// Package worktree implements outer OS, git worktree, TOML config, holdout,
// and subprocess runner adapters for internal/bus consumer-owned ports.
package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/platform"
)

const (
	kvasirRefPrefix = "refs/heads/kvasir/"
	headsRefPrefix  = "refs/heads/"
)

// GitAdapter implements bus.GitRepo using the system git binary with NUL-delimited
// parsing and strict KV-05 ref prefix confinement.
type GitAdapter struct {
	repoDir      string
	targetBranch string
	mu           sync.Mutex
	mergeDir     string
}

// NewGitAdapter returns a GitAdapter rooted at repoDir for targetBranch.
func NewGitAdapter(repoDir, targetBranch string) *GitAdapter {
	return &GitAdapter{
		repoDir:      repoDir,
		targetBranch: targetBranch,
	}
}

// IntegrationWorktreeDir returns the directory of the dedicated integration worktree
// populated by the most recent MergeInWorktree call.
func (g *GitAdapter) IntegrationWorktreeDir() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.mergeDir != "" {
		return g.mergeDir
	}
	return g.defaultMergeDir()
}

func (g *GitAdapter) defaultMergeDir() string {
	return filepath.Join(g.repoDir, ".kvasir", "integration-worktree")
}

// ShowFile reads path from commit/ref (e.g. refs/heads/main:kvasir.toml) without reading the working tree.
func (g *GitAdapter) ShowFile(ctx context.Context, ref, relPath string) (string, error) {
	out, err := g.runGit(ctx, g.repoDir, "show", ref+":"+relPath)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// Head returns the full commit hash currently referenced by ref.
func (g *GitAdapter) Head(ctx context.Context, ref string) (model.CommitHash, error) {
	out, err := g.runGit(ctx, g.repoDir, "rev-parse", "--verify", "--end-of-options", ref)
	if err != nil {
		return "", fmt.Errorf("git head %s: %w", ref, err)
	}
	return model.CommitHash(strings.TrimSpace(string(out))), nil
}

// ResolveCommit resolves a revision string to a full 40- or 64-hex commit hash,
// never parsing option-like input as a git flag.
func (g *GitAdapter) ResolveCommit(ctx context.Context, rev string) (model.CommitHash, error) {
	out, err := g.runGit(ctx, g.repoDir, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve commit %q: %w", rev, err)
	}
	hex := strings.TrimSpace(string(out))
	if !isHexCommitHash(hex) {
		return "", fmt.Errorf("resolve commit %q: unexpected hash %q", rev, hex)
	}
	return model.CommitHash(hex), nil
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isHexCommitHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := range len(s) {
		if !isHexByte(s[i]) {
			return false
		}
	}
	return true
}

// IsAncestor reports whether ancestor is reachable from descendant.
func (g *GitAdapter) IsAncestor(ctx context.Context, ancestor, descendant model.CommitHash) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", g.repoDir, "-c", "core.hooksPath="+os.DevNull, "merge-base", "--is-ancestor", "--end-of-options", string(ancestor), string(descendant))
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor: %w", err)
}

// Diff computes bus-verified KV-17 diff metrics between base and tip.
// Renames and copies include both old and new paths in TouchedWrite.
func (g *GitAdapter) Diff(ctx context.Context, base, tip model.CommitHash) (bus.DiffSummary, error) {
	nsOut, err := g.runGit(ctx, g.repoDir, "-c", "core.quotepath=false", "diff", "--raw", "--ignore-submodules=none", "-z", "-M", "--find-renames", "--end-of-options", string(base), string(tip))
	if err != nil {
		return bus.DiffSummary{}, fmt.Errorf("git diff --raw: %w", err)
	}
	summary, err := parseRawDiff(nsOut)
	if err != nil {
		return bus.DiffSummary{}, err
	}
	numOut, err := g.runGit(ctx, g.repoDir, "-c", "core.quotepath=false", "diff", "--numstat", "-z", "--end-of-options", string(base), string(tip))
	if err != nil {
		return bus.DiffSummary{}, fmt.Errorf("git diff --numstat: %w", err)
	}
	summary.SliceLOC, summary.HasBinary = parseNumstatLOCZ(numOut)
	return summary, nil
}

// ExistingTestChanges lists the files matching testPaths that commit changed or
// deleted since it left the target branch. A renamed test counts as deleted.
func (g *GitAdapter) ExistingTestChanges(ctx context.Context, commit model.CommitHash, testPaths []model.TestPathPattern) ([]string, error) {
	out, err := g.runGit(ctx, g.repoDir, "diff", "--name-status", "--no-renames", "--diff-filter=a", "-z", "--end-of-options", headsRefPrefix+g.targetBranch+"..."+string(commit))
	if err != nil {
		return nil, fmt.Errorf("git diff --name-status: %w", err)
	}
	var changes []string
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		status, path := fields[i], fields[i+1]
		if !model.TestPathsMatchAllFiles(testPaths, []string{path}) {
			continue
		}
		verb := "changed"
		if status == "D" {
			verb = "deleted"
		}
		changes = append(changes, verb+" "+path)
	}
	return changes, nil
}

