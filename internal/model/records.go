package model

import "cmp"

// PendingHead records an in-flight single git-ref update under bus.lock crash recovery (KV-03, KV-19).
type PendingHead struct {
	Ref       string     `json:"ref"`
	Commit    CommitHash `json:"commit"`
	HandoffID *HandoffID `json:"handoff_id"`
}

// HaltRecord stores the active incident halt payload in bus.json (KV-08, PROTOCOL-V2.md §3).
type HaltRecord struct {
	Caller FamilyID    `json:"caller"`
	Stm    *StimulusID `json:"stm"`
	Reason string      `json:"reason"`
	Seq    Seq         `json:"seq"`
}

// Bus models .kvasir/bus.json (PROTOCOL-V2.md §3).
type Bus struct {
	Seq          Seq                      `json:"seq"`
	TargetBranch string                   `json:"target_branch"`
	Mode         Mode                     `json:"mode"`
	LastNowNs    int64                    `json:"last_now_ns"`
	DrainUntilNs int64                    `json:"drain_until_ns"`
	ResumedAtNs  int64                    `json:"resumed_at_ns"`
	Gates        map[Capability]GateState `json:"gates"`
	Halt         *HaltRecord              `json:"halt"`
}

// Stimulus models .kvasir/stimuli/<stm>.json (PROTOCOL-V2.md §3).
type Stimulus struct {
	ID               StimulusID     `json:"id"`
	Owner            FamilyID       `json:"owner"`
	Status           StimulusStatus `json:"status"`
	SliceCount       int            `json:"slice_count"`
	TestedCommit     CommitHash     `json:"tested_commit"`
	FailedLandCommit *CommitHash    `json:"failed_land_commit"`
	PendingHead      *PendingHead   `json:"pending_head"`
	CreatedSeq       Seq            `json:"created_seq"`
}

// Handoff models .kvasir/handoffs/<id>.json and .kvasir/dlq/<id>.json (PROTOCOL-V2.md §3).
// Non-nullable slices serialize as [] under encoding/json/v2 even when nil.
type Handoff struct {
	ID               HandoffID     `json:"id"`
	Stm              StimulusID    `json:"stm"`
	ParentID         *HandoffID    `json:"parent_id"`
	DedupeKey        DedupeKey     `json:"dedupe_key"`
	Kind             HandoffKind   `json:"kind"`
	Capability       Capability    `json:"capability"`
	PreferFamily     *FamilyID     `json:"prefer_family"`
	ExcludeFamilies  []FamilyID    `json:"exclude_families"`
	TriedFamilies    []FamilyID    `json:"tried_families"`
	BaseCommit       CommitHash    `json:"base_commit"`
	ReproducerCommit *CommitHash   `json:"reproducer_commit"`
	FailedSettleHead *CommitHash   `json:"failed_settle_head"`
	WriteScope       []ScopeEntry  `json:"write_scope"`
	ReadScope        []ScopeEntry  `json:"read_scope"`
	Priority         Priority      `json:"priority"`
	Round            int           `json:"round"`
	MaxRounds        int           `json:"max_rounds"`
	ChildBudget      int           `json:"child_budget"`
	ReofferCount     int           `json:"reoffer_count"`
	ClaimEpoch       ClaimEpoch    `json:"claim_epoch"`
	LeaseCapS        int64         `json:"lease_cap_s"`
	ClaimTTLS        int64         `json:"claim_ttl_s"`
	ClaimedBy        *FamilyID     `json:"claimed_by"`
	ClaimedAtNs      *int64        `json:"claimed_at_ns"`
	LeaseExpiresAtNs *int64        `json:"lease_expires_at_ns"`
	ReadySinceNs     int64         `json:"ready_since_ns"`
	ReadyAfterNs     int64         `json:"ready_after_ns"`
	RenewCount       int           `json:"renew_count"`
	Status           HandoffStatus `json:"status"`
	RequiresVerify   bool          `json:"requires_verify"`
	Verdict          *Verdict      `json:"verdict"`
	Findings         []Finding     `json:"findings"`
	DeliveredCommit  *CommitHash   `json:"delivered_commit"`
	TouchedWrite     []string      `json:"touched_write"`
	TouchedRead      []string      `json:"touched_read"`
	SliceFiles       int           `json:"slice_files"`
	SliceLOC         int           `json:"slice_loc"`
	Evidence         Evidence      `json:"evidence"`
	CreatedSeq       Seq           `json:"created_seq"`
}

