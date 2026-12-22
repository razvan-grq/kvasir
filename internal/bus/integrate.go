package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

type settleSnapshot struct {
	state         model.Bus
	cfg           model.Config
	stm           model.Stimulus
	h             model.Handoff
	e0            model.ClaimEpoch
	b0            int
	h0            model.CommitHash
	reviewCommits []model.CommitHash
	overlapsRisk  bool
	evidenceStale bool
}

// Settle executes two-phase KV-19.1 settle(h):
//  1. Acquire merge.lock FIRST (bounded wait §13.5, exit 75 on timeout, NO pre-lock guard check).
//  2. Under bus.lock, verify KV-18 & §4.1 guards and snapshot E_0, B_0, H_0 (release & refuse on mismatch).
//  3. Release bus.lock; merge & run integration_cmd (+ holdout_cmd if risk_paths) under merge.lock.
//  4. Re-acquire bus.lock, re-check E_0, B_0, H_0, mode, status & active reviews, persist pending_head, commit.
func (b *Bus) Settle(ctx context.Context, id model.HandoffID, actor model.FamilyID) (model.Handoff, error) {
	var out model.Handoff
	err := b.withMergeLock(ctx, func() error {
		snap, err := b.settlePhase1(ctx, id, actor)
		if err != nil {
			return err
		}
		merged, passed, holdoutPassed, timings, err := b.runSettleMergeAndTests(ctx, snap)
		if err != nil {
			// A transient git error releases both locks without setting failed_settle_head.
			return err
		}
		settled, err := b.settlePhase2(ctx, snap, actor, merged, passed, holdoutPassed, timings, &out)
		if err == nil {
			for i := range settled {
				b.pruneEpochs(ctx, settled[i], merged)
			}
		}
		return err
	})
	return out, err
}

type runTimings struct {
	setupMs int64
	wallMs  int64
}

func (b *Bus) settlePhase1(ctx context.Context, id model.HandoffID, actor model.FamilyID) (settleSnapshot, error) {
	var snap settleSnapshot
	var all []model.Handoff
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return err
		}
		h, err := b.store.loadHandoff(id)
		if err != nil {
			return err
		}
		stm, err := b.store.loadStimulus(h.Stm)
		if err != nil {
			return err
		}
		all, err = b.store.listHandoffs(false)
		if err != nil {
			return err
		}
		h0, err := b.git.Head(ctx, integrationRef(stm.ID))
		if err != nil {
			return err
		}
		if err := checkSettleGuards(state, stm, h, h0, actor, all); err != nil {
			return err
		}
		snap = buildSettleSnapshot(state, cfg, stm, h, h0, all)
		return nil
	})
	if err == nil {
		snap.evidenceStale, err = b.computeEvidenceStale(ctx, snap.h, all)
	}
	return snap, err
}

func checkSettleGuards(
	state model.Bus,
	stm model.Stimulus,
	h model.Handoff,
	h0 model.CommitHash,
	actor model.FamilyID,
	all []model.Handoff,
) error {
	if state.Mode == model.ModeIncident {
		return errConflict("KV-07", "cannot settle while bus.mode is incident")
	}
	if actor != stm.Owner {
		return errForbidden("KV-01", "only stimulus owner %q may settle %s", stm.Owner, h.ID)
	}
	if stm.Status != model.StimulusActive {
		return errConflict("KV-01", "stimulus %s is %s", stm.ID, stm.Status)
	}
	if h.Kind != model.KindImplement || h.Status != model.HandoffDelivered {
		return errConflict("KV-19", "settle requires delivered implement handoff (got %s/%s)", h.Kind, h.Status)
	}
	if h.FailedSettleHead != nil && *h.FailedSettleHead == h0 {
		return errConflict("KV-19", "integration head %s already failed settle for %s", h0, h.ID)
	}
	if model.HasActiveReview(h, all) {
		return errConflict("KV-18", "cannot settle %s while a review is ready or claimed", h.ID)
	}
	if !model.ReviewGateSatisfied(h, all) {
		return errConflict("KV-18", "review gate unsatisfied for %s round %d", h.ID, h.Round)
	}
	return nil
}

