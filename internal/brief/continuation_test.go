package brief_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestContinuationReport(t *testing.T) {
	cs := openBriefStore(t)
	mustPublishSource(t, cs, "Fix parser", "accept -PT24H")
	h := model.Handoff{Stm: "STM-1", ID: "H-1", Round: 1, ClaimEpoch: 2, Kind: model.KindImplement}
	expect := func(digest string, want bool) {
		t.Helper()
		err := cs.CheckContinuationReport(h, "abc123", digest)
		if (err == nil) != want {
			t.Fatalf("want accepted=%t, got %v", want, err)
		}
	}
	expect("", true)
	h.Kind = model.KindVerify
	expect("", false)
	h.Kind = model.KindImplement
	report := brief.Report{Stm: h.Stm, HandoffID: h.ID, Round: 1, Epoch: 2, Commit: "abc123", Rationale: "fix", TestsRun: []string{"go test"}, Results: "pass"}
	if _, err := cs.PublishReport(report); err != nil {
		t.Fatal(err)
	}
	dir, err := cs.StimulusDir(h.Stm)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "reports", "H-1-r1-e2-abc123.json")
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	expect(digest, true)
	expect("", false)
	expect("bad", false)
	report.Commit = "def456"
	if _, err := cs.PublishReport(report); err != nil {
		t.Fatal(err)
	}
	expect(digest, false)
}

func TestContinuationRejectsReportSubstitution(t *testing.T) {
	cs := openBriefStore(t)
	mustPublishSource(t, cs, "Fix parser", "accept -PT24H")
	h := model.Handoff{Stm: "STM-1", ID: "V-1", Round: 1, ClaimEpoch: 2, Kind: model.KindVerify}
	dir, err := cs.StimulusDir(h.Stm)
	if err != nil {
		t.Fatal(err)
	}
	reports := filepath.Join(dir, "reports")
	if err := os.MkdirAll(reports, 0o700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(reports, "V-1-r1-e2-abc123.json")
	data := []byte(`{"stm":"STM-1","handoff_id":"V-1","round":1,"epoch":1,"commit":"abc123","rationale":"review","tests_run":["test"],"results":"pass"}`)
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if cs.CheckContinuationReport(h, "abc123", digest) == nil {
		t.Fatal("accepted incorrect epoch")
	}
	data = []byte(strings.Replace(string(data), `"epoch":1`, `"epoch":2`, 1))
	digest = fmt.Sprintf("%x", sha256.Sum256(data))
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cs.CheckContinuationReport(h, "abc123", digest); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(name, filepath.Join(reports, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("original", name); err != nil {
		t.Skip(err)
	}
	if cs.CheckContinuationReport(h, "abc123", digest) == nil {
		t.Fatal("accepted symlink")
	}
}
