package session

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

// EnvRepo points every worker and owner subprocess at the primary repository root.
const EnvRepo = "KVASIR_REPO"

// EnvTier tells the worker which tier (1, 2 or 3) kvasir launched it at.
const EnvTier = "KVASIR_TIER"

// BusPort is the narrow consumer-owned port satisfied by *bus.Bus.
type BusPort interface {
	Status(ctx context.Context) (bus.Snapshot, error)
	LoadConfig(ctx context.Context) (model.Config, error)
	Claim(ctx context.Context, actor model.FamilyID) (model.Handoff, error)
	Release(ctx context.Context, id model.HandoffID, actor model.FamilyID, epoch model.ClaimEpoch, retryAfterS int64) (model.Handoff, error)
}

// ExecResult captures stdout, stderr, start status, and exit error from a headless provider invocation.
type ExecResult struct {
	Started bool
	Stdout  []byte
	Stderr  []byte
	Err     error
}

// WorkerAdapter connects watch.WakeEvent hints to cross-process capacity-gated KV-12 claims,
// collision-free repo-scoped sessions, shared KVASIR_CONTEXT_DIR briefs, and provider CLIs.
type WorkerAdapter struct {
	primaryRepo string
	repoSlug    string
	bus         BusPort
	registry    *Registry
	ctxStore    *brief.Store
	provider    Provider
	runner      Runner
	logger      io.Writer
	lookPath    func(string) (string, error)
	override    LaunchOptions
}

// SetLaunchOverride makes every turn use o's non-zero fields over the tier kvasir.toml
// resolves (o.Tier) and over that tier's model and effort.
func (a *WorkerAdapter) SetLaunchOverride(o LaunchOptions) { a.override = o }

// launchFor resolves the tier for family's turn on h (nil for owner turns) and its
// model and effort, applying the adapter's override.
func (a *WorkerAdapter) launchFor(cfg model.Config, family model.FamilyID, h *model.Handoff) LaunchOptions {
	tier := cfg.WorkTier(family, "", "")
	if h != nil {
		tier = cfg.WorkTier(family, h.Capability, h.Kind)
	}
	if t := model.Tier(a.override.Tier); t.Valid() {
		tier = t
	}
	tc := cfg.Families[family].Tier(tier)
	return LaunchOptions{
		Tier:   int(tier),
		Model:  cmp.Or(a.override.Model, tc.Model),
		Effort: cmp.Or(a.override.Effort, tc.Effort),
	}
}

// NewWorkerAdapter constructs a WorkerAdapter for one family/provider against primaryRepo.
func NewWorkerAdapter(
	primaryRepo string,
	b BusPort,
	reg *Registry,
	ctxStore *brief.Store,
	provider Provider,
	runner Runner,
) *WorkerAdapter {
	canon, err := CanonicalRepoPath(primaryRepo)
	if err != nil {
		canon, _ = filepath.Abs(primaryRepo)
	}
	if runner == nil {
		runner = OSRunner{}
	}
	return &WorkerAdapter{
		primaryRepo: canon,
		repoSlug:    filepath.Base(canon),
		bus:         b,
		registry:    reg,
		ctxStore:    ctxStore,
		provider:    provider,
		runner:      runner,
		logger:      os.Stderr,
		lookPath:    exec.LookPath,
	}
}

// HandleWake dispatches either an owner wake (no claim) or a capacity-gated worker wake (claim-then-bind).
func (a *WorkerAdapter) HandleWake(ctx context.Context, ev watch.WakeEvent) error {
	if ev.Type == watch.WakeReady {
		return a.handleReadyWake(ctx, ev)
	}
	return a.handleOwnerWake(ctx, withTestedHead(ev))
}

