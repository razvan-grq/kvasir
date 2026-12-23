package brief

import (
	"errors"
	"fmt"
	"path"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

// FirstReviewView is what the second reviewer sees after finishing an own review.
type FirstReviewView struct {
	HandoffID model.HandoffID  `json:"handoff_id"`
	Family    model.FamilyID   `json:"family"`
	Verdict   model.Verdict    `json:"verdict"`
	Commit    model.CommitHash `json:"commit"`
	Report    *Report          `json:"report"`    // nil when the first reviewer published none
	Decisions []Decision       `json:"decisions"` // made since the first review began
	Questions []model.Question `json:"questions"` // asked by the first reviewer
}

// FirstReview returns the settled first review of the delivery that second reviews.
func FirstReview(snap bus.Snapshot, second model.Handoff) (model.Handoff, error) {
	for i := range snap.Handoffs {
		h := snap.Handoffs[i]
		if h.Kind == model.KindVerify && h.Status == model.HandoffSettled && h.ParentID != nil && second.ParentID != nil &&
			*h.ParentID == *second.ParentID && h.BaseCommit == second.BaseCommit && h.Round == second.Round &&
			h.ClaimedBy != nil && h.ClaimedAtNs != nil && h.Verdict != nil && h.DeliveredCommit != nil {
			return h, nil
		}
	}
	return model.Handoff{}, fmt.Errorf("the first review for %s is not on the bus", second.ID)
}

// SplitDecisions separates the decisions made before the first review began from later ones.
func SplitDecisions(all []Decision, first model.Handoff) (before, since []Decision) {
	for _, d := range all {
		if d.RecordedAt < *first.ClaimedAtNs {
			before = append(before, d)
		} else {
			since = append(since, d)
		}
	}
	return before, since
}

// ShowFirstReview saves the second reviewer's own findings and returns the first review. Own
// findings come first, so that the first verdict cannot steer them.
func (s *Store) ShowFirstReview(snap bus.Snapshot, second model.Handoff, own Report) (FirstReviewView, error) {
	first, err := FirstReview(snap, second)
	if err != nil {
		return FirstReviewView{}, err
	}
	if own.Rationale == "" {
		return FirstReviewView{}, errors.New("finish your own review first: its rationale is empty")
	}
	own.Stm, own.HandoffID, own.Round, own.Epoch, own.Commit = second.Stm, second.ID, second.Round, second.ClaimEpoch, second.BaseCommit
	if err := s.withStmLock(second.Stm, func() error {
		rel := path.Join(string(second.Stm), "reports", fmt.Sprintf("%s-r%d-e%d-own.json", second.ID, second.Round, second.ClaimEpoch))
		var saved Report
		if err := s.readJSON(rel, &saved); err == nil {
			return nil // Keep what was written before the first review was shown.
		}
		return s.writeAtomicJSON(rel, own)
	}); err != nil {
		return FirstReviewView{}, err
	}
	view := FirstReviewView{HandoffID: first.ID, Family: *first.ClaimedBy, Verdict: *first.Verdict, Commit: *first.DeliveredCommit, Questions: first.Questions}
	if r, err := s.MatchAcceptedReport(ReportKey(first, *first.DeliveredCommit)); err == nil {
		view.Report = &r
	}
	decisions, err := s.LoadDecisions(second.Stm)
	if err != nil {
		return FirstReviewView{}, err
	}
	_, view.Decisions = SplitDecisions(decisions, first)
	return view, nil
}
