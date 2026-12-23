package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

// Sentinels for explicit continuation. Session and capacity contention keep
// their own ErrSessionBusy and ErrCapacityFull sentinels.
var (
	ErrContinuationRefused = errors.New("CONTINUATION_REFUSED: claim cannot be safely continued")
	ErrContinuationUsed    = fmt.Errorf("%w: this claim has already been continued once", ErrContinuationRefused)
)

// ContinuationRequest names one interrupted claimed assignment and the Kvasir
// execution that left it claimed. Every field is required.
type ContinuationRequest struct {
	Stm       model.StimulusID
	HandoffID model.HandoffID
	Family    model.FamilyID
	Round     int
	Epoch     model.ClaimEpoch
	// PriorInvocationID is the Kvasir execution UUID of the interrupted run,
	// never a provider session ID.
	PriorInvocationID string
	Commit            model.CommitHash
	// Validate checks Commit, the worktree and the worker's report for the
	// supplied assigned handoff and canonical worktree directory. It runs
	// before capacity is reserved and again under session ownership.
	Validate func(context.Context, model.Handoff, string) error
}

// Continue launches one fresh provider session for a claim whose worker stopped
// without finishing. Only an operator calls it; no watcher or wake does. It
// never claims, renews, releases, delivers or decides a verdict: the launched
// worker does its own checks and delivery under the claim it already holds.
//
// The claim is consumed by an exclusive record under .kvasir/continuations/
// written just before launch, so a claim is continued at most once even when
// that continuation fails. A refusal before the record is written may be retried.
//
// Trust limits: the record, execution evidence and session registry are local
// files that anyone able to write the repository can alter or delete. Liveness
// is judged from the PIDs and slot locks the adapter recorded, so a provider
// run outside the adapter is invisible. The bus can still change between the
// last check and the provider start; the claim epoch fences later delivery.
// Validate is trusted supervisor code.
func (a *WorkerAdapter) Continue(ctx context.Context, req ContinuationRequest) error {
	if err := req.validate(); err != nil {
		return err
	}
	cfg, err := a.continuationConfig(ctx, req.Family)
	if err != nil {
		return err
	}
	// Refuse before taking capacity or a session.
	target, err := a.checkContinuation(ctx, req)
	if err != nil {
		return err
	}
	if err := a.checkSessionIdle(req, roleForKind(target.handoff.Kind)); err != nil {
		return err
	}
	if err := runContinuationGuard(ctx, req, target); err != nil {
		return err
	}
	slotID, err := a.reserveFamilySlot(cfg, req.Family, "continue:"+string(req.HandoffID))
	if err != nil {
		return err
	}
	defer func() { _ = a.registry.ReleaseSlot(slotID) }()

	entry, err := a.acquireContinuation(req, target, slotID, a.launchFor(cfg, req.Family, &target.handoff))
	if err != nil {
		return err
	}
	// The tracked invocation releases the session itself; this covers every
	// refusal before it and is a no-op (stale token) afterwards.
	defer func() { _ = a.registry.Release(entry.Key, entry.InvocationID, "") }()
	return a.launchContinuation(ctx, req, target, entry)
}

func (a *WorkerAdapter) continuationConfig(ctx context.Context, family model.FamilyID) (model.Config, error) {
	cfg, err := a.bus.LoadConfig(ctx)
	if err != nil {
		return model.Config{}, refuseContinuation("load config: %w", err)
	}
	if _, ok := cfg.Families[family]; !ok {
		return model.Config{}, refuseContinuation("family %q is not configured", family)
	}
	return cfg, a.preflightLauncher(cfg, family)
}

func (a *WorkerAdapter) acquireContinuation(req ContinuationRequest, target continuationTarget, slotID string, launch LaunchOptions) (Entry, error) {
	h := target.handoff
	role := roleForKind(h.Kind)
	entry, err := a.registry.acquireIdle(Entry{
		Key:         Key(a.primaryRepo, req.Family, h.Stm, role, h.ID),
		LogicalName: LogicalName(req.Family, a.repoSlug, h.Stm, role, h.ID),
		Family:      req.Family,
		Provider:    a.provider.Name(),
		Role:        role,
		Stm:         h.Stm,
		HandoffID:   h.ID,
		WorktreeDir: target.dir,
		Epoch:       h.ClaimEpoch,
		SlotID:      slotID,
		Launch:      launch,
	})
	if err != nil {
		return Entry{}, err
	}
	// Always a fresh provider session: the inherited ID is cleared from this
	// launch only, so there is no resume and no session-loss replay.
	entry.ProviderSessionID = ""
	return entry, nil
}

