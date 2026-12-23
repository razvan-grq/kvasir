// Package model defines Kvasir Protocol 0.2.0's pure, zero-IO domain types,
// algebraic evidence lattice (KV-09), review gate (KV-07),
// zero-allocation lexical path scopes (KV-10), and review-gate predicates (KV-18).
package model

import "fmt"

// Distinct defined identifier types (Poka-Yoke Rung 1 Contact control:
// transposing typed StimulusID, HandoffID, FamilyID, or Capability values fails to compile;
// untyped string literals remain assignable in Go).
type (
	// StimulusID identifies a stimulus thread (e.g. "STM-0001").
	StimulusID string
	// HandoffID identifies a delegated handoff record.
	HandoffID string
	// FamilyID identifies a registered vendor-isolated AI model family (e.g. "claude", "gemini"),
	// never a single model variant (CS-09, KV-02, KV-06).
	FamilyID string
	// Capability names a routing capability tag in kvasir.toml (e.g. "core").
	Capability string
	// DedupeKey provides per-(StimulusID, DedupeKey) delegate idempotency (KV-11).
	DedupeKey string
	// CommitHash represents a git commit object ID.
	CommitHash string
	// Actor identifies the caller of a bus verb (a FamilyID, ActorHuman, or ActorBus).
	Actor string
	// ClaimEpoch is a monotonically non-decreasing fencing token per handoff (KV-13).
	ClaimEpoch uint64
	// Seq is the bus-wide contiguous event sequence number (1, 2, ...; KV-04).
	Seq uint64
)

const (
	// ActorHuman represents the human operator on human-gated transitions (resume, reset, escalate).
	ActorHuman Actor = "human"
	// ActorBus represents internal bus transitions (expire, automatic metastable drain reset).
	ActorBus Actor = "bus"
)

// FamilyActor converts a FamilyID into a verb Actor.
func FamilyActor(f FamilyID) Actor {
	return Actor(f)
}

// Mode represents the bus-wide operating mode (KV-07).
type Mode string

// Valid bus operating modes (KV-07).
const (
	ModeCruise   Mode = "cruise"
	ModeStrict   Mode = "strict"
	ModeIncident Mode = "incident"
)

// Valid reports whether m is a legal protocol operating mode.
func (m Mode) Valid() bool {
	switch m {
	case ModeCruise, ModeStrict, ModeIncident:
		return true
	default:
		return false
	}
}

// MarshalText rejects invalid Mode values before JSON/TOML encoding.
func (m Mode) MarshalText() ([]byte, error) {
	if !m.Valid() {
		return nil, fmt.Errorf("invalid mode %q", m)
	}
	return []byte(m), nil
}

// UnmarshalText validates Mode at JSON/TOML decode boundaries.
func (m *Mode) UnmarshalText(text []byte) error {
	v := Mode(text)
	if !v.Valid() {
		return fmt.Errorf("invalid mode %q", text)
	}
	*m = v
	return nil
}

// StimulusStatus represents the lifecycle state of a Stimulus (PROTOCOL-V2.md §3, §4.2).
type StimulusStatus string

// Valid stimulus lifecycle statuses (PROTOCOL-V2.md §3, §4.2).
const (
	StimulusActive    StimulusStatus = "active"
	StimulusSettled   StimulusStatus = "settled"
	StimulusEscalated StimulusStatus = "escalated"
)