func buildSettleSnapshot(
	state model.Bus,
	cfg model.Config,
	stm model.Stimulus,
	h model.Handoff,
	h0 model.CommitHash,
	all []model.Handoff,
) settleSnapshot {
	overlapsRisk := model.ScopesOverlap(h.WriteScope, cfg.RiskPaths) ||
		model.ScopeOverlapsAnyPath(cfg.RiskPaths, h.TouchedWrite)
	return settleSnapshot{
		state:         state,
		cfg:           cfg,
		stm:           stm,
		h:             h,
		e0:            h.ClaimEpoch,
		b0:            h.ChildBudget,
		h0:            h0,
		reviewCommits: model.ApprovingReviewCommits(h, all),
		overlapsRisk:  overlapsRisk,
	}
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

func (b *Bus) runSettleMergeAndTests(ctx context.Context, snap settleSnapshot) (model.CommitHash, bool, *bool, runTimings, error) {
	t0 := b.clock.NowNs()
	others := make([]model.CommitHash, 0, 1+len(snap.reviewCommits))
	if snap.h.DeliveredCommit != nil {
		others = append(others, *snap.h.DeliveredCommit)
	}
	others = append(others, snap.reviewCommits...)
	res, err := b.git.MergeInWorktree(ctx, snap.h0, others)
	if err != nil {
		return "", false, nil, runTimings{}, err
	}
	tMerge := b.clock.NowNs()
	if res.Conflict {
		return "", false, nil, runTimings{setupMs: max((tMerge-t0)/1e6, 0)}, nil
	}
	passed, hp, err := b.runVerificationCommands(ctx, snap.cfg, snap.overlapsRisk)
	if err != nil {
		return "", false, nil, runTimings{}, err
	}
	tEnd := b.clock.NowNs()
	return res.Commit, passed, hp, runTimings{
		setupMs: max((tMerge-t0)/1e6, 0),
		wallMs:  max((tEnd-tMerge)/1e6, 0),
	}, nil
}

func (b *Bus) settlePhase2(
	ctx context.Context,
	snap settleSnapshot,
	actor model.FamilyID,
	merged model.CommitHash,
	passed bool,
	holdoutPassed *bool,
	timings runTimings,
	out *model.Handoff,
) ([]model.Handoff, error) {
	var settled []model.Handoff
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		stm, err := b.store.loadStimulus(snap.stm.ID)
		if err != nil {
			return err
		}
		h, err := b.store.loadHandoff(snap.h.ID)
		if err != nil {
			return err
		}
		all, err := b.store.listHandoffs(true)
		if err != nil {
			return err
		}
		curHead, err := b.git.Head(ctx, integrationRef(stm.ID))
		if err != nil {
			return err
		}
		if err := recheckSettleCommit(state, stm, h, curHead, snap, all); err != nil {
			return err
		}
		if !passed {
			return b.commitRedSettle(&state, &stm, &h, snap, actor, holdoutPassed, timings, all, out)
		}
		settled = settledFamily(h, all)
		return b.commitGreenSettle(ctx, &state, &stm, &h, snap, actor, merged, holdoutPassed, timings, all, out)
	})
	return settled, err
}

func recheckSettleCommit(
	state model.Bus,
	stm model.Stimulus,
	h model.Handoff,
	curHead model.CommitHash,
	snap settleSnapshot,
	all []model.Handoff,
) error {
	if state.Mode == model.ModeIncident {
		return errConflict("KV-19", "bus entered incident mode during settle")
	}
	if stm.Status != model.StimulusActive {
		return errConflict("KV-19", "stimulus %s is no longer active", stm.ID)
	}
	if h.Status != model.HandoffDelivered {
		return errConflict("KV-19", "handoff %s is no longer delivered", h.ID)
	}
	if h.ClaimEpoch != snap.e0 {
		return errConflict("KV-19", "handoff %s claim_epoch changed (%d -> %d)", h.ID, snap.e0, h.ClaimEpoch)
	}
	if h.ChildBudget != snap.b0 {
		return errConflict("KV-19", "handoff %s child_budget changed (%d -> %d)", h.ID, snap.b0, h.ChildBudget)
	}
	if model.HasActiveReview(h, all) {
		return errConflict("KV-19", "review became active for %s during settle", h.ID)
	}
	if curHead != snap.h0 {
		return errConflict("KV-19", "integration head moved during settle (%s -> %s)", snap.h0, curHead)
	}
	return nil
}

