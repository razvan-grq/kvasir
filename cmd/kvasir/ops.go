package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"iter"
	"path/filepath"
	"strings"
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
	p := newPrinter(opts)
	if len(args) != 0 {
		return p.noArgUsage("status", args, statusHelpText())
	}
	snap, trace, err := bus.Inspect(ctx, filepath.Join(opts.repo, ".kvasir"))
	if err != nil {
		return inspectionFailure(p, opts.repo, snap, err, false)
	}
	ga := worktree.NewGitAdapter(opts.repo, snap.Bus.TargetBranch)
	view := buildStatusView(ctx, opts.repo, trace, ga, snap)
	return p.ok(view, formatStatusHuman(view), view.Progress.NextAction)
}

func inspectionHint(repo string, err error) string {
	switch {
	case bus.IsKind(err, bus.KindConfig):
		return fmt.Sprintf("Run kvasir init --branch main from %q with KVASIR_REPO unset.", cleanRepoPath(repo))
	case bus.IsKind(err, bus.KindConflict):
		return fmt.Sprintf("Run kvasir doctor (without --setup) from %q with KVASIR_REPO unset to complete recovery, then repeat this check.", cleanRepoPath(repo))
	case errors.Is(err, fs.ErrNotExist):
		return "Check the --repo path and the repository's .kvasir directory."
	default:
		return defaultFixHint(bus.ExitCodeOf(err))
	}
}

func inspectionFailure(p printer, repo string, snap bus.Snapshot, err error, setup bool) int {
	fix := inspectionHint(repo, err)
	var data map[string]any
	if setup {
		checks := newSetupChecks()
		checks.record("inspection", fix)
		data = checks.data(snap.Bus.TargetBranch)
		fix += " " + untested
	}
	if snap.Bus.TargetBranch != "" {
		if data == nil {
			data = map[string]any{}
		}
		data["unconfirmed_snapshot"] = snap
		if !p.asJSON {
			_, _ = fmt.Fprintf(p.stderr, "unconfirmed snapshot: mode=%s seq=%d target=%s handoffs=%d\n", snap.Bus.Mode, snap.Bus.Seq, snap.Bus.TargetBranch, len(snap.Handoffs))
			for _, stm := range snap.Stimuli {
				_, _ = fmt.Fprintf(p.stderr, "  stimulus %s status=%s\n", stm.ID, stm.Status)
			}
		}
	}
	if e, ok := errors.AsType[*bus.Error](err); ok {
		return p.reportError(e.ExitCode(), jsonErrorBody{Code: e.Rule, Message: e.Msg, Fix: fix, Transient: e.Kind == bus.KindLockBusy}, data)
	}
	return p.failWithData(err, fix, data)
}

func cmdWatch(ctx context.Context, opts globalOpts, args []string) int {
	var interval, wakeTimeout, alertTimeout, retryBackoff time.Duration
	var maxConcurrent, maxRetries int
	var once bool
	if !parseSubFlags(opts, "watch", args, func(fs *flag.FlagSet) {
		fs.DurationVar(&interval, "interval", watch.DefaultPollInterval, "poll interval")
		fs.IntVar(&maxConcurrent, "max-concurrent", watch.DefaultMaxConcurrent, "max concurrent wake/alert subprocesses")
		fs.DurationVar(&wakeTimeout, "wake-timeout", watch.DefaultWakeTimeout, "per-invocation wake command timeout")
		fs.DurationVar(&alertTimeout, "alert-timeout", watch.DefaultAlertTimeout, "per-invocation notify_cmd timeout")
		fs.IntVar(&maxRetries, "max-retries", watch.DefaultMaxRetries, "max attempts per unchanged wake key")
		fs.DurationVar(&retryBackoff, "retry-backoff", watch.DefaultRetryBackoff, "base exponential retry backoff")
		fs.BoolVar(&once, "once", false, "run one sweep, dispatch eligible wakes, wait for completion, and exit")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	state := filepath.Join(opts.repo, ".kvasir")
	release, err := watch.Lock(state)
	if errors.Is(err, watch.ErrBusy) {
		return p.fail(&bus.Error{Kind: bus.KindLockBusy, Rule: "WATCHER_RUNNING", Msg: "another kvasir watch is running for this repository"}, "Leave it running, or stop it first.")
	}
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = release() }()
	w := watch.New(b, watch.ExecNotifier{Dir: opts.repo}, interval,
		watch.WithMaxConcurrent(maxConcurrent),
		watch.WithWakeTimeout(wakeTimeout),
		watch.WithAlertTimeout(alertTimeout),
		watch.WithMaxRetries(maxRetries),
		watch.WithRetryBackoff(retryBackoff),
		watch.WithLogger(opts.stderr),
		watch.WithQuestionLog(state),
	)
	if once {
		if err := w.TickOnce(ctx); err != nil {
			return p.fail(err, "")
		}
		return p.ok(map[string]bool{"ticked": true}, "watch tick complete", "")
	}
	_, _ = fmt.Fprintf(opts.stderr, "watching %s every %s (ctrl-c cancels in-flight wakes and waits)\n", opts.repo, interval)
	if err := w.Run(ctx); err != nil {
		return p.fail(err, "")
	}
	return bus.ExitOK
}

func cmdDoctor(ctx context.Context, opts globalOpts, args []string) int {
	var setup bool
	if !parseSubFlags(opts, "doctor", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&setup, "setup", false, "check committed configuration, launchers, worktree access and target availability offline")
	}) {
		return bus.ExitUsage
	}
	if setup {
		return checkSetup(ctx, opts)
	}
	p := newPrinter(opts)
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "Run: kvasir init --branch main")
	}
	defer func() { _ = b.Close() }()
	if _, err := b.Status(ctx); err != nil {
		return p.fail(err, "")
	}
	cfg, err := b.LoadConfig(ctx)
	if err != nil {
		return p.fail(err, "Commit a valid KV-06 kvasir.toml to target branch HEAD.")
	}
	snap, events, err := b.Diagnose(ctx)
	if bus.IsKind(err, bus.KindConflict) {
		return p.fail(err, "Stop writers and back up .kvasir. Compare the named records with .kvasir/events.jsonl, then restore a verified matching snapshot. doctor does not repair drift.")
	}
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
	var dryRun, force bool
	if !parseSubFlags(opts, "prune", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&force, "force", false, "discard local changes and untracked files in verified terminal worktrees")
		fs.BoolVar(&dryRun, "dry-run", false, "list terminal worktrees without removing them")
	}) {
		return bus.ExitUsage
	}
	p := newPrinter(opts)
	snap, _, err := bus.Inspect(ctx, filepath.Join(opts.repo, ".kvasir"))
	if err != nil {
		return inspectionFailure(p, opts.repo, snap, err, false)
	}
	ga := worktree.NewGitAdapter(opts.repo, snap.Bus.TargetBranch)
	result := pruneResult{Pruned: []string{}, DryRun: dryRun, Skipped: []pruneSkip{}}
	for branch := range terminalBranches(snap.Handoffs) {
		present, err := pruneWorktree(ctx, ga, branch, dryRun, force)
		if err != nil {
			result.Skipped = append(result.Skipped, pruneSkip{Branch: branch, Reason: err.Error()})
		} else if present {
			result.Pruned = append(result.Pruned, branch)
		}
	}
	result.LaunchRecords, err = watch.PruneLaunchRecords(opts.repo, snap.Stimuli, dryRun)
	if err != nil {
		result.LaunchError = err.Error()
	}
	return result.print(p)
}