// Valid reports whether s is a legal stimulus status.
func (s StimulusStatus) Valid() bool {
	switch s {
	case StimulusActive, StimulusSettled, StimulusEscalated:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether s is an absorbing terminal state (KV-22).
func (s StimulusStatus) IsTerminal() bool {
	return s == StimulusSettled || s == StimulusEscalated
}

// MarshalText rejects invalid StimulusStatus values before encoding.
func (s StimulusStatus) MarshalText() ([]byte, error) {
	if !s.Valid() {
		return nil, fmt.Errorf("invalid stimulus status %q", s)
	}
	return []byte(s), nil
}

// UnmarshalText validates StimulusStatus at decode boundaries.
func (s *StimulusStatus) UnmarshalText(text []byte) error {
	v := StimulusStatus(text)
	if !v.Valid() {
		return fmt.Errorf("invalid stimulus status %q", text)
	}
	*s = v
	return nil
}

// HandoffStatus represents the lifecycle state of a Handoff (PROTOCOL-V2.md §3, §4.1).
type HandoffStatus string

// Valid handoff lifecycle statuses (PROTOCOL-V2.md §3, §4.1).
const (
	HandoffReady     HandoffStatus = "ready"
	HandoffClaimed   HandoffStatus = "claimed"
	HandoffAsked     HandoffStatus = "asked"
	HandoffDelivered HandoffStatus = "delivered"
	HandoffSettled   HandoffStatus = "settled"
	HandoffEscalated HandoffStatus = "escalated"
	HandoffDLQ       HandoffStatus = "dlq"
)

// Valid reports whether s is a legal handoff status.
func (s HandoffStatus) Valid() bool {
	switch s {
	case HandoffReady, HandoffClaimed, HandoffAsked, HandoffDelivered, HandoffSettled, HandoffEscalated, HandoffDLQ:
		return true
	default:
		return false
	}
}

// IsOpen reports whether the work of s is still to be done ({ready, claimed, asked}).
func (s HandoffStatus) IsOpen() bool {
	return s == HandoffReady || s == HandoffClaimed || s == HandoffAsked
}

// IsActive reports whether s is non-terminal ({ready, claimed, asked, delivered}).
func (s HandoffStatus) IsActive() bool {
	return s.IsOpen() || s == HandoffDelivered
}

// IsTerminal reports whether s is an absorbing terminal state ({settled, escalated, dlq}; KV-22).
func (s HandoffStatus) IsTerminal() bool {
	return s == HandoffSettled || s == HandoffEscalated || s == HandoffDLQ
}

// PhaseRank returns the KV-23 multiset potential phase rank (asked=3, ready=2, claimed=1, delivered=0).
func (s HandoffStatus) PhaseRank() int {
	switch s {
	case HandoffAsked:
		return 3
	case HandoffReady:
		return 2
	case HandoffClaimed:
		return 1
	case HandoffDelivered, HandoffSettled, HandoffEscalated, HandoffDLQ:
		return 0
	default:
		return 0
	}
}

// MarshalText rejects invalid HandoffStatus values before encoding.
func (s HandoffStatus) MarshalText() ([]byte, error) {
	if !s.Valid() {
		return nil, fmt.Errorf("invalid handoff status %q", s)
	}
	return []byte(s), nil
}

// UnmarshalText validates HandoffStatus at decode boundaries.
func (s *HandoffStatus) UnmarshalText(text []byte) error {
	v := HandoffStatus(text)
	if !v.Valid() {
		return fmt.Errorf("invalid handoff status %q", text)
	}
	*s = v
	return nil
}

// HandoffKind classifies root implementation slices vs child review handoffs (KV-11).
type HandoffKind string

// Valid handoff kinds (KV-11).
const (
	KindImplement HandoffKind = "implement"
	KindVerify    HandoffKind = "verify"
	KindTiebreak  HandoffKind = "tiebreak"
)

// Valid reports whether k is a legal handoff kind.
func (k HandoffKind) Valid() bool {
	switch k {
	case KindImplement, KindVerify, KindTiebreak:
		return true
	default:
		return false
	}
}

// IsReview reports whether k is verify or tiebreak.
func (k HandoffKind) IsReview() bool {
	return k == KindVerify || k == KindTiebreak
}

// StageRank returns the KV-23 stage number (implement=0, verify=1, tiebreak=2).
func (k HandoffKind) StageRank() int {
	switch k {
	case KindImplement:
		return 0
	case KindVerify:
		return 1
	case KindTiebreak:
		return 2
	default:
		return 0
	}
}

// MarshalText rejects invalid HandoffKind values before encoding.
func (k HandoffKind) MarshalText() ([]byte, error) {
	if !k.Valid() {
		return nil, fmt.Errorf("invalid handoff kind %q", k)
	}
	return []byte(k), nil
}

// UnmarshalText validates HandoffKind at decode boundaries.
func (k *HandoffKind) UnmarshalText(text []byte) error {
	v := HandoffKind(text)
	if !v.Valid() {
		return fmt.Errorf("invalid handoff kind %q", text)
	}
	*k = v
	return nil
}

// Verdict represents a review handoff's decision (KV-17, KV-18).
type Verdict string

// Valid review verdicts (KV-17, KV-18).
const (
	VerdictApprove Verdict = "approve"
	VerdictReject  Verdict = "reject"
)

// Valid reports whether v is a legal review verdict.
func (v Verdict) Valid() bool {
	return v == VerdictApprove || v == VerdictReject
}

// MarshalText rejects invalid Verdict values before encoding.
func (v Verdict) MarshalText() ([]byte, error) {
	if !v.Valid() {
		return nil, fmt.Errorf("invalid verdict %q", v)
	}
	return []byte(v), nil
}

// UnmarshalText validates Verdict at decode boundaries.
func (v *Verdict) UnmarshalText(text []byte) error {
	parsed := Verdict(text)
	if !parsed.Valid() {
		return fmt.Errorf("invalid verdict %q", text)
	}
	*v = parsed
	return nil
}

// Severity classifies a Finding's impact (KV-25).
type Severity string

// Valid finding severities (KV-25).
const (
	SeverityLow    Severity = "low"
	SeverityMedium Severity = "medium"
	SeverityHigh   Severity = "high"
)

// Valid reports whether s is a legal finding severity.
func (s Severity) Valid() bool {
	switch s {
	case SeverityLow, SeverityMedium, SeverityHigh:
		return true
	default:
		return false
	}
}

// MarshalText rejects invalid Severity values before encoding.
func (s Severity) MarshalText() ([]byte, error) {
	if !s.Valid() {
		return nil, fmt.Errorf("invalid severity %q", s)
	}
	return []byte(s), nil
}

// UnmarshalText validates Severity at decode boundaries.
func (s *Severity) UnmarshalText(text []byte) error {
	parsed := Severity(text)
	if !parsed.Valid() {
		return fmt.Errorf("invalid severity %q", text)
	}
	*s = parsed
	return nil
}

// Verb names one of the 15 state-mutating protocol verbs logged in events.jsonl (KV-25).
type Verb string

// Valid KV-25 protocol verbs recorded in events.jsonl.
const (
	VerbOpen     Verb = "open"
	VerbDelegate Verb = "delegate"
	VerbClaim    Verb = "claim"
	VerbRenew    Verb = "renew"
	VerbDeliver  Verb = "deliver"
	VerbRelease  Verb = "release"
	VerbFail     Verb = "fail"
	VerbExpire   Verb = "expire"
	VerbAsk      Verb = "ask"
	VerbAnswer   Verb = "answer"
	VerbRework   Verb = "rework"
	VerbLand     Verb = "land"
	VerbEscalate Verb = "escalate"
	VerbHalt     Verb = "halt"
	VerbResume   Verb = "resume"
	VerbReset    Verb = "reset"
)

// Valid reports whether v is one of the KV-25 verbs.
func (v Verb) Valid() bool {
	switch v {
	case VerbOpen, VerbDelegate, VerbClaim, VerbRenew, VerbDeliver,
		VerbRelease, VerbFail, VerbExpire, VerbAsk, VerbAnswer, VerbRework,
		VerbLand, VerbEscalate, VerbHalt, VerbResume, VerbReset:
		return true
	default:
		return false
	}
}

// MarshalText rejects invalid Verb values before encoding.
func (v Verb) MarshalText() ([]byte, error) {
	if !v.Valid() {
		return nil, fmt.Errorf("invalid verb %q", v)
	}
	return []byte(v), nil
}

// UnmarshalText validates Verb at decode boundaries.
func (v *Verb) UnmarshalText(text []byte) error {
	parsed := Verb(text)
	if !parsed.Valid() {
		return fmt.Errorf("invalid verb %q", text)
	}
	*v = parsed
	return nil
}

// EventStatus represents the union of valid handoff, stimulus, and mode statuses in Event.
type EventStatus string

// Valid reports whether s is a valid status literal for Event.FromStatus/ToStatus.
func (s EventStatus) Valid() bool {
	return HandoffStatus(s).Valid() || StimulusStatus(s).Valid() || Mode(s).Valid()
}

// MarshalText rejects invalid EventStatus values before encoding.
func (s EventStatus) MarshalText() ([]byte, error) {
	if !s.Valid() {
		return nil, fmt.Errorf("invalid event status %q", s)
	}
	return []byte(s), nil
}

// UnmarshalText validates EventStatus at decode boundaries.
func (s *EventStatus) UnmarshalText(text []byte) error {
	parsed := EventStatus(text)
	if !parsed.Valid() {
		return fmt.Errorf("invalid event status %q", text)
	}
	*s = parsed
	return nil
}
