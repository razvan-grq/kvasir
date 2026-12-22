package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

// settleState is what a settle reads under bus.lock, once before the merge and again before it commits.
type settleState struct {
	bus  model.Bus
	stm  model.Stimulus
	h    model.Handoff
	all  []model.Handoff
	head model.CommitHash // of the integration branch
}

type settleSnapshot struct {
	settleState
	cfg           model.Config
	actor         model.FamilyID
	base          model.CommitHash // the merge starts here, see settleBase
	overlapsRisk  bool
	evidenceStale bool
}

// checkedMerge is one merge with its check result. Settle and land both record it.
type checkedMerge struct {
	commit   model.CommitHash
	conflict bool
	passed   bool
	holdout  *bool
	setupMs  int64
	wallMs   int64
}

func (m checkedMerge) recordIn(ev *model.Event) {
	ev.IntegrationPassed = &m.passed
	ev.HoldoutPassed = m.holdout
	ev.SetupMs = &m.setupMs
	ev.WallMs = &m.wallMs
}

// Settle executes two-phase KV-19.1 settle(h):
//  1. Acquire merge.lock FIRST (bounded wait §13.5, exit 75 on timeout, NO pre-lock guard check).
//  2. Under bus.lock, verify KV-18 & §4.1 guards and snapshot E_0, B_0, H_0 and the base (release & refuse on mismatch).
//  3. Release bus.lock; merge & run integration_cmd (+ holdout_cmd if risk_paths) under merge.lock.
//  4. Re-acquire bus.lock, re-check E_0, B_0, H_0, mode, status & active reviews, persist pending_head, commit.
func (b *Bus) Settle(ctx context.Context, id model.HandoffID, actor model.FamilyID) (model.Handoff, error) {
	h, _, err := b.SettleWithBase(ctx, id, actor)
	return h, err
}

// SettleWithBase also returns the commit the delivery was merged onto. After a failure
// failed_settle_head names the integration head instead, which only guards against a repeat.
func (b *Bus) SettleWithBase(ctx context.Context, id model.HandoffID, actor model.FamilyID) (model.Handoff, model.CommitHash, error) {
	var out model.Handoff
	var base model.CommitHash
	err := b.withMergeLock(ctx, func() error {
		snap, err := b.settlePhase1(ctx, id, actor)
		if err != nil {
			return err
		}
		merge, err := b.mergeAndCheck(ctx, snap.base, settleParents(snap), snap.cfg, snap.overlapsRisk)
		if err != nil {
			// A transient git error releases both locks without setting failed_settle_head.
			return err
		}
		cur, err := b.settlePhase2(ctx, snap, merge)
		if err != nil {
			return err
		}
		out, base = cur.h, snap.base
		if merge.passed {
			for _, h := range settledFamily(cur.h, cur.all) {
				b.pruneEpochs(ctx, h, merge.commit)
			}
		}
		return nil
	})
	return out, base, err
}

func (b *Bus) loadSettleState(ctx context.Context, id model.HandoffID, includeDLQ bool) (settleState, error) {
	var cur settleState
	var err error
	if cur.bus, err = b.store.loadBus(); err != nil {
		return cur, err
	}
	if cur.h, err = b.store.loadHandoff(id); err != nil {
		return cur, err
	}
	if cur.stm, err = b.store.loadStimulus(cur.h.Stm); err != nil {
		return cur, err
	}
	if cur.all, err = b.store.listHandoffs(includeDLQ); err != nil {
		return cur, err
	}
	cur.head, err = b.git.Head(ctx, integrationRef(cur.stm.ID))
	return cur, err
}

