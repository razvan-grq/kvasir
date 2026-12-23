package brief

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestFirstReviewIsShownForOwnFindings(t *testing.T) {
	t.Parallel()
	parent, claude, codex := model.HandoffID("H-1"), model.FamilyID("claude"), model.FamilyID("codex")
	first := model.Handoff{
		ID: "V-1", Stm: "STM-1", ParentID: &parent, Kind: model.KindVerify, Round: 1, ClaimEpoch: 1, Status: model.HandoffSettled,
		BaseCommit: "c1", ClaimedBy: &claude, ClaimedAtNs: new(int64(1)), Verdict: new(model.VerdictReject), DeliveredCommit: new(model.CommitHash("r1")),
		Questions: []model.Question{{Family: claude, Question: "is empty ok?"}},
	}
	second := model.Handoff{
		ID: "T-1", Stm: "STM-1", ParentID: &parent, Kind: model.KindTiebreak, Round: 1, ClaimEpoch: 1, Status: model.HandoffClaimed, BaseCommit: "c1", ClaimedBy: &codex,
	}
	snap := bus.Snapshot{Handoffs: []model.Handoff{first, second}}
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.AppendDecision(Decision{Stm: "STM-1", Actor: "claude", Summary: "since then"}); err != nil {
		t.Fatal(err)
	}
	if view, err := s.ShowFirstReview(snap, second, Report{}); err == nil {
		t.Fatalf("shown without an own review: %+v", view)
	}
	own := Report{Rationale: "mine", Findings: []FindingNote{{ID: "F-1", Fix: "check for nil"}}}
	view, err := s.ShowFirstReview(snap, second, own)
	if err != nil || view.Verdict != model.VerdictReject || view.Family != claude || view.Report != nil || len(view.Decisions) != 1 || len(view.Questions) != 1 {
		t.Fatalf("without a report: %+v, %v", view, err)
	}
	r := ReportKey(first, "r1")
	r.Rationale, r.Results, r.Findings = "theirs", "red", []FindingNote{{ID: "F-9", Fix: "close it"}}
	if _, err := s.PublishReport(r); err != nil {
		t.Fatal(err)
	}
	view, err = s.ShowFirstReview(snap, second, Report{Rationale: "changed after reading"})
	if err != nil || view.Report == nil || !slices.Equal(view.Report.Findings, r.Findings) {
		t.Fatalf("with a report: %+v, %v", view, err)
	}
	var saved Report
	if err := s.readJSON("STM-1/own-findings/T-1-r1-e1.json", &saved); err != nil || saved.Rationale != "mine" || !slices.Equal(saved.Findings, own.Findings) {
		t.Fatalf("own findings were not kept: %+v, %v", saved, err)
	}

	// The saved findings are not a second report, so an interrupted review can still continue.
	final := ReportKey(second, "r2")
	final.Rationale, final.Results = "both", "red"
	if _, err := s.PublishReport(final); err != nil {
		t.Fatal(err)
	}
	data, err := s.root.ReadFile(reportRelPath(final))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CheckContinuationReport(second, "r2", fmt.Sprintf("%x", sha256.Sum256(data))); err != nil {
		t.Errorf("continuing after the first review was shown: %v", err)
	}
}
