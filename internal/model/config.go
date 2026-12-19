package model

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"slices"
)

// Priority carries WSJF dispatch parameters for a Handoff (PROTOCOL-V2.md §3, KV-12).
type Priority struct {
	CostOfDelay int `json:"cost_of_delay"`
	DurationEst int `json:"duration_est"`
}

// Validate enforces KV-12 bounds: cost_of_delay >= 0 and duration_est >= 1.
func (p Priority) Validate() error {
	if p.CostOfDelay < 0 {
		return fmt.Errorf("priority.cost_of_delay must be >= 0 (got %d)", p.CostOfDelay)
	}
	if p.DurationEst < 1 {
		return fmt.Errorf("priority.duration_est must be >= 1 (got %d)", p.DurationEst)
	}
	return nil
}

// CompareWSJF compares p and other by exact rational ratio cost_of_delay / duration_est
// using 128-bit unsigned multiplication to prevent int64 overflow (GR-10, KV-12).
// Returns +1 if p > other, -1 if p < other, 0 if equal.
func (p Priority) CompareWSJF(other Priority) int {
	lhi, llo := bits.Mul64(uint64(max(p.CostOfDelay, 0)), uint64(max(other.DurationEst, 0)))
	rhi, rlo := bits.Mul64(uint64(max(other.CostOfDelay, 0)), uint64(max(p.DurationEst, 0)))
	if c := cmp.Compare(lhi, rhi); c != 0 {
		return c
	}
	return cmp.Compare(llo, rlo)
}

// FamilyConfig defines [families.<id>] in kvasir.toml (KV-06).
type FamilyConfig struct {
	MaxWIP  int      `json:"max_wip" toml:"max_wip"`
	WakeCmd []string `json:"wake_cmd" toml:"wake_cmd"`
}

// RolesConfig defines [roles] default ranked failover lists in kvasir.toml (KV-06).
type RolesConfig struct {
	Implement []FamilyID `json:"implement" toml:"implement"`
	Verify    []FamilyID `json:"verify" toml:"verify"`
	Tiebreak  []FamilyID `json:"tiebreak" toml:"tiebreak"`
}

// ForKind returns the role family ranking for kind.
func (r RolesConfig) ForKind(kind HandoffKind) []FamilyID {
	switch kind {
	case KindImplement:
		return r.Implement
	case KindVerify:
		return r.Verify
	case KindTiebreak:
		return r.Tiebreak
	default:
		return nil
	}
}

// CapabilityConfig defines optional [capabilities.<tag>] overrides in kvasir.toml (KV-06).
type CapabilityConfig struct {
	Implement   []FamilyID `json:"implement,omitzero" toml:"implement"`
	Verify      []FamilyID `json:"verify,omitzero" toml:"verify"`
	Tiebreak    []FamilyID `json:"tiebreak,omitzero" toml:"tiebreak"`
	MinEvidence *Evidence  `json:"min_evidence,omitzero" toml:"min_evidence"`
}

// ForKind returns the capability-specific family list for kind (empty if not overridden).
func (c CapabilityConfig) ForKind(kind HandoffKind) []FamilyID {
	switch kind {
	case KindImplement:
		return c.Implement
	case KindVerify:
		return c.Verify
	case KindTiebreak:
		return c.Tiebreak
	default:
		return nil
	}
}

// VerifyConfig defines optional [verify] settings in kvasir.toml (KV-06, KV-10).
type VerifyConfig struct {
	TestPaths []TestPathPattern `json:"test_paths" toml:"test_paths"`
}

// LimitsConfig defines [limits] positive integer ceilings in kvasir.toml (KV-06).
type LimitsConfig struct {
	MaxActiveStimuli     int   `json:"max_active_stimuli" toml:"max_active_stimuli"`
	MaxWIPPerStimulus    int   `json:"max_wip_per_stimulus" toml:"max_wip_per_stimulus"`
	MaxSlicesPerStimulus int   `json:"max_slices_per_stimulus" toml:"max_slices_per_stimulus"`
	DefaultClaimTTLS     int64 `json:"default_claim_ttl_s" toml:"default_claim_ttl_s"`
	LeaseCapS            int64 `json:"lease_cap_s" toml:"lease_cap_s"`
	MaxRenewals          int   `json:"max_renewals" toml:"max_renewals"`
	DefaultMaxRounds     int   `json:"default_max_rounds" toml:"default_max_rounds"`
	HardMaxRounds        int   `json:"hard_max_rounds" toml:"hard_max_rounds"`
	MaxReoffers          int   `json:"max_reoffers" toml:"max_reoffers"`
	BaseBackoffS         int64 `json:"base_backoff_s" toml:"base_backoff_s"`
	WakeGraceS           int64 `json:"wake_grace_s" toml:"wake_grace_s"`
	IntegrationTimeoutS  int64 `json:"integration_timeout_s" toml:"integration_timeout_s"`
	DrainTriggerReoffers int   `json:"drain_trigger_reoffers" toml:"drain_trigger_reoffers"`
}