// withTestedHead fills a missing tested head on a land_ready wake from the environment that
// the watcher set for this process. An explicit head wins, and an environment that describes
// any other wake is ignored. Without a head the wake is judged on live state alone.
func withTestedHead(ev watch.WakeEvent) watch.WakeEvent {
	if ev.Type != watch.WakeLandReady || ev.TestedCommit != "" {
		return ev
	}
	if os.Getenv("KVASIR_WAKE_TYPE") == string(ev.Type) &&
		os.Getenv("KVASIR_FAMILY") == string(ev.Family) &&
		os.Getenv("KVASIR_STM") == string(ev.Stm) {
		ev.TestedCommit = model.CommitHash(os.Getenv(watch.EnvTestedCommit))
	}
	return ev
}

func (a *WorkerAdapter) reserveFamilySlot(cfg model.Config, family model.FamilyID, tag string) (string, error) {
	slotID, err := newUUIDv4()
	if err != nil {
		return "", err
	}
	maxWIP := max(cfg.Families[family].MaxWIP, 1)
	if err := a.registry.ReserveSlot(family, maxWIP, slotID, tag); err != nil {
		return "", err
	}
	return slotID, nil
}

func (a *WorkerAdapter) handleOwnerWake(ctx context.Context, ev watch.WakeEvent) error {
	cfg, err := a.bus.LoadConfig(ctx)
	if err != nil {
		return err
	}
	ctxDir, err := a.ctxStore.StimulusDir(ev.Stm)
	if err != nil {
		return err
	}
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return err
	}
	// Validate exact actionable owner decision (mode, stimulus, handoff, head) before reserving capacity.
	if _, ok := resolveOwnerDecision(snap, ev, ctxDir); !ok {
		return landHeadReadError(snap, ev) // nil for a stale wake hint — discard
	}
	if err := a.preflightLauncher(cfg, ev.Family); err != nil {
		return err
	}
	slotID, err := a.reserveFamilySlot(cfg, ev.Family, "owner:"+string(ev.Stm))
	if err != nil {
		return err
	}
	defer func() { _ = a.registry.ReleaseSlot(slotID) }()

	entry, err := a.registry.Acquire(Entry{
		Key:         Key(a.primaryRepo, ev.Family, ev.Stm, RoleOwner, ""),
		LogicalName: LogicalName(ev.Family, a.repoSlug, ev.Stm, RoleOwner, ""),
		Family:      ev.Family,
		Provider:    a.provider.Name(),
		Role:        RoleOwner,
		Stm:         ev.Stm,
		WorktreeDir: a.primaryRepo,
		SlotID:      slotID,
	})
	if err != nil {
		return err
	}
	entry.Launch = a.launchFor(cfg, ev.Family, nil)
	// Recheck live bus state after acquiring slot and session lock.
	freshSnap, err := a.bus.Status(ctx)
	if err != nil {
		_ = a.registry.Release(entry.Key, entry.InvocationID, "")
		return err
	}
	prompt, ok := resolveOwnerDecision(freshSnap, ev, ctxDir)
	if !ok {
		_ = a.registry.Release(entry.Key, entry.InvocationID, "")
		return landHeadReadError(freshSnap, ev)
	}
	decision := captureOwnerDecision(freshSnap, ev)
	return a.invoke(ctx, &attemptRun{entry: entry, dir: a.primaryRepo, ctxDir: ctxDir, ev: ev, decision: decision}, prompt)
}

func (a *WorkerAdapter) handleReadyWake(ctx context.Context, ev watch.WakeEvent) error {
	cfg, err := a.bus.LoadConfig(ctx)
	if err != nil {
		return err
	}
	// Preflight known setup failures BEFORE claiming so reoffer budget is not burned.
	if err := a.preflightLauncher(cfg, ev.Family); err != nil {
		return err
	}
	if err := a.preflightHintedBrief(ctx, ev); err != nil {
		return err
	}
	// Reserve cross-process execution capacity BEFORE calling claim.
	slotID, err := a.reserveFamilySlot(cfg, ev.Family, "ready:"+string(ev.HandoffID))
	if err != nil {
		return err
	}
	defer func() { _ = a.registry.ReleaseSlot(slotID) }()

	if stale, err := a.isReadyHintStale(ctx, ev); err != nil || stale {
		return err
	}
	// KV-12: claim may return handoff B even when the wake hint named A.
	assigned, err := a.bus.Claim(ctx, ev.Family)
	if err != nil {
		if bus.IsKind(err, bus.KindNotFound) || bus.IsKind(err, bus.KindConflict) {
			return nil // already claimed, drained, or excluded — discard cleanly
		}
		return err
	}
	return a.runAssigned(ctx, ev.Family, slotID, assigned, a.launchFor(cfg, ev.Family, &assigned))
}

