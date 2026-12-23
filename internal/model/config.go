package model

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"slices"
	"strings"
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
// using 128-bit unsigned multiplication to prevent int64 overflow (KV-12).
// Returns +1 if p > other, -1 if p < other, 0 if equal.
func (p Priority) CompareWSJF(other Priority) int {
	lhi, llo := bits.Mul64(uint64(max(p.CostOfDelay, 0)), uint64(max(other.DurationEst, 0)))
	rhi, rlo := bits.Mul64(uint64(max(other.CostOfDelay, 0)), uint64(max(p.DurationEst, 0)))
	if c := cmp.Compare(lhi, rhi); c != 0 {
		return c
	}
	return cmp.Compare(llo, rlo)
}

// Vendor names who makes a family's model, such as "anthropic". Families that share a
// vendor cannot give the second review of each other's complex changes (KV-11).
type Vendor string

// FamilyConfig defines [families.<id>] in kvasir.toml (KV-06).
//
// A family without WakeCmd is never launched: a person or another tool runs its commands.
//
// WakeTier and Tiers are optional launcher hints outside the frozen KV-06 field list.
// They never change family identity (KV-11, KV-18).
type FamilyConfig struct {
	Vendor   Vendor                `json:"vendor" toml:"vendor"`
	MaxWIP   int                   `json:"max_wip" toml:"max_wip"`
	WakeCmd  []string              `json:"wake_cmd,omitzero" toml:"wake_cmd"`
	WakeTier Tier                  `json:"wake_tier,omitzero" toml:"wake_tier"`
	Tiers    map[string]TierConfig `json:"tiers,omitzero" toml:"tiers"`
}

// Tier is a cost and reasoning gear inside one family (GLOSSARY "Tiers 1 / 2 / 3"):
// 1 fast and cheap mechanical work, 2 daily builder, 3 heavy reasoning.
type Tier int

// Tier values. TierUnset falls back to DefaultWakeTier.
const (
	TierUnset Tier = iota
	Tier1
	Tier2
	Tier3
)

// DefaultWakeTier is the tier a family is woken at when wake_tier is omitted.
const DefaultWakeTier = Tier2

// Valid reports whether t is 1, 2 or 3.
func (t Tier) Valid() bool { return t >= Tier1 && t <= Tier3 }

// TierConfig names the provider model and reasoning effort for one tier
// ([families.<id>.tiers] 1 / 2 / 3). Empty fields keep the provider CLI's default.
type TierConfig struct {
	Model  string `json:"model,omitzero" toml:"model"`
	Effort string `json:"effort,omitzero" toml:"effort"`
}

// EffectiveWakeTier returns wake_tier, or DefaultWakeTier when it is omitted.
func (f FamilyConfig) EffectiveWakeTier() Tier {
	if f.WakeTier == TierUnset {
		return DefaultWakeTier
	}
	return f.WakeTier
}

// Tier returns the model and effort configured for t (zero value if not configured).
func (f FamilyConfig) Tier(t Tier) TierConfig {
	if !t.Valid() {
		return TierConfig{}
	}
	return f.Tiers[string(rune('0'+t))]
}

// validLaunchValue reports whether s is safe to pass as a single provider CLI flag value:
// it must not start with '-' and may only contain ASCII letters, digits and ._:/@[]-
func validLaunchValue(s string) bool {
	return s != "" && s[0] != '-' && strings.Trim(s, launchValueChars) == ""
}

const launchValueChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._:/@[]-"

// Validate checks that model and effort, when set, are safe single CLI flag values.
// field names the config location used in errors.
func (tc TierConfig) Validate(field string) error {
	if tc.Model != "" && !validLaunchValue(tc.Model) {
		return fmt.Errorf("%s.model %q must not start with '-' and may only contain letters, digits and ._:/@[]-", field, tc.Model)
	}
	if tc.Effort != "" && !validLaunchValue(tc.Effort) {
		return fmt.Errorf("%s.effort %q must not start with '-' and may only contain letters, digits and ._:/@[]-", field, tc.Effort)
	}
	return nil
}

func (f FamilyConfig) validateTiers(id FamilyID) error {
	if f.WakeTier != TierUnset && !f.WakeTier.Valid() {
		return fmt.Errorf("families.%s.wake_tier must be 1, 2 or 3 (got %d)", id, f.WakeTier)
	}
	for _, key := range slices.Sorted(maps.Keys(f.Tiers)) {
		if key != "1" && key != "2" && key != "3" {
			return fmt.Errorf("families.%s.tiers key %q must be 1, 2 or 3", id, key)
		}
		if err := f.Tiers[key].Validate(fmt.Sprintf("families.%s.tiers.%s", id, key)); err != nil {
			return err
		}
	}
	return nil
}