func (b *Bus) settlePhase1(ctx context.Context, id model.HandoffID, actor model.FamilyID) (settleSnapshot, error) {
	snap := settleSnapshot{actor: actor}
	err := b.withBusLock(ctx, func() error {
		var err error
		if snap.settleState, err = b.loadSettleState(ctx, id, false); err != nil {
			return err
		}
		if snap.cfg, err = b.loadConfig(ctx, snap.bus.TargetBranch); err != nil {
			return err
		}
		snap.overlapsRisk = model.ScopesOverlap(snap.h.WriteScope, snap.cfg.RiskPaths) ||
			model.ScopeOverlapsAnyPath(snap.cfg.RiskPaths, snap.h.TouchedWrite)
		if err := checkSettleGuards(snap); err != nil {
			return err
		}
		if err := requireRecordedHead("KV-19", snap.stm, snap.head); err != nil {
			return err
		}
		snap.base, err = b.settleBase(ctx, snap.bus.TargetBranch, snap.stm.ID, snap.all)
		return err
	})
	if err == nil {
		snap.evidenceStale, err = b.computeEvidenceStale(ctx, snap.h, snap.all)
	}
	return snap, err
}

// settleBase returns the current target until a slice of stm has settled, then the integration
// head. The first settle therefore tests what land will publish (KV-19.1).
func (b *Bus) settleBase(ctx context.Context, targetBranch string, stm model.StimulusID, all []model.Handoff) (model.CommitHash, error) {
	for i := range all {
		if h := &all[i]; h.Stm == stm && h.Kind == model.KindImplement && h.Status == model.HandoffSettled {
			return b.git.Head(ctx, integrationRef(stm))
		}
	}
	return b.git.Head(ctx, targetRef(targetBranch))
}

func checkSettleGuards(snap settleSnapshot) error {
	stm, h := snap.stm, snap.h
	if snap.bus.Mode == model.ModeIncident {
		return errConflict("KV-07", "cannot settle while bus.mode is incident")
	}
	if snap.actor != stm.Owner {
		return errForbidden("KV-01", "only stimulus owner %q may settle %s", stm.Owner, h.ID)
	}
	if stm.Status != model.StimulusActive {
		return errConflict("KV-01", "stimulus %s is %s", stm.ID, stm.Status)
	}
	if h.Kind != model.KindImplement || h.Status != model.HandoffDelivered {
		return errConflict("KV-19", "settle requires delivered implement handoff (got %s/%s)", h.Kind, h.Status)
	}
	if h.FailedSettleHead != nil && *h.FailedSettleHead == snap.head {
		return errConflict("KV-19", "integration head %s already failed settle for %s", snap.head, h.ID)
	}
	if model.HasActiveReview(h, snap.all) {
		return errConflict("KV-18", "cannot settle %s while a review is ready or claimed", h.ID)
	}
	if !model.ReviewGateSatisfied(h, snap.all) {
		return errConflict("KV-18", "review gate unsatisfied for %s round %d", h.ID, h.Round)
	}
	return nil
}

func (b *Bus) isPeerStale(ctx context.Context, h, peer model.Handoff) (bool, error) {
	if peer.Stm != h.Stm || peer.ID == h.ID || peer.Kind != model.KindImplement || peer.Status != model.HandoffSettled {
		return false, nil
	}
	if !model.ScopeOverlapsAnyPath(h.ReadScope, peer.TouchedWrite) {
		return false, nil
	}
	if peer.DeliveredCommit == nil || b.git == nil {
		return true, nil
	}
	anc, err := b.git.IsAncestor(ctx, *peer.DeliveredCommit, h.BaseCommit)
	if err != nil {
		return false, err
	}
	return !anc, nil
}

// computeEvidenceStale flags only settled implement peers whose commit was NOT already
// contained in h.BaseCommit (KV-09).
func (b *Bus) computeEvidenceStale(ctx context.Context, h model.Handoff, all []model.Handoff) (bool, error) {
	for i := range all {
		stale, err := b.isPeerStale(ctx, h, all[i])
		if err != nil || stale {
			return stale, err
		}
	}
	return false, nil
}

