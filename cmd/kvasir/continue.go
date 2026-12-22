package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/session"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

type continueFlags struct {
	claimKey
	stm, from, commit, digest string
	round                     int
	noReport                  bool
}

func (f *continueFlags) bind(fs *flag.FlagSet) {
	f.flags(fs)
	fs.StringVar(&f.stm, "stm", "", "stimulus ID")
	fs.IntVar(&f.round, "round", 0, "current claim round")
	fs.StringVar(&f.from, "from", "", "interrupted Kvasir invocation ID from usage")
	fs.StringVar(&f.commit, "commit", "", "full commit at the clean claim HEAD")
	fs.StringVar(&f.digest, "report-sha256", "", "SHA-256 of the original published report file")
	fs.BoolVar(&f.noReport, "no-report", false, "require no report for this implementation claim")
}

func cmdContinue(ctx context.Context, opts globalOpts, args []string) int {
	var f continueFlags
	if !parseSubFlags(opts, "continue", args, f.bind) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if !f.valid() || f.stm == "" || f.round < 1 || f.from == "" || f.commit == "" || f.noReport == (f.digest != "") {
		return p.usageErr("identify the interrupted turn and supply exactly one report condition", "Run: kvasir continue --help")
	}
	// Resolve the repository once, so that the bus, registry, brief store and
	// worker adapter all use the same physical path, even through a symlink.
	repo, err := continuationRepo(opts.repo)
	if err != nil {
		return claimConflict(p, err.Error())
	}
	opts.repo = repo
	b, g, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	return f.run(ctx, opts, b, g)
}

// continuationRepo returns the physical path of the operator's repository.
// CanonicalRepoPath cleans "link/.." away before it follows links, but Git and
// the OS follow the link first. Refuse a path where the two disagree.
func continuationRepo(raw string) (string, error) {
	raw = cmp.Or(raw, ".")
	repo, err := session.CanonicalRepoPath(raw)
	if err != nil || !sameExistingPath(raw, repo) {
		return "", errors.New("repository path is missing or ambiguous: pass --repo with its physical path")
	}
	return repo, nil
}

func (f continueFlags) run(ctx context.Context, opts globalOpts, b *bus.Bus, g *worktree.GitAdapter) int {
	p := newPrinter(opts)
	cfg, err := b.LoadConfig(ctx)
	if err != nil {
		return p.fail(err, "")
	}
	family := model.FamilyID(f.actor)
	provider, override, err := continuationProvider(opts.repo, family, cfg.Families[family].WakeCmd)
	if err != nil {
		return claimConflict(p, err.Error())
	}
	cs, err := brief.OpenExisting(opts.repo)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = cs.Close() }()
	reg, err := session.OpenRegistry(opts.repo)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = reg.Close() }()
	adapter := session.NewWorkerAdapter(opts.repo, b, reg, cs, provider, session.OSRunner{})
	adapter.SetLaunchOverride(override)
	req := session.ContinuationRequest{
		Stm: model.StimulusID(f.stm), HandoffID: model.HandoffID(f.id), Family: family,
		Round: f.round, Epoch: model.ClaimEpoch(f.epoch), PriorInvocationID: f.from, Commit: model.CommitHash(f.commit),
		Validate: f.validator(b, g, cs),
	}
	if err := adapter.Continue(ctx, req); err != nil {
		if errors.Is(err, session.ErrContinuationRefused) {
			return claimConflict(p, "continuation refused: verify the claim, prior attempt, report, worktree and session ownership")
		}
		return failSessionErr(p, err, "Inspect kvasir status and kvasir usage before acting.")
	}
	return p.ok(map[string]string{"continued_from": f.from, "handoff_id": f.id}, fmt.Sprintf("continued %s from %s", f.id, f.from), "kvasir status")
}

func (f continueFlags) validator(b *bus.Bus, g *worktree.GitAdapter, cs *brief.Store) func(context.Context, model.Handoff, string) error {
	return func(ctx context.Context, h model.Handoff, dir string) error {
		t, err := f.target(ctx, b, g)
		if err != nil || t.stm != h.Stm || t.round != h.Round || t.dir != dir || string(t.head) != f.commit {
			return errors.New("claim checkout changed")
		}
		return cs.CheckContinuationReport(h, t.head, f.digest)
	}
}

// Continuation must use the configured wake-worker invocation. In particular,
// never replace a scoped wrapper with an unrestricted provider binary.
func continuationProvider(repo string, family model.FamilyID, wake []string) (session.Provider, session.LaunchOptions, error) {
	var zero session.LaunchOptions
	name, bin, override, ok := parseWakeWorkerCmd(family, wake)
	if !ok || !sameWakeTarget(repo, wake) || validateLaunchFlags(override) != nil {
		return nil, zero, errors.New("continuation requires a direct kvasir wake-worker launcher for this repository")
	}
	prov, err := session.BuiltinProvider(name, bin)
	return prov, override, err
}

// sameWakeTarget resolves relative launcher paths against repo, the directory
// kvasir watch runs wake_cmd in, never against the operator's own directory.
// wake-worker passes --repo to Git as written but cleans it to find its state,
// so both readings must name repo.
func sameWakeTarget(repo string, wake []string) bool {
	if len(wake) < 2 {
		return false
	}
	if wake[0] != "kvasir" && !isRunningBinary(repo, wake[0]) {
		return false
	}
	if wake[1] == "wake-worker" {
		return true
	}
	if len(wake) < 4 || wake[1] != "--repo" || wake[3] != "wake-worker" {
		return false
	}
	target := launcherPath(repo, wake[2])
	return sameExistingPath(repo, target) && sameExistingPath(repo, filepath.Clean(target))
}

// isRunningBinary follows os/exec: a bare name comes from PATH and any other
// relative name from the launcher directory.
func isRunningBinary(repo, name string) bool {
	if filepath.Base(name) != name {
		name = launcherPath(repo, name)
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		return false
	}
	exe, err := os.Executable()
	return err == nil && sameExistingPath(bin, exe)
}

// launcherPath returns name as seen from dir. It does not use filepath.Join,
// which would clean "link/.." and so could name a different file. It returns
// "" for Windows paths such as \x and C:x, which are not relative to dir.
func launcherPath(dir, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	if filepath.VolumeName(name) != "" || (name != "" && os.IsPathSeparator(name[0])) {
		return ""
	}
	return dir + string(filepath.Separator) + name
}

// sameExistingPath compares the files that the OS finds, without cleaning.
func sameExistingPath(a, b string) bool {
	left, err := os.Stat(a)
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
}