// preflightLauncher checks the provider binary and the family's tier models and efforts
// before any slot or claim is taken.
func (a *WorkerAdapter) preflightLauncher(cfg model.Config, family model.FamilyID) error {
	if err := a.preflightBinary(); err != nil {
		return err
	}
	return ValidateFamilyLaunch(a.provider, family, cfg.Families[family], a.override)
}

func (a *WorkerAdapter) preflightBinary() error {
	bin := a.provider.Binary()
	if bin == "" {
		return fmt.Errorf("%w: empty provider binary", ErrMissingCLI)
	}
	if _, err := a.lookPath(bin); err != nil {
		return fmt.Errorf("%w: %s (%w)", ErrMissingCLI, bin, err)
	}
	return nil
}

func (a *WorkerAdapter) preflightHintedBrief(_ context.Context, ev watch.WakeEvent) error {
	if ev.Stm == "" || ev.HandoffID == "" || ev.Kind == "" || ev.Round < 1 {
		return nil
	}
	if _, _, err := a.ctxStore.CheckBriefForAssignment(ev.Stm, ev.HandoffID, ev.Round, ev.Kind); err != nil {
		return fmt.Errorf("%w: %w", ErrContextMissing, err)
	}
	return nil
}

func (a *WorkerAdapter) isReadyHintStale(ctx context.Context, ev watch.WakeEvent) (bool, error) {
	if ev.HandoffID == "" {
		return false, nil
	}
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return false, err
	}
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		if h.ID == ev.HandoffID {
			return h.Status != model.HandoffReady, nil
		}
	}
	return false, nil
}