// RolesConfig defines [roles] default ranked failover lists in kvasir.toml (KV-06).
type RolesConfig struct {
	Implement []FamilyID `json:"implement" toml:"implement"`
	Verify    []FamilyID `json:"verify" toml:"verify"`
	Tiebreak  []FamilyID `json:"tiebreak" toml:"tiebreak"`
	// Tiers is the optional [roles.tiers] launcher hint: the tier a worker uses per handoff kind.
	Tiers KindTiers `json:"tiers,omitzero" toml:"tiers"`
}

// KindTiers maps handoff kinds to tiers ([roles.tiers]); TierUnset means no preference.
// Rework is the lowest tier an implement handoff runs at from round 2 on.
type KindTiers struct {
	Implement Tier `json:"implement,omitzero" toml:"implement"`
	Rework    Tier `json:"rework,omitzero" toml:"rework"`
	Verify    Tier `json:"verify,omitzero" toml:"verify"`
	Tiebreak  Tier `json:"tiebreak,omitzero" toml:"tiebreak"`
}

// ForKind returns the tier configured for kind, or TierUnset.
func (k KindTiers) ForKind(kind HandoffKind) Tier {
	switch kind {
	case KindImplement:
		return k.Implement
	case KindVerify:
		return k.Verify
	case KindTiebreak:
		return k.Tiebreak
	default:
		return TierUnset
	}
}

func (k KindTiers) validate() error {
	for _, kt := range []struct {
		name string
		t    Tier
	}{{"implement", k.Implement}, {"rework", k.Rework}, {"verify", k.Verify}, {"tiebreak", k.Tiebreak}} {
		if kt.t != TierUnset && !kt.t.Valid() {
			return fmt.Errorf("roles.tiers.%s must be 1, 2 or 3 (got %d)", kt.name, kt.t)
		}
	}
	return nil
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
	// Tier is an optional launcher hint: the tier a worker uses for any handoff with this capability.
	Tier Tier `json:"tier,omitzero" toml:"tier"`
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
	MaxQuestions         *int  `json:"max_questions,omitzero" toml:"max_questions"` // see QuestionLimit
}

const defaultMaxQuestions = 3

// QuestionLimit is how many questions one handoff may ask (KV-26). 0 turns questions off.
func (l LimitsConfig) QuestionLimit() int {
	if l.MaxQuestions == nil {
		return defaultMaxQuestions
	}
	return *l.MaxQuestions
}