// runVerificationCommands reports whether every configured check passed. An error
// means a check could not run, so callers must not record a failed head.
func (b *Bus) runVerificationCommands(ctx context.Context, cfg model.Config, overlapsRisk bool) (bool, *bool, error) {
	if b.runner == nil {
		return true, nil, nil
	}
	timeout := time.Duration(cfg.Limits.IntegrationTimeoutS) * time.Second
	passed, err := checkResult(ctx, b.runner.Run(ctx, cfg.IntegrationCmd, timeout, false))
	if err != nil {
		return false, nil, fmt.Errorf("integration_cmd: %w", err)
	}
	if !passed || !overlapsRisk || b.holds == nil {
		return passed, nil, nil
	}
	holdCmd, ok := b.holds.HoldoutCmd()
	if !ok || len(holdCmd) == 0 {
		return true, nil, nil
	}
	passed, err = checkResult(ctx, b.runner.Run(ctx, holdCmd, timeout, true))
	if err != nil {
		if ctx.Err() == nil {
			// The cause can name the hidden command.
			err = errConfig("KV-19", "holdout_cmd could not run, so no result was recorded")
		}
		return false, nil, err
	}
	return passed, &passed, nil
}

func checkResult(ctx context.Context, err error) (bool, error) {
	switch {
	case err == nil:
		return true, nil
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.Is(err, ErrCheckFailed):
		return false, nil
	default:
		return false, errConfig("KV-19", "could not run, so no result was recorded: %v", err)
	}
}

func settleParents(snap settleSnapshot) []model.CommitHash {
	var parents []model.CommitHash
	if snap.h.DeliveredCommit != nil {
		parents = append(parents, *snap.h.DeliveredCommit)
	}
	return append(parents, model.ApprovingReviewCommits(snap.h, snap.all)...)
}

// mergeAndCheck merges parents into base outside bus.lock and runs the configured checks on the result.
func (b *Bus) mergeAndCheck(ctx context.Context, base model.CommitHash, parents []model.CommitHash, cfg model.Config, risk bool) (checkedMerge, error) {
	started := b.clock.NowNs()
	res, err := b.git.MergeInWorktree(ctx, base, parents)
	if err != nil {
		return checkedMerge{}, err
	}
	merged := b.clock.NowNs()
	m := checkedMerge{commit: res.Commit, conflict: res.Conflict, setupMs: max((merged-started)/1e6, 0)}
	if res.Conflict {
		return m, nil
	}
	m.passed, m.holdout, err = b.runVerificationCommands(ctx, cfg, risk)
	m.wallMs = max((b.clock.NowNs()-merged)/1e6, 0)
	return m, err
}

func (b *Bus) settlePhase2(ctx context.Context, snap settleSnapshot, merge checkedMerge) (settleState, error) {
	var cur settleState
	err := b.withBusLock(ctx, func() error {
		var err error
		if cur, err = b.loadSettleState(ctx, snap.h.ID, true); err != nil {
			return err
		}
		if err := recheckSettleCommit(cur, snap); err != nil {
			return err
		}
		if merge.passed {
			if err := b.advanceIntegration(ctx, &cur, merge.commit); err != nil {
				return err
			}
		} else {
			cur.h.FailedSettleHead = &snap.head
		}
		return b.commitSettle(&cur, snap, merge)
	})
	return cur, err
}

func recheckSettleCommit(cur settleState, snap settleSnapshot) error {
	h := cur.h
	if cur.bus.Mode == model.ModeIncident {
		return errConflict("KV-19", "bus entered incident mode during settle")
	}
	if cur.stm.Status != model.StimulusActive {
		return errConflict("KV-19", "stimulus %s is no longer active", cur.stm.ID)
	}
	if h.Status != model.HandoffDelivered {
		return errConflict("KV-19", "handoff %s is no longer delivered", h.ID)
	}
	if h.ClaimEpoch != snap.h.ClaimEpoch {
		return errConflict("KV-19", "handoff %s claim_epoch changed (%d -> %d)", h.ID, snap.h.ClaimEpoch, h.ClaimEpoch)
	}
	if h.ChildBudget != snap.h.ChildBudget {
		return errConflict("KV-19", "handoff %s child_budget changed (%d -> %d)", h.ID, snap.h.ChildBudget, h.ChildBudget)
	}
	if model.HasActiveReview(h, cur.all) {
		return errConflict("KV-19", "review became active for %s during settle", h.ID)
	}
	if cur.head != snap.head {
		return errConflict("KV-19", "integration head moved during settle (%s -> %s)", snap.head, cur.head)
	}
	return nil
}

