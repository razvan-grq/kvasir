package model

import "fmt"

// Fidelity measures how directly a slice or review verified behavior (KV-09: none < read < reproduced < live).
type Fidelity string

// Valid KV-09 fidelity levels ordered none < read < reproduced < live.
const (
	FidelityNone       Fidelity = "none"
	FidelityRead       Fidelity = "read"
	FidelityReproduced Fidelity = "reproduced"
	FidelityLive       Fidelity = "live"
)

// AllFidelities lists all four KV-09 fidelity levels in strictly increasing order.
var AllFidelities = [4]Fidelity{
	FidelityNone,
	FidelityRead,
	FidelityReproduced,
	FidelityLive,
}

// Rank returns the ordinal rank in [0, 3], or -1 if invalid.
func (f Fidelity) Rank() int {
	switch f {
	case FidelityNone:
		return 0
	case FidelityRead:
		return 1
	case FidelityReproduced:
		return 2
	case FidelityLive:
		return 3
	default:
		return -1
	}
}

// Valid reports whether f is one of the four KV-09 fidelity values.
func (f Fidelity) Valid() bool {
	return f.Rank() >= 0
}

// MarshalText rejects invalid Fidelity values before encoding (GR-03).
func (f Fidelity) MarshalText() ([]byte, error) {
	if !f.Valid() {
		return nil, fmt.Errorf("invalid fidelity %q", f)
	}
	return []byte(f), nil
}

// UnmarshalText validates Fidelity at decode boundaries.
func (f *Fidelity) UnmarshalText(text []byte) error {
	parsed := Fidelity(text)
	if !parsed.Valid() {
		return fmt.Errorf("invalid fidelity %q", text)
	}
	*f = parsed
	return nil
}

// Permanence measures how durably verification persists (KV-09: none < manual < automated < runtime).
type Permanence string

// Valid KV-09 permanence levels ordered none < manual < automated < runtime.
const (
	PermanenceNone      Permanence = "none"
	PermanenceManual    Permanence = "manual"
	PermanenceAutomated Permanence = "automated"
	PermanenceRuntime   Permanence = "runtime"
)

// AllPermanences lists all four KV-09 permanence levels in strictly increasing order.
var AllPermanences = [4]Permanence{
	PermanenceNone,
	PermanenceManual,
	PermanenceAutomated,
	PermanenceRuntime,
}

// Rank returns the ordinal rank in [0, 3], or -1 if invalid.
func (p Permanence) Rank() int {
	switch p {
	case PermanenceNone:
		return 0
	case PermanenceManual:
		return 1
	case PermanenceAutomated:
		return 2
	case PermanenceRuntime:
		return 3
	default:
		return -1
	}
}

// Valid reports whether p is one of the four KV-09 permanence values.
func (p Permanence) Valid() bool {
	return p.Rank() >= 0
}

// MarshalText rejects invalid Permanence values before encoding (GR-03).
func (p Permanence) MarshalText() ([]byte, error) {
	if !p.Valid() {
		return nil, fmt.Errorf("invalid permanence %q", p)
	}
	return []byte(p), nil
}

// UnmarshalText validates Permanence at decode boundaries.
func (p *Permanence) UnmarshalText(text []byte) error {
	parsed := Permanence(text)
	if !parsed.Valid() {
		return fmt.Errorf("invalid permanence %q", text)
	}
	*p = parsed
	return nil
}

// Evidence is an element of the 16-point product lattice Fidelity x Permanence (KV-09).
type Evidence struct {
	Fidelity   Fidelity   `json:"fidelity" toml:"fidelity"`
	Permanence Permanence `json:"permanence" toml:"permanence"`
}

var (
	// DefaultImplementEvidenceFloor is the baseline KV-09 floor ("reproduced", "automated") for implement slices.
	DefaultImplementEvidenceFloor = Evidence{Fidelity: FidelityReproduced, Permanence: PermanenceAutomated}
	// DefaultRiskEvidenceFloor is the KV-06 default risk_min_evidence ("reproduced", "automated").
	DefaultRiskEvidenceFloor = Evidence{Fidelity: FidelityReproduced, Permanence: PermanenceAutomated}
	// DefaultVerifyEvidenceFloor is the KV-06 default verify_min_evidence ("read", "none").
	DefaultVerifyEvidenceFloor = Evidence{Fidelity: FidelityRead, Permanence: PermanenceNone}
)

// Valid reports whether both components of e belong to the KV-09 lattice.
func (e Evidence) Valid() bool {
	return e.Fidelity.Valid() && e.Permanence.Valid()
}

// AtLeast reports whether e >= floor in the component-wise product order (KV-09).
// Invalid evidence values always return false.
func (e Evidence) AtLeast(floor Evidence) bool {
	if !e.Valid() || !floor.Valid() {
		return false
	}
	return e.Fidelity.Rank() >= floor.Fidelity.Rank() &&
		e.Permanence.Rank() >= floor.Permanence.Rank()
}

// Join returns the component-wise supremum (least upper bound) of e and other (KV-09).
// Both operands must satisfy Valid().
func (e Evidence) Join(other Evidence) Evidence {
	fid := e.Fidelity
	if other.Fidelity.Rank() > fid.Rank() {
		fid = other.Fidelity
	}
	perm := e.Permanence
	if other.Permanence.Rank() > perm.Rank() {
		perm = other.Permanence
	}
	return Evidence{Fidelity: fid, Permanence: perm}
}

// Meet returns the component-wise infimum (greatest lower bound) of e and other (KV-09).
// Both operands must satisfy Valid().
func (e Evidence) Meet(other Evidence) Evidence {
	fid := e.Fidelity
	if other.Fidelity.Rank() < fid.Rank() {
		fid = other.Fidelity
	}
	perm := e.Permanence
	if other.Permanence.Rank() < perm.Rank() {
		perm = other.Permanence
	}
	return Evidence{Fidelity: fid, Permanence: perm}
}

// MinEvidence computes min_evidence(h) per KV-09:
//   - For implement: join(capMin, ("reproduced", "automated")), raised to join(..., riskMin) if overlapsRisk.
//   - For verify / tiebreak: verifyMin.
func MinEvidence(
	kind HandoffKind,
	capMin *Evidence,
	overlapsRisk bool,
	riskMin Evidence,
	verifyMin Evidence,
) Evidence {
	if kind.IsReview() {
		return verifyMin
	}
	floor := DefaultImplementEvidenceFloor
	if capMin != nil {
		floor = floor.Join(*capMin)
	}
	if overlapsRisk {
		floor = floor.Join(riskMin)
	}
	return floor
}
