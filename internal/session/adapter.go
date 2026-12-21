package session

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

// EnvRepo points every worker and owner subprocess at the primary repository root (GR-45).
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

// Runner executes a single headless CLI invocation in dir with extraEnv.
type Runner interface {
	Run(ctx context.Context, bin string, args []string, dir string, extraEnv []string) ExecResult
}

// PIDCallbackRunner is an optional extension notifying the caller of the spawned child PID (GR-50).
type PIDCallbackRunner interface {
	RunWithPID(ctx context.Context, bin string, args []string, dir string, extraEnv []string, onStart func(pid int)) ExecResult
}

// GuardedRunner is an optional extension passing an inherited slot-lock fd to the child
// subprocess so wrapper death before SetChildPID cannot free family capacity (GR-71).
type GuardedRunner interface {
	RunWithGuard(ctx context.Context, bin string, args []string, dir string, extraEnv []string, extraFiles []*os.File, onStart func(pid int)) ExecResult
}

// OSRunner invokes provider binaries directly (no shell), recording child PID on Start.
type OSRunner struct{}

// Run executes bin with args inside dir.
func (r OSRunner) Run(ctx context.Context, bin string, args []string, dir string, extraEnv []string) ExecResult {
	return r.RunWithGuard(ctx, bin, args, dir, extraEnv, nil, nil)
}

// RunWithPID starts bin directly and invokes onStart(pid) immediately after Start succeeds.
func (r OSRunner) RunWithPID(ctx context.Context, bin string, args []string, dir string, extraEnv []string, onStart func(int)) ExecResult {
	return r.RunWithGuard(ctx, bin, args, dir, extraEnv, nil, onStart)
}

// RunWithGuard starts bin directly with optional extraFiles inherited across exec so a kernel
// slot flock stays held by the child from fork until exit (GR-71).
func (OSRunner) RunWithGuard(ctx context.Context, bin string, args []string, dir string, extraEnv []string, extraFiles []*os.File, onStart func(int)) ExecResult {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(append(os.Environ(), extraEnv...), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(key, watch.EnvWakeResult)
	})
	cmd.ExtraFiles = extraFiles
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderr)
	if err := cmd.Start(); err != nil {
		return ExecResult{Started: false, Stderr: stderr.Bytes(), Err: err}
	}
	if onStart != nil && cmd.Process != nil {
		onStart(cmd.Process.Pid)
	}
	err := cmd.Wait()
	return ExecResult{Started: true, Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), Err: err}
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
	return a.handleOwnerWake(ctx, ev)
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
	// GR-69: validate exact actionable owner decision (mode, stimulus, handoff, head) before reserving capacity.
	if _, ok := resolveOwnerDecision(snap, ev, ctxDir); !ok {
		return nil // stale wake hint — discard
	}
	if err := a.preflightBinary(); err != nil {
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
	// GR-69: recheck live bus state after acquiring slot and session lock.
	freshSnap, err := a.bus.Status(ctx)
	if err != nil {
		_ = a.registry.Release(entry.Key, entry.InvocationID, "")
		return err
	}
	prompt, ok := resolveOwnerDecision(freshSnap, ev, ctxDir)
	if !ok {
		_ = a.registry.Release(entry.Key, entry.InvocationID, "")
		return nil
	}
	decision := captureOwnerDecision(freshSnap, ev)
	_, _, err = a.invokeWithRebuildTracked(ctx, entry, a.primaryRepo, ctxDir, ev, prompt, nil, decision)
	return err
}

func (a *WorkerAdapter) handleReadyWake(ctx context.Context, ev watch.WakeEvent) error {
	cfg, err := a.bus.LoadConfig(ctx)
	if err != nil {
		return err
	}
	// GR-59: preflight known setup failures BEFORE claiming so reoffer budget is not burned.
	if err := a.preflightBinary(); err != nil {
		return err
	}
	if err := a.preflightHintedBrief(ctx, ev); err != nil {
		return err
	}
	// GR-51: reserve cross-process execution capacity BEFORE calling claim.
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
		// GR-59: genuinely unstartable authorized claim (e.g. KV-12 switched to B with missing brief) MUST release.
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
	started, diagRef, err := a.invokeWithRebuildTracked(ctx, entry, wtDir, ctxDir, ev, prompt, &h, nil)
	if err != nil && !started {
		// GR-59: release ONLY when provider never started; after start, preserve epoch for partial progress.
		releaseClaim("provider failed to start")
		return err
	}
	if err != nil {
		return err
	}
	return a.verifyWorkerCompletion(ctx, family, h, wtDir, diagRef)
}