func (b *Bus) commitRedSettle(
	state *model.Bus,
	stm *model.Stimulus,
	h *model.Handoff,
	snap settleSnapshot,
	actor model.FamilyID,
	holdoutPassed *bool,
	timings runTimings,
	all []model.Handoff,
	out *model.Handoff,
) error {
	h0 := snap.h0
	h.FailedSettleHead = &h0
	wip, famWIP := computeWIP(stm.ID, all)
	ev := b.baseEvent(state, model.VerbSettle, model.FamilyActor(actor), &stm.ID, h, evStatus(string(model.HandoffDelivered)), evStatus(string(model.HandoffDelivered)), intPtr(wip), famWIP)
	populateDeliveryEvent(&ev, h)
	ev.EvidenceStale = boolPtr(snap.evidenceStale)
	ev.IntegrationPassed = boolPtr(false)
	ev.HoldoutPassed = holdoutPassed
	ev.FirstPass = boolPtr(false)
	ev.SetupMs = int64Ptr(timings.setupMs)
	ev.WallMs = int64Ptr(timings.wallMs)
	txn := newTxn()
	if err := txn.putHandoff(*h); err != nil {
		return err
	}
	if err := txn.putBus(*state); err != nil {
		return err
	}
	txn.setEvent(ev)
	if err := b.store.commitTxn(txn); err != nil {
		return err
	}
	*out = *h
	return nil
}

func (b *Bus) commitGreenSettle(
	ctx context.Context,
	state *model.Bus,
	stm *model.Stimulus,
	h *model.Handoff,
	snap settleSnapshot,
	actor model.FamilyID,
	merged model.CommitHash,
	holdoutPassed *bool,
	timings runTimings,
	all []model.Handoff,
	out *model.Handoff,
) error {
	ref := integrationRef(stm.ID)
	hid := h.ID
	stm.PendingHead = &model.PendingHead{Ref: ref, Commit: merged, HandoffID: &hid}
	if err := b.store.saveStimulus(*stm); err != nil {
		return err
	}
	if err := b.git.UpdateRef(ctx, ref, merged); err != nil {
		return err
	}
	stm.TestedCommit = merged
	stm.PendingHead = nil
	h.Status = model.HandoffSettled

	replaceInSlice(all, *h)
	wip, famWIP := computeWIP(stm.ID, all)
	ev := b.baseEvent(state, model.VerbSettle, model.FamilyActor(actor), &stm.ID, h, evStatus(string(model.HandoffDelivered)), evStatus(string(model.HandoffSettled)), intPtr(wip), famWIP)
	populateDeliveryEvent(&ev, h)
	ev.EvidenceStale = boolPtr(snap.evidenceStale)
	ev.IntegrationPassed = boolPtr(true)
	ev.HoldoutPassed = holdoutPassed
	ev.FirstPass = boolPtr(h.Round == 1)
	ev.SetupMs = int64Ptr(timings.setupMs)
	ev.WallMs = int64Ptr(timings.wallMs)
	txn := newTxn()
	if err := txn.putHandoff(*h); err != nil {
		return err
	}
	if err := txn.putStimulus(*stm); err != nil {
		return err
	}
	if err := txn.putBus(*state); err != nil {
		return err
	}
	txn.setEvent(ev)
	if err := b.store.commitTxn(txn); err != nil {
		return err
	}
	*out = *h
	return nil
}

type landSnapshot struct {
	updateTarget func() error
	state        model.Bus
	cfg          model.Config
	stm          model.Stimulus
	intHead      model.CommitHash
	targetHead   model.CommitHash
	overlapsRisk bool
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
		merged, outcome, holdoutPassed, timings, err := b.runLandMergeAndTests(ctx, snap)
		if err != nil {
			// A transient git error releases both locks without escalating stimulus.
			return err
		}
		if outcome == landGreen {
			snap.updateTarget, err = b.prepareTarget(ctx, targetRef(snap.state.TargetBranch), snap.targetHead, merged)
			if err != nil {
				return err
			}
		}
		err = b.landPhase2(ctx, snap, actor, merged, outcome, holdoutPassed, timings, &out)
		if err == nil && outcome == landRed {
			failedHead = merged
		}
		return err
	})
	return out, failedHead, err
}

func (b *Bus) landPhase1(ctx context.Context, stmID model.StimulusID, actor model.FamilyID) (landSnapshot, error) {
	var snap landSnapshot
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return err
		}
		stm, err := b.store.loadStimulus(stmID)
		if err != nil {
			return err
		}
		all, err := b.store.listHandoffs(true)
		if err != nil {
			return err
		}
		intHead, err := b.git.Head(ctx, integrationRef(stm.ID))
		if err != nil {
			return err
		}
		tgtHead, err := b.git.Head(ctx, targetRef(state.TargetBranch))
		if err != nil {
			return err
		}
		if err := checkLandGuards(state, stm, intHead, actor, all); err != nil {
			return err
		}
		snap = landSnapshot{
			state:        state,
			cfg:          cfg,
			stm:          stm,
			intHead:      intHead,
			targetHead:   tgtHead,
			overlapsRisk: stimulusOverlapsRisk(stm.ID, cfg.RiskPaths, all),
		}
		return nil
	})
	return snap, err
}