// advanceIntegration moves the integration branch to the tested merge. pending_head is saved
// first, so recovery can finish or drop the settle after a crash.
func (b *Bus) advanceIntegration(ctx context.Context, cur *settleState, merged model.CommitHash) error {
	ref, hid := integrationRef(cur.stm.ID), cur.h.ID
	cur.stm.PendingHead = &model.PendingHead{Ref: ref, Commit: merged, HandoffID: &hid}
	if err := b.store.saveStimulus(cur.stm); err != nil {
		return err
	}
	if err := b.git.UpdateRef(ctx, ref, merged); err != nil {
		return err
	}
	cur.stm.TestedCommit = merged
	cur.stm.PendingHead = nil
	cur.h.Status = model.HandoffSettled
	return nil
}

func (b *Bus) commitSettle(cur *settleState, snap settleSnapshot, merge checkedMerge) error {
	replaceInSlice(cur.all, cur.h)
	wip, famWIP := computeWIP(cur.stm.ID, cur.all)
	ev := b.newEvent(&cur.bus, &cur.h, model.Event{
		Verb: model.VerbSettle, Actor: model.FamilyActor(snap.actor), Stm: &cur.stm.ID, FromStatus: evStatus(model.HandoffDelivered), ToStatus: evStatus(cur.h.Status), StmWIP: &wip, FamilyWIP: famWIP,
	})
	populateDeliveryEvent(&ev, &cur.h)
	merge.recordIn(&ev)
	ev.EvidenceStale = new(snap.evidenceStale)
	ev.SettleBase = snap.base
	ev.FirstPass = new(merge.passed && cur.h.Round == 1)
	txn := newTxn()
	if err := txn.putHandoff(cur.h); err != nil {
		return err
	}
	if merge.passed {
		if err := txn.putStimulus(cur.stm); err != nil {
			return err
		}
	}
	if err := txn.putBus(cur.bus); err != nil {
		return err
	}
	txn.setEvent(ev)
	return b.store.commitTxn(txn)
}

// landState is what a land reads under bus.lock, once before the merge and again before it commits.
type landState struct {
	bus    model.Bus
	stm    model.Stimulus
	all    []model.Handoff
	target model.CommitHash // head of the target branch
}

type landSnapshot struct {
	landState
	cfg          model.Config
	actor        model.FamilyID
	intHead      model.CommitHash
	updateTarget func() error
}

// Land executes two-phase KV-19.2 land(stm):
//  1. Acquire merge.lock FIRST (bounded wait §13.5, exit 75 on timeout, NO pre-lock guard check).
//  2. Under bus.lock, verify §4.2 guards and snapshot I and T (release & refuse on failure).
//  3. Release bus.lock; fast-path if T ancestor of I, else sync-merge T into I and run tests.
//  4. Re-acquire bus.lock, re-check mode, status, active handoffs & target head == T, commit single ref.
func (b *Bus) Land(ctx context.Context, stmID model.StimulusID, actor model.FamilyID) (model.Stimulus, error) {
	stm, _, err := b.LandWithFailedHead(ctx, stmID, actor)
	return stm, err
}

// LandWithFailedHead also returns the merge that failed verification on this
// attempt. At the slice limit the stimulus escalates without recording that head.
func (b *Bus) LandWithFailedHead(ctx context.Context, stmID model.StimulusID, actor model.FamilyID) (model.Stimulus, model.CommitHash, error) {
	var out model.Stimulus
	var failedHead model.CommitHash
	err := b.withMergeLock(ctx, func() error {
		snap, err := b.landPhase1(ctx, stmID, actor)
		if err != nil {
			return err
		}
		merge, err := b.landMerge(ctx, snap)
		if err != nil {
			// A transient git error releases both locks without escalating stimulus.
			return err
		}
		if merge.passed {
			snap.updateTarget, err = b.prepareTarget(ctx, targetRef(snap.bus.TargetBranch), snap.target, merge.commit)
			if err != nil {
				return err
			}
		}
		if out, err = b.landPhase2(ctx, snap, merge); err != nil {
			return err
		}
		if !merge.passed {
			failedHead = merge.commit // empty after a conflict
		}
		return nil
	})
	return out, failedHead, err
}

