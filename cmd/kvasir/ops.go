package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

func cmdInit(ctx context.Context, opts globalOpts, args []string) int {
	var branch string
	var writeCfg, dryRun bool
	if !parseSubFlags(opts, "init", args, func(fs *flag.FlagSet) {
		fs.StringVar(&branch, "branch", "main", "target branch name")
		fs.BoolVar(&writeCfg, "write-config", false, "write starter kvasir.toml if missing")
		fs.BoolVar(&dryRun, "dry-run", false, "report planned actions without mutating files")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	if dryRun {
		return p.ok(map[string]any{"repo": opts.repo, "target_branch": branch, "write_config": writeCfg, "dry_run": true},
			fmt.Sprintf("Would initialize .kvasir/ in %s (target_branch=%s)", opts.repo, branch), "")
	}
	res, err := worktree.InitRepo(opts.repo, branch, writeCfg)
	if err != nil {
		return p.fail(err, "Ensure --repo points to an initialized git repository.")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	state, err := b.Init(ctx, branch)
	if err != nil {
		return p.fail(err, "")
	}
	human := fmt.Sprintf("Initialized bus in %s (target_branch=%s, exclude_updated=%v, config_created=%v)",
		res.BusDir, state.TargetBranch, res.ExcludeUpdated, res.ConfigCreated)
	return p.ok(map[string]any{"init": res, "bus": state}, human, "Verify setup with: kvasir doctor")
}

func cmdStatus(ctx context.Context, opts globalOpts, args []string) int {
	if !parseSubFlags(opts, "status", args, func(*flag.FlagSet) {}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "Run: kvasir init --branch main")
	}
	defer func() { _ = b.Close() }()
	snap, err := b.Status(ctx)
	if err != nil {
		return p.fail(err, "")
	}
	human := fmt.Sprintf("bus: mode=%s seq=%d target=%s stimuli=%d handoffs=%d",
		snap.Bus.Mode, snap.Bus.Seq, snap.Bus.TargetBranch, len(snap.Stimuli), len(snap.Handoffs))
	return p.ok(snap, human, "Check conformance with: kvasir doctor")
}

func cmdWatch(ctx context.Context, opts globalOpts, args []string) int {
	var interval time.Duration
	var once bool
	if !parseSubFlags(opts, "watch", args, func(fs *flag.FlagSet) {
		fs.DurationVar(&interval, "interval", watch.DefaultPollInterval, "poll interval")
		fs.BoolVar(&once, "once", false, "run a single sweep-and-notify tick and exit")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	w := watch.New(b, watch.ExecNotifier{Dir: opts.repo}, interval)
	if once {
		if err := w.Tick(ctx); err != nil {
			return p.fail(err, "")
		}
		return p.ok(map[string]bool{"ticked": true}, "watch tick complete", "")
	}
	_, _ = fmt.Fprintf(opts.stderr, "watching %s every %s (ctrl-c to stop)\n", opts.repo, interval)
	if err := w.Run(ctx); err != nil {
		return p.fail(err, "")
	}
	return bus.ExitOK
}

func cmdDoctor(ctx context.Context, opts globalOpts, args []string) int {
	if !parseSubFlags(opts, "doctor", args, func(*flag.FlagSet) {}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "Run: kvasir init --branch main")
	}
	defer func() { _ = b.Close() }()
	snap, err := b.Status(ctx)
	if err != nil {
		return p.fail(err, "")
	}
	cfg, err := b.LoadConfig(ctx)
	if err != nil {
		return p.fail(err, "Commit a valid KV-06 kvasir.toml to target branch HEAD.")
	}
	events, err := b.ValidateTraceFile(ctx)
	if err != nil {
		return p.fail(err, "Inspect .kvasir/events.jsonl for KV-25 conformance errors.")
	}
	report := map[string]any{
		"target_branch": snap.Bus.TargetBranch,
		"mode":          snap.Bus.Mode,
		"families":      len(cfg.Families),
		"events_valid":  events,
		"ok":            true,
	}
	human := fmt.Sprintf("doctor: OK (target=%s, mode=%s, families=%d, events_checked=%d)",
		snap.Bus.TargetBranch, snap.Bus.Mode, len(cfg.Families), events)
	return p.ok(report, human, "")
}

func cmdPrune(ctx context.Context, opts globalOpts, args []string) int {
	var dryRun bool
	if !parseSubFlags(opts, "prune", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&dryRun, "dry-run", false, "list terminal worktrees without removing them")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	b, ga, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	snap, err := b.Status(ctx)
	if err != nil {
		return p.fail(err, "")
	}
	pruned := make([]string, 0)
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		if h.Status.IsActive() || h.ClaimEpoch == 0 {
			continue
		}
		branch := fmt.Sprintf("kvasir/%s/%s/e%d", h.Stm, h.ID, h.ClaimEpoch)
		safeDir := filepath.Join(opts.repo, ".kvasir", "worktrees", branch)
		if !dryRun {
			_ = ga.RemoveWorktree(ctx, branch)
			_ = os.RemoveAll(safeDir)
		}
		pruned = append(pruned, branch)
	}
	return p.ok(map[string]any{"pruned": pruned, "dry_run": dryRun},
		fmt.Sprintf("prune: %d terminal handoff worktrees (dry_run=%v)", len(pruned), dryRun), "")
}

func parseFamily(s string) (model.FamilyID, error) {
	if s == "" {
		return "", errors.New("--actor is required")
	}
	return model.FamilyID(s), nil
}