func checkLandGuards(
	state model.Bus,
	stm model.Stimulus,
	intHead model.CommitHash,
	actor model.FamilyID,
	all []model.Handoff,
) error {
	if state.Mode == model.ModeIncident {
		return errConflict("KV-07", "cannot land while bus.mode is incident")
	}
	if actor != stm.Owner {
		return errForbidden("KV-01", "only stimulus owner %q may land %s", stm.Owner, stm.ID)
	}
	if stm.Status != model.StimulusActive {
		return errConflict("KV-01", "stimulus %s is %s", stm.ID, stm.Status)
	}
	if err := checkLandHandoffs(stm.ID, all); err != nil {
		return err
	}
	if stm.TestedCommit != intHead {
		return errConflict("KV-19", "tested_commit %s != integration head %s", stm.TestedCommit, intHead)
	}
	if stm.FailedLandCommit != nil && *stm.FailedLandCommit == intHead {
		return errConflict("KV-19", "integration head %s already failed land", intHead)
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

type landOutcome int

const (
	landGreen landOutcome = iota
	landRed
	landConflict
)

func (b *Bus) runLandMergeAndTests(ctx context.Context, snap landSnapshot) (model.CommitHash, landOutcome, *bool, runTimings, error) {
	t0 := b.clock.NowNs()
	anc, err := b.git.IsAncestor(ctx, snap.targetHead, snap.intHead)
	if err != nil {
		return "", landConflict, nil, runTimings{}, err
	}
	if anc {
		// Fast-path: T is an ancestor of I; no sync merge or re-test needed (KV-19.2).
		return snap.intHead, landGreen, nil, runTimings{}, nil
	}
	res, err := b.git.MergeInWorktree(ctx, snap.intHead, []model.CommitHash{snap.targetHead})
	if err != nil {
		return "", landConflict, nil, runTimings{}, err
	}
	tMerge := b.clock.NowNs()
	if res.Conflict {
		return "", landConflict, nil, runTimings{setupMs: max((tMerge-t0)/1e6, 0)}, nil
	}
	passed, hp, err := b.runVerificationCommands(ctx, snap.cfg, snap.overlapsRisk)
	if err != nil {
		return "", landConflict, nil, runTimings{}, err
	}
	tEnd := b.clock.NowNs()
	timings := runTimings{setupMs: max((tMerge-t0)/1e6, 0), wallMs: max((tEnd-tMerge)/1e6, 0)}
	if !passed {
		return res.Commit, landRed, hp, timings, nil
	}
	return res.Commit, landGreen, hp, timings, nil
}

func (b *Bus) landPhase2(
	ctx context.Context,
	snap landSnapshot,
	actor model.FamilyID,
	merged model.CommitHash,
	outcome landOutcome,
	holdoutPassed *bool,
	timings runTimings,
	out *model.Stimulus,
) error {
	return b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		stm, err := b.store.loadStimulus(snap.stm.ID)
		if err != nil {
			return err
		}
		all, err := b.store.listHandoffs(false)
		if err != nil {
			return err
		}
		curTarget, err := b.git.Head(ctx, targetRef(state.TargetBranch))
		if err != nil {
			return err
		}
		if err := recheckLandCommit(state, stm, curTarget, snap, all); err != nil {
			return err
		}
		return b.applyLandOutcome(ctx, &state, &stm, snap, actor, merged, outcome, holdoutPassed, timings, all, out)
	})
}

func recheckLandCommit(
	state model.Bus,
	stm model.Stimulus,
	curTarget model.CommitHash,
	snap landSnapshot,
	all []model.Handoff,
) error {
	if state.Mode == model.ModeIncident {
		return errConflict("KV-19", "bus entered incident mode during land")
	}
	if stm.Status != model.StimulusActive {
		return errConflict("KV-19", "stimulus %s is no longer active", stm.ID)
	}
	for i := range all {
		if all[i].Stm == stm.ID && all[i].Status.IsActive() {
			return errConflict("KV-19", "handoff %s became active during land", all[i].ID)
		}
	}
	if curTarget != snap.targetHead {
		return errConflict("KV-19", "target_branch moved during land (%s -> %s)", snap.targetHead, curTarget)
	}
	return nil
}

