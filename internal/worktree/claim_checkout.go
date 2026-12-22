package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/razvan-grq/kvasir/internal/model"
)

// ClaimCheckout verifies the registered branch and clean checkout before a
// local check or continuation. Revalidate after running a check.
func (g *GitAdapter) ClaimCheckout(ctx context.Context, h model.Handoff) (string, model.CommitHash, error) {
	if err := checkGitEnvironment(); err != nil {
		return "", "", err
	}
	branch := fmt.Sprintf("kvasir/%s/%s/e%d", h.Stm, h.ID, h.ClaimEpoch)
	if err := g.checkWorktree(ctx, branch); err != nil {
		return "", "", errors.New("claim worktree does not match the registered branch")
	}
	dir, err := g.claimDirectory(branch)
	if err != nil {
		return "", "", err
	}
	if err := g.checkClaimIndex(ctx, dir); err != nil {
		return "", "", err
	}
	ref := "refs/heads/" + branch
	out, err := g.runGit(ctx, dir, "symbolic-ref", "-q", "HEAD")
	if err != nil || strings.TrimSpace(string(out)) != ref {
		return "", "", errors.New("claim branch changed")
	}
	commit, err := g.Head(ctx, ref)
	if err != nil || !isHexCommitHash(string(commit)) {
		return "", "", errors.New("cannot identify claim commit")
	}
	if err = g.requireClean(ctx, dir); err != nil {
		return "", "", errors.New("claim worktree must be clean")
	}
	return dir, commit, nil
}

func (g *GitAdapter) claimDirectory(branch string) (string, error) {
	repo, err := filepath.Abs(g.repoDir)
	if err != nil {
		return "", err
	}
	repo, err = filepath.EvalSymlinks(repo)
	if err != nil {
		return "", err
	}
	dir := repo
	for _, part := range []string{".kvasir", "worktrees", filepath.Base(g.worktreePath(branch))} {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return "", errors.New("missing or linked claim directory")
		}
	}
	return dir, nil
}

func checkGitEnvironment() error {
	// An inherited Git override can make both status and the check inspect
	// a different checkout even when Git is given the right directory.
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_NAMESPACE"} {
		if _, ok := os.LookupEnv(key); ok {
			return fmt.Errorf("unset %s before checking a claim", key)
		}
	}
	return nil
}

// A matching path and branch can survive replacement of a registered checkout.
// Git status also omits changes to assume-unchanged or skip-worktree entries.
func (g *GitAdapter) checkClaimIndex(ctx context.Context, dir string) error {
	primary, err := g.commonGitDir(ctx, g.repoDir)
	if err != nil {
		return errors.New("cannot identify primary repository")
	}
	claim, err := g.commonGitDir(ctx, dir)
	if err != nil || !os.SameFile(primary, claim) {
		return errors.New("claim checkout belongs to another repository")
	}
	raw, err := g.runGit(ctx, dir, "ls-files", "-v", "-z")
	if err != nil {
		return errors.New("cannot inspect claim index")
	}
	for entry := range strings.SplitSeq(string(raw), "\x00") {
		if entry != "" && !strings.HasPrefix(entry, "H ") {
			return errors.New("claim index contains hidden or unresolved entries")
		}
	}
	return nil
}

func (g *GitAdapter) commonGitDir(ctx context.Context, dir string) (os.FileInfo, error) {
	raw, err := g.runGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	return os.Stat(strings.TrimSuffix(string(raw), "\n"))
}