func (a *WorkerAdapter) runAssigned(ctx context.Context, family model.FamilyID, slotID string, h model.Handoff, launch LaunchOptions) error {
	if err := watch.RecordAssignment(family, h); err != nil {
		_, _ = fmt.Fprintf(a.logger, "record wake assignment: %v\n", err)
	}
	releaseClaim := func(cause string) {
		if _, relErr := a.bus.Release(ctx, h.ID, family, h.ClaimEpoch, 5); relErr != nil {
			_, _ = fmt.Fprintf(a.logger, "session: failed to release unstartable claim %s (epoch %d, cause=%s): %v\n",
				h.ID, h.ClaimEpoch, cause, relErr)
		}
	}
	ctxDir, prompt, err := a.prepareWorkerPrompt(family, h)
	if err != nil {
		// Genuinely unstartable authorized claim (e.g. KV-12 switched to B with missing brief) MUST release.
		releaseClaim("context check failed")
		return fmt.Errorf("%w: %w", ErrContextMissing, err)
	}
	wtDir := worktreeDir(a.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	role := roleForKind(h.Kind)
	key := Key(a.primaryRepo, family, h.Stm, role, h.ID)
	entry, err := a.registry.Acquire(Entry{
		Key:         key,
		LogicalName: LogicalName(family, a.repoSlug, h.Stm, role, h.ID),
		Family:      family,
		Provider:    a.provider.Name(),
		Role:        role,
		Stm:         h.Stm,
		HandoffID:   h.ID,
		WorktreeDir: wtDir,
		Epoch:       h.ClaimEpoch,
		SlotID:      slotID,
	})
	if err != nil {
		// Never queue a claimed task behind a busy session.
		releaseClaim("session busy")
		return err
	}
	entry.Launch = launch
	_ = a.registry.BindWorktree(entry.Key, entry.InvocationID, wtDir, h.ClaimEpoch)
	ev := watch.WakeEvent{
		Type: watch.WakeReady, Family: family, Stm: h.Stm, HandoffID: h.ID,
		Kind: h.Kind, Capability: h.Capability, Round: h.Round, Epoch: h.ClaimEpoch,
		Reason: fmt.Sprintf("assigned %s %s", h.Kind, h.ID),
	}
	run := &attemptRun{entry: entry, dir: wtDir, ctxDir: ctxDir, ev: ev, assigned: &h}
	if err := a.invoke(ctx, run, prompt); err != nil {
		if !run.res.Started {
			// Release ONLY when provider never started; after start, preserve epoch for partial progress.
			releaseClaim("provider failed to start")
		}
		return err
	}
	return a.verifyWorkerCompletion(ctx, run)
}

func isSameLiveClaim(cur model.Handoff, assigned model.Handoff, family model.FamilyID) bool {
	return cur.Status == model.HandoffClaimed &&
		cur.Round == assigned.Round &&
		cur.ClaimEpoch == assigned.ClaimEpoch &&
		cur.ClaimedBy != nil &&
		*cur.ClaimedBy == family
}

// verifyWorkerCompletion fails when the worker exited but still holds its claim.
func (a *WorkerAdapter) verifyWorkerCompletion(ctx context.Context, run *attemptRun) error {
	h, family := *run.assigned, run.entry.Family
	diagRef := cmp.Or(run.diagRef, "unavailable")
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return fmt.Errorf("%w: %s/%s/r%d/e%d (%w); diagnostic=%s; run `kvasir status` before acting",
			ErrPostCheckFailed, h.Stm, h.ID, h.Round, h.ClaimEpoch, err, diagRef)
	}
	cur, ok := findHandoffForStm(snap.Handoffs, h.Stm, h.ID)
	if !ok {
		return fmt.Errorf("%w: %s/%s/r%d/e%d missing from bus snapshot; diagnostic=%s; run `kvasir status`",
			ErrPostCheckFailed, h.Stm, h.ID, h.Round, h.ClaimEpoch, diagRef)
	}
	if !isSameLiveClaim(cur, h, family) {
		return nil
	}
	expiry := "unknown"
	if cur.LeaseExpiresAtNs != nil && *cur.LeaseExpiresAtNs > 0 {
		expiry = time.Unix(0, *cur.LeaseExpiresAtNs).UTC().Format(time.RFC3339)
	}
	return fmt.Errorf(
		"%w: %s/%s/r%d/e%d holder=%s status=%s lease_expires=%s worktree=%s diagnostic=%s; inspect worktree and diagnostic before releasing or waiting for lease expiry",
		ErrIncompleteTurn, h.Stm, h.ID, h.Round, h.ClaimEpoch, family, cur.Status, expiry, run.dir, diagRef,
	)
}