// HandoffPotentialTuple is the 6-component KV-23 Dershowitz-Manna element in Psi(stm)
// for a non-terminal handoff:
//
//	(R_max - round, 2 - stage, child_budget, M_reoffer - reoffer_count, phase, M_renew - renew_count)
type HandoffPotentialTuple [6]int

// PotentialTuple computes the KV-23 6-tuple for an active handoff given hardMaxRounds, maxReoffers, and maxRenewals.
func (h Handoff) PotentialTuple(hardMaxRounds, maxReoffers, maxRenewals int) HandoffPotentialTuple {
	renewRem := 0
	if h.RenewCount <= maxRenewals {
		renewRem = maxRenewals - h.RenewCount
	}
	return HandoffPotentialTuple{
		hardMaxRounds - h.Round,
		2 - h.Kind.StageRank(),
		h.ChildBudget,
		(maxReoffers + 1) - h.ReofferCount,
		h.Status.PhaseRank(),
		renewRem,
	}
}

// Compare returns -1 if t < other, 0 if t == other, or +1 if t > other lexicographically (KV-23).
func (t HandoffPotentialTuple) Compare(other HandoffPotentialTuple) int {
	for i := range t {
		if c := cmp.Compare(t[i], other[i]); c != 0 {
			return c
		}
	}
	return 0
}

// Event models one JSON line in .kvasir/events.jsonl (PROTOCOL-V2.md §7, KV-25).
// Verb-conditional fields use pointers or omitzero where absent on other verbs.
type Event struct {
	Seq          Seq              `json:"seq"`
	TsNs         int64            `json:"ts_ns"`
	Verb         string           `json:"verb"`
	Stm          *StimulusID      `json:"stm"`
	HandoffID    *HandoffID       `json:"handoff_id"`
	Kind         *HandoffKind     `json:"kind"`
	Capability   *Capability      `json:"capability"`
	Actor        Actor            `json:"actor"`
	FromStatus   *string          `json:"from_status"`
	ToStatus     *string          `json:"to_status"`
	Round        *int             `json:"round"`
	ClaimEpoch   *ClaimEpoch      `json:"claim_epoch"`
	ReofferCount *int             `json:"reoffer_count"`
	Mode         Mode             `json:"mode"`
	StmWIP       *int             `json:"stm_wip"`
	FamilyWIP    map[FamilyID]int `json:"family_wip"`

	// claim-only field
	ClaimRank *int `json:"claim_rank,omitzero"`

	// resume-only fields
	HaltConfirmed *bool   `json:"halt_confirmed,omitzero"`
	Reason        *string `json:"reason,omitzero"`

	// deliver, settle & land fields (branch_age_s also on escalate and to_status == "dlq")
	ReadScope          []ScopeEntry `json:"read_scope,omitzero"`
	WriteScope         []ScopeEntry `json:"write_scope,omitzero"`
	TouchedRead        []string     `json:"touched_read,omitzero"`
	TouchedWrite       []string     `json:"touched_write,omitzero"`
	Evidence           *Evidence    `json:"evidence,omitzero"`
	Verdict            *Verdict     `json:"verdict,omitzero"`
	EvidenceStale      *bool        `json:"evidence_stale,omitzero"`
	SetupMs            *int64       `json:"setup_ms,omitzero"`
	WallMs             *int64       `json:"wall_ms,omitzero"`
	TokensIn           *int64       `json:"tokens_in,omitzero"`
	TokensOut          *int64       `json:"tokens_out,omitzero"`
	SliceFiles         *int         `json:"slice_files,omitzero"`
	SliceLOC           *int         `json:"slice_loc,omitzero"`
	FirstPass          *bool        `json:"first_pass,omitzero"`
	BranchAgeS         *int64       `json:"branch_age_s,omitzero"`
	HoldoutPassed      *bool        `json:"holdout_passed,omitzero"`
	HoldoutFailedCount *int         `json:"holdout_failed_count,omitzero"`
	IntegrationPassed  *bool        `json:"integration_passed,omitzero"`
	Findings           []Finding    `json:"findings,omitzero"`
	OpenHighFindings   *int         `json:"open_high_findings,omitzero"`
}