// Validate enforces KV-06 positive integer limits and ordering constraints.
func (l LimitsConfig) Validate() error {
	if !l.allPositive() {
		return errors.New("all [limits] fields must be positive integers")
	}
	if l.DefaultClaimTTLS > l.LeaseCapS {
		return fmt.Errorf("limits.default_claim_ttl_s (%d) must be <= limits.lease_cap_s (%d)", l.DefaultClaimTTLS, l.LeaseCapS)
	}
	if l.DefaultMaxRounds > l.HardMaxRounds {
		return fmt.Errorf("limits.default_max_rounds (%d) must be <= limits.hard_max_rounds (%d)", l.DefaultMaxRounds, l.HardMaxRounds)
	}
	return nil
}

func (l LimitsConfig) allPositive() bool {
	vals := [13]int64{
		int64(l.MaxActiveStimuli),
		int64(l.MaxWIPPerStimulus),
		int64(l.MaxSlicesPerStimulus),
		l.DefaultClaimTTLS,
		l.LeaseCapS,
		int64(l.MaxRenewals),
		int64(l.DefaultMaxRounds),
		int64(l.HardMaxRounds),
		int64(l.MaxReoffers),
		l.BaseBackoffS,
		l.WakeGraceS,
		l.IntegrationTimeoutS,
		int64(l.DrainTriggerReoffers),
	}
	for _, v := range vals {
		if v <= 0 {
			return false
		}
	}
	return true
}

// Config models kvasir.toml after KV-06 parsing and validation.
// Note: holdout_cmd MUST NEVER appear in Config / kvasir.toml (KV-06).
type Config struct {
	TargetBranch      string                          `json:"target_branch" toml:"target_branch"`
	IntegrationCmd    []string                        `json:"integration_cmd" toml:"integration_cmd"`
	NotifyCmd         []string                        `json:"notify_cmd,omitzero" toml:"notify_cmd"`
	RiskPaths         []ScopeEntry                    `json:"risk_paths" toml:"risk_paths"`
	RiskMinEvidence   *Evidence                       `json:"risk_min_evidence,omitzero" toml:"risk_min_evidence"`
	VerifyMinEvidence *Evidence                       `json:"verify_min_evidence,omitzero" toml:"verify_min_evidence"`
	Verify            VerifyConfig                    `json:"verify" toml:"verify"`
	Limits            LimitsConfig                    `json:"limits" toml:"limits"`
	Gate              GateConfig                      `json:"gate" toml:"gate"`
	Families          map[FamilyID]FamilyConfig       `json:"families" toml:"families"`
	Roles             RolesConfig                     `json:"roles" toml:"roles"`
	Capabilities      map[Capability]CapabilityConfig `json:"capabilities,omitzero" toml:"capabilities"`
}

// EffectiveRiskMinEvidence returns risk_min_evidence or KV-06 default ("reproduced", "automated").
func (c Config) EffectiveRiskMinEvidence() Evidence {
	if c.RiskMinEvidence != nil {
		return *c.RiskMinEvidence
	}
	return DefaultRiskEvidenceFloor
}

// EffectiveVerifyMinEvidence returns verify_min_evidence or KV-06 default ("read", "none").
func (c Config) EffectiveVerifyMinEvidence() Evidence {
	if c.VerifyMinEvidence != nil {
		return *c.VerifyMinEvidence
	}
	return DefaultVerifyEvidenceFloor
}

// Ranked resolves ranked(capability, kind) per KV-06, returning a defensive copy.
func (c Config) Ranked(capability Capability, kind HandoffKind) []FamilyID {
	if ov, ok := c.Capabilities[capability]; ok {
		if list := ov.ForKind(kind); len(list) > 0 {
			out := make([]FamilyID, len(list))
			copy(out, list)
			return out
		}
	}
	base := c.Roles.ForKind(kind)
	out := make([]FamilyID, len(base))
	copy(out, base)
	return out
}

// MinEvidenceFor computes min_evidence(h) for (kind, capability, overlapsRisk) under KV-09.
func (c Config) MinEvidenceFor(kind HandoffKind, capability Capability, overlapsRisk bool) Evidence {
	var capFloor *Evidence
	if ov, ok := c.Capabilities[capability]; ok {
		capFloor = ov.MinEvidence
	}
	return MinEvidence(kind, capFloor, overlapsRisk, c.EffectiveRiskMinEvidence(), c.EffectiveVerifyMinEvidence())
}

// Validate checks every KV-06 configuration invariant against expectedTargetBranch (if non-empty).
func (c Config) Validate(expectedTargetBranch string) error {
	if err := c.validateCoreFields(expectedTargetBranch); err != nil {
		return err
	}
	if err := c.validateFamilies(); err != nil {
		return err
	}
	if err := c.validateRolesAndCapabilities(); err != nil {
		return err
	}
	if err := c.Gate.Validate(); err != nil {
		return err
	}
	return c.Limits.Validate()
}