type pathSet struct {
	seen    map[string]struct{}
	summary *bus.DiffSummary
}

func (ps *pathSet) add(p string) {
	if p == "" {
		return
	}
	if _, ok := ps.seen[p]; ok {
		return
	}
	ps.seen[p] = struct{}{}
	ps.summary.TouchedWrite = append(ps.summary.TouchedWrite, p)
	ps.summary.AllChangedFiles = append(ps.summary.AllChangedFiles, p)
}

func parseRawDiff(raw []byte) (bus.DiffSummary, error) {
	summary := bus.DiffSummary{AddedOnly: true}
	if len(raw) == 0 {
		return summary, nil
	}
	parts := bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
	ps := pathSet{seen: make(map[string]struct{}, len(parts)), summary: &summary}
	for i := 0; i < len(parts); {
		status, err := regularChange(parts[i])
		if err != nil {
			return bus.DiffSummary{}, err
		}
		i++
		if status == "" || i >= len(parts) {
			break
		}
		if status[0] != 'A' {
			summary.AddedOnly = false
		}
		if (status[0] == 'R' || status[0] == 'C') && i+1 < len(parts) {
			ps.add(string(parts[i]))
			ps.add(string(parts[i+1]))
			summary.SliceFiles++
			i += 2
			continue
		}
		ps.add(string(parts[i]))
		summary.SliceFiles++
		i++
	}
	return summary, nil
}

func regularChange(header []byte) (string, error) {
	fields := bytes.Fields(header)
	if len(fields) != 5 {
		return "", errors.New("invalid git raw diff header")
	}
	for _, mode := range fields[:2] {
		switch strings.TrimPrefix(string(mode), ":") {
		case "000000", "100644", "100755":
		default:
			return "", &bus.Error{Kind: bus.KindConflict, Rule: "KV-17", Msg: fmt.Sprintf("unsupported git mode %s (symlinks and gitlinks cannot be delivered)", mode)}
		}
	}
	return string(fields[4]), nil
}

func parseNumstatLOCZ(raw []byte) (int, bool) {
	total, skip := 0, 0
	binary := false
	for entry := range bytes.SplitSeq(raw, []byte{0}) {
		if skip > 0 {
			skip--
			continue
		}
		add, rest, ok := bytes.Cut(entry, []byte{'\t'})
		if !ok {
			continue
		}
		del, path, ok := bytes.Cut(rest, []byte{'\t'})
		if !ok {
			continue
		}
		// A rename has two following NUL-terminated paths.
		if len(path) == 0 {
			skip = 2
		}
		if string(add) == "-" || string(del) == "-" {
			binary = true
			continue
		}
		a, _ := strconv.Atoi(string(add))
		d, _ := strconv.Atoi(string(del))
		total += a + d
	}
	return total, binary
}

// MergeInWorktree checks out base in the dedicated detached integration worktree
// and merges each commit in others without editing the primary checkout (KV-19).
func (g *GitAdapter) MergeInWorktree(ctx context.Context, base model.CommitHash, others []model.CommitHash) (bus.MergeResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	dir := g.defaultMergeDir()
	if err := g.ensureDetachedWorktree(ctx, dir, base); err != nil {
		return bus.MergeResult{}, err
	}
	g.mergeDir = dir
	for _, other := range others {
		if other == "" {
			continue
		}
		// Bus-owned merges disable user signing here and hooks in runGit;
		// --end-of-options keeps other from being parsed as a flag.
		if _, err := g.runGit(ctx, dir, "-c", "user.name=Kvasir", "-c", "user.email=kvasir@local",
			"-c", "commit.gpgsign=false",
			"merge", "--no-edit", "--no-ff", "--end-of-options", string(other)); err != nil {
			unmerged, uErr := g.runGit(ctx, dir, "diff", "--name-only", "--diff-filter=U")
			_, _ = g.runGit(ctx, dir, "merge", "--abort")
			if uErr == nil && len(bytes.TrimSpace(unmerged)) > 0 {
				// Like the output of a failed check, this is only shown, not recorded.
				_, _ = fmt.Fprintf(os.Stderr, "merging %s conflicts in:\n%s", other, unmerged)
				return bus.MergeResult{Conflict: true}, nil
			}
			return bus.MergeResult{}, fmt.Errorf("git merge %s: %w", other, err)
		}
	}
	head, err := g.runGit(ctx, dir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return bus.MergeResult{}, fmt.Errorf("git merge head: %w", err)
	}
	return bus.MergeResult{Commit: model.CommitHash(strings.TrimSpace(string(head)))}, nil
}