type pruneSkip struct {
	Branch string `json:"branch"`
	Reason string `json:"reason"`
}

type pruneResult struct {
	LaunchError   string      `json:"launch_error,omitzero"`
	LaunchRecords int         `json:"launch_records"`
	Pruned        []string    `json:"pruned"`
	DryRun        bool        `json:"dry_run"`
	Skipped       []pruneSkip `json:"skipped"`
}

func (r pruneResult) print(p printer) int {
	summary := fmt.Sprintf("prune: %d terminal handoff worktrees and %d launch records (dry_run=%v)", len(r.Pruned), r.LaunchRecords, r.DryRun)
	if r.LaunchError != "" {
		summary += "\nCould not finish pruning launch records: " + r.LaunchError
	}
	if len(r.Skipped) == 0 && r.LaunchError == "" {
		return p.ok(r, summary, "")
	}
	var msg strings.Builder
	msg.WriteString(summary)
	for _, skip := range r.Skipped {
		fmt.Fprintf(&msg, "\nskipped %s: %s", skip.Branch, skip.Reason)
	}
	fix := "Inspect skipped worktrees and save useful files. Use kvasir prune --force only to discard local changes in all terminal worktrees."
	if r.LaunchError != "" {
		fix = "Check access to .kvasir and inspect any skipped worktrees before retrying."
	}
	return p.failWithData(&bus.Error{Kind: bus.KindConflict, Rule: "KV-05", Msg: msg.String()}, fix, r)
}

func terminalBranches(all []model.Handoff) iter.Seq[string] {
	return func(yield func(string) bool) {
		for i := range all {
			h := &all[i]
			if !h.Status.IsTerminal() {
				continue
			}
			for ep := range h.ClaimEpoch {
				if !yield(fmt.Sprintf("kvasir/%s/%s/e%d", h.Stm, h.ID, ep+1)) {
					return
				}
			}
		}
	}
}

func retainedWorktrees(ga *worktree.GitAdapter, all []model.Handoff) []string {
	var retained []string
	for branch := range terminalBranches(all) {
		if present, err := ga.WorktreeExists(branch); present || err != nil {
			retained = append(retained, branch)
		}
	}
	return retained
}

func pruneWorktree(ctx context.Context, ga *worktree.GitAdapter, branch string, dryRun, force bool) (bool, error) {
	present, err := ga.WorktreeExists(branch)
	if err != nil || !present {
		return present, err
	}
	if err := ga.PruneWorktree(ctx, branch, force, dryRun); err != nil {
		return false, err
	}
	if dryRun {
		return true, nil
	}
	if remains, err := ga.WorktreeExists(branch); err != nil {
		return false, err
	} else if remains {
		return false, fmt.Errorf("worktree for %s still exists after removal", branch)
	}
	return true, nil
}

func parseFamily(s string) (model.FamilyID, error) {
	if s == "" {
		return "", errors.New("--actor is required")
	}
	return model.FamilyID(s), nil
}