func (c Config) validateCoreFields(expectedTargetBranch string) error {
	if c.TargetBranch == "" {
		return errors.New("target_branch must not be empty")
	}
	if expectedTargetBranch != "" && c.TargetBranch != expectedTargetBranch {
		return fmt.Errorf("kvasir.toml target_branch %q does not match bus.target_branch %q", c.TargetBranch, expectedTargetBranch)
	}
	if len(c.IntegrationCmd) == 0 || c.IntegrationCmd[0] == "" {
		return errors.New("integration_cmd must be non-empty")
	}
	if len(c.NotifyCmd) > 0 && c.NotifyCmd[0] == "" {
		return errors.New("notify_cmd[0] must not be empty when notify_cmd is set")
	}
	return c.validateEvidenceDefaults()
}

func (c Config) validateEvidenceDefaults() error {
	if c.RiskMinEvidence != nil && !c.RiskMinEvidence.Valid() {
		return fmt.Errorf("invalid risk_min_evidence %+v", *c.RiskMinEvidence)
	}
	if c.VerifyMinEvidence != nil && !c.VerifyMinEvidence.Valid() {
		return fmt.Errorf("invalid verify_min_evidence %+v", *c.VerifyMinEvidence)
	}
	for i := range c.RiskPaths {
		if !c.RiskPaths[i].Valid() {
			return errors.New("risk_paths contains an unvalidated ScopeEntry")
		}
	}
	for i := range c.Verify.TestPaths {
		if !c.Verify.TestPaths[i].Valid() {
			return errors.New("verify.test_paths contains an unvalidated TestPathPattern")
		}
	}
	return nil
}

func (c Config) validateFamilies() error {
	if len(c.Families) < 2 {
		return fmt.Errorf("kvasir.toml must define >= 2 families (got %d)", len(c.Families))
	}
	for _, id := range slices.Sorted(maps.Keys(c.Families)) {
		fam := c.Families[id]
		if id == "" || Actor(id) == ActorHuman || Actor(id) == ActorBus {
			return fmt.Errorf("invalid family id %q", id)
		}
		if fam.MaxWIP < 1 {
			return fmt.Errorf("families.%s.max_wip must be >= 1 (got %d)", id, fam.MaxWIP)
		}
		if len(fam.WakeCmd) == 0 || fam.WakeCmd[0] == "" {
			return fmt.Errorf("families.%s.wake_cmd must be non-empty", id)
		}
	}
	return nil
}

func (c Config) validateRolesAndCapabilities() error {
	minVerifyLen := 1
	if len(c.RiskPaths) > 0 {
		minVerifyLen = 2
	}
	if err := c.validateFamilyList("roles.implement", c.Roles.Implement, 1); err != nil {
		return err
	}
	if err := c.validateFamilyList("roles.verify", c.Roles.Verify, minVerifyLen); err != nil {
		return err
	}
	if err := c.validateFamilyList("roles.tiebreak", c.Roles.Tiebreak, 1); err != nil {
		return err
	}
	for _, tag := range slices.Sorted(maps.Keys(c.Capabilities)) {
		capCfg := c.Capabilities[tag]
		if err := c.validateCapabilityOverride(tag, capCfg, minVerifyLen); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) validateCapabilityOverride(tag Capability, capCfg CapabilityConfig, minVerifyLen int) error {
	if tag == "" {
		return errors.New("capabilities key must not be empty")
	}
	if capCfg.MinEvidence != nil && !capCfg.MinEvidence.Valid() {
		return fmt.Errorf("capabilities.%s.min_evidence is invalid", tag)
	}
	if len(capCfg.Implement) > 0 {
		if err := c.validateFamilyList("capabilities."+string(tag)+".implement", capCfg.Implement, 1); err != nil {
			return err
		}
	}
	if len(capCfg.Verify) > 0 {
		if err := c.validateFamilyList("capabilities."+string(tag)+".verify", capCfg.Verify, minVerifyLen); err != nil {
			return err
		}
	}
	if len(capCfg.Tiebreak) > 0 {
		if err := c.validateFamilyList("capabilities."+string(tag)+".tiebreak", capCfg.Tiebreak, 1); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) validateFamilyList(field string, list []FamilyID, minLen int) error {
	if len(list) < minLen {
		return fmt.Errorf("%s must contain >= %d registered families (got %d)", field, minLen, len(list))
	}
	seen := make(map[FamilyID]struct{}, len(list))
	for _, f := range list {
		if _, ok := c.Families[f]; !ok {
			return fmt.Errorf("%s references unregistered family %q", field, f)
		}
		if _, dup := seen[f]; dup {
			return fmt.Errorf("%s contains duplicate family %q", field, f)
		}
		seen[f] = struct{}{}
	}
	return nil
}
