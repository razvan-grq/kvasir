package main

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/session"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func cmdSession(_ context.Context, opts globalOpts, args []string) int {
	p := newPrinter(opts)
	if len(args) == 0 {
		return p.usageErr("session subcommand required (list | clear | reset-id)", "Example: kvasir session list")
	}
	if args[0] == "list" && len(args) > 1 {
		return p.noArgUsage("session list", args[1:], "USAGE\n  kvasir session list\n")
	}
	reg, err := session.OpenRegistry(opts.repo)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = reg.Close() }()
	switch args[0] {
	case "list":
		return sessionList(p, reg)
	case "clear":
		return sessionClear(opts, p, reg, args[1:])
	case "reset-id":
		return sessionResetID(opts, p, reg, args[1:])
	default:
		return p.usageErr(fmt.Sprintf("unknown session subcommand %q", args[0]), "Use: list | clear | reset-id")
	}
}

func sessionList(p printer, reg *session.Registry) int {
	entries, err := reg.List()
	if err != nil {
		return p.fail(err, "")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "sessions: %d", len(entries))
	for _, e := range entries {
		fmt.Fprintf(&b, "\n  %s role=%s family=%s active_pid=%d child_pid=%d provider_id=%s",
			e.LogicalName, e.Role, e.Family, e.ActivePID, e.ChildPID, e.ProviderSessionID)
	}
	return p.ok(entries, b.String(), "")
}

func sessionClear(opts globalOpts, p printer, reg *session.Registry, args []string) int {
	var name string
	if !parseSubFlags(opts, "session clear", args, func(fs *flag.FlagSet) {
		fs.StringVar(&name, "name", "", "logical session name or exact session key")
	}) {
		return bus.ExitUsage
	}
	if name == "" {
		return p.usageErr("--name is required", "Example: kvasir session clear --name <logical-name>")
	}
	if err := reg.Clear(name); err != nil {
		return failSessionErr(p, err, "Stop the running active_pid/child_pid shown in `kvasir session list` before clearing.")
	}
	return p.ok(map[string]any{"cleared": name}, "cleared session "+name, "")
}

func sessionResetID(opts globalOpts, p printer, reg *session.Registry, args []string) int {
	var name string
	if !parseSubFlags(opts, "session reset-id", args, func(fs *flag.FlagSet) {
		fs.StringVar(&name, "name", "", "logical session name or exact session key")
	}) {
		return bus.ExitUsage
	}
	if name == "" {
		return p.usageErr("--name is required", "")
	}
	if err := reg.ResetProviderID(name, ""); err != nil {
		return failSessionErr(p, err, "Stop any active invocation before resetting provider ID.")
	}
	return p.ok(map[string]any{"reset": name}, "reset provider ID for session "+name, "")
}

func cmdContext(ctx context.Context, opts globalOpts, args []string) int {
	p := newPrinter(opts)
	if len(args) == 0 {
		return p.usageErr("context subcommand required (publish-source | publish-brief | publish-report | first-review | decision | check | match-report)", "")
	}
	cs, err := brief.Open(opts.repo)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = cs.Close() }()
	switch args[0] {
	case "publish-source":
		return ctxPublishSource(opts, p, cs, args[1:])
	case "publish-brief":
		return ctxPublishBrief(opts, p, cs, args[1:])
	case "publish-report":
		return ctxPublishReport(opts, p, cs, args[1:])
	case "first-review":
		return ctxFirstReview(ctx, opts, p, cs, args[1:])
	case "decision":
		return ctxDecision(ctx, opts, p, cs, args[1:])
	case "check":
		return ctxCheck(opts, p, cs, args[1:])
	case "match-report":
		return ctxMatchReport(ctx, opts, p, cs, args[1:])
	default:
		return p.usageErr(fmt.Sprintf("unknown context subcommand %q", args[0]), "")
	}
}