func (b *Bus) loadLandState(ctx context.Context, id model.StimulusID, includeDLQ bool) (landState, error) {
	var cur landState
	var err error
	if cur.bus, err = b.store.loadBus(); err != nil {
		return cur, err
	}
	if cur.stm, err = b.store.loadStimulus(id); err != nil {
		return cur, err
	}
	if cur.all, err = b.store.listHandoffs(includeDLQ); err != nil {
		return cur, err
	}
	cur.target, err = b.git.Head(ctx, targetRef(cur.bus.TargetBranch))
	return cur, err
}

func (b *Bus) landPhase1(ctx context.Context, stmID model.StimulusID, actor model.FamilyID) (landSnapshot, error) {
	snap := landSnapshot{actor: actor}
	err := b.withBusLock(ctx, func() error {
		var err error
		if snap.landState, err = b.loadLandState(ctx, stmID, true); err != nil {
			return err
		}
		if snap.cfg, err = b.loadConfig(ctx, snap.bus.TargetBranch); err != nil {
			return err
		}
		if snap.intHead, err = b.git.Head(ctx, integrationRef(stmID)); err != nil {
			return err
		}
		return checkLandGuards(snap)
	})
	return snap, err
}

func checkLandGuards(snap landSnapshot) error {
	stm := snap.stm
	if snap.bus.Mode == model.ModeIncident {
		return errConflict("KV-07", "cannot land while bus.mode is incident")
	}
	if snap.actor != stm.Owner {
		return errForbidden("KV-01", "only stimulus owner %q may land %s", stm.Owner, stm.ID)
	}
	if stm.Status != model.StimulusActive {
		return errConflict("KV-01", "stimulus %s is %s", stm.ID, stm.Status)
	}
	if err := checkLandHandoffs(stm.ID, snap.all); err != nil {
		return err
	}
	if stm.TestedCommit != snap.intHead {
		return errConflict("KV-19", "tested_commit %s != integration head %s", stm.TestedCommit, snap.intHead)
	}
	if stm.FailedLandCommit != nil && *stm.FailedLandCommit == snap.intHead {
		return errConflict("KV-19", "integration head %s already failed land", snap.intHead)
	}
	return nil
}

func checkLandHandoffs(stmID model.StimulusID, all []model.Handoff) error {
	hasSettledImpl := false
	for i := range all {
		h := &all[i]
		if h.Stm != stmID {
			continue
		}
		if h.Status.IsActive() {
			return errConflict("KV-19", "cannot land %s while handoff %s is %s", stmID, h.ID, h.Status)
		}
		if h.Kind == model.KindImplement && h.Status == model.HandoffSettled {
			hasSettledImpl = true
		}
	}
	if !hasSettledImpl {
		return errConflict("KV-19", "cannot land %s without >= 1 settled implement handoff", stmID)
	}
	return nil
}

func stimulusOverlapsRisk(stmID model.StimulusID, riskPaths []model.ScopeEntry, all []model.Handoff) bool {
	for i := range all {
		h := &all[i]
		if h.Stm != stmID {
			continue
		}
		if model.ScopesOverlap(h.WriteScope, riskPaths) || model.ScopeOverlapsAnyPath(riskPaths, h.TouchedWrite) {
			return true
		}
	}
	return false
}

func (b *Bus) landMerge(ctx context.Context, snap landSnapshot) (checkedMerge, error) {
	anc, err := b.git.IsAncestor(ctx, snap.target, snap.intHead)
	if err != nil {
		return checkedMerge{}, err
	}
	if anc {
		// The target is already in the tested integration head, so nothing is merged or tested again (KV-19.2).
		return checkedMerge{commit: snap.intHead, passed: true}, nil
	}
	return b.mergeAndCheck(ctx, snap.intHead, []model.CommitHash{snap.target}, snap.cfg,
		stimulusOverlapsRisk(snap.stm.ID, snap.cfg.RiskPaths, snap.all))
}

