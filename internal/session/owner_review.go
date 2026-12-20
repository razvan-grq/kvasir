package session

import (
	"context"
	"fmt"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

// ownerReviewSnapshot captures the exact prelaunch settled-review decision tuple (GR-83).
type ownerReviewSnapshot struct {
	owner          model.FamilyID
	stmID          model.StimulusID
	reviewID       model.HandoffID
	reviewKind     model.HandoffKind
	reviewRound    int
	reviewEpoch    model.ClaimEpoch
	verdict        model.Verdict
	parentID       model.HandoffID
	parentRound    int
	reviewedCommit model.CommitHash
}

// captureOwnerReviewDecision snapshots the exact governing settled-review decision when
// ev is a WakeReviewSettled wake and snap shows it is currently actionable.
func captureOwnerReviewDecision(snap bus.Snapshot, ev watch.WakeEvent) *ownerReviewSnapshot {
	if ev.Type != watch.WakeReviewSettled || !isActionableOwnerMode(snap.Bus.Mode) {
		return nil
	}
	stm, ok := activeOwnedStimulus(snap, ev)
	if !ok {
		return nil
	}
	r, ok := findHandoffForStm(snap.Handoffs, stm.ID, ev.HandoffID)
	if !ok || !handoffTupleMatches(r, ev) || !isSettledReviewForParent(r) {
		return nil
	}
	parent, ok := findHandoffForStm(snap.Handoffs, stm.ID, *r.ParentID)
	if !ok || !isDeliveredParentMatchingReview(parent, r) {
		return nil
	}
	return newOwnerReviewSnapshot(stm.Owner, stm.ID, r, parent)
}

func activeOwnedStimulus(snap bus.Snapshot, ev watch.WakeEvent) (model.Stimulus, bool) {
	stm, ok := findStimulus(snap.Stimuli, ev.Stm)
	if !ok || stm.Status != model.StimulusActive || stm.Owner != ev.Family {
		return model.Stimulus{}, false
	}
	return stm, true
}

func newOwnerReviewSnapshot(owner model.FamilyID, stmID model.StimulusID, r, parent model.Handoff) *ownerReviewSnapshot {
	var verdict model.Verdict
	if r.Verdict != nil {
		verdict = *r.Verdict
	}
	return &ownerReviewSnapshot{
		owner:          owner,
		stmID:          stmID,
		reviewID:       r.ID,
		reviewKind:     r.Kind,
		reviewRound:    r.Round,
		reviewEpoch:    r.ClaimEpoch,
		verdict:        verdict,
		parentID:       parent.ID,
		parentRound:    parent.Round,
		reviewedCommit: *parent.DeliveredCommit,
	}
}

func isSettledReviewForParent(r model.Handoff) bool {
	return r.Status == model.HandoffSettled && r.Kind.IsReview() && r.ParentID != nil
}

func isDeliveredParentMatchingReview(parent, r model.Handoff) bool {
	if parent.Status != model.HandoffDelivered || parent.Round != r.Round {
		return false
	}
	return parent.DeliveredCommit != nil && *parent.DeliveredCommit == r.BaseCommit
}

// evaluateOwnerReviewAfterExit verifies in one fresh bus.Status read whether target
// remains actionable after a zero-exit review_settled owner turn (GR-83).
func (a *WorkerAdapter) evaluateOwnerReviewAfterExit(
	ctx context.Context,
	target ownerReviewSnapshot,
) (string, error) {
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return "owner_post_check_failed", fmt.Errorf(
			"%w: %s review=%s/r%d/e%d parent=%s/r%d (%w)",
			ErrOwnerPostCheckFailed, target.stmID, target.reviewID, target.reviewRound,
			target.reviewEpoch, target.parentID, target.parentRound, err,
		)
	}
	if !ownerReviewStillActionable(snap, target) {
		return "owner_exit_ok", nil
	}
	return "incomplete_owner_decision", fmt.Errorf(
		"%w: %s owner=%s mode=%s review=%s/r%d/e%d verdict=%s parent=%s/r%d commit=%s",
		ErrIncompleteOwnerDecision, target.stmID, target.owner, snap.Bus.Mode,
		target.reviewID, target.reviewRound, target.reviewEpoch, verdictLabel(target.verdict),
		target.parentID, target.parentRound, target.reviewedCommit,
	)
}