func isSameLiveClaim(cur model.Handoff, assigned model.Handoff, family model.FamilyID) bool {
	return cur.Status == model.HandoffClaimed &&
		cur.Round == assigned.Round &&
		cur.ClaimEpoch == assigned.ClaimEpoch &&
		cur.ClaimedBy != nil &&
		*cur.ClaimedBy == family
}

func (a *WorkerAdapter) verifyWorkerCompletion(
	ctx context.Context,
	family model.FamilyID,
	h model.Handoff,
	wtDir string,
	diagRef string,
) error {
	if diagRef == "" {
		diagRef = "unavailable"
	}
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
		ErrIncompleteTurn, h.Stm, h.ID, h.Round, h.ClaimEpoch, family, cur.Status, expiry, wtDir, diagRef,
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
	// GR-54: verify embedded stm, handoff, round, kind, and objective_revision.
	src, br, err := a.ctxStore.CheckBriefForAssignment(h.Stm, h.ID, h.Round, h.Kind)
	if err != nil {
		return "", "", err
	}
	return ctxDir, BuildImplementPrompt(h, family, src, br, ctxDir, wtDir), nil
}

// invokeWithRebuild preserves the legacy non-ledger wrapper used by the
// existing TestSetChildPIDFailureKillsChild regression (which passes a
// synthetic non-UUID InvocationID). Production paths (handleOwnerWake and
// runAssigned) call invokeWithRebuildTracked directly.
func (a *WorkerAdapter) invokeWithRebuild(
	ctx context.Context,
	entry Entry,
	dir string,
	ctxDir string,
	ev watch.WakeEvent,
	prompt string,
	assigned *model.Handoff,
) (bool, string, error) {
	return a.invokeWithRebuildWithLedger(ctx, entry, dir, ctxDir, ev, prompt, assigned, nil, false)
}

func (a *WorkerAdapter) invokeWithRebuildTracked(
	ctx context.Context,
	entry Entry,
	dir string,
	ctxDir string,
	ev watch.WakeEvent,
	prompt string,
	assigned *model.Handoff,
	decision *ownerDecision,
) (bool, string, error) {
	return a.invokeWithRebuildWithLedger(ctx, entry, dir, ctxDir, ev, prompt, assigned, decision, true)
}

type attemptRun struct {
	entry        Entry
	dir          string
	ctxDir       string
	extraEnv     []string
	ev           watch.WakeEvent
	assigned     *model.Handoff
	decision     *ownerDecision
	attempt      int
	rebuilt      bool
	startAt      time.Time
	finishAt     time.Time
	res          ExecResult
	assignedID   string
	lost         bool
	recordLedger bool
}

func (a *WorkerAdapter) invokeWithRebuildWithLedger(
	ctx context.Context,
	entry Entry,
	dir string,
	ctxDir string,
	ev watch.WakeEvent,
	prompt string,
	assigned *model.Handoff,
	decision *ownerDecision,
	recordLedger bool,
) (bool, string, error) {
	// GR-45: always export primary KVASIR_REPO so commands from worktrees hit the primary bus.
	extraEnv := append(ev.EnvVars(), EnvRepo+"="+a.primaryRepo, brief.EnvContextDir+"="+ctxDir)
	if entry.Launch.Tier > 0 {
		extraEnv = append(extraEnv, EnvTier+"="+strconv.Itoa(entry.Launch.Tier))
	}
	run := &attemptRun{
		entry: entry, dir: dir, ctxDir: ctxDir, extraEnv: extraEnv, ev: ev,
		assigned: assigned, decision: decision, attempt: 1, recordLedger: recordLedger,
	}
	if diagRef, err := a.executeAttempt(ctx, run, prompt); err != nil {
		return false, diagRef, err
	}
	// GR-49, GR-66, GR-69, GR-74: rebuild ONLY on unambiguous provider-specific session-loss
	// evidence matching this session ID, NEVER on incidental output or ordinary failure.
	run.lost = run.res.Err != nil && run.entry.ProviderSessionID != "" && isSessionLostForEntry(a.provider, run.entry.ProviderSessionID, run.res)
	if run.lost {
		if handled, started, diagRef, err := a.tryRebuildAttempt(ctx, run); handled {
			return started, diagRef, err
		}
	}
	return a.finishAttemptRun(ctx, run)
}