func (b *Bus) landPhase2(ctx context.Context, snap landSnapshot, merge checkedMerge) (model.Stimulus, error) {
	var out model.Stimulus
	err := b.withBusLock(ctx, func() error {
		cur, err := b.loadLandState(ctx, snap.stm.ID, false)
		if err != nil {
			return err
		}
		if err := recheckLandCommit(cur, snap); err != nil {
			return err
		}
		if err := b.applyLand(ctx, &cur, snap, merge); err != nil {
			return err
		}
		out = cur.stm
		return nil
	})
	return out, err
}

func recheckLandCommit(cur landState, snap landSnapshot) error {
	if cur.bus.Mode == model.ModeIncident {
		return errConflict("KV-19", "bus entered incident mode during land")
	}
	if cur.stm.Status != model.StimulusActive {
		return errConflict("KV-19", "stimulus %s is no longer active", cur.stm.ID)
	}
	for i := range cur.all {
		if cur.all[i].Stm == cur.stm.ID && cur.all[i].Status.IsActive() {
			return errConflict("KV-19", "handoff %s became active during land", cur.all[i].ID)
		}
	}
	if cur.target != snap.target {
		return errConflict("KV-19", "target_branch moved during land (%s -> %s)", snap.target, cur.target)
	}
	return nil
}

func (b *Bus) applyLand(ctx context.Context, cur *landState, snap landSnapshot, merge checkedMerge) error {
	var err error
	switch {
	case merge.passed:
		err = b.advanceTarget(cur, snap, merge.commit)
	case merge.conflict || cur.stm.SliceCount >= snap.cfg.Limits.MaxSlicesPerStimulus:
		// No slice is left to fix it. The event keeps verb "land" with to_status "escalated".
		return b.cascadeEscalateWithVerb(&cur.bus, &cur.stm, nil, model.VerbLand, model.FamilyActor(snap.actor), cur.all)
	default:
		err = b.recordFailedLand(ctx, &cur.stm, merge.commit)
	}
	if err != nil {
		return err
	}
	wip, famWIP := computeWIP(cur.stm.ID, cur.all)
	ev := b.newEvent(&cur.bus, nil, model.Event{
		Verb: model.VerbLand, Actor: model.FamilyActor(snap.actor), Stm: &cur.stm.ID, FromStatus: evStatus(model.StimulusActive), ToStatus: evStatus(cur.stm.Status), StmWIP: &wip, FamilyWIP: famWIP,
	})
	merge.recordIn(&ev)
	ev.BranchAgeS = new(int64(0))
	ev.Evidence = &model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}
	txn := newTxn()
	if err := txn.putStimulus(cur.stm); err != nil {
		return err
	}
	if err := txn.putBus(cur.bus); err != nil {
		return err
	}
	txn.setEvent(ev)
	return b.store.commitTxn(txn)
}

// advanceTarget moves only the target branch. The integration branch and tested_commit stay (KV-19.2).
func (b *Bus) advanceTarget(cur *landState, snap landSnapshot, merged model.CommitHash) error {
	ref := targetRef(cur.bus.TargetBranch)
	if ref != targetRef(snap.bus.TargetBranch) {
		return errConflict("KV-19", "target branch changed")
	}
	cur.stm.PendingHead = &model.PendingHead{Ref: ref, Commit: merged}
	if err := b.store.saveStimulus(cur.stm); err != nil {
		return err
	}
	if err := snap.updateTarget(); err != nil {
		var refused *RefUpdateRefusedError
		if errors.As(err, &refused) {
			return b.clearPendingRefusal(&cur.stm, refused)
		}
		return err
	}
	cur.stm.PendingHead = nil
	cur.stm.Status = model.StimulusSettled
	return nil
}