func ctxPublishSource(opts globalOpts, p printer, cs *brief.Store, args []string) int {
	var file string
	if !parseSubFlags(opts, "context publish-source", args, func(fs *flag.FlagSet) {
		fs.StringVar(&file, "file", "", "path to source snapshot JSON")
	}) {
		return bus.ExitUsage
	}
	var src brief.SourceSnapshot
	if err := readJSONFile(file, &src); err != nil {
		return p.usageErr(err.Error(), "Pass --file <source.json>")
	}
	out, err := cs.PublishSource(src)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(out, fmt.Sprintf("published source %s r%d", out.Stm, out.Revision), "")
}

func ctxPublishBrief(opts globalOpts, p printer, cs *brief.Store, args []string) int {
	var file string
	if !parseSubFlags(opts, "context publish-brief", args, func(fs *flag.FlagSet) {
		fs.StringVar(&file, "file", "", "path to brief JSON")
	}) {
		return bus.ExitUsage
	}
	var b brief.Brief
	if err := readJSONFile(file, &b); err != nil {
		return p.usageErr(err.Error(), "Pass --file <brief.json>")
	}
	out, err := cs.PublishBrief(b)
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(out, fmt.Sprintf("published brief %s r%d v%d", out.HandoffID, out.Round, out.Version), "")
}

func ctxPublishReport(opts globalOpts, p printer, cs *brief.Store, args []string) int {
	var file string
	if !parseSubFlags(opts, "context publish-report", args, func(fs *flag.FlagSet) {
		fs.StringVar(&file, "file", "", "path to report JSON")
	}) {
		return bus.ExitUsage
	}
	var r brief.Report
	if err := readJSONFile(file, &r); err != nil {
		return p.usageErr(err.Error(), "Pass --file <report.json>")
	}
	out, err := cs.PublishReport(r)
	if err != nil {
		if errors.Is(err, brief.ErrReportConflict) {
			return p.fail(&bus.Error{Kind: bus.KindConflict, Rule: "REPORT_CONFLICT", Msg: err.Error()},
				"Do not overwrite an existing delivery report with different content.")
		}
		return p.fail(err, "")
	}
	return p.ok(out, fmt.Sprintf("published report %s r%d e%d %s", out.HandoffID, out.Round, out.Epoch, out.Commit), "")
}

// ctxFirstReview shows the holder of a second review the first one, in exchange for own findings.
func ctxFirstReview(ctx context.Context, opts globalOpts, p printer, cs *brief.Store, args []string) int {
	var id model.HandoffID
	var actor model.FamilyID
	var epoch uint64
	var file string
	if !parseSubFlags(opts, "context first-review", args, func(fs *flag.FlagSet) {
		fs.StringVar((*string)(&id), "id", "", "handoff ID of the second review")
		fs.StringVar((*string)(&actor), "actor", "", "family that holds it")
		fs.Uint64Var(&epoch, "epoch", 0, "claim epoch")
		fs.StringVar(&file, "file", "", "path to your own review as report JSON")
	}) {
		return bus.ExitUsage
	}
	var own brief.Report
	if err := readJSONFile(file, &own); err != nil {
		return p.usageErr(err.Error(), "Finish your own review, then pass --file <own-review.json>")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "Run from primary repo or set KVASIR_REPO.")
	}
	defer func() { _ = b.Close() }()
	snap, err := b.Status(ctx)
	if err != nil {
		return p.fail(err, "")
	}
	i := slices.IndexFunc(snap.Handoffs, func(h model.Handoff) bool {
		return h.ID == id && h.Kind == model.KindTiebreak && h.Status == model.HandoffClaimed && deref(h.ClaimedBy) == actor && uint64(h.ClaimEpoch) == epoch
	})
	if i < 0 {
		return p.usageErr(fmt.Sprintf("%s does not hold second review %s at epoch %d", actor, id, epoch), "")
	}
	view, err := cs.ShowFirstReview(snap, snap.Handoffs[i], own)
	if err != nil {
		return p.fail(err, "")
	}
	text, err := json.Marshal(view, jsontext.WithIndent("  "))
	if err != nil {
		return p.fail(err, "")
	}
	return p.ok(view, "saved your own findings; first review:\n"+string(text), "")
}

