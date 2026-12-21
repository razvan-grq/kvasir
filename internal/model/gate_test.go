package model_test

import (
	"math"
	"math/big"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func sampleGateConfig() model.GateConfig {
	return model.GateConfig{
		LeakNum:            1,
		LeakDen:            2,
		Threshold:          40,
		MaxUnverifiedLOC:   400,
		MaxUnverifiedFiles: 8,
		Weights: model.SeverityWeights{
			Low:    10,
			Medium: 40,
			High:   100,
		},
	}
}

func TestEvaluateImplementGateDisjunctsAndDecay(t *testing.T) {
	t.Parallel()
	cfg := sampleGateConfig()

	base := model.GateInput{
		Mode:       model.ModeCruise,
		Round:      1,
		SliceLOC:   120,
		SliceFiles: 3,
		Findings:   []model.Finding{{ID: "F-1", Path: "a.go", Severity: model.SeverityLow}},
	}
	// v=31 -> floor(31*1/2) + 10 = 15 + 10 = 25 < 40 -> does not fire.
	fire, nextV, err := model.EvaluateImplementGate(31, cfg, base)
	if err != nil || fire || nextV != 25 {
		t.Fatalf("got (fire=%v, nextV=%d, err=%v), want (false, 25, nil)", fire, nextV, err)
	}

	// Medium finding (40) hits threshold 40 -> fires and resets nextV to 0.
	withMed := base
	withMed.Findings = []model.Finding{{ID: "F-2", Path: "a.go", Severity: model.SeverityMedium}}
	fire, nextV, err = model.EvaluateImplementGate(25, cfg, withMed)
	if err != nil || !fire || nextV != 0 {
		t.Fatalf("threshold fire: got (%v, %d, %v), want (true, 0, nil)", fire, nextV, err)
	}

	verifyHardFireDisjuncts(t, cfg, base)
}

func verifyHardFireDisjuncts(t *testing.T, cfg model.GateConfig, base model.GateInput) {
	t.Helper()
	cases := []struct {
		name   string
		mutate func(*model.GateInput)
	}{
		{"kvasir.toml", func(in *model.GateInput) { in.TouchesKvasirTOML = true }},
		{"risk_paths", func(in *model.GateInput) { in.OverlapsRiskPaths = true }},
		{"strict_mode", func(in *model.GateInput) { in.Mode = model.ModeStrict }},
		{"round_gt_1", func(in *model.GateInput) { in.Round = 2 }},
		{"binary", func(in *model.GateInput) { in.HasBinary = true }},
		{"loc_cap", func(in *model.GateInput) { in.SliceLOC = 401 }},
		{"files_cap", func(in *model.GateInput) { in.SliceFiles = 9 }},
	}
	for _, tc := range cases {
		in := base
		in.Findings = nil
		tc.mutate(&in)
		fire, nextV, err := model.EvaluateImplementGate(20, cfg, in)
		if err != nil || !fire || nextV != 0 {
			t.Errorf("%s: got (fire=%v, nextV=%d, err=%v), want (true, 0, nil)", tc.name, fire, nextV, err)
		}
	}
}

func TestVerifyRejectGateAndOpenHighFindings(t *testing.T) {
	t.Parallel()
	cfg := sampleGateConfig()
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
	nextV, err := model.ApplyVerifyRejectGate(15, findings, cfg.Weights)
	if err != nil || nextV != 325 {
		t.Fatalf("ApplyVerifyRejectGate = (%d, %v), want (325, nil)", nextV, err)
	}
}

// FuzzEvaluateImplementGate proves KV-07 invariants across randomized integer gate configs and inputs.
func FuzzEvaluateImplementGate(f *testing.F) {
	f.Add(math.MaxInt, 2, 3, 40, 0, 0, 0, false, false, false, 0, 0, 0, false)
	f.Add(math.MaxInt, math.MaxInt-1, math.MaxInt, math.MaxInt, 1, 0, 0, false, false, false, 0, 0, 0, false)
	f.Add(25, 1, 2, 40, 2, 1, 0, false, false, false, 1, 100, 2, false)
	f.Add(0, 0, 3, 10, 0, 0, 1, true, false, false, 2, 500, 9, false)
	f.Add(0, 0, 1, 40, 0, 0, 0, false, false, false, 0, 0, 1, true)
	f.Fuzz(func(
		t *testing.T,
		curV, leakNum, leakDen, thresh int,
		nLow, nMed, nHigh int,
		touchesToml, risk, strict bool,
		round, loc, files int,
		binary bool,
	) {
		curV, thresh = max(curV, 0), max(thresh, 0)
		leakDen = max(1, leakDen)
		leakNum = max(0, leakNum) % leakDen
		nLow, nMed, nHigh = clampNonNeg(nLow, 5), clampNonNeg(nMed, 5), clampNonNeg(nHigh, 5)
		round = 1 + clampNonNeg(round, 3)
		loc, files = clampNonNeg(loc, 1_000), clampNonNeg(files, 20)

		cfg := sampleGateConfig()
		cfg.LeakNum, cfg.LeakDen, cfg.Threshold = leakNum, leakDen, thresh
		in := buildFuzzGateInput(nLow, nMed, nHigh, touchesToml, risk, strict, round, loc, files)
		in.HasBinary = binary

		fire, nextV, err := model.EvaluateImplementGate(curV, cfg, in)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertGateProperties(t, curV, cfg, in, fire, nextV)
	})
}

func clampNonNeg(v, capVal int) int {
	return int(uint(v) % (uint(capVal) + 1))
}

func buildFuzzGateInput(
	nLow, nMed, nHigh int,
	touchesToml, risk, strict bool,
	round, loc, files int,
) model.GateInput {
	mode := model.ModeCruise
	if strict {
		mode = model.ModeStrict
	}
	findings := make([]model.Finding, 0, nLow+nMed+nHigh)
	for range nLow {
		findings = append(findings, model.Finding{ID: "L", Severity: model.SeverityLow})
	}
	for range nMed {
		findings = append(findings, model.Finding{ID: "M", Severity: model.SeverityMedium})
	}
	for range nHigh {
		findings = append(findings, model.Finding{ID: "H", Severity: model.SeverityHigh})
	}
	return model.GateInput{
		Mode:              mode,
		Round:             round,
		SliceLOC:          loc,
		SliceFiles:        files,
		TouchesKvasirTOML: touchesToml,
		OverlapsRiskPaths: risk,
		Findings:          findings,
	}
}

func assertGateProperties(
	t *testing.T,
	curV int,
	cfg model.GateConfig,
	in model.GateInput,
	fire bool,
	nextV int,
) {
	t.Helper()
	if nextV < 0 {
		t.Fatalf("negative nextV %d", nextV)
	}
	if fire && nextV != 0 {
		t.Fatalf("fired gate must reset nextV to 0, got %d", nextV)
	}
	checkGateOracle(t, curV, cfg, in, fire, nextV)
	higher := curV + min(cfg.LeakDen, math.MaxInt-curV)
	fireHigher, nextHigher, err := model.EvaluateImplementGate(higher, cfg, in)
	if err != nil {
		t.Fatalf("higher curV err: %v", err)
	}
	if fire && !fireHigher {
		t.Fatalf("non-monotonic fire: fired at %d but not at %d", curV, higher)
	}
	if !fire && !fireHigher && nextHigher < nextV {
		t.Fatalf("non-monotonic potential: %d -> %d vs %d -> %d", curV, nextV, higher, nextHigher)
	}
}

func checkGateOracle(t *testing.T, curV int, cfg model.GateConfig, in model.GateInput, fire bool, nextV int) {
	t.Helper()
	added, _ := model.SumFindingsWeight(in.Findings, cfg.Weights)
	v := big.NewInt(int64(curV))
	v.Mul(v, big.NewInt(int64(cfg.LeakNum)))
	v.Quo(v, big.NewInt(int64(cfg.LeakDen)))
	v.Add(v, big.NewInt(int64(added)))
	vPrime := v.Uint64()
	wantFire := gateRequiresReview(cfg, in, vPrime)
	if fire != wantFire {
		t.Fatalf("gate oracle mismatch: got fire=%v, want %v (v'=%d)", fire, wantFire, vPrime)
	}
	if !fire && uint64(nextV) != vPrime {
		t.Fatalf("unfired nextV=%d, want v'=%d", nextV, vPrime)
	}
}

func gateRequiresReview(cfg model.GateConfig, in model.GateInput, vPrime uint64) bool {
	return in.HasBinary || in.TouchesKvasirTOML || in.OverlapsRiskPaths ||
		in.Mode != model.ModeCruise || in.Round > 1 ||
		in.SliceLOC > cfg.MaxUnverifiedLOC || in.SliceFiles > cfg.MaxUnverifiedFiles ||
		vPrime >= uint64(cfg.Threshold)
}