func ownerReviewStillActionable(snap bus.Snapshot, target ownerReviewSnapshot) bool {
	if !isActionableOwnerMode(snap.Bus.Mode) {
		return false
	}
	stm, ok := findStimulus(snap.Stimuli, target.stmID)
	if !ok || stm.Status != model.StimulusActive || stm.Owner != target.owner {
		return false
	}
	parent, ok := findHandoffForStm(snap.Handoffs, target.stmID, target.parentID)
	if !ok || !parentAwaitsGoverningReview(stm, parent, target, snap.Handoffs) {
		return false
	}
	r, ok := findHandoffForStm(snap.Handoffs, target.stmID, target.reviewID)
	if !ok || !reviewMatchesTarget(r, target) {
		return false
	}
	return isGoverningSettledReview(parent, target, snap.Handoffs)
}

func parentAwaitsGoverningReview(stm model.Stimulus, parent model.Handoff, target ownerReviewSnapshot, all []model.Handoff) bool {
	if !parent.RequiresVerify || parent.Status != model.HandoffDelivered || parent.Round != target.parentRound {
		return false
	}
	if parent.DeliveredCommit == nil || *parent.DeliveredCommit != target.reviewedCommit {
		return false
	}
	// Failed-settle handoff now belongs to WakeFailedSettle, not WakeReviewSettled.
	if parent.FailedSettleHead != nil && *parent.FailedSettleHead == stm.TestedCommit {
		return false
	}
	return !model.HasActiveReview(parent, all)
}

func reviewMatchesTarget(r model.Handoff, target ownerReviewSnapshot) bool {
	return r.Status == model.HandoffSettled &&
		r.Kind == target.reviewKind &&
		r.Round == target.reviewRound &&
		r.ClaimEpoch == target.reviewEpoch &&
		r.BaseCommit == target.reviewedCommit &&
		r.ParentID != nil && *r.ParentID == target.parentID
}

// isGoverningSettledReview mirrors KV-18/TR-18: a settled tiebreak supersedes verify;
// a dlq tiebreak is ignored so the settled verify remains governing.
func isGoverningSettledReview(parent model.Handoff, target ownerReviewSnapshot, all []model.Handoff) bool {
	var verifyID, tiebreakID model.HandoffID
	for i := range all {
		cand := &all[i]
		if !isSettledReviewForParentCommit(parent, cand) {
			continue
		}
		switch cand.Kind {
		case model.KindTiebreak:
			tiebreakID = cand.ID
		case model.KindVerify:
			verifyID = cand.ID
		case model.KindImplement:
		}
	}
	if tiebreakID != "" {
		return target.reviewKind == model.KindTiebreak && target.reviewID == tiebreakID
	}
	return target.reviewKind == model.KindVerify && target.reviewID == verifyID
}

func isSettledReviewForParentCommit(parent model.Handoff, r *model.Handoff) bool {
	if r.Status != model.HandoffSettled || !r.Kind.IsReview() || r.ParentID == nil {
		return false
	}
	return *r.ParentID == parent.ID && r.Round == parent.Round &&
		parent.DeliveredCommit != nil && r.BaseCommit == *parent.DeliveredCommit
}

func verdictLabel(v model.Verdict) string {
	if v == "" {
		return "none"
	}
	return string(v)
}

func attachOwnerDiagRef(postErr error, diagRef string) error {
	if postErr == nil {
		return nil
	}
	if diagRef == "" {
		diagRef = "unavailable"
	}
	return fmt.Errorf("%w; diagnostic=%s; inspect `kvasir status`, decisions, briefs, and diagnostic before acting", postErr, diagRef)
}
