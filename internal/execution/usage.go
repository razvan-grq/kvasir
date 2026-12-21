package execution

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"math"
	"strconv"
)

const outcomeSchemaVersionV2 = 2

// Allowlisted provider names recorded in persisted usage observations.
const (
	UsageProviderCodex  = "codex"
	UsageProviderClaude = "claude"
	UsageProviderGemini = "gemini"
)

// UsageCoverage reports how completely a provider envelope's expected usage
// counters were validly observed for an attempt.
type UsageCoverage string

// UsageCoverage values distinguish complete provider envelopes, partial
// observations, and unknown usage (no valid counters observed).
const (
	CoverageUnknown  UsageCoverage = "unknown"
	CoveragePartial  UsageCoverage = "partial"
	CoverageComplete UsageCoverage = "complete"
)

// UsageAttribution distinguishes single-turn observations from cumulative
// resumed-session totals and ambiguous multi-event or truncated output.
type UsageAttribution string

// UsageAttribution values prevent consumers from treating cumulative or
// ambiguous counters as incremental single-turn usage.
const (
	AttributionUnknown    UsageAttribution = "unknown"
	AttributionTurn       UsageAttribution = "turn"
	AttributionCumulative UsageAttribution = "cumulative"
	AttributionAmbiguous  UsageAttribution = "ambiguous"
)

// Usage holds bounded, typed, provider-observed usage counters stored in a
// versioned (schema_version=2) outcome record. Every numeric field is a pointer
// where nil means unknown/absent/unsupported and a pointer to 0 means an
// explicitly reported zero. Provider-specific counters are kept separate; no
// estimates, cross-field sums, or model/billing guesses are persisted.
type Usage struct {
	Provider                 string           `json:"provider"`
	Coverage                 UsageCoverage    `json:"coverage"`
	Attribution              UsageAttribution `json:"attribution"`
	InputTokens              *int64           `json:"input_tokens"`
	OutputTokens             *int64           `json:"output_tokens"`
	CachedInputTokens        *int64           `json:"cached_input_tokens"`
	CacheCreationInputTokens *int64           `json:"cache_creation_input_tokens"`
	ReasoningTokens          *int64           `json:"reasoning_tokens"`
	TotalTokens              *int64           `json:"total_tokens"`
	ReportedCostUSD          *float64         `json:"reported_cost_usd"`
	ObservedEvents           int              `json:"observed_events"`
	RejectedEvents           int              `json:"rejected_events"`
}

// HasAnyCounter reports whether at least one numeric usage counter or reported
// cost was validly observed (including explicit zero).
func (u Usage) HasAnyCounter() bool {
	return u.InputTokens != nil ||
		u.OutputTokens != nil ||
		u.CachedInputTokens != nil ||
		u.CacheCreationInputTokens != nil ||
		u.ReasoningTokens != nil ||
		u.TotalTokens != nil ||
		u.ReportedCostUSD != nil
}

func validateUsage(u Usage) error {
	if !isAllowedUsageProvider(u.Provider) {
		return fmt.Errorf("invalid usage provider %q: not in allowlist", u.Provider)
	}
	if !isAllowedUsageCoverage(u.Coverage) {
		return fmt.Errorf("invalid usage coverage %q: not in allowlist", u.Coverage)
	}
	if !isAllowedUsageAttribution(u.Attribution) {
		return fmt.Errorf("invalid usage attribution %q: not in allowlist", u.Attribution)
	}
	if u.ObservedEvents < 0 || u.RejectedEvents < 0 {
		return fmt.Errorf("invalid usage event counts (%d observed, %d rejected): must be non-negative", u.ObservedEvents, u.RejectedEvents)
	}
	if err := validateUsageNumbers(u); err != nil {
		return err
	}
	if err := validateProviderUnsupportedFields(u); err != nil {
		return err
	}
	return validateUsageConsistency(u)
}

func isAllowedUsageProvider(p string) bool {
	switch p {
	case UsageProviderCodex, UsageProviderClaude, UsageProviderGemini:
		return true
	default:
		return false
	}
}

func isAllowedUsageCoverage(c UsageCoverage) bool {
	switch c {
	case CoverageUnknown, CoveragePartial, CoverageComplete:
		return true
	default:
		return false
	}
}

func isAllowedUsageAttribution(a UsageAttribution) bool {
	switch a {
	case AttributionUnknown, AttributionTurn, AttributionCumulative, AttributionAmbiguous:
		return true
	default:
		return false
	}
}

func validateUsageNumbers(u Usage) error {
	for _, field := range []struct {
		name string
		val  *int64
	}{
		{"input_tokens", u.InputTokens},
		{"output_tokens", u.OutputTokens},
		{"cached_input_tokens", u.CachedInputTokens},
		{"cache_creation_input_tokens", u.CacheCreationInputTokens},
		{"reasoning_tokens", u.ReasoningTokens},
		{"total_tokens", u.TotalTokens},
	} {
		if field.val != nil && *field.val < 0 {
			return fmt.Errorf("invalid usage %s %d: must be non-negative", field.name, *field.val)
		}
	}
	if u.ReportedCostUSD != nil {
		c := *u.ReportedCostUSD
		if math.IsNaN(c) || math.IsInf(c, 0) || c < 0 || math.Signbit(c) {
			return fmt.Errorf("invalid usage reported_cost_usd %v: must be finite and non-negative", c)
		}
	}
	return nil
}