func (g *GitAdapter) ensureDetachedWorktree(ctx context.Context, dir string, base model.CommitHash) error {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		if g.resetWorktree(ctx, dir, base) == nil {
			return nil
		}
		// A killed land can leave a stale index.lock. merge.lock keeps everyone else out, so start over.
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("clean integration worktree: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	_, _ = g.runGit(ctx, g.repoDir, "worktree", "prune")
	if _, err := g.runGit(ctx, g.repoDir, "worktree", "add", "--force", "--detach", "--end-of-options", dir, string(base)); err != nil {
		return fmt.Errorf("create integration worktree: %w", err)
	}
	return nil
}

func (g *GitAdapter) resetWorktree(ctx context.Context, dir string, base model.CommitHash) error {
	_, _ = g.runGit(ctx, dir, "merge", "--abort")
	if _, err := g.runGit(ctx, dir, "checkout", "--force", "--detach", "--end-of-options", string(base)); err != nil {
		return err
	}
	_, err := g.runGit(ctx, dir, "clean", "-fdx")
	return err
}

// CASUpdateRef atomically advances a KV-05-allowed ref from expected to next.
// For the configured target branch, it refuses if any worktree currently has that exact ref checked out.
func (g *GitAdapter) CASUpdateRef(ctx context.Context, ref string, expected, next model.CommitHash) error {
	if err := g.validateAllowedRef(ref); err != nil {
		return err
	}
	if g.targetBranch != "" && ref == headsRefPrefix+g.targetBranch {
		if err := g.requireRefFree(ctx, ref); err != nil {
			return err
		}
	}
	if _, err := g.runGit(ctx, g.repoDir, "update-ref", "--", ref, string(next), string(expected)); err != nil {
		return fmt.Errorf("git cas update-ref %s: %w", ref, err)
	}
	return nil
}

// WorktreesWithRef returns paths of all git worktrees whose HEAD is attached to the exact full ref
// (e.g. refs/heads/main). Detached HEADs and other branches are ignored.
func (g *GitAdapter) WorktreesWithRef(ctx context.Context, ref string) ([]string, error) {
	out, err := g.runGit(ctx, g.repoDir, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, fmt.Errorf("git worktree list: %w", err)
	}
	return parseWorktreesWithRef(out, ref)
}

func (g *GitAdapter) requireRefFree(ctx context.Context, ref string) error {
	holders, err := g.WorktreesWithRef(ctx, ref)
	if err != nil {
		return &bus.RefUpdateRefusedError{Ref: ref, Err: err}
	}
	if len(holders) > 0 {
		return &bus.RefUpdateRefusedError{Ref: ref, Holders: holders}
	}
	return nil
}

func parseWorktreesWithRef(raw []byte, targetRef string) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("empty git worktree list output")
	}
	fields := bytes.Split(raw, []byte{0})
	var (
		holders []string
		wtPath  string
		branch  string
		seen    int
	)
	flush := func() {
		if wtPath == "" {
			return
		}
		seen++
		if branch == targetRef {
			holders = append(holders, wtPath)
		}
		wtPath = ""
		branch = ""
	}
	for _, f := range fields {
		if len(f) == 0 {
			flush()
			continue
		}
		line := string(f)
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			wtPath = p
		} else if b, ok := strings.CutPrefix(line, "branch "); ok {
			branch = b
		}
	}
	flush()
	if seen == 0 {
		return nil, errors.New("unparseable git worktree list output: no worktree entries")
	}
	return holders, nil
}

// DeleteRef removes a Kvasir-managed ref only if it still points at expected.
func (g *GitAdapter) DeleteRef(ctx context.Context, ref string, expected model.CommitHash) error {
	if !strings.HasPrefix(ref, kvasirRefPrefix) {
		return fmt.Errorf("KV-05: refusing to delete non-kvasir ref %q", ref)
	}
	_, err := g.runGit(ctx, g.repoDir, "update-ref", "-d", "--", ref, string(expected))
	if err != nil {
		return fmt.Errorf("git delete-ref %s: %w", ref, err)
	}
	return nil
}