// launchContinuation rechecks everything while this supervisor owns the session,
// consumes the one-shot record and runs the normal tracked invocation.
func (a *WorkerAdapter) launchContinuation(ctx context.Context, req ContinuationRequest, first continuationTarget, entry Entry) error {
	ctxDir, prompt, err := a.recheckContinuation(ctx, req, first)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return refuseContinuation("cancelled before launch: %w", err)
	}
	h := first.handoff
	if err := writeContinuationRecord(a.primaryRepo, continuationRecord{
		SchemaVersion:     continuationSchemaVersion,
		Stm:               h.Stm,
		HandoffID:         h.ID,
		Kind:              h.Kind,
		Family:            req.Family,
		Round:             h.Round,
		Epoch:             h.ClaimEpoch,
		Commit:            req.Commit,
		PriorInvocationID: req.PriorInvocationID,
		InvocationID:      entry.InvocationID,
		CreatedAtNs:       time.Now().UTC().UnixNano(),
	}); err != nil {
		return err
	}
	ev := watch.WakeEvent{
		Type: watch.WakeReady, Family: req.Family, Stm: h.Stm, HandoffID: h.ID,
		Kind: h.Kind, Capability: h.Capability, Round: h.Round, Epoch: h.ClaimEpoch,
		Reason: fmt.Sprintf("continuation of %s %s", h.Kind, h.ID),
	}
	run := &attemptRun{entry: entry, dir: first.dir, ctxDir: ctxDir, ev: ev, assigned: &h}
	if err := a.invoke(ctx, run, prompt); err != nil {
		// The claim is left as it is, whether or not the provider started.
		return err
	}
	return a.verifyWorkerCompletion(ctx, run)
}

// recheckContinuation builds the prompt, runs the guard again and then confirms
// that state and evidence did not move while either of them ran.
func (a *WorkerAdapter) recheckContinuation(ctx context.Context, req ContinuationRequest, first continuationTarget) (string, string, error) {
	if err := a.confirmContinuation(ctx, req, first); err != nil {
		return "", "", err
	}
	ctxDir, prompt, err := a.prepareWorkerPrompt(ctx, req.Family, first.handoff)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w: %w", ErrContinuationRefused, ErrContextMissing, err)
	}
	if err := runContinuationGuard(ctx, req, first); err != nil {
		return "", "", err
	}
	if err := a.confirmContinuation(ctx, req, first); err != nil {
		return "", "", err
	}
	return ctxDir, withContinuationInstructions(prompt, req), nil
}

func runContinuationGuard(ctx context.Context, req ContinuationRequest, target continuationTarget) error {
	if err := req.Validate(ctx, target.handoff, target.dir); err != nil {
		return refuseContinuation("guard: %w", err)
	}
	return nil
}

func withContinuationInstructions(prompt string, req ContinuationRequest) string {
	var b strings.Builder
	b.WriteString(prompt)
	fmt.Fprintf(&b, "\nContinuation: the operator started a one-shot continuation of your interrupted claim on %s (epoch %d). Prior Kvasir invocation: %s. Commit checked before launch: %s.\n", req.HandoffID, req.Epoch, req.PriorInvocationID, req.Commit)
	b.WriteString("This is a new session with no memory of the prior one. You already hold the claim: do NOT claim again.\n")
	b.WriteString("First inspect your own published report and your worktree (git status, git log), and keep the existing work.\n")
	b.WriteString("Rerun the required checks. Earlier results are not evidence for this turn.\n")
	b.WriteString("Only you decide the outcome, including any verdict, and deliver it from what you reproduce now. Nothing has been delivered or inferred for you.\n")
	b.WriteString("If the claim or worktree no longer matches, stop. This claim cannot be continued again.\n")
	return b.String()
}