func (a *WorkerAdapter) prepareWorkerPrompt(family model.FamilyID, h model.Handoff) (string, string, error) {
	ctxDir, err := a.ctxStore.StimulusDir(h.Stm)
	if err != nil {
		return "", "", err
	}
	wtDir := worktreeDir(a.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	if h.Kind.IsReview() {
		rc, err := a.ctxStore.BuildReviewPromptContext(h.Stm, h.ID, h.Round, h.BaseCommit)
		if err != nil {
			return "", "", err
		}
		if rc.Brief.Kind != h.Kind {
			return "", "", fmt.Errorf("brief kind %q != assigned kind %q", rc.Brief.Kind, h.Kind)
		}
		return ctxDir, BuildReviewPrompt(h, family, rc, ctxDir, wtDir), nil
	}
	// Verify embedded stm, handoff, round, kind, and objective_revision.
	src, br, err := a.ctxStore.CheckBriefForAssignment(h.Stm, h.ID, h.Round, h.Kind)
	if err != nil {
		return "", "", err
	}
	return ctxDir, BuildImplementPrompt(h, family, src, br, ctxDir, wtDir), nil
}

// attemptRun is one invocation. The caller sets the fields above attempt.
type attemptRun struct {
	entry    Entry
	dir      string
	ctxDir   string
	ev       watch.WakeEvent
	assigned *model.Handoff // nil for owner turns
	decision *ownerDecision // nil for worker turns

	attempt    int
	rebuilt    bool
	startAt    time.Time
	finishAt   time.Time
	res        ExecResult
	assignedID string
	lost       bool
	diagRef    string
}

// invoke runs the provider and records the attempt. A lost provider session is rebuilt at
// most once, with a fresh prompt.
func (a *WorkerAdapter) invoke(ctx context.Context, run *attemptRun, prompt string) error {
	run.attempt = 1
	if err := a.executeAttempt(ctx, run, prompt); err != nil {
		return err
	}
	// Rebuild ONLY on unambiguous provider-specific session-loss
	// evidence matching this session ID, NEVER on incidental output or ordinary failure.
	run.lost = run.res.Err != nil && run.entry.ProviderSessionID != "" && isSessionLostForEntry(a.provider, run.entry.ProviderSessionID, run.res)
	if run.lost {
		if prompt, decision, ok := a.reverifyBeforeRebuild(ctx, run); ok {
			if err := a.rebuildAttempt(ctx, run, prompt, decision); err != nil {
				return err
			}
		}
	}
	return a.finishInvoke(ctx, run)
}

func (a *WorkerAdapter) executeAttempt(ctx context.Context, run *attemptRun, prompt string) error {
	run.startAt = time.Now().UTC()
	if err := a.persistExecutionStart(run, prompt); err != nil {
		_ = a.registry.Release(run.entry.Key, run.entry.InvocationID, "")
		return err
	}
	err := a.runOnce(ctx, run, prompt)
	run.finishAt = time.Now().UTC()
	if err != nil {
		_ = a.registry.Release(run.entry.Key, run.entry.InvocationID, "")
		a.persistAttempt(run, execution.ResultRunnerError)
	}
	return err
}

func (a *WorkerAdapter) rebuildAttempt(ctx context.Context, run *attemptRun, prompt string, decision *ownerDecision) error {
	a.persistAttempt(run, execution.ResultSessionLostRebuilding)
	run.diagRef = ""
	if err := a.registry.ClearChildPID(run.entry.Key, run.entry.InvocationID); err != nil {
		_ = a.registry.Release(run.entry.Key, run.entry.InvocationID, "")
		return err
	}
	_ = a.registry.ResetProviderID(run.entry.Key, run.entry.InvocationID)
	run.entry.ProviderSessionID = ""
	run.decision = decision
	run.attempt, run.rebuilt, run.lost = 2, true, false
	run.res, run.assignedID = ExecResult{}, ""
	return a.executeAttempt(ctx, run, prompt)
}

func (a *WorkerAdapter) finishInvoke(ctx context.Context, run *attemptRun) error {
	// Never persist an extracted stdout ID from a failed turn; keep the stored mapping intact.
	sessionID := ""
	if run.res.Err == nil {
		sessionID = cmp.Or(a.provider.ExtractSessionID(run.res.Stdout), run.assignedID)
	}
	_ = a.registry.Release(run.entry.Key, run.entry.InvocationID, sessionID)
	outcome, postErr := a.evaluateAttemptOutcome(ctx, run)
	a.persistAttempt(run, outcome)
	if run.res.Err != nil {
		return run.res.Err
	}
	return attachOwnerDiagRef(postErr, run.diagRef)
}

func (a *WorkerAdapter) evaluateAttemptOutcome(ctx context.Context, run *attemptRun) (string, error) {
	if run.assigned == nil && run.decision != nil && run.res.Err == nil {
		return a.evaluateOwnerAfterExit(ctx, *run.decision)
	}
	return a.classifyDiagnosticOutcome(ctx, run), nil
}

func (a *WorkerAdapter) classifyDiagnosticOutcome(ctx context.Context, run *attemptRun) string {
	if run.assigned == nil {
		if run.res.Err != nil {
			return "owner_error"
		}
		return "owner_exit_ok"
	}
	if run.res.Err != nil {
		return "provider_error"
	}
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return "post_check_failed"
	}
	cur, ok := findHandoffForStm(snap.Handoffs, run.assigned.Stm, run.assigned.ID)
	if !ok {
		return "post_check_failed"
	}
	if isSameLiveClaim(cur, *run.assigned, run.ev.Family) {
		return "incomplete_claimed"
	}
	return "completed_transition"
}