// CreateWorktree creates a dedicated git worktree for branch starting from base (KV-05).
func (g *GitAdapter) CreateWorktree(ctx context.Context, branch string, base model.CommitHash) error {
	if !strings.HasPrefix(branch, "kvasir/") {
		return fmt.Errorf("KV-05: refusing to create non-kvasir worktree branch %q", branch)
	}
	dir := g.worktreePath(branch)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err == nil {
		return g.validateInterruptedSetup(ctx, branch, base, info)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// A crash can also leave just the ref. Never reset it to another commit.
	tip, err := g.Head(ctx, "refs/heads/"+branch)
	if err == nil {
		if tip != base {
			return fmt.Errorf("stale claim branch %s at %s", branch, tip)
		}
		_, err = g.runGit(ctx, g.repoDir, "worktree", "add", dir, branch)
	} else {
		_, err = g.runGit(ctx, g.repoDir, "worktree", "add", "-b", branch, dir, string(base))
	}
	if err != nil {
		return fmt.Errorf("git worktree add %s: %w", branch, err)
	}
	return nil
}

// WorktreeExists checks the dedicated worktree path without following a final symlink.
func (g *GitAdapter) WorktreeExists(branch string) (bool, error) {
	_, err := os.Lstat(g.worktreePath(branch))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// RemoveWorktree removes the dedicated git worktree for branch if present.
func (g *GitAdapter) RemoveWorktree(ctx context.Context, branch string) error {
	return g.PruneWorktree(ctx, branch, false, false)
}

// PruneWorktree never bypasses identity checks, even with explicit permission
// to discard uncommitted changes. A single --force respects Git worktree locks.
func (g *GitAdapter) PruneWorktree(ctx context.Context, branch string, force, dryRun bool) error {
	if !strings.HasPrefix(branch, "kvasir/") {
		return fmt.Errorf("refusing to prune unmanaged branch %q", branch)
	}
	if err := g.checkWorktree(ctx, branch); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	dir := g.worktreePath(branch)
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	} else if err := g.requireClean(ctx, dir); err != nil {
		return err
	}
	if dryRun {
		return nil
	}
	if _, err := g.runGit(ctx, g.repoDir, append(args, dir)...); err != nil {
		return fmt.Errorf("git worktree remove %s: %w", branch, err)
	}
	return nil
}

func (g *GitAdapter) checkWorktree(ctx context.Context, branch string) error {
	dir := g.worktreePath(branch)
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	ref := "refs/heads/" + branch
	holders, err := g.WorktreesWithRef(ctx, ref)
	if err != nil {
		return err
	}
	if !info.IsDir() || len(holders) != 1 {
		return fmt.Errorf("unrecognized worktree for %s", branch)
	}
	holder, err := os.Stat(holders[0])
	if err != nil || !os.SameFile(info, holder) {
		return fmt.Errorf("refusing to remove unrelated checkout for %s", branch)
	}
	return nil
}

func (g *GitAdapter) worktreePath(branch string) string {
	safe := strings.NewReplacer("/", "__", "\\", "__", ":", "_").Replace(branch)
	return filepath.Join(g.repoDir, ".kvasir", "worktrees", safe)
}

func (g *GitAdapter) validateAllowedRef(ref string) error {
	if strings.HasPrefix(ref, kvasirRefPrefix) {
		return nil
	}
	if g.targetBranch != "" && ref == headsRefPrefix+g.targetBranch {
		return nil
	}
	return fmt.Errorf("KV-05: refusing to mutate disallowed ref %q", ref)
}

func (g *GitAdapter) runGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	full := make([]string, 0, len(args)+6)
	// A file system monitor would outlive the command and keep its inherited locks.
	full = append(full, "-C", dir, "-c", "core.hooksPath="+os.DevNull, "-c", "core.fsmonitor=false")
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	platform.InheritLocks(ctx, cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// validateInterruptedSetup accepts only a registered, pristine checkout of
// the exact claim branch and starting commit. A stale directory is evidence.
func (g *GitAdapter) validateInterruptedSetup(ctx context.Context, branch string, base model.CommitHash, info os.FileInfo) error {
	ref := "refs/heads/" + branch
	holders, err := g.WorktreesWithRef(ctx, ref)
	if err != nil {
		return err
	}
	if len(holders) != 1 || !info.IsDir() {
		return fmt.Errorf("unrecognized claim worktree %s", branch)
	}
	holder, err := os.Stat(holders[0])
	if err != nil || !os.SameFile(info, holder) {
		return fmt.Errorf("claim branch %s checked out elsewhere", branch)
	}
	head, err := g.Head(ctx, ref)
	if err != nil || head != base {
		return fmt.Errorf("unexpected claim head for %s", branch)
	}
	return g.requireClean(ctx, holders[0])
}

func (g *GitAdapter) requireClean(ctx context.Context, dir string) error {
	status, err := g.runGit(ctx, dir, "--no-optional-locks", "status", "--porcelain", "--ignored", "--untracked-files=normal")
	if err != nil {
		return err
	}
	if len(status) != 0 {
		return fmt.Errorf("worktree %s contains modified, untracked or ignored files", dir)
	}
	return nil
}
