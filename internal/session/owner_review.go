package session

import (
	"context"
	"fmt"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

// ownerDecision binds a wake to the live tuple at launch, even when the hint
// omitted the round, epoch or failed head. Ignore unrelated bus sequence changes.
type ownerDecision struct {
	wake            watch.WakeEvent
	deliveredCommit model.CommitHash
	parentID        model.HandoffID
	reviewedCommit  model.CommitHash
	verdict         model.Verdict
	reoffers        int
}

// captureOwnerDecision runs after resolveOwnerDecision on the same snapshot.
// A nil target means this wake can legitimately end without an owner action.
func captureOwnerDecision(snap bus.Snapshot, ev watch.WakeEvent) *ownerDecision {
	stm, ok := findStimulus(snap.Stimuli, ev.Stm)
	if !ok || ev.Type == "" || ev.Type == watch.WakeQuestion {
		return nil
	}
	d := &ownerDecision{wake: ev}
	h, ok := findHandoffForStm(snap.Handoffs, ev.Stm, ev.HandoffID)
	if !ok {
		return nil
	}
	d.bindHandoff(h)
	if ev.Type == watch.WakeDLQ {
		return d.captureDLQ(h, snap.Handoffs)
	}
	if ev.Type == watch.WakeReviewSettled {
		return d.captureReview(stm, h, snap.Handoffs)
	}
	if ev.Type == watch.WakeDelivered && deliveryAwaitsReviewWake(h, snap.Handoffs) {
		return nil
	}
	return d
}

func (d *ownerDecision) bindHandoff(h model.Handoff) {
	d.wake.Kind, d.wake.Round, d.wake.Epoch = h.Kind, h.Round, h.ClaimEpoch
	if h.DeliveredCommit != nil {
		d.deliveredCommit = *h.DeliveredCommit
	}
}

// Active reviews block action. A required settled review has its own wake.
func deliveryAwaitsReviewWake(h model.Handoff, all []model.Handoff) bool {
	return model.HasActiveReview(h, all) || (h.RequiresVerify && model.GoverningReview(h, all) != nil)
}

func (d *ownerDecision) captureReview(stm model.Stimulus, r model.Handoff, all []model.Handoff) *ownerDecision {
	parent, ok := findHandoffForStm(all, stm.ID, *r.ParentID)
	if !ok || !parent.RequiresVerify || model.HasActiveReview(parent, all) {
		return nil
	}
	if parent.FailedLandBase != nil {
		return nil // WakeFailedLand takes over.
	}
	if governing := model.GoverningReview(parent, all); governing == nil || governing.ID != r.ID {
		return nil
	}
	d.parentID, d.reviewedCommit = parent.ID, r.BaseCommit
	if r.Verdict != nil {
		d.verdict = *r.Verdict
	}
	return d
}

// DLQ records are terminal. A dead implementation leaves only escalation, which ends the
// stimulus. For a dead review, look for a decision on its parent, which can land or be reworked.
func (d *ownerDecision) captureDLQ(h model.Handoff, all []model.Handoff) *ownerDecision {
	d.reoffers = h.ReofferCount
	if h.Kind != model.KindImplement {
		if h.ParentID == nil {
			return nil
		}
		parent, ok := findHandoffForStm(all, h.Stm, *h.ParentID)
		if !ok || parent.Status != model.HandoffDelivered || parent.Round != h.Round || parent.FailedLandBase != nil {
			return nil // WakeFailedLand takes over once a land has failed.
		}
		d.parentID, d.reviewedCommit = parent.ID, h.BaseCommit
		return d
	}
	return d
}

func (d ownerDecision) String() string {
	ev := d.wake
	if ev.Type == watch.WakeReviewSettled {
		return fmt.Sprintf("%s owner=%s review=%s/r%d/e%d verdict=%s parent=%s/r%d commit=%s",
			ev.Stm, ev.Family, ev.HandoffID, ev.Round, ev.Epoch, verdictLabel(d.verdict), d.parentID, ev.Round, d.reviewedCommit)
	}
	return fmt.Sprintf("%s owner=%s wake=%s handoff=%s/r%d/e%d", ev.Stm, ev.Family, ev.Type, ev.HandoffID, ev.Round, ev.Epoch)
}

// evaluateOwnerAfterExit checks the launched decision against one fresh status.
func (a *WorkerAdapter) evaluateOwnerAfterExit(ctx context.Context, target ownerDecision) (string, error) {
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return "owner_post_check_failed", fmt.Errorf("%w: %s (%w)", ErrOwnerPostCheckFailed, target, err)
	}
	if _, ok := resolveOwnerDecision(snap, target.wake, ""); !ok {
		return "owner_exit_ok", nil
	}
	current := captureOwnerDecision(snap, target.wake)
	if current == nil || *current != target {
		return "owner_exit_ok", nil
	}
	return "incomplete_owner_decision", fmt.Errorf("%w: %s mode=%s", ErrIncompleteOwnerDecision, target, snap.Bus.Mode)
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