// persistAttempt writes the diagnostic and the execution outcome of the current attempt.
func (a *WorkerAdapter) persistAttempt(run *attemptRun, result string) {
	path, err := a.registry.writeDiagnostic(buildAttemptDiagnostic(run, result))
	if err != nil {
		_, _ = fmt.Fprintf(a.logger, "session: failed to write diagnostic for %s attempt %d: %v\n", run.entry.LogicalName, run.attempt, err)
		path = fmt.Sprintf("unavailable (%v)", err)
	}
	run.diagRef = path
	a.persistExecutionOutcome(run, result)
}

// reverifyBeforeRebuild reloads live bus state for BOTH workers and owners before
// replaying in a fresh session. It reports false for obsolete work.
func (a *WorkerAdapter) reverifyBeforeRebuild(ctx context.Context, run *attemptRun) (string, *ownerDecision, bool) {
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return "", nil, false
	}
	if run.assigned == nil {
		prompt, ok := resolveOwnerDecision(snap, run.ev, run.ctxDir)
		return prompt, captureOwnerDecision(snap, run.ev), ok
	}
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		if h.ID != run.assigned.ID {
			continue
		}
		if h.Status != model.HandoffClaimed || h.ClaimEpoch != run.assigned.ClaimEpoch || h.ClaimedBy == nil || *h.ClaimedBy != run.ev.Family {
			return "", nil, false
		}
		_, prompt, err := a.prepareWorkerPrompt(run.ev.Family, *h)
		return prompt, nil, err == nil
	}
	return "", nil, false
}

func isSessionLostForEntry(p Provider, sessionID string, res ExecResult) bool {
	if m, ok := p.(LossMatcher); ok {
		return m.IsSessionLostFor(sessionID, res)
	}
	return p.IsSessionLost(res)
}

// runOnce starts the provider and waits for it. An error means that it never ran.
func (a *WorkerAdapter) runOnce(ctx context.Context, run *attemptRun, prompt string) error {
	entry := run.entry
	bin, args, assignedID, err := a.provider.BuildInvocation(InvocationRequest{
		LogicalName:       entry.LogicalName,
		ProviderSessionID: entry.ProviderSessionID,
		WorktreeDir:       run.dir,
		Prompt:            prompt,
		Launch:            entry.Launch,
	})
	if err != nil {
		return err
	}
	// Always export primary KVASIR_REPO so commands from worktrees hit the primary bus.
	env := append(run.ev.EnvVars(), EnvRepo+"="+a.primaryRepo, brief.EnvContextDir+"="+run.ctxDir)
	if entry.Launch.Tier > 0 {
		env = append(env, EnvTier+"="+strconv.Itoa(entry.Launch.Tier))
	}
	p := Process{Bin: bin, Args: args, Dir: run.dir, Env: env}
	if entry.SlotID != "" {
		guard, err := a.registry.AcquireSlotLock(entry.SlotID)
		if err != nil {
			return err
		}
		defer func() { _ = guard.Close() }()
		p.ExtraFiles = []*os.File{guard.File()}
	}
	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var persistErr error
	p.OnStart = func(pid int) {
		if err := a.registry.SetChildPID(entry.Key, entry.InvocationID, pid); err != nil {
			persistErr = fmt.Errorf("persist child pid %d for %s: %w", pid, entry.LogicalName, err)
			_, _ = fmt.Fprintf(a.logger, "session: %v — terminating untracked child\n", persistErr)
			cancel()
		}
	}
	run.res, run.assignedID = a.runner.Run(childCtx, p), assignedID
	if persistErr != nil {
		run.res.Err = persistErr
	}
	return nil
}