func (a *WorkerAdapter) executeAttempt(ctx context.Context, run *attemptRun, prompt string) (string, error) {
	run.startAt = time.Now().UTC()
	if run.recordLedger {
		if err := a.persistExecutionStart(run.entry, run.assigned, run.decision, run.attempt, run.startAt); err != nil {
			_ = a.registry.Release(run.entry.Key, run.entry.InvocationID, "")
			return "", err
		}
	}
	res, assignedID, err := a.runOnce(ctx, run.entry, run.dir, run.extraEnv, prompt)
	run.finishAt = time.Now().UTC()
	run.res = res
	run.assignedID = assignedID
	if err == nil {
		return "", nil
	}
	_ = a.registry.Release(run.entry.Key, run.entry.InvocationID, "")
	diagRef := a.persistAttemptDiagnostic(run.entry, run.assigned, run.decision, run.attempt, run.rebuilt, run.startAt, run.finishAt, res, false, execution.ResultRunnerError)
	if run.recordLedger {
		a.persistExecutionOutcome(run.entry, run.attempt, run.finishAt, res, false, execution.ResultRunnerError)
	}
	return diagRef, err
}

func (a *WorkerAdapter) tryRebuildAttempt(ctx context.Context, run *attemptRun) (bool, bool, string, error) {
	ok, refreshedPrompt, refreshedDecision := a.reverifyBeforeRebuild(ctx, run.ev, run.ctxDir, run.assigned)
	if !ok {
		return false, false, "", nil
	}
	_ = a.persistAttemptDiagnostic(run.entry, run.assigned, run.decision, run.attempt, run.rebuilt, run.startAt, run.finishAt, run.res, true, execution.ResultSessionLostRebuilding)
	if run.recordLedger {
		a.persistExecutionOutcome(run.entry, run.attempt, run.finishAt, run.res, true, execution.ResultSessionLostRebuilding)
	}
	if err := a.registry.ClearChildPID(run.entry.Key, run.entry.InvocationID); err != nil {
		_ = a.registry.Release(run.entry.Key, run.entry.InvocationID, "")
		return true, run.res.Started, "", err
	}
	_ = a.registry.ResetProviderID(run.entry.Key, run.entry.InvocationID)
	run.entry.ProviderSessionID = ""
	run.decision = refreshedDecision
	run.attempt = 2
	run.rebuilt = true
	run.lost = false
	run.res = ExecResult{}
	run.assignedID = ""
	if diagRef, err := a.executeAttempt(ctx, run, refreshedPrompt); err != nil {
		return true, run.res.Started, diagRef, err
	}
	return false, false, "", nil
}

func (a *WorkerAdapter) finishAttemptRun(ctx context.Context, run *attemptRun) (bool, string, error) {
	return a.finishInvoke(
		ctx, run.entry, run.ev, run.assigned, run.decision,
		run.attempt, run.rebuilt, run.startAt, run.finishAt,
		run.res, run.assignedID, run.lost, run.recordLedger,
	)
}

func (a *WorkerAdapter) finishInvoke(
	ctx context.Context,
	entry Entry,
	ev watch.WakeEvent,
	assigned *model.Handoff,
	decision *ownerDecision,
	attempt int,
	rebuilt bool,
	startAt, finishAt time.Time,
	res ExecResult,
	assignedID string,
	lost bool,
	recordLedger bool,
) (bool, string, error) {
	// GR-66: never persist an extracted stdout ID from a failed turn; keep the stored mapping intact.
	sessionID := ""
	if res.Err == nil {
		sessionID = a.provider.ExtractSessionID(res.Stdout)
		if sessionID == "" {
			sessionID = assignedID
		}
	}
	_ = a.registry.Release(entry.Key, entry.InvocationID, sessionID)
	outcome, postErr := a.evaluateAttemptOutcome(ctx, ev.Family, assigned, decision, res.Err)
	diagRef := a.persistAttemptDiagnostic(entry, assigned, decision, attempt, rebuilt, startAt, finishAt, res, lost, outcome)
	if recordLedger {
		a.persistExecutionOutcome(entry, attempt, finishAt, res, lost, outcome)
	}
	if res.Err != nil {
		return res.Started, diagRef, res.Err
	}
	return res.Started, diagRef, attachOwnerDiagRef(postErr, diagRef)
}

