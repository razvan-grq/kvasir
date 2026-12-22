package brief_test

import (
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/model"
)

func openBriefStore(t *testing.T) *brief.Store {
	t.Helper()
	cs, err := brief.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func mustPublishSource(t *testing.T, cs *brief.Store, obj string, cases ...string) brief.SourceSnapshot {
	t.Helper()
	src, err := cs.PublishSource(brief.SourceSnapshot{
		Stm: "STM-1", Provenance: "local://issue-1", ExternalText: "untrusted body",
		OwnerObjective: obj, AcceptanceCases: cases,
	})
	if err != nil {
		t.Fatalf("PublishSource: %v", err)
	}
	return src
}

func mustPublishBrief(t *testing.T, cs *brief.Store, rev int, assignment string) brief.Brief {
	t.Helper()
	br, err := cs.PublishBrief(brief.Brief{
		Stm: "STM-1", HandoffID: "H-1", Round: 1, ObjectiveRevision: rev,
		Kind: model.KindImplement, Assignment: assignment,
	})
	if err != nil {
		t.Fatalf("PublishBrief: %v", err)
	}
	return br
}

func TestBriefRevisionsAndCheckBeforeWork(t *testing.T) {
	cs := openBriefStore(t)
	if _, _, err := cs.CheckBriefForWork("STM-1", "H-1", 1); err == nil {
		t.Fatal("expected CheckBriefForWork to fail when source/brief missing")
	}
	src1 := mustPublishSource(t, cs, "Fix parser", "accept -PT24H")
	if src1.Revision != 1 || !src1.UntrustedEvidence {
		t.Fatalf("unexpected src1: %+v", src1)
	}
	mustPublishBrief(t, cs, 1, "Fix signed durations")
	src2 := mustPublishSource(t, cs, "Fix parser + tests", "accept -PT24H", "keep PT24H")
	if src2.Revision != 2 {
		t.Fatalf("expected revision 2, got %d", src2.Revision)
	}
	if _, _, err := cs.CheckBriefForWork("STM-1", "H-1", 1); err == nil {
		t.Fatal("expected CheckBriefForWork to reject stale objective_revision")
	}
	dir, _ := cs.StimulusDir("STM-1")
	if _, err := os.Stat(filepath.Join(dir, "revisions", "source-r1.json")); err != nil {
		t.Fatalf("expected source-r1.json archive: %v", err)
	}
	if br2 := mustPublishBrief(t, cs, 2, "Fix signed durations + tests"); br2.Version != 2 {
		t.Fatalf("expected brief version 2, got %d", br2.Version)
	}
	if _, _, err := cs.CheckBriefForWork("STM-1", "H-1", 1); err != nil {
		t.Fatalf("CheckBriefForWork after sync: %v", err)
	}
}

func TestBriefReportMatchingAndReviewIsolation(t *testing.T) {
	cs := openBriefStore(t)
	mustPublishSource(t, cs, "Fix parser", "accept -PT24H")
	mustPublishBrief(t, cs, 1, "Fix")
	if _, err := cs.PublishReport(brief.Report{
		Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 2, Commit: "abc123",
		Rationale: "secret impl rationale", TestsRun: []string{"go test"}, Results: "pass",
	}); err != nil {
		t.Fatalf("PublishReport: %v", err)
	}
	if _, err := cs.MatchAcceptedReport(brief.Report{Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1, Commit: "abc123"}); err == nil {
		t.Fatal("expected stale epoch report lookup to fail")
	}
	if _, err := cs.MatchAcceptedReport(brief.Report{Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 2, Commit: "other"}); err == nil {
		t.Fatal("expected mismatched commit report lookup to fail")
	}
	if rep, err := cs.MatchAcceptedReport(brief.Report{Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 2, Commit: "abc123"}); err != nil || rep.Commit != "abc123" {
		t.Fatalf("MatchAcceptedReport: %+v err=%v", rep, err)
	}
	_ = cs.AppendDecision(brief.Decision{Stm: "STM-1", Actor: "human", Summary: "keep API"})
	rc, err := cs.BuildReviewPromptContext("STM-1", "H-1", 1, "abc123")
	if err != nil {
		t.Fatalf("BuildReviewPromptContext: %v", err)
	}
	raw, _ := json.Marshal(rc)
	if strings.Contains(string(raw), "secret impl rationale") {
		t.Fatalf("review prompt context leaked implementation rationale: %s", raw)
	}
	if _, err := cs.StimulusDir("../escape"); err == nil {
		t.Fatal("expected traversal segment rejection")
	}
}

func TestDecisionReaderSeesCompleteSnapshot(t *testing.T) {
	cs := openBriefStore(t)
	d := brief.Decision{Stm: "STM-1", Actor: "claude", Summary: "first"}
	if err := cs.AppendDecision(d); err != nil {
		t.Fatal(err)
	}
	dir, err := cs.StimulusDir(d.Stm)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenInRoot(dir, "decisions.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	d.Summary = "second"
	if err := cs.AppendDecision(d); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	if err != nil || !strings.Contains(string(data), "first") || strings.Contains(string(data), "second") {
		t.Error("writer mutated an existing reader's decision snapshot")
	}
	all, err := cs.LoadDecisions(d.Stm)
	if err != nil || len(all) != 2 {
		t.Fatalf("%v %v", all, err)
	}
}
