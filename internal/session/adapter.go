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
	"github.com/razvan-grq/kvasir/internal/worktree"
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
	tier := cfg.WorkTier(family, h)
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
	// Validate exact actionable owner decision (mode, stimulus, handoff, head) before reserving capacity.
	if _, ok := resolveOwnerDecision(snap, ev, ctxDir); !ok {
		return nil // stale wake hint — discard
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
		Launch:      a.launchFor(cfg, ev.Family, nil),
	})
	if err != nil {
		return err
	}
	// Recheck live bus state after acquiring slot and session lock.
	freshSnap, err := a.bus.Status(ctx)
	if err != nil {
		_ = a.registry.Release(entry.Key, entry.InvocationID, "")
		return err
	}
	prompt, ok := a.ownerPrompt(freshSnap, ev, ctxDir)
	if !ok {
		_ = a.registry.Release(entry.Key, entry.InvocationID, "")
		return nil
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
	ctxDir, prompt, err := a.prepareWorkerPrompt(ctx, family, h)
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
		Launch:      launch,
	})
	if err != nil {
		// Never queue a claimed task behind a busy session.
		releaseClaim("session busy")
		return err
	}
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

func (a *WorkerAdapter) prepareWorkerPrompt(ctx context.Context, family model.FamilyID, h model.Handoff) (string, string, error) {
	ctxDir, err := a.ctxStore.StimulusDir(h.Stm)
	if err != nil {
		return "", "", err
	}
	wtDir := worktreeDir(a.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	cfg, err := a.bus.LoadConfig(ctx)
	if err != nil {
		return "", "", err
	}
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return "", "", err
	}
	h, err = a.hideReconciliation(h)
	if err != nil {
		return "", "", err
	}
	answers := answeredQuestions(snap, h)
	if h.Kind.IsReview() {
		rc, err := a.reviewContext(snap, h)
		if err != nil {
			return "", "", err
		}
		if rc.Brief.Kind != h.Kind {
			return "", "", fmt.Errorf("brief kind %q != assigned kind %q", rc.Brief.Kind, h.Kind)
		}
		rc.Decisions = append(rc.Decisions, answers...)
		return ctxDir, BuildReviewPrompt(h, family, rc, cfg.TargetBranch, a.testChangesNote(ctx, cfg, h.BaseCommit), ctxDir, wtDir) + a.pausedNote(h), nil
	}
	// Verify embedded stm, handoff, round, kind, and objective_revision.
	src, br, err := a.ctxStore.CheckBriefForAssignment(h.Stm, h.ID, h.Round, h.Kind)
	if err != nil {
		return "", "", err
	}
	decisions, err := a.ctxStore.LoadDecisions(h.Stm)
	if err != nil {
		return "", "", err
	}
	return ctxDir, BuildImplementPrompt(h, family, src, br, append(decisions, answers...), cfg.QuickCmd, ctxDir, wtDir) + a.pausedNote(h), nil
}

// hideReconciliation drops the questions that second review h asked after it saw the first one.
// They can quote its verdict, and a new session has to review on its own before it reads them.
func (a *WorkerAdapter) hideReconciliation(h model.Handoff) (model.Handoff, error) {
	if h.Kind != model.KindTiebreak {
		return h, nil
	}
	var kept []model.Question
	for _, q := range h.Questions {
		saw, err := a.ctxStore.SawFirstReview(h, q.ClaimEpoch)
		if err != nil {
			return h, err
		}
		if !saw {
			kept = append(kept, q)
		}
	}
	h.Questions = kept
	return h, nil
}

// answeredQuestions returns the answers that h's worker has to follow, in the form of decisions.
// A reviewer does not get those of the other review, which could give away its findings.
func answeredQuestions(snap bus.Snapshot, h model.Handoff) []brief.Decision {
	var out []brief.Decision
	for _, x := range snap.Handoffs {
		if x.ID == h.ID {
			x = h
		}
		if x.Stm != h.Stm || (x.ID != h.ID && x.Kind.IsReview() && h.Kind.IsReview()) {
			continue
		}
		for _, q := range x.Questions {
			if q.Answer != "" {
				out = append(out, brief.Decision{Actor: q.AnsweredBy, Ref: "question on " + string(x.ID), Summary: q.Question + " Answer: " + q.Answer})
			}
		}
	}
	return out
}