// Validate enforces KV-06 positive integer limits and ordering constraints.
func (l LimitsConfig) Validate() error {
	if !l.allPositive() {
		return errors.New("all [limits] fields must be positive integers")
	}
	if l.QuestionLimit() < 0 {
		return errors.New("limits.max_questions must not be negative")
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
	vals := [...]int64{
		int64(l.MaxActiveStimuli),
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
//
// QuickCmd is an optional check that the CLI runs before it delivers an implementation.
// It is outside the KV-06 field list, and the bus does not know about it.
type Config struct {
	TargetBranch      string                          `json:"target_branch" toml:"target_branch"`
	IntegrationCmd    []string                        `json:"integration_cmd" toml:"integration_cmd"`
	QuickCmd          []string                        `json:"quick_cmd,omitzero" toml:"quick_cmd"`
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

// WorkTier resolves the tier family uses for h: capabilities.<capability>.tier, else
// roles.tiers.<kind>, else the family's wake_tier, else 2. An implement handoff in round 2
// or later is raised to roles.tiers.rework if that is higher.
// Owner turns pass nil and get the family's wake tier.
func (c Config) WorkTier(family FamilyID, h *Handoff) Tier {
	wake := c.Families[family].EffectiveWakeTier()
	if h == nil {
		return wake
	}
	tier := cmp.Or(c.Capabilities[h.Capability].Tier, c.Roles.Tiers.ForKind(h.Kind), wake)
	if h.Kind == KindImplement && h.Round > 1 {
		tier = max(tier, c.Roles.Tiers.Rework)
	}
	return tier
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

// BaseEligible returns the families that may claim h, in ranked order and whether or not they
// tried it before (KV-15). It reads the vendors from the current config, so a family that was
// added or changed after h was delegated cannot get around ExcludeVendor.
func (c Config) BaseEligible(h Handoff) []FamilyID {
	return slices.DeleteFunc(slices.Clone(c.Ranked(h.Capability, h.Kind)), func(f FamilyID) bool {
		return slices.Contains(h.ExcludeFamilies, f) || (h.ExcludeVendor != "" && c.Families[f].Vendor == h.ExcludeVendor)
	})
}

// Candidates returns the families that may claim h now, ignoring their load: the preferred
// family first, then the others in ranked order (KV-12).
func (c Config) Candidates(h Handoff) []FamilyID {
	out := slices.DeleteFunc(c.BaseEligible(h), func(f FamilyID) bool { return slices.Contains(h.TriedFamilies, f) })
	if h.PreferFamily != nil {
		if i := slices.Index(out, *h.PreferFamily); i > 0 {
			out = slices.Insert(slices.Delete(out, i, i+1), 0, *h.PreferFamily)
		}
	}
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
	if len(c.QuickCmd) > 0 && c.QuickCmd[0] == "" {
		return errors.New("quick_cmd[0] must not be empty when quick_cmd is set")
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
	for _, id := range slices.Sorted(maps.Keys(c.Families)) {
		fam := c.Families[id]
		if id == "" || Actor(id) == ActorHuman || Actor(id) == ActorBus {
			return fmt.Errorf("invalid family id %q", id)
		}
		if err := fam.validate(id); err != nil {
			return err
		}
	}
	return nil
}

func (f FamilyConfig) validate(id FamilyID) error {
	if f.Vendor == "" {
		return fmt.Errorf("families.%s.vendor is missing: name who makes its model, such as \"anthropic\", \"openai\" or \"google\"", id)
	}
	// One spelling per vendor: "Anthropic" and "anthropic" must not count as two.
	if strings.Trim(string(f.Vendor), "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return fmt.Errorf("families.%s.vendor %q may only contain lowercase letters, digits and -", id, f.Vendor)
	}
	if f.MaxWIP < 1 {
		return fmt.Errorf("families.%s.max_wip must be >= 1 (got %d)", id, f.MaxWIP)
	}
	if len(f.WakeCmd) > 0 && f.WakeCmd[0] == "" {
		return fmt.Errorf("families.%s.wake_cmd[0] must not be empty: omit wake_cmd if the family is never launched", id)
	}
	return f.validateTiers(id)
}

func (c Config) validateRolesAndCapabilities() error {
	for _, kind := range []HandoffKind{KindImplement, KindVerify, KindTiebreak} {
		if err := c.validateFamilyList("roles."+string(kind), c.Roles.ForKind(kind)); err != nil {
			return err
		}
	}
	if err := c.Roles.Tiers.validate(); err != nil {
		return err
	}
	if err := c.validateReviewers("roles", ""); err != nil {
		return err
	}
	for _, tag := range slices.Sorted(maps.Keys(c.Capabilities)) {
		capCfg := c.Capabilities[tag]
		if err := c.validateCapabilityOverride(tag, capCfg); err != nil {
			return err
		}
	}
	return nil
}

func (c CapabilityConfig) validateHints(tag Capability) error {
	if c.Tier != TierUnset && !c.Tier.Valid() {
		return fmt.Errorf("capabilities.%s.tier must be 1, 2 or 3 (got %d)", tag, c.Tier)
	}
	if c.MinEvidence != nil && !c.MinEvidence.Valid() {
		return fmt.Errorf("capabilities.%s.min_evidence is invalid", tag)
	}
	return nil
}

func (c Config) validateCapabilityOverride(tag Capability, capCfg CapabilityConfig) error {
	if tag == "" {
		return errors.New("capabilities key must not be empty")
	}
	if err := capCfg.validateHints(tag); err != nil {
		return err
	}
	field := "capabilities." + string(tag)
	for _, kind := range []HandoffKind{KindImplement, KindVerify, KindTiebreak} {
		if list := capCfg.ForKind(kind); len(list) > 0 {
			if err := c.validateFamilyList(field+"."+string(kind), list); err != nil {
				return err
			}
		}
	}
	return c.validateReviewers(field, tag)
}

// validateReviewers checks that any implementer's change can get a second review from
// another vendor, since any change can turn out to be complex (KV-06, KV-07).
func (c Config) validateReviewers(field string, tag Capability) error {
	reviewers := c.Ranked(tag, KindTiebreak)
	for _, author := range c.Ranked(tag, KindImplement) {
		vendor := c.Families[author].Vendor
		if !slices.ContainsFunc(reviewers, func(r FamilyID) bool { return c.Families[r].Vendor != vendor }) {
			return fmt.Errorf("%s: no tiebreak family can give the second review of a complex change by %q: all of them share its vendor %q", field, author, vendor)
		}
	}
	return nil
}

func (c Config) validateFamilyList(field string, list []FamilyID) error {
	if len(list) == 0 {
		return fmt.Errorf("%s must name at least one registered family", field)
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
