package model_test

import (
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func sampleGateConfig() model.GateConfig {
	return model.GateConfig{MaxUnverifiedLOC: 400, MaxUnverifiedFiles: 8}
}

func TestReviewGateTriggers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*model.GateConfig, *model.GateInput)
		want   bool
	}{
		{"small change", func(*model.GateConfig, *model.GateInput) {}, false},
		{"at both limits", func(_ *model.GateConfig, in *model.GateInput) { in.SliceLOC, in.SliceFiles = 400, 8 }, false},
		{"kvasir.toml", func(_ *model.GateConfig, in *model.GateInput) { in.TouchesKvasirTOML = true }, true},
		{"risk path", func(_ *model.GateConfig, in *model.GateInput) { in.OverlapsRiskPaths = true }, true},
		{"strict mode", func(_ *model.GateConfig, in *model.GateInput) { in.Mode = model.ModeStrict }, true},
		{"delivered during a halt", func(_ *model.GateConfig, in *model.GateInput) { in.Mode = model.ModeIncident }, true},
		{"rework round", func(_ *model.GateConfig, in *model.GateInput) { in.Round = 2 }, true},
		{"binary file", func(_ *model.GateConfig, in *model.GateInput) { in.HasBinary = true }, true},
		{"too many lines", func(_ *model.GateConfig, in *model.GateInput) { in.SliceLOC = 401 }, true},
		{"too many files", func(_ *model.GateConfig, in *model.GateInput) { in.SliceFiles = 9 }, true},
		{"zero files reviews every change", func(g *model.GateConfig, in *model.GateInput) {
			g.MaxUnverifiedFiles, in.SliceLOC, in.SliceFiles = 0, 0, 1
		}, true},
	}
	for _, tc := range cases {
		cfg := sampleGateConfig()
		in := model.GateInput{Mode: model.ModeCruise, Round: 1, SliceLOC: 120, SliceFiles: 3}
		tc.mutate(&cfg, &in)
		if err := cfg.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v", tc.name, err)
		}
		if got := cfg.RequiresReview(in); got != tc.want {
			t.Errorf("%s: RequiresReview = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestReviewGateRejectsNegativeLimits(t *testing.T) {
	t.Parallel()
	for _, cfg := range []model.GateConfig{{MaxUnverifiedLOC: -1}, {MaxUnverifiedFiles: -1}} {
		if cfg.Validate() == nil {
			t.Errorf("%+v: negative limit accepted", cfg)
		}
	}
}

func TestCountOpenHighFindings(t *testing.T) {
	t.Parallel()
	tr, fa := true, false
	findings := []model.Finding{
		{ID: "F1", Severity: model.SeverityHigh, Confirmed: nil},
		{ID: "F2", Severity: model.SeverityHigh, Confirmed: &tr},
		{ID: "F3", Severity: model.SeverityHigh, Confirmed: &fa},
		{ID: "F4", Severity: model.SeverityLow, Confirmed: nil},
	}
	if got := model.CountOpenHighFindings(findings); got != 2 {
		t.Fatalf("CountOpenHighFindings = %d, want 2", got)
	}
}