// pausedNote points to the work of an attempt that stopped to ask a question.
func (a *WorkerAdapter) pausedNote(h model.Handoff) string {
	n := len(h.Questions)
	if n == 0 || h.Questions[n-1].ClaimEpoch+1 != h.ClaimEpoch {
		return ""
	}
	return fmt.Sprintf("The previous attempt stopped to ask a question, which is answered above. Its unfinished work, if any, is in %s. Take over what helps.\n",
		worktreeDir(a.primaryRepo, h.Stm, h.ID, h.ClaimEpoch-1))
}

// questionPrompt tells the owner to answer from what is written down, or to leave it to a person.
func questionPrompt(h model.Handoff, owner model.FamilyID) string {
	q := h.Questions[len(h.Questions)-1]
	return fmt.Sprintf("%s stopped work on %s (%s) with this question: %q\n", q.Family, h.ID, h.Kind, q.Question) +
		fmt.Sprintf("If the source, the recorded decisions or the repository settle it, use your file tool, not the shell, to write the answer and where it comes from to a text file in the current directory. Keep it out of Git and run: kvasir answer --id %s --actor %s --epoch %d --file <answer.txt>\nThen delete that file.\n", h.ID, owner, q.ClaimEpoch) +
		"If they do not, do not guess. Exit without answering, which leaves the question open for a person. Do not do the work yourself.\n"
}

// reviewContext loads what reviewer h may see at the start. For a second review it leaves out
// the decisions made since the first review began, because they can give away its verdict.
func (a *WorkerAdapter) reviewContext(snap bus.Snapshot, h model.Handoff) (brief.ReviewPromptContext, error) {
	rc, err := a.ctxStore.BuildReviewPromptContext(h.Stm, h.ID, h.Round, h.BaseCommit)
	if err != nil || h.Kind != model.KindTiebreak {
		return rc, err
	}
	first, err := brief.FirstReview(snap, h)
	if err != nil {
		return rc, err
	}
	rc.Decisions, _ = brief.SplitDecisions(rc.Decisions, first)
	return rc, nil
}