func (a *WorkerAdapter) evaluateAttemptOutcome(
	ctx context.Context,
	family model.FamilyID,
	assigned *model.Handoff,
	decision *ownerDecision,
	runErr error,
) (string, error) {
	if assigned == nil && decision != nil && runErr == nil {
		return a.evaluateOwnerAfterExit(ctx, *decision)
	}
	return a.classifyDiagnosticOutcome(ctx, family, assigned, runErr), nil
}

func (a *WorkerAdapter) classifyDiagnosticOutcome(
	ctx context.Context,
	family model.FamilyID,
	assigned *model.Handoff,
	runErr error,
) string {
	if assigned == nil {
		if runErr != nil {
			return "owner_error"
		}
		return "owner_exit_ok"
	}
	if runErr != nil {
		return "provider_error"
	}
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return "post_check_failed"
	}
	cur, ok := findHandoffForStm(snap.Handoffs, assigned.Stm, assigned.ID)
	if !ok {
		return "post_check_failed"
	}
	if isSameLiveClaim(cur, *assigned, family) {
		return "incomplete_claimed"
	}
	return "completed_transition"
}

func (a *WorkerAdapter) persistAttemptDiagnostic(
	entry Entry,
	assigned *model.Handoff,
	decision *ownerDecision,
	attempt int,
	rebuilt bool,
	startedAt, finishedAt time.Time,
	res ExecResult,
	sessionLost bool,
	busOutcome string,
) string {
	d := buildAttemptDiagnostic(entry, attempt, rebuilt, startedAt, finishedAt, res, sessionLost, busOutcome)
	d.HandoffID, d.Round, d.Epoch = attemptTuple(entry, assigned, decision)
	path, err := a.registry.writeDiagnostic(d)
	if err != nil {
		_, _ = fmt.Fprintf(a.logger, "session: failed to write diagnostic for %s attempt %d: %v\n", entry.LogicalName, attempt, err)
		return fmt.Sprintf("unavailable (%v)", err)
	}
	return path
}

// reverifyBeforeRebuild reloads live bus state for BOTH workers (GR-49) and owners (GR-69)
// before replaying in a fresh session. Obsolete work returns (false, "").
func (a *WorkerAdapter) reverifyBeforeRebuild(
	ctx context.Context,
	ev watch.WakeEvent,
	ctxDir string,
	assigned *model.Handoff,
) (bool, string, *ownerDecision) {
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return false, "", nil
	}
	if assigned == nil {
		prompt, ok := resolveOwnerDecision(snap, ev, ctxDir)
		if !ok {
			return false, "", nil
		}
		return true, prompt, captureOwnerDecision(snap, ev)
	}
	return a.reverifyWorkerBeforeRebuild(snap, ev.Family, assigned)
}

func (a *WorkerAdapter) reverifyWorkerBeforeRebuild(snap bus.Snapshot, family model.FamilyID, assigned *model.Handoff) (bool, string, *ownerDecision) {
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		if h.ID != assigned.ID {
			continue
		}
		if h.Status != model.HandoffClaimed || h.ClaimEpoch != assigned.ClaimEpoch || h.ClaimedBy == nil || *h.ClaimedBy != family {
			return false, "", nil
		}
		_, prompt, err := a.prepareWorkerPrompt(family, *h)
		if err != nil {
			return false, "", nil
		}
		return true, prompt, nil
	}
	return false, "", nil
}

func isSessionLostForEntry(p Provider, sessionID string, res ExecResult) bool {
	if m, ok := p.(LossMatcher); ok {
		return m.IsSessionLostFor(sessionID, res)
	}
	return p.IsSessionLost(res)
}

