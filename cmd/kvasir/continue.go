package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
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
	b, g, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	return f.run(ctx, opts, b, g)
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

func sameWakeTarget(repo string, wake []string) bool {
	if len(wake) < 2 {
		return false
	}
	if wake[0] != "kvasir" && !isRunningBinary(wake[0]) {
		return false
	}
	if wake[1] == "wake-worker" {
		return true
	}
	return len(wake) >= 4 && wake[1] == "--repo" && sameExistingPath(repo, wake[2]) && wake[3] == "wake-worker"
}

func isRunningBinary(name string) bool {
	exe, err := os.Executable()
	return err == nil && sameExistingPath(name, exe)
}

func sameExistingPath(a, b string) bool {
	left, err := os.Stat(filepath.Clean(a))
	if err != nil {
		return false
	}
	right, err := os.Stat(filepath.Clean(b))
	return err == nil && os.SameFile(left, right)
}