func ctxDecision(ctx context.Context, opts globalOpts, p printer, cs *brief.Store, args []string) int {
	var stm, actor, summary, ref string
	if !parseSubFlags(opts, "context decision", args, func(fs *flag.FlagSet) {
		fs.StringVar(&stm, "stm", "", "stimulus ID")
		fs.StringVar(&actor, "actor", "", "decision actor")
		fs.StringVar(&summary, "summary", "", "decision summary")
		fs.StringVar(&ref, "ref", "", "optional reference")
	}) {
		return bus.ExitUsage
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "Run from primary repo or set KVASIR_REPO.")
	}
	defer func() { _ = b.Close() }()
	snap, err := b.Status(ctx)
	if err != nil {
		return p.fail(err, "")
	}
	d := brief.Decision{Stm: model.StimulusID(stm), Actor: model.Actor(actor), Summary: summary, Ref: ref, BusSeq: snap.Bus.Seq}
	if err := cs.AppendDecision(d); err != nil {
		return p.usageErr(err.Error(), "")
	}
	return p.ok(d, "recorded decision for "+stm, "")
}

func ctxCheck(opts globalOpts, p printer, cs *brief.Store, args []string) int {
	var stm, hid, kind string
	var round int
	if !parseSubFlags(opts, "context check", args, func(fs *flag.FlagSet) {
		fs.StringVar(&stm, "stm", "", "stimulus ID")
		fs.StringVar(&hid, "id", "", "handoff ID")
		fs.IntVar(&round, "round", 1, "round")
		fs.StringVar(&kind, "kind", "", "optional expected handoff kind (implement|verify|tiebreak)")
	}) {
		return bus.ExitUsage
	}
	var src brief.SourceSnapshot
	var br brief.Brief
	var err error
	if kind != "" {
		src, br, err = cs.CheckBriefForAssignment(model.StimulusID(stm), model.HandoffID(hid), round, model.HandoffKind(kind))
	} else {
		src, br, err = cs.CheckBriefForWork(model.StimulusID(stm), model.HandoffID(hid), round)
	}
	if err != nil {
		return p.fail(err, "Publish matching source.json and brief before starting work.")
	}
	return p.ok(map[string]any{"source": src, "brief": br}, fmt.Sprintf("context OK (%s %s r%d obj=%d)", stm, hid, round, br.ObjectiveRevision), "")
}

// ctxMatchReport verifies the tuple against the live bus delivery before returning the report.
func ctxMatchReport(ctx context.Context, opts globalOpts, p printer, cs *brief.Store, args []string) int {
	var want brief.Report
	var allowPriorRejection bool
	if !parseSubFlags(opts, "context match-report", args, func(fs *flag.FlagSet) {
		fs.StringVar((*string)(&want.Stm), "stm", "", "stimulus ID")
		fs.StringVar((*string)(&want.HandoffID), "id", "", "handoff ID")
		fs.IntVar(&want.Round, "round", 1, "round")
		fs.Uint64Var((*uint64)(&want.Epoch), "epoch", 1, "claim epoch")
		fs.StringVar((*string)(&want.Commit), "commit", "", "delivered commit hash")
		fs.BoolVar(&allowPriorRejection, "allow-prior-rejection", false, "allow settled rejecting review report for rework")
	}) {
		return bus.ExitUsage
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "Run from primary repo or set KVASIR_REPO.")
	}
	defer func() { _ = b.Close() }()
	snap, err := b.Status(ctx)
	if err != nil {
		return p.fail(err, "")
	}
	if err := brief.VerifyReportAgainstBus(snap, want, allowPriorRejection); err != nil {
		return p.fail(&bus.Error{Kind: bus.KindConflict, Rule: "REPORT_UNACCEPTED", Msg: err.Error()},
			"Only reports matching accepted bus deliveries may be consumed.")
	}
	r, err := cs.MatchAcceptedReport(want)
	if err != nil {
		return p.fail(err, "Ensure report matches accepted (handoff, round, epoch, commit).")
	}
	return p.ok(r, fmt.Sprintf("matched report %s r%d e%d %s", r.HandoffID, r.Round, r.Epoch, r.Commit), "")
}