func (a *WorkerAdapter) runOnce(ctx context.Context, entry Entry, dir string, extraEnv []string, prompt string) (ExecResult, string, error) {
	bin, args, assignedID, err := a.provider.BuildInvocation(InvocationRequest{
		LogicalName:       entry.LogicalName,
		ProviderSessionID: entry.ProviderSessionID,
		WorktreeDir:       dir,
		Prompt:            prompt,
		Launch:            entry.Launch,
	})
	if err != nil {
		return ExecResult{}, "", err
	}
	if gr, ok := a.runner.(GuardedRunner); ok {
		return a.runGuarded(ctx, gr, entry, bin, args, dir, extraEnv, assignedID)
	}
	if pr, ok := a.runner.(PIDCallbackRunner); ok {
		return a.runWithPIDCallback(ctx, pr, entry, bin, args, dir, extraEnv, assignedID)
	}
	return a.runner.Run(ctx, bin, args, dir, extraEnv), assignedID, nil
}

func (a *WorkerAdapter) runGuarded(
	ctx context.Context,
	gr GuardedRunner,
	entry Entry,
	bin string,
	args []string,
	dir string,
	extraEnv []string,
	assignedID string,
) (ExecResult, string, error) {
	var guard *SlotGuard
	if entry.SlotID != "" {
		var err error
		guard, err = a.registry.AcquireSlotLock(entry.SlotID)
		if err != nil {
			return ExecResult{}, "", err
		}
		defer func() { _ = guard.Close() }()
	}
	childCtx, childCancel := context.WithCancel(ctx)
	defer childCancel()
	var persistErr error
	onStart := a.makeChildPIDCallback(entry, &persistErr, childCancel)
	res := gr.RunWithGuard(childCtx, bin, args, dir, extraEnv, extraFilesForGuard(guard.File()), onStart)
	if persistErr != nil {
		res.Err = persistErr
	}
	return res, assignedID, nil
}

func (a *WorkerAdapter) runWithPIDCallback(
	ctx context.Context,
	pr PIDCallbackRunner,
	entry Entry,
	bin string,
	args []string,
	dir string,
	extraEnv []string,
	assignedID string,
) (ExecResult, string, error) {
	childCtx, childCancel := context.WithCancel(ctx)
	defer childCancel()
	var persistErr error
	onStart := a.makeChildPIDCallback(entry, &persistErr, childCancel)
	res := pr.RunWithPID(childCtx, bin, args, dir, extraEnv, onStart)
	if persistErr != nil {
		res.Err = persistErr
	}
	return res, assignedID, nil
}

func (a *WorkerAdapter) makeChildPIDCallback(entry Entry, persistErr *error, childCancel context.CancelFunc) func(int) {
	return func(pid int) {
		if err := a.registry.SetChildPID(entry.Key, entry.InvocationID, pid); err != nil {
			*persistErr = fmt.Errorf("persist child pid %d for %s: %w", pid, entry.LogicalName, err)
			_, _ = fmt.Fprintf(a.logger, "session: %v — terminating untracked child\n", *persistErr)
			childCancel()
		}
	}
}

func isActionableOwnerMode(mode model.Mode) bool {
	return mode == "" || mode == model.ModeCruise || mode == model.ModeStrict
}

func resolveOwnerDecision(snap bus.Snapshot, ev watch.WakeEvent, ctxDir string) (string, bool) {
	// GR-74: both cruise and strict are actionable operating modes (KV-07/KV-08); suppress incident/unknown.
	if !isActionableOwnerMode(snap.Bus.Mode) {
		return "", false
	}
	stm, ok := findStimulus(snap.Stimuli, ev.Stm)
	if !ok || stm.Status != model.StimulusActive || stm.Owner != ev.Family {
		return "", false
	}
	switch ev.Type {
	case "":
		return BuildOwnerPrompt(stm, "", ctxDir, ev.Reason), true
	case watch.WakeLandReady, watch.WakeFailedLand:
		return resolveOwnerLandDecision(stm, snap.Handoffs, ev, ctxDir)
	case watch.WakeDelivered, watch.WakeFailedSettle, watch.WakeDLQ, watch.WakeReviewSettled:
		return resolveOwnerHandoffDecision(stm, snap.Handoffs, ev, ctxDir)
	case watch.WakeReady, watch.WakeHalt, watch.WakeEscalated:
		return "", false
	default:
		return "", false
	}
}

