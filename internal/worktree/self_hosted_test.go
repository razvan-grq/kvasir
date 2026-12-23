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
	// One family per review keeps the order fixed, also when a review is offered again.
	if v, t2 := cfg.Roles.Verify, cfg.Roles.Tiebreak; len(v) != 1 || v[0] != "claude" || len(t2) != 1 || t2[0] != "codex" {
		t.Errorf("reviews by %v, then %v, want claude, then codex", v, t2)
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
		if got := cfg.Gate.IsComplex(small); got != want {
			t.Errorf("small change to %s is complex = %v, want %v", path, got, want)
		}
	}
}