func isActionableOwnerMode(mode model.Mode) bool {
	return mode == "" || mode == model.ModeCruise || mode == model.ModeStrict
}

func resolveOwnerDecision(snap bus.Snapshot, ev watch.WakeEvent, ctxDir string) (string, bool) {
	// Both cruise and strict are actionable operating modes (KV-07/KV-08); suppress incident/unknown.
	if !isActionableOwnerMode(snap.Bus.Mode) {
		return "", false
	}
	stm, ok := findStimulus(snap.Stimuli, ev.Stm)
	if !ok || stm.Status != model.StimulusActive || stm.Owner != ev.Family {
		return "", false
	}
	reason, ok := ownerWakeReason(snap, stm, ev)
	if !ok {
		return "", false
	}
	return BuildOwnerPrompt(stm, snap.LandState(stm), string(ev.Type), ctxDir, reason), true
}

// ownerWakeReason describes the decision ev asks for, or reports that it is no longer live.
func ownerWakeReason(snap bus.Snapshot, stm model.Stimulus, ev watch.WakeEvent) (string, bool) {
	switch ev.Type {
	case "":
		return ev.Reason, true
	case watch.WakeLandReady, watch.WakeFailedLand:
		return resolveOwnerLandDecision(snap, stm, ev)
	case watch.WakeDelivered, watch.WakeFailedSettle, watch.WakeDLQ, watch.WakeReviewSettled:
		return resolveOwnerHandoffDecision(stm, snap.Handoffs, ev)
	case watch.WakeReady, watch.WakeHalt, watch.WakeEscalated:
		return "", false
	default:
		return "", false
	}
}

func resolveOwnerLandDecision(snap bus.Snapshot, stm model.Stimulus, ev watch.WakeEvent) (string, bool) {
	if !landWakeCurrent(snap, stm, ev) {
		return "", false
	}
	state := snap.LandState(stm)
	if ev.Type == watch.WakeFailedLand {
		if state != model.LandFailed {
			return "", false
		}
		return fmt.Sprintf("failed land %s at %s", stm.ID, *stm.FailedLandCommit), true
	}
	return fmt.Sprintf("ready to land %s", stm.ID), state == model.LandEligible
}

// landWakeCurrent reports whether stm could land and still records the commit that ev names.
// A wake that names no commit matches any.
func landWakeCurrent(snap bus.Snapshot, stm model.Stimulus, ev watch.WakeEvent) bool {
	if !model.ReadyToLand(stm.ID, snap.Handoffs) {
		return false
	}
	if ev.Type == watch.WakeFailedLand {
		return stm.FailedLandCommit != nil && (ev.FailedLandCommit == "" || ev.FailedLandCommit == *stm.FailedLandCommit)
	}
	return ev.TestedCommit == "" || ev.TestedCommit == stm.TestedCommit
}

// landHeadReadError separates an unreadable integration head from a stale land wake. A stale
// wake ends quietly, which would drop a decision that the owner still has to make.
func landHeadReadError(snap bus.Snapshot, ev watch.WakeEvent) error {
	if ev.Type != watch.WakeLandReady && ev.Type != watch.WakeFailedLand {
		return nil
	}
	stm, ok := findStimulus(snap.Stimuli, ev.Stm)
	if !ok || stm.Status != model.StimulusActive || stm.Owner != ev.Family ||
		!isActionableOwnerMode(snap.Bus.Mode) || !landWakeCurrent(snap, stm, ev) {
		return nil
	}
	if err := snap.IntegrationHead(stm).Err; err != nil {
		return fmt.Errorf("read integration head of %s: %w", stm.ID, err)
	}
	return nil
}

