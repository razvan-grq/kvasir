package worktree_test

import (
	"os"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

func TestSelfHostedReviewPolicy(t *testing.T) {
	data, err := os.ReadFile("../../docs/examples/self-hosted/kvasir.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := worktree.DecodeConfig(string(data), "candidate")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"internal/bus/integrate.go": true,
		"internal/platform/sync.go": true, // locks and durable writes
		"cmd/kvasir/output.go":      false,
	} {
		small := model.GateInput{
			Mode: model.ModeCruise, Round: 1, SliceLOC: 5, SliceFiles: 1,
			OverlapsRiskPaths: model.ScopeOverlapsAnyPath(cfg.RiskPaths, []string{path}),
		}
		if got, _, err := model.EvaluateImplementGate(0, cfg.Gate, small); err != nil || got != want {
			t.Errorf("small change to %s needs review = %v, %v, want %v", path, got, err, want)
		}
	}
}
