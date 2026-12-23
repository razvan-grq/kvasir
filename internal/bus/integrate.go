package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

// landState is what a land reads under bus.lock, once before the merge and again before it commits.
type landState struct {
	bus    model.Bus
	stm    model.Stimulus
	h      model.Handoff // the implement handoff of stm, zero if none was delegated
	all    []model.Handoff
	target model.CommitHash // head of the target branch
}

type landSnapshot struct {
	landState
	cfg          model.Config
	actor        model.FamilyID
	overlapsRisk bool
}

// checkedMerge is one merge with its check result.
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

// Land merges the delivered slice of stmID onto the target branch, checks that merge and
// publishes exactly the commit that passed (KV-19):
//  1. Acquire merge.lock first (bounded wait §13.5, exit 75 on timeout, no guard check before it).
//  2. Under bus.lock, verify the KV-18 and §4 guards and snapshot E_0, B_0 and the target head T.
//  3. Holding only merge.lock, merge onto T and run integration_cmd (+ holdout_cmd on risk_paths).
//  4. Under bus.lock again, re-check the snapshot. Then advance the target, or record T as failed_land_base.
//
// A failed merge or check is not an error. The returned handoff is then still delivered.
func (b *Bus) Land(ctx context.Context, stmID model.StimulusID, actor model.FamilyID) (model.Handoff, error) {
	var out model.Handoff
	err := b.withMergeLock(ctx, func(ctx context.Context) error {
		snap, err := b.landPhase1(ctx, stmID, actor)
		if err != nil {
			return err
		}
		// Publishing would be refused anyway, so find out before the checks run.
		if err := b.requireRefNotCheckedOut(ctx, targetRef(snap.bus.TargetBranch)); err != nil {
			return err
		}
		merge, err := b.mergeAndCheck(ctx, snap.target, landParents(snap), snap.cfg, snap.overlapsRisk)
		if err != nil {
			// A transient git error releases both locks without recording a failure.
			return err
		}
		cur, err := b.landPhase2(ctx, snap, merge)
		if err != nil {
			return err
		}
		out = cur.h
		if merge.passed {
			for _, h := range settledFamily(cur.h, cur.all) {
				b.pruneEpochs(ctx, h, merge.commit)
			}
		}
		return nil
	})
	return out, err
}

func (b *Bus) loadLandState(ctx context.Context, id model.StimulusID) (landState, error) {
	var cur landState
	var err error
	if cur.bus, err = b.store.loadBus(); err != nil {
		return cur, err
	}
	if cur.stm, err = b.store.loadStimulus(id); err != nil {
		return cur, err
	}
	if cur.all, err = b.store.listHandoffs(true); err != nil {
		return cur, err
	}
	if h := findImplement(cur.all, id); h != nil {
		cur.h = *h
	}
	cur.target, err = b.git.Head(ctx, targetRef(cur.bus.TargetBranch))
	return cur, err
}

func (b *Bus) landPhase1(ctx context.Context, stmID model.StimulusID, actor model.FamilyID) (landSnapshot, error) {
	snap := landSnapshot{actor: actor}
	err := b.withBusLock(ctx, func() error {
		var err error
		if snap.landState, err = b.loadLandState(ctx, stmID); err != nil {
			return err
		}
		if snap.cfg, err = b.loadConfig(ctx, snap.bus.TargetBranch); err != nil {
			return err
		}
		snap.overlapsRisk = model.ScopesOverlap(snap.h.WriteScope, snap.cfg.RiskPaths) ||
			model.ScopeOverlapsAnyPath(snap.cfg.RiskPaths, snap.h.TouchedWrite)
		return checkLandGuards(snap)
	})
	return snap, err
}