func parseWakeFlags(opts globalOpts, args []string) (string, string, session.LaunchOptions, bool) {
	var provName, binOverride string
	var launchFlags session.LaunchOptions
	var tierFlag int
	ok := parseSubFlags(opts, "wake-worker", args, func(fs *flag.FlagSet) {
		fs.StringVar(&provName, "provider", "", "provider override (defaults to KVASIR_FAMILY)")
		fs.StringVar(&binOverride, "bin", "", "optional provider binary path override")
		fs.IntVar(&tierFlag, "tier", 0, "tier 1, 2 or 3 for every turn (defaults to capability, [roles.tiers], wake_tier, else 2)")
		fs.StringVar(&launchFlags.Model, "model", "", "model override for this wake (defaults to the tier's model)")
		fs.StringVar(&launchFlags.Effort, "effort", "", "reasoning effort override for this wake (defaults to the tier's effort)")
	})
	launchFlags.Tier = tierFlag
	return provName, binOverride, launchFlags, ok
}

func cmdWakeWorker(ctx context.Context, opts globalOpts, args []string) int {
	rule := "OK"
	p := newPrinter(opts)
	p.wakeRule = &rule
	exit := runWakeWorker(ctx, opts, args, p)
	if err := watch.WriteWakeResult(rule, exit); err != nil {
		_, _ = fmt.Fprintf(opts.stderr, "wake result: %v\n", err)
	}
	return exit
}

func runWakeWorker(ctx context.Context, opts globalOpts, args []string, p printer) int {
	provName, binOverride, launchFlags, ok := parseWakeFlags(opts, args)
	if !ok {
		*p.wakeRule = "USAGE"
		return bus.ExitUsage
	}
	ev, err := wakeEventFromEnv()
	if err != nil {
		return p.usageErr(err.Error(), "Invoke via `kvasir watch`.")
	}
	if ev.Family == "" || ev.Type == "" {
		return p.usageErr("KVASIR_FAMILY and KVASIR_WAKE_TYPE env vars are required", "Invoke via `kvasir watch`.")
	}

	if err := validateLaunchFlags(launchFlags); err != nil {
		return p.usageErr(err.Error(), "Omit --tier, --model or --effort to use kvasir.toml.")
	}
	prov, err := session.BuiltinProvider(cmp.Or(provName, string(ev.Family)), binOverride)
	if err != nil {
		return p.usageErr(err.Error(), "Pass --provider codex|claude|gemini.")
	}
	b, _, err := openBus(opts)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = b.Close() }()
	reg, err := session.OpenRegistry(opts.repo)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = reg.Close() }()
	cs, err := brief.Open(opts.repo)
	if err != nil {
		return p.fail(err, "")
	}
	defer func() { _ = cs.Close() }()
	adapter := session.NewWorkerAdapter(opts.repo, b, reg, cs, prov, session.OSRunner{})
	adapter.SetLaunchOverride(launchFlags)
	if err := adapter.HandleWake(ctx, ev); err != nil {
		return failSessionErr(p, err, wakeHint(err, ev.Family, prov.Binary(), binOverride != ""))
	}
	return p.ok(map[string]any{"handled": ev.Type, "family": ev.Family}, fmt.Sprintf("handled wake %s for %s", ev.Type, ev.Family), "")
}

// validateLaunchFlags checks --tier (0 or 1-3) and that --model / --effort are safe flag values.
func validateLaunchFlags(o session.LaunchOptions) error {
	if o.Tier != 0 && !model.Tier(o.Tier).Valid() {
		return fmt.Errorf("--tier must be 1, 2 or 3 (got %d)", o.Tier)
	}
	return model.TierConfig{Model: o.Model, Effort: o.Effort}.Validate("wake-worker")
}

func wakeHint(err error, family model.FamilyID, bin string, override bool) string {
	if errors.Is(err, session.ErrMissingCLI) {
		return missingCLIFixHint(family, bin, override)
	}
	return ""
}