func validateProviderUnsupportedFields(u Usage) error {
	switch u.Provider {
	case UsageProviderCodex:
		return requireNilFields(u.Provider,
			nilCheck{"cache_creation_input_tokens", u.CacheCreationInputTokens != nil},
			nilCheck{"total_tokens", u.TotalTokens != nil},
			nilCheck{"reported_cost_usd", u.ReportedCostUSD != nil},
		)
	case UsageProviderClaude:
		return requireNilFields(u.Provider,
			nilCheck{"reasoning_tokens", u.ReasoningTokens != nil},
			nilCheck{"total_tokens", u.TotalTokens != nil},
		)
	case UsageProviderGemini:
		return requireNilFields(u.Provider,
			nilCheck{"cache_creation_input_tokens", u.CacheCreationInputTokens != nil},
			nilCheck{"reported_cost_usd", u.ReportedCostUSD != nil},
		)
	default:
		return fmt.Errorf("invalid usage provider %q: not in allowlist", u.Provider)
	}
}

type nilCheck struct {
	name    string
	present bool
}

func requireNilFields(provider string, checks ...nilCheck) error {
	for _, c := range checks {
		if c.present {
			return fmt.Errorf("invalid usage field %q for provider %q", c.name, provider)
		}
	}
	return nil
}

func validateUsageConsistency(u Usage) error {
	hasAny := u.HasAnyCounter()
	if err := validateUsageCoverageConsistency(u, hasAny); err != nil {
		return err
	}
	return validateUsageEventCount(u, hasAny)
}

func validateUsageEventCount(u Usage, hasAny bool) error {
	if u.ObservedEvents == 0 {
		if hasAny || u.Attribution != AttributionUnknown || u.Coverage != CoverageUnknown {
			return errors.New("invalid usage: zero observed events requires unknown coverage, unknown attribution, and no counters")
		}
		return nil
	}
	if u.ObservedEvents > 1 && u.Attribution != AttributionAmbiguous {
		return fmt.Errorf("invalid usage: %d observed events require ambiguous attribution, got %q", u.ObservedEvents, u.Attribution)
	}
	if u.ObservedEvents == 1 && u.Attribution == AttributionUnknown && hasAny {
		return errors.New("invalid usage: single observed event with counters cannot have unknown attribution")
	}
	return nil
}

func validateUsageCoverageConsistency(u Usage, hasAny bool) error {
	switch u.Coverage {
	case CoverageUnknown:
		if hasAny {
			return errors.New("invalid usage: unknown coverage must not contain counters")
		}
		return nil
	case CoveragePartial:
		if !hasAny {
			return errors.New("invalid usage: partial coverage requires at least one counter")
		}
		return nil
	case CoverageComplete:
		return validateCompleteCoverage(u)
	default:
		return fmt.Errorf("invalid usage coverage %q: not in allowlist", u.Coverage)
	}
}

func validateCompleteCoverage(u Usage) error {
	if u.ObservedEvents != 1 || u.RejectedEvents != 0 {
		return errors.New("invalid usage: complete coverage requires one event with no rejected events")
	}
	if u.Attribution == AttributionAmbiguous || u.Attribution == AttributionUnknown {
		return errors.New("invalid usage: complete coverage requires unambiguous attribution")
	}
	if !hasAllProviderFields(u) {
		return fmt.Errorf("invalid usage: complete coverage missing expected %s counters", u.Provider)
	}
	return nil
}

func hasAllProviderFields(u Usage) bool {
	switch u.Provider {
	case UsageProviderCodex:
		return allInt64Present(u.InputTokens, u.OutputTokens, u.CachedInputTokens, u.ReasoningTokens)
	case UsageProviderClaude:
		return u.ReportedCostUSD != nil && allInt64Present(u.InputTokens, u.OutputTokens, u.CachedInputTokens, u.CacheCreationInputTokens)
	case UsageProviderGemini:
		return allInt64Present(u.InputTokens, u.OutputTokens, u.CachedInputTokens, u.ReasoningTokens, u.TotalTokens)
	default:
		return false
	}
}

func allInt64Present(vals ...*int64) bool {
	for _, v := range vals {
		if v == nil {
			return false
		}
	}
	return true
}

// parseStrictCostToken verifies that a JSON number token decodes to a finite,
// non-negative float64 without overflow, nonzero underflow to zero, or
// negative zero.
func parseStrictCostToken(raw jsontext.Value) error {
	if raw.Kind() == 'n' {
		return nil
	}
	if raw.Kind() != '0' {
		return errors.New("reported_cost_usd must be a JSON number or null")
	}
	if bytes.HasPrefix(raw, []byte("-")) {
		return errors.New("reported_cost_usd must not be negative")
	}
	v, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || !isValidNonNegativeCost(v, raw) {
		return fmt.Errorf("reported_cost_usd %s is out of range, nonfinite, or underflows to zero", string(raw))
	}
	return nil
}

func isValidNonNegativeCost(v float64, raw []byte) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || math.Signbit(v) {
		return false
	}
	return v != 0 || isZeroMantissa(raw)
}

func isZeroMantissa(raw []byte) bool {
	for _, b := range raw {
		if b == 'e' || b == 'E' {
			return true
		}
		if b >= '1' && b <= '9' {
			return false
		}
	}
	return true
}

func checkNullableNonNegativeIntToken(raw jsontext.Value, field string) error {
	if raw.Kind() == 'n' {
		return nil
	}
	if raw.Kind() != '0' {
		return fmt.Errorf("usage field %q must be a JSON integer or null", field)
	}
	if bytes.ContainsAny(raw, ".eE-") {
		return fmt.Errorf("usage field %q must be a non-negative integer without fraction or exponent", field)
	}
	v, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || v < 0 {
		return fmt.Errorf("usage field %q is out of int64 range", field)
	}
	return nil
}