func (b *Bus) requireRefNotCheckedOut(ctx context.Context, ref string) error {
	holders, err := b.git.WorktreesWithRef(ctx, ref)
	if err != nil || len(holders) > 0 {
		return refCheckoutConflict(ref, holders, err)
	}
	return nil
}

func (b *Bus) clearPendingRefusal(stm *model.Stimulus, refused *RefUpdateRefusedError) error {
	stm.PendingHead = nil
	if saveErr := b.store.saveStimulus(*stm); saveErr != nil {
		return fmt.Errorf("clear pending_head after %w: %w", refused, saveErr)
	}
	return refCheckoutConflict(refused.Ref, refused.Holders, refused.Err)
}

func refCheckoutConflict(ref string, holders []string, err error) error {
	if err != nil {
		return errConflict("KV-19", "refusing to advance %s: failed to inspect git worktrees: %v; run `git worktree list --porcelain` and retry `kvasir land`", ref, err)
	}
	return errConflict(
		"KV-19",
		"refusing to advance %s because it is checked out in worktree(s): %s; switch or detach that checkout (e.g. `git -C %q checkout --detach` or switch to a working branch) and retry `kvasir land`",
		ref, strings.Join(holders, ", "), holders[0],
	)
}

// recordFailedLand keeps the failing merge on the integration branch for the next slice to fix.
func (b *Bus) recordFailedLand(ctx context.Context, stm *model.Stimulus, merged model.CommitHash) error {
	ref := integrationRef(stm.ID)
	stm.PendingHead = &model.PendingHead{Ref: ref, Commit: merged}
	if err := b.store.saveStimulus(*stm); err != nil {
		return err
	}
	if err := b.git.UpdateRef(ctx, ref, merged); err != nil {
		return err
	}
	stm.PendingHead = nil
	stm.FailedLandCommit = &merged
	return nil
}

// ValidateFamilyRegistered reports whether actor is registered in kvasir.toml.
func ValidateFamilyRegistered(cfg model.Config, actor model.FamilyID) bool {
	_, ok := cfg.Families[actor]
	return ok
}

func (b *Bus) prepareTarget(ctx context.Context, ref string, expected, next model.CommitHash) (func() error, error) {
	if err := b.requireRefNotCheckedOut(ctx, ref); err != nil {
		return nil, err
	}
	update, err := b.git.PrepareCASUpdateRef(ctx, ref, expected, next)
	var refused *RefUpdateRefusedError
	if errors.As(err, &refused) {
		return nil, refCheckoutConflict(refused.Ref, refused.Holders, refused.Err)
	}
	return update, err
}

// Keep review refs reachable until their parent settles, including across rework.
func settledFamily(parent model.Handoff, all []model.Handoff) []model.Handoff {
	group := []model.Handoff{parent}
	for i := range all {
		h := &all[i]
		if h.Stm == parent.Stm && h.ParentID != nil && *h.ParentID == parent.ID && (h.Status == model.HandoffSettled || h.Status == model.HandoffDLQ) {
			group = append(group, *h)
		}
	}
	return group
}

// Cleanup is best effort after publication and outside bus.lock (KV-03).
func (b *Bus) pruneEpochs(ctx context.Context, h model.Handoff, integrated model.CommitHash) {
	for epoch := h.ClaimEpoch; epoch > 0; epoch-- {
		branch := worktreeBranch(h.Stm, h.ID, epoch)
		if err := b.git.RemoveWorktree(ctx, branch); err == nil && integrated != "" {
			b.pruneIntegratedRef(ctx, targetRef(branch), integrated)
		}
	}
}

// A rejected review can be the sole ref to a reproducer. Preserve any
// unmerged tip, including when ancestry cannot be established.
func (b *Bus) pruneIntegratedRef(ctx context.Context, ref string, integrated model.CommitHash) {
	tip, err := b.git.Head(ctx, ref)
	if err != nil {
		return
	}
	if ok, err := b.git.IsAncestor(ctx, tip, integrated); err == nil && ok {
		_ = b.git.DeleteRef(ctx, ref, tip)
	}
}