// testChangesNote tells the reviewer which existing tests the delivery touched. A failed
// comparison is stated, so that it cannot be read as "none".
func (a *WorkerAdapter) testChangesNote(ctx context.Context, cfg model.Config, delivered model.CommitHash) string {
	if len(cfg.Verify.TestPaths) == 0 {
		return ""
	}
	changes, err := worktree.NewGitAdapter(a.primaryRepo, cfg.TargetBranch).ExistingTestChanges(ctx, delivered, cfg.Verify.TestPaths)
	switch {
	case err != nil:
		return "Existing tests: Kvasir could not list which ones this delivery changed or deleted. Check that yourself.\n"
	case len(changes) == 0:
		return "Existing tests: Kvasir compared the delivery with git and found none changed or deleted.\n"
	}
	return fmt.Sprintf("Existing tests this delivery changed or deleted, from git: %q. For each one, check that the source asks for the change and that the test still catches what it caught before.\n", changes)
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
		prompt, ok := a.ownerPrompt(snap, run.ev, run.ctxDir)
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
		_, prompt, err := a.prepareWorkerPrompt(ctx, run.ev.Family, *h)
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

// ownerPrompt adds what the handoffs and reports say about a live decision to its prompt.
func (a *WorkerAdapter) ownerPrompt(snap bus.Snapshot, ev watch.WakeEvent, ctxDir string) (string, bool) {
	prompt, ok := resolveOwnerDecision(snap, ev, ctxDir)
	impl, _ := findHandoffForStm(snap.Handoffs, ev.Stm, ev.HandoffID)
	switch {
	case !ok:
		return prompt, false
	case ev.Type == watch.WakeQuestion:
		return prompt + questionPrompt(impl, ev.Family), true
	case ev.Type == watch.WakeFailedLand:
		return prompt + reviewClashNote(impl, snap.Handoffs), true
	case ev.Type != watch.WakeDelivered && ev.Type != watch.WakeReviewSettled:
		return prompt, true
	}
	if impl.Verdict != nil && *impl.Verdict == model.VerdictReject {
		prompt += "If a finding is of a kind that a review reported before, also ask in the rework brief for a lint rule or test that catches that kind, with a failure message that says how to fix it.\n"
	}
	if impl.ParentID != nil && impl.Kind.IsReview() {
		first := impl.Kind == model.KindVerify
		impl, _ = findHandoffForStm(snap.Handoffs, ev.Stm, *impl.ParentID)
		if first && impl.NeedsSecondReview() {
			prompt += fmt.Sprintf("This is the first review of a complex change. Whatever its verdict, delegate the second one before you land or rework: publish a brief of kind tiebreak, then run kvasir delegate --kind tiebreak --parent %s. The second reviewer comes from another vendor, reconciles both reviews and proposes one list of issues and fixes.\n", impl.ID)
		}
	}
	if notes := a.ctxStore.DeliveryNotes(impl, snap.Handoffs); len(notes) > 0 {
		prompt += fmt.Sprintf("Left unchecked or uncertain, from the reports: %q. Before you land, settle each one or record a decision to accept it.\n", notes)
	}
	return prompt, true
}

// reviewClashNote names a cause of a failed land that the implementer cannot see: two approving
// reviews that added the same file or the same top-level name.
func reviewClashNote(impl model.Handoff, handoffs []model.Handoff) string {
	reviews := model.ApprovingReviewCommits(impl, handoffs)
	if len(reviews) < 2 {
		return ""
	}
	return fmt.Sprintf("The slice was merged together with the files that two approving reviews added. If both added the same file or the same top-level name, they clash with each other, and git diff %s %s shows it. "+
		"The slice itself then needs no change. Say so in the rework brief, so that the implementer can deliver it again as it is, and ask for both reviews again.\n", reviews[0], reviews[1])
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
	reason, ok := ownerWakeReason(stm, snap.Handoffs, ev)
	if !ok {
		return "", false
	}
	return BuildOwnerPrompt(stm, string(ev.Type), ctxDir, reason), true
}

// ownerWakeReason describes the decision ev asks for, or reports that it is no longer live.
func ownerWakeReason(stm model.Stimulus, handoffs []model.Handoff, ev watch.WakeEvent) (string, bool) {
	switch ev.Type {
	case "":
		return ev.Reason, true
	case watch.WakeDelivered, watch.WakeFailedLand, watch.WakeDLQ, watch.WakeReviewSettled, watch.WakeQuestion:
		return resolveOwnerHandoffDecision(stm, handoffs, ev)
	case watch.WakeReady, watch.WakeHalt, watch.WakeEscalated:
		return "", false
	default:
		return "", false
	}
}

func resolveOwnerHandoffDecision(stm model.Stimulus, handoffs []model.Handoff, ev watch.WakeEvent) (string, bool) {
	h, ok := findHandoffForStm(handoffs, stm.ID, ev.HandoffID)
	if !ok || !handoffTupleMatches(h, ev) {
		return "", false
	}
	switch ev.Type {
	case watch.WakeDelivered:
		return fmt.Sprintf("delivered %s", h.ID), h.Status == model.HandoffDelivered && h.FailedLandBase == nil
	case watch.WakeFailedLand:
		return resolveFailedLandDecision(h, ev)
	case watch.WakeDLQ:
		if h.Status != model.HandoffDLQ {
			return "", false
		}
		return fmt.Sprintf("dlq %s", h.ID), true
	case watch.WakeReviewSettled:
		return resolveOwnerReviewDecision(stm, handoffs, h)
	case watch.WakeQuestion:
		return fmt.Sprintf("question on %s", h.ID), h.Status == model.HandoffAsked && len(h.Questions) > 0
	case watch.WakeReady, watch.WakeHalt, watch.WakeEscalated:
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

func resolveFailedLandDecision(h model.Handoff, ev watch.WakeEvent) (string, bool) {
	if h.Status != model.HandoffDelivered || h.FailedLandBase == nil {
		return "", false
	}
	if ev.FailedLandBase != "" && *h.FailedLandBase != ev.FailedLandBase {
		return "", false
	}
	return fmt.Sprintf("failed land %s on %s", h.ID, *h.FailedLandBase), true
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
