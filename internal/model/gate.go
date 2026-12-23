package model

import (
	"errors"
	"fmt"
)

// Finding records a structured issue reported on deliver (PROTOCOL-V2.md §3, KV-25).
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

// GateConfig holds [gate] from kvasir.toml (KV-06, KV-07).
// Zero files means that every change is complex. ReviewSmall also requires a review of
// simple changes, which any family can give.
type GateConfig struct {
	MaxUnverifiedLOC   int  `json:"max_unverified_loc" toml:"max_unverified_loc"`
	MaxUnverifiedFiles int  `json:"max_unverified_files" toml:"max_unverified_files"`
	ReviewSmall        bool `json:"review_small,omitzero" toml:"review_small"`
}

// Validate enforces KV-06 gate configuration bounds.
func (g GateConfig) Validate() error {
	if g.MaxUnverifiedLOC < 0 || g.MaxUnverifiedFiles < 0 {
		return fmt.Errorf("gate limits must be non-negative (loc=%d files=%d)", g.MaxUnverifiedLOC, g.MaxUnverifiedFiles)
	}
	return nil
}

// GateInput captures all inputs to the KV-07 review gate on implement deliver.
type GateInput struct {
	Mode              Mode
	Round             int
	SliceLOC          int
	HasBinary         bool
	SliceFiles        int
	TouchesKvasirTOML bool
	OverlapsRiskPaths bool
}

// IsComplex reports whether an implementation needs a review from another vendor (KV-07).
func (g GateConfig) IsComplex(in GateInput) bool {
	if in.HasBinary || in.TouchesKvasirTOML || in.OverlapsRiskPaths {
		return true
	}
	if in.Mode != ModeCruise || in.Round > 1 {
		return true
	}
	return in.SliceLOC > g.MaxUnverifiedLOC || in.SliceFiles > g.MaxUnverifiedFiles
}