func checkLandGuards(snap landSnapshot) error {
	stm, h := snap.stm, snap.h
	if snap.bus.Mode == model.ModeIncident {
		return errConflict("KV-07", "cannot land while bus.mode is incident")
	}
	if snap.actor != stm.Owner {
		return errForbidden("KV-01", "only stimulus owner %q may land %s", stm.Owner, stm.ID)
	}
	if stm.Status != model.StimulusActive {
		return errConflict("KV-01", "stimulus %s is %s", stm.ID, stm.Status)
	}
	if h.ID == "" {
		return errConflict("KV-19", "cannot land %s without a delivered implement handoff", stm.ID)
	}
	if h.Status != model.HandoffDelivered {
		return errConflict("KV-19", "cannot land %s while its implement handoff %s is %s", stm.ID, h.ID, h.Status)
	}
	if h.FailedLandBase != nil {
		return errConflict("KV-19", "%s round %d already failed to land on %s; rework it first", h.ID, h.Round, *h.FailedLandBase)
	}
	if model.HasActiveReview(h, snap.all) {
		return errConflict("KV-18", "cannot land %s while a review of %s is ready or claimed", stm.ID, h.ID)
	}
	if !model.ReviewGateSatisfied(h, snap.all) {
		return errConflict("KV-18", "review gate unsatisfied for %s round %d", h.ID, h.Round)
	}
	return nil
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

func landParents(snap landSnapshot) []model.CommitHash {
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

func (b *Bus) landPhase2(ctx context.Context, snap landSnapshot, merge checkedMerge) (landState, error) {
	var cur landState
	err := b.withInheritedBusLock(ctx, func(ctx context.Context) error {
		var err error
		if cur, err = b.loadLandState(ctx, snap.stm.ID); err != nil {
			return err
		}
		if err := recheckLand(cur, snap); err != nil {
			return err
		}
		if merge.passed {
			if err := b.advanceTarget(ctx, &cur, merge.commit); err != nil {
				return err
			}
		} else {
			cur.h.FailedLandBase = &snap.target
		}
		return b.commitLand(&cur, snap, merge)
	})
	return cur, err
}

func recheckLand(cur landState, snap landSnapshot) error {
	h := cur.h
	if cur.bus.Mode == model.ModeIncident {
		return errConflict("KV-19", "bus entered incident mode during land")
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
		return errConflict("KV-19", "review became active for %s during land", h.ID)
	}
	if cur.bus.TargetBranch != snap.bus.TargetBranch || cur.target != snap.target {
		return errConflict("KV-19", "target_branch moved during land (%s -> %s); run `kvasir land` again", snap.target, cur.target)
	}
	return nil
}

// advanceTarget moves the target branch to the tested merge. pending_head is saved first, so
// recovery can finish or drop the land after a crash.
func (b *Bus) advanceTarget(ctx context.Context, cur *landState, merged model.CommitHash) error {
	ref := targetRef(cur.bus.TargetBranch)
	cur.stm.PendingHead = &model.PendingHead{Ref: ref, Base: cur.target, Commit: merged, HandoffID: cur.h.ID}
	if err := b.store.saveStimulus(cur.stm); err != nil {
		return err
	}
	if err := b.git.CASUpdateRef(ctx, ref, cur.target, merged); err != nil {
		var refused *RefUpdateRefusedError
		if errors.As(err, &refused) {
			return b.clearPendingRefusal(&cur.stm, refused)
		}
		return err
	}
	cur.stm.PendingHead = nil
	markLanded(&cur.stm, &cur.h, merged)
	return nil
}

func markLanded(stm *model.Stimulus, h *model.Handoff, commit model.CommitHash) {
	h.Status = model.HandoffSettled
	stm.Status = model.StimulusSettled
	stm.LandedCommit = &commit
}

func (b *Bus) commitLand(cur *landState, snap landSnapshot, merge checkedMerge) error {
	replaceInSlice(cur.all, cur.h)
	ev := b.landEvent(&cur.bus, cur.h, cur.all, model.FamilyActor(snap.actor), merge.passed)
	merge.recordIn(&ev)
	ev.LandBase = snap.target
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

// landEvent describes a finished land of h, whose status is already updated.
func (b *Bus) landEvent(state *model.Bus, h model.Handoff, all []model.Handoff, actor model.Actor, passed bool) model.Event {
	wip, famWIP := computeWIP(h.Stm, all)
	ev := b.newEvent(state, &h, model.Event{
		Verb: model.VerbLand, Actor: actor, Stm: &h.Stm, FromStatus: evStatus(model.HandoffDelivered), ToStatus: evStatus(h.Status), StmWIP: &wip, FamilyWIP: famWIP,
	})
	populateDeliveryEvent(&ev, &h)
	ev.IntegrationPassed = &passed
	ev.FirstPass = new(passed && h.Round == 1)
	return ev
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

// ValidateFamilyRegistered reports whether actor is registered in kvasir.toml.
func ValidateFamilyRegistered(cfg model.Config, actor model.FamilyID) bool {
	_, ok := cfg.Families[actor]
	return ok
}

// Keep review refs reachable until their parent lands, including across rework.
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
