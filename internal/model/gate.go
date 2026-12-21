package model

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
)

// Finding records a structured issue reported on deliver (PROTOCOL-V2.md §3, KV-07, KV-25).
type Finding struct {
	ID        string   `json:"id"`
	Path      string   `json:"path"`
	Severity  Severity `json:"severity"`
	Confirmed *bool    `json:"confirmed"`
}

// Validate checks that a Finding carries a non-empty ID and valid Severity.
func (f Finding) Validate() error {
	if f.ID == "" {
		return errors.New("finding id must not be empty")
	}
	if !f.Severity.Valid() {
		return fmt.Errorf("finding %q has invalid severity %q", f.ID, f.Severity)
	}
	return nil
}

// IsOpenHigh reports whether f is a high-severity finding not marked unconfirmed (KV-25 open_high_findings).
func (f Finding) IsOpenHigh() bool {
	if f.Severity != SeverityHigh {
		return false
	}
	return f.Confirmed == nil || *f.Confirmed
}

// CountOpenHighFindings counts findings where IsOpenHigh() holds.
func CountOpenHighFindings(findings []Finding) int {
	n := 0
	for i := range findings {
		if findings[i].IsOpenHigh() {
			n++
		}
	}
	return n
}

// SeverityWeights maps finding severities to positive integer weights (KV-06, KV-07).
type SeverityWeights struct {
	Low    int `json:"low" toml:"low"`
	Medium int `json:"medium" toml:"medium"`
	High   int `json:"high" toml:"high"`
}

// Validate enforces KV-06 positive integer weights.
func (w SeverityWeights) Validate() error {
	if w.Low <= 0 || w.Medium <= 0 || w.High <= 0 {
		return fmt.Errorf("gate severity weights must be positive (got low=%d medium=%d high=%d)", w.Low, w.Medium, w.High)
	}
	return nil
}

// Weight returns the configured positive integer weight for s.
func (w SeverityWeights) Weight(s Severity) (int, error) {
	switch s {
	case SeverityLow:
		return w.Low, nil
	case SeverityMedium:
		return w.Medium, nil
	case SeverityHigh:
		return w.High, nil
	default:
		return 0, fmt.Errorf("unknown severity %q", s)
	}
}

// SumFindingsWeight computes sum_{x in findings} w(sev(x)) without float arithmetic (KV-07).
// Saturates at math.MaxInt rather than wrapping negative (GR-11).
func SumFindingsWeight(findings []Finding, weights SeverityWeights) (int, error) {
	sum := 0
	for i := range findings {
		w, err := weights.Weight(findings[i].Severity)
		if err != nil {
			return 0, err
		}
		if sum > math.MaxInt-w {
			sum = math.MaxInt
			continue
		}
		sum += w
	}
	return sum, nil
}

// GateConfig holds the [gate] integer leaky-integrator parameters from kvasir.toml (KV-06, KV-07).
type GateConfig struct {
	LeakNum            int             `json:"leak_num" toml:"leak_num"`
	LeakDen            int             `json:"leak_den" toml:"leak_den"`
	Threshold          int             `json:"threshold" toml:"threshold"`
	MaxUnverifiedLOC   int             `json:"max_unverified_loc" toml:"max_unverified_loc"`
	MaxUnverifiedFiles int             `json:"max_unverified_files" toml:"max_unverified_files"`
	Weights            SeverityWeights `json:"weights" toml:"weights"`
}

// Validate enforces KV-06 gate configuration bounds.
func (g GateConfig) Validate() error {
	if g.LeakNum < 0 || g.LeakNum >= g.LeakDen {
		return fmt.Errorf("gate leak ratio must satisfy 0 <= leak_num < leak_den (got %d/%d)", g.LeakNum, g.LeakDen)
	}
	if g.Threshold < 0 {
		return fmt.Errorf("gate threshold must be non-negative (got %d)", g.Threshold)
	}
	if g.MaxUnverifiedLOC <= 0 || g.MaxUnverifiedFiles <= 0 {
		return fmt.Errorf("gate unverified caps must be positive (loc=%d files=%d)", g.MaxUnverifiedLOC, g.MaxUnverifiedFiles)
	}
	return g.Weights.Validate()
}

// GateInput captures all inputs to the KV-07 escalation gate on implement deliver.
type GateInput struct {
	Mode              Mode
	Round             int
	SliceLOC          int
	HasBinary         bool
	SliceFiles        int
	TouchesKvasirTOML bool
	OverlapsRiskPaths bool
	Findings          []Finding
}

// GateState stores the per-capability non-negative integer potential v_a in bus.json (PROTOCOL-V2.md §3).
type GateState struct {
	V int `json:"v"`
}

// EvaluateImplementGate evaluates KV-07 on an implement deliver:
//
//	v' = floor((v * leak_num) / leak_den) + sum_{x in findings} w(sev(x))
//
// Fires (requiresVerify=true, nextV=0) when any KV-07 disjunct holds; else returns (false, v').
func EvaluateImplementGate(currentV int, cfg GateConfig, in GateInput) (requiresVerify bool, nextV int, err error) {
	if currentV < 0 {
		return false, 0, fmt.Errorf("current gate potential must be non-negative (got %d)", currentV)
	}
	if err := cfg.Validate(); err != nil {
		return false, 0, err
	}
	added, err := SumFindingsWeight(in.Findings, cfg.Weights)
	if err != nil {
		return false, 0, err
	}
	// The validated ratio is below one, so the double-width product
	// divides to at most currentV. The sum of two nonnegative ints fits uint.
	hi, lo := bits.Mul(uint(currentV), uint(cfg.LeakNum))
	leaked, _ := bits.Div(hi, lo, uint(cfg.LeakDen))
	vPrime := int(min(leaked+uint(added), uint(math.MaxInt)))
	if shouldFireGate(cfg, in, vPrime) {
		return true, 0, nil
	}
	return false, vPrime, nil
}

func shouldFireGate(cfg GateConfig, in GateInput, vPrime int) bool {
	if in.HasBinary || in.TouchesKvasirTOML || in.OverlapsRiskPaths {
		return true
	}
	if in.Mode != ModeCruise || in.Round > 1 {
		return true
	}
	if in.SliceLOC > cfg.MaxUnverifiedLOC || in.SliceFiles > cfg.MaxUnverifiedFiles {
		return true
	}
	return vPrime >= cfg.Threshold
}

// ApplyVerifyRejectGate updates bus.gates[a].v on a verify deliver with verdict == "reject" (KV-07).
func ApplyVerifyRejectGate(currentV int, findings []Finding, weights SeverityWeights) (int, error) {
	if currentV < 0 {
		return 0, fmt.Errorf("current gate potential must be non-negative (got %d)", currentV)
	}
	if err := weights.Validate(); err != nil {
		return 0, err
	}
	added, err := SumFindingsWeight(findings, weights)
	if err != nil {
		return 0, err
	}
	if currentV > math.MaxInt-added {
		return math.MaxInt, nil
	}
	return currentV + added, nil
}