func resolveOwnerHandoffDecision(stm model.Stimulus, handoffs []model.Handoff, ev watch.WakeEvent) (string, bool) {
	h, ok := findHandoffForStm(handoffs, stm.ID, ev.HandoffID)
	if !ok || !handoffTupleMatches(h, ev) {
		return "", false
	}
	switch ev.Type {
	case watch.WakeDelivered:
		return resolveDeliveredDecision(stm, h)
	case watch.WakeFailedSettle:
		return resolveFailedSettleDecision(stm, h, ev)
	case watch.WakeDLQ:
		if h.Status != model.HandoffDLQ {
			return "", false
		}
		return fmt.Sprintf("dlq %s", h.ID), true
	case watch.WakeReviewSettled:
		return resolveOwnerReviewDecision(stm, handoffs, h)
	case watch.WakeReady, watch.WakeLandReady, watch.WakeFailedLand, watch.WakeHalt, watch.WakeEscalated:
		return "", false
	default:
		return "", false
	}
}

func handoffTupleMatches(h model.Handoff, ev watch.WakeEvent) bool {
	if ev.Round > 0 && h.Round != ev.Round {
		return false
	}
	return ev.Epoch == 0 || h.ClaimEpoch == ev.Epoch
}

func resolveDeliveredDecision(stm model.Stimulus, h model.Handoff) (string, bool) {
	if h.Status != model.HandoffDelivered || (h.FailedSettleHead != nil && *h.FailedSettleHead == stm.TestedCommit) {
		return "", false
	}
	return fmt.Sprintf("delivered %s", h.ID), true
}

func resolveFailedSettleDecision(stm model.Stimulus, h model.Handoff, ev watch.WakeEvent) (string, bool) {
	if h.Status != model.HandoffDelivered || h.FailedSettleHead == nil || *h.FailedSettleHead != stm.TestedCommit {
		return "", false
	}
	if ev.FailedHead != "" && *h.FailedSettleHead != ev.FailedHead {
		return "", false
	}
	return fmt.Sprintf("failed settle %s at %s", h.ID, *h.FailedSettleHead), true
}

func resolveOwnerReviewDecision(stm model.Stimulus, handoffs []model.Handoff, h model.Handoff) (string, bool) {
	if h.Status != model.HandoffSettled || h.Kind == model.KindImplement || h.ParentID == nil {
		return "", false
	}
	parent, ok := findHandoffForStm(handoffs, stm.ID, *h.ParentID)
	if !ok || parent.Status != model.HandoffDelivered || parent.Round != h.Round {
		return "", false
	}
	return fmt.Sprintf("review settled %s", h.ID), true
}

func findHandoffForStm(list []model.Handoff, stm model.StimulusID, id model.HandoffID) (model.Handoff, bool) {
	for i := range list {
		if list[i].Stm == stm && list[i].ID == id {
			return list[i], true
		}
	}
	return model.Handoff{}, false
}

func worktreeDir(primaryRepo string, stm model.StimulusID, hid model.HandoffID, epoch model.ClaimEpoch) string {
	safe := fmt.Sprintf("kvasir__%s__%s__e%d", stm, hid, epoch)
	return filepath.Join(primaryRepo, ".kvasir", "worktrees", safe)
}

func roleForKind(k model.HandoffKind) Role {
	switch k {
	case model.KindImplement:
		return RoleImplement
	case model.KindVerify:
		return RoleVerify
	case model.KindTiebreak:
		return RoleTiebreak
	default:
		return RoleImplement
	}
}

func findStimulus(list []model.Stimulus, id model.StimulusID) (model.Stimulus, bool) {
	for i := range list {
		if list[i].ID == id {
			return list[i], true
		}
	}
	return model.Stimulus{}, false
}
