package brief_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestConcurrentSourceAndBriefPublishKeepsAllRevisions(t *testing.T) {
	cs := openBriefStore(t)
	const n = 16
	var wg sync.WaitGroup
	revs := make([]int, n)
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			out, err := cs.PublishSource(brief.SourceSnapshot{
				Stm: "STM-1", Provenance: "p", OwnerObjective: "o", AcceptanceCases: []string{"a"},
			})
			errs[i] = err
			if err == nil {
				revs[i] = out.Revision
			}
		})
	}
	wg.Wait()
	seen := make(map[int]int, n)
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("publish %d failed: %v", i, errs[i])
		}
		seen[revs[i]]++
		if seen[revs[i]] > 1 {
			t.Fatalf("GR-53: duplicate revision %d in %v", revs[i], revs)
		}
	}
}

func TestBriefCheckRejectsSwappedIdentityAndKind(t *testing.T) {
	cs := openBriefStore(t)
	mustPublishSource(t, cs, "obj", "case")
	mustPublishBrief(t, cs, 1, "impl")
	if _, _, err := cs.CheckBriefForAssignment("STM-1", "H-1", 1, model.KindVerify); err == nil {
		t.Fatal("GR-54: expected wrong brief kind to be rejected")
	}
	if _, _, err := cs.CheckBriefForAssignment("STM-1", "H-1", 1, model.KindImplement); err != nil {
		t.Fatalf("GR-54: expected matching kind to succeed: %v", err)
	}
}

func TestReportImmutableRetryAndConflict(t *testing.T) {
	cs := openBriefStore(t)
	r := brief.Report{
		Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1, Commit: "c1",
		Rationale: "first", TestsRun: []string{"go test"}, Results: "ok",
	}
	first, err := cs.PublishReport(r)
	if err != nil {
		t.Fatalf("first PublishReport: %v", err)
	}
	dup, err := cs.PublishReport(r)
	if err != nil || dup.PublishedAtNs != first.PublishedAtNs {
		t.Fatalf("GR-55: identical retry should be idempotent, got %+v err=%v", dup, err)
	}
	r.Rationale = "tampered"
	if _, err := cs.PublishReport(r); !errors.Is(err, brief.ErrReportConflict) {
		t.Fatalf("GR-55: conflicting report overwrite must return ErrReportConflict, got %v", err)
	}
}

func TestVerifyReportAgainstBus(t *testing.T) {
	c1 := model.CommitHash("c1")
	c2 := model.CommitHash("c2")
	rej := model.VerdictReject
	snap := bus.Snapshot{
		Handoffs: []model.Handoff{
			{ID: "H-READY", Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffReady, Round: 1, ClaimEpoch: 0},
			{ID: "H-DELIV", Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1, ClaimEpoch: 1, DeliveredCommit: &c1},
			{ID: "H-REJ", Stm: "STM-1", Kind: model.KindVerify, Status: model.HandoffSettled, Round: 1, ClaimEpoch: 2, DeliveredCommit: &c2, Verdict: &rej},
		},
	}
	if err := brief.VerifyReportAgainstBus(snap, brief.Report{Stm: "STM-1", HandoffID: "H-NONE", Round: 1, Epoch: 1, Commit: c1}, false); err == nil {
		t.Fatal("GR-48: undelegated handoff must be rejected")
	}
	if err := brief.VerifyReportAgainstBus(snap, brief.Report{Stm: "STM-1", HandoffID: "H-READY", Round: 1, Epoch: 1, Commit: c1}, false); err == nil {
		t.Fatal("GR-48: unaccepted ready handoff must be rejected")
	}
	if err := brief.VerifyReportAgainstBus(snap, brief.Report{Stm: "STM-1", HandoffID: "H-DELIV", Round: 1, Epoch: 1, Commit: c1}, false); err != nil {
		t.Fatalf("GR-48: matching delivered tuple should pass: %v", err)
	}
	if err := brief.VerifyReportAgainstBus(snap, brief.Report{Stm: "STM-1", HandoffID: "H-DELIV", Round: 1, Epoch: 2, Commit: c1}, false); err == nil {
		t.Fatal("GR-48: superseded epoch must be rejected")
	}
	if err := brief.VerifyReportAgainstBus(snap, brief.Report{Stm: "STM-1", HandoffID: "H-REJ", Round: 1, Epoch: 2, Commit: c2}, false); err == nil {
		t.Fatal("settled rejection matched without permission")
	}
	if err := brief.VerifyReportAgainstBus(snap, brief.Report{Stm: "STM-1", HandoffID: "H-REJ", Round: 1, Epoch: 2, Commit: c2}, true); err != nil {
		t.Fatalf("GR-48: prior rejecting review should pass when allowPriorRejection=true: %v", err)
	}
}