func (b *Bus) applyLandOutcome(
	ctx context.Context,
	state *model.Bus,
	stm *model.Stimulus,
	snap landSnapshot,
	actor model.FamilyID,
	merged model.CommitHash,
	outcome landOutcome,
	holdoutPassed *bool,
	timings runTimings,
	all []model.Handoff,
	out *model.Stimulus,
) error {
	if outcome == landConflict {
		// A merge conflict emits verb "land" with to_status "escalated" (not a fake owner escalate).
		if err := b.cascadeEscalateWithVerb(state, stm, nil, model.VerbLand, model.FamilyActor(actor), all); err != nil {
			return err
		}
		*out = *stm
		return nil
	}
	if outcome == landGreen {
		return b.commitGreenLand(state, stm, snap, actor, merged, holdoutPassed, timings, all, out)
	}
	// Red sync land: escalate if slice_count >= max_slices_per_stimulus, else advance integration & set failed_land_commit.
	if stm.SliceCount >= snap.cfg.Limits.MaxSlicesPerStimulus {
		if err := b.cascadeEscalateWithVerb(state, stm, nil, model.VerbLand, model.FamilyActor(actor), all); err != nil {
			return err
		}
		*out = *stm
		return nil
	}
	return b.commitRedLand(ctx, state, stm, actor, merged, holdoutPassed, timings, all, out)
}

func (b *Bus) commitGreenLand(
	state *model.Bus,
	stm *model.Stimulus,
	snap landSnapshot,
	actor model.FamilyID,
	merged model.CommitHash,
	holdoutPassed *bool,
	timings runTimings,
	all []model.Handoff,
	out *model.Stimulus,
) error {
	ref := targetRef(state.TargetBranch)
	if ref != targetRef(snap.state.TargetBranch) {
		return errConflict("KV-19", "target branch changed")
	}
	stm.PendingHead = &model.PendingHead{Ref: ref, Commit: merged, HandoffID: nil}
	if err := b.store.saveStimulus(*stm); err != nil {
		return err
	}
	// B-4: single ref update (target_branch only); integration & tested_commit stay at I.
	if err := snap.updateTarget(); err != nil {
		var refused *RefUpdateRefusedError
		if errors.As(err, &refused) {
			return b.clearPendingRefusal(stm, refused)
		}
		return err
	}
	stm.PendingHead = nil
	stm.Status = model.StimulusSettled
	wip, famWIP := computeWIP(stm.ID, all)
	ev := b.baseEvent(state, model.VerbLand, model.FamilyActor(actor), &stm.ID, nil, evStatus(string(model.StimulusActive)), evStatus(string(model.StimulusSettled)), intPtr(wip), famWIP)
	ev.IntegrationPassed = boolPtr(true)
	ev.HoldoutPassed = holdoutPassed
	ev.SetupMs = int64Ptr(timings.setupMs)
	ev.WallMs = int64Ptr(timings.wallMs)
	ev.BranchAgeS = int64Ptr(0)
	ev.Evidence = &model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}
	txn := newTxn()
	if err := txn.putStimulus(*stm); err != nil {
		return err
	}
	if err := txn.putBus(*state); err != nil {
		return err
	}
	txn.setEvent(ev)
	if err := b.store.commitTxn(txn); err != nil {
		return err
	}
	*out = *stm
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

func (b *Bus) commitRedLand(
	ctx context.Context,
	state *model.Bus,
	stm *model.Stimulus,
	actor model.FamilyID,
	merged model.CommitHash,
	holdoutPassed *bool,
	timings runTimings,
	all []model.Handoff,
	out *model.Stimulus,
) error {
	ref := integrationRef(stm.ID)
	stm.PendingHead = &model.PendingHead{Ref: ref, Commit: merged, HandoffID: nil}
	if err := b.store.saveStimulus(*stm); err != nil {
		return err
	}
	if err := b.git.UpdateRef(ctx, ref, merged); err != nil {
		return err
	}
	stm.PendingHead = nil
	c := merged
	stm.FailedLandCommit = &c
	wip, famWIP := computeWIP(stm.ID, all)
	ev := b.baseEvent(state, model.VerbLand, model.FamilyActor(actor), &stm.ID, nil, evStatus(string(model.StimulusActive)), evStatus(string(model.StimulusActive)), intPtr(wip), famWIP)
	ev.IntegrationPassed = boolPtr(false)
	ev.HoldoutPassed = holdoutPassed
	ev.SetupMs = int64Ptr(timings.setupMs)
	ev.WallMs = int64Ptr(timings.wallMs)
	ev.BranchAgeS = int64Ptr(0)
	ev.Evidence = &model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}
	txn := newTxn()
	if err := txn.putStimulus(*stm); err != nil {
		return err
	}
	if err := txn.putBus(*state); err != nil {
		return err
	}
	txn.setEvent(ev)
	if err := b.store.commitTxn(txn); err != nil {
		return err
	}
	*out = *stm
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