// sessionErrRule maps a session sentinel error to its CLI error kind, rule and fix hint.
// With callerFix, a non-empty fix passed to failSessionErr replaces the hint.
type sessionErrRule struct {
	target    error
	kind      bus.Kind
	rule      string
	fix       string
	callerFix bool
}

var sessionErrRules = []sessionErrRule{
	{session.ErrSessionBusy, bus.KindLockBusy, "SESSION_BUSY", "", true},
	{session.ErrCapacityFull, bus.KindLockBusy, "CAPACITY_FULL", "Wait for an active worker slot to free.", false},
	{session.ErrInvalidLaunch, bus.KindConfig, "INVALID_LAUNCH", "Fix the tier's model or effort in kvasir.toml, or the --model / --effort flags, then rerun kvasir doctor --setup.", false},
	{session.ErrMissingCLI, bus.KindConfig, "MISSING_CLI", "Install provider CLI or pass --bin <path>.", true},
	{session.ErrContextMissing, bus.KindConflict, "CONTEXT_MISSING", "Publish matching source.json and brief before delegating.", false},
	{session.ErrAuthFailure, bus.KindForbidden, "AUTH_FAILURE", "Re-authenticate the provider CLI.", false},
	{session.ErrIncompleteTurn, bus.KindConflict, "INCOMPLETE_TURN", "Inspect the worktree and session diagnostic before releasing or waiting for lease expiry.", false},
	{session.ErrPostCheckFailed, bus.KindInternal, "POST_CHECK_FAILED", "Run `kvasir status` and inspect the session diagnostic; do not assume completion.", false},
	{session.ErrIncompleteOwnerDecision, bus.KindConflict, "INCOMPLETE_OWNER_DECISION", incompleteOwnerDecisionErrorFixHint(), false},
	{session.ErrOwnerPostCheckFailed, bus.KindInternal, "OWNER_POST_CHECK_FAILED", "Run `kvasir status` and inspect the session diagnostic before acting; owner completion could not be verified.", false},
}

func failSessionErr(p printer, err error, fix string) int {
	for _, r := range sessionErrRules {
		if !errors.Is(err, r.target) {
			continue
		}
		hint := r.fix
		if r.callerFix {
			hint = cmp.Or(fix, r.fix)
		}
		return p.fail(&bus.Error{Kind: r.kind, Rule: r.rule, Msg: err.Error()}, hint)
	}
	return p.fail(err, fix)
}

func wakeEventFromEnv() (watch.WakeEvent, error) {
	round, err := strconv.ParseUint(cmp.Or(os.Getenv("KVASIR_ROUND"), "0"), 10, 31)
	if err != nil {
		return watch.WakeEvent{}, fmt.Errorf("KVASIR_ROUND: %w", err)
	}
	epoch, err := strconv.ParseUint(cmp.Or(os.Getenv("KVASIR_EPOCH"), "0"), 10, 64)
	if err != nil {
		return watch.WakeEvent{}, fmt.Errorf("KVASIR_EPOCH: %w", err)
	}
	return watch.WakeEvent{
		Type:           watch.WakeType(os.Getenv("KVASIR_WAKE_TYPE")),
		Family:         model.FamilyID(os.Getenv("KVASIR_FAMILY")),
		Stm:            model.StimulusID(os.Getenv("KVASIR_STM")),
		HandoffID:      model.HandoffID(os.Getenv("KVASIR_HANDOFF_ID")),
		Kind:           model.HandoffKind(os.Getenv("KVASIR_HANDOFF_KIND")),
		Capability:     model.Capability(os.Getenv("KVASIR_CAPABILITY")),
		Round:          int(round),
		Epoch:          model.ClaimEpoch(epoch),
		FailedLandBase: model.CommitHash(os.Getenv("KVASIR_FAILED_LAND_BASE")),
		Reason:         os.Getenv("KVASIR_WAKE_REASON"),
	}, nil
}

func readJSONFile(path string, dst any) error {
	if path == "" {
		return errors.New("--file is required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}