func resolveOwnerLandDecision(stm model.Stimulus, handoffs []model.Handoff, ev watch.WakeEvent, ctxDir string) (string, bool) {
	if !ownerReadyToLand(stm, handoffs) {
		return "", false
	}
	failedMatch := stm.FailedLandCommit != nil && *stm.FailedLandCommit == stm.TestedCommit
	if ev.Type == watch.WakeFailedLand {
		if !failedMatch || (ev.FailedLandCommit != "" && *stm.FailedLandCommit != ev.FailedLandCommit) {
			return "", false
		}
		return BuildOwnerPrompt(stm, string(ev.Type), ctxDir, fmt.Sprintf("failed land %s at %s", stm.ID, *stm.FailedLandCommit)), true
	}
	if failedMatch {
		return "", false
	}
	return BuildOwnerPrompt(stm, string(ev.Type), ctxDir, fmt.Sprintf("ready to land %s", stm.ID)), true
}

func resolveOwnerHandoffDecision(stm model.Stimulus, handoffs []model.Handoff, ev watch.WakeEvent, ctxDir string) (string, bool) {
	h, ok := findHandoffForStm(handoffs, stm.ID, ev.HandoffID)
	if !ok || !handoffTupleMatches(h, ev) {
		return "", false
	}
	switch ev.Type {
	case watch.WakeDelivered:
		return resolveDeliveredDecision(stm, h, ev, ctxDir)
	case watch.WakeFailedSettle:
		return resolveFailedSettleDecision(stm, h, ev, ctxDir)
	case watch.WakeDLQ:
		if h.Status != model.HandoffDLQ {
			return "", false
		}
		return BuildOwnerPrompt(stm, string(ev.Type), ctxDir, fmt.Sprintf("dlq %s", h.ID)), true
	case watch.WakeReviewSettled:
		return resolveOwnerReviewDecision(stm, handoffs, h, ev, ctxDir)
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

func resolveDeliveredDecision(stm model.Stimulus, h model.Handoff, ev watch.WakeEvent, ctxDir string) (string, bool) {
	if h.Status != model.HandoffDelivered || (h.FailedSettleHead != nil && *h.FailedSettleHead == stm.TestedCommit) {
		return "", false
	}
	return BuildOwnerPrompt(stm, string(ev.Type), ctxDir, fmt.Sprintf("delivered %s", h.ID)), true
}

func resolveFailedSettleDecision(stm model.Stimulus, h model.Handoff, ev watch.WakeEvent, ctxDir string) (string, bool) {
	if h.Status != model.HandoffDelivered || h.FailedSettleHead == nil || *h.FailedSettleHead != stm.TestedCommit {
		return "", false
	}
	if ev.FailedHead != "" && *h.FailedSettleHead != ev.FailedHead {
		return "", false
	}
	return BuildOwnerPrompt(stm, string(ev.Type), ctxDir, fmt.Sprintf("failed settle %s at %s", h.ID, *h.FailedSettleHead)), true
}

func resolveOwnerReviewDecision(stm model.Stimulus, handoffs []model.Handoff, h model.Handoff, ev watch.WakeEvent, ctxDir string) (string, bool) {
	if h.Status != model.HandoffSettled || h.Kind == model.KindImplement || h.ParentID == nil {
		return "", false
	}
	parent, ok := findHandoffForStm(handoffs, stm.ID, *h.ParentID)
	if !ok || parent.Status != model.HandoffDelivered || parent.Round != h.Round {
		return "", false
	}
	return BuildOwnerPrompt(stm, string(ev.Type), ctxDir, fmt.Sprintf("review settled %s", h.ID)), true
}

func ownerReadyToLand(stm model.Stimulus, list []model.Handoff) bool {
	hasSettledImpl := false
	for i := range list {
		h := &list[i]
		if h.Stm != stm.ID {
			continue
		}
		if h.Status.IsActive() {
			return false
		}
		if h.Kind == model.KindImplement && h.Status == model.HandoffSettled {
			hasSettledImpl = true
		}
	}
	return hasSettledImpl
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
