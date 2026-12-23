package model

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
)

// PendingHead records an in-flight single git-ref update under bus.lock crash recovery (KV-03, KV-19).
type PendingHead struct {
	Ref       string     `json:"ref"`
	Base      CommitHash `json:"base"` // target commit the land started from
	Commit    CommitHash `json:"commit"`
	HandoffID HandoffID  `json:"handoff_id"`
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
	Seq          Seq         `json:"seq"`
	TargetBranch string      `json:"target_branch"`
	Mode         Mode        `json:"mode"`
	LastNowNs    int64       `json:"last_now_ns"`
	DrainUntilNs int64       `json:"drain_until_ns"`
	ResumedAtNs  int64       `json:"resumed_at_ns"`
	Halt         *HaltRecord `json:"halt"`
}

// Stimulus models .kvasir/stimuli/<stm>.json (PROTOCOL-V2.md §3).
type Stimulus struct {
	ID           StimulusID     `json:"id"`
	Owner        FamilyID       `json:"owner"`
	Status       StimulusStatus `json:"status"`
	LandedCommit *CommitHash    `json:"landed_commit"`
	PendingHead  *PendingHead   `json:"pending_head"`
	CreatedSeq   Seq            `json:"created_seq"`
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
	ExcludeVendor    Vendor        `json:"exclude_vendor,omitzero"` // no family of this vendor may claim h (KV-11)
	TriedFamilies    []FamilyID    `json:"tried_families"`
	BaseCommit       CommitHash    `json:"base_commit"`
	ReproducerCommit *CommitHash   `json:"reproducer_commit"`
	FailedLandBase   *CommitHash   `json:"failed_land_base"`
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
	ClaimedVendor    Vendor        `json:"claimed_vendor,omitzero"` // vendor of claimed_by when it claimed (KV-11)
	ClaimedAtNs      *int64        `json:"claimed_at_ns"`
	FirstClaimedSeq  Seq           `json:"first_claimed_seq,omitzero"` // event of the first claim
	LeaseExpiresAtNs *int64        `json:"lease_expires_at_ns"`
	ReadySinceNs     int64         `json:"ready_since_ns"`
	ReadyAfterNs     int64         `json:"ready_after_ns"`
	RenewCount       int           `json:"renew_count"`
	Status           HandoffStatus `json:"status"`
	Complex          bool          `json:"complex"` // needs a second review, from another vendor (KV-11)
	RequiresVerify   bool          `json:"requires_verify"`
	Verdict          *Verdict      `json:"verdict"`
	Findings         []Finding     `json:"findings"`
	DeliveredCommit  *CommitHash   `json:"delivered_commit"`
	TouchedWrite     []string      `json:"touched_write"`
	TouchedRead      []string      `json:"touched_read"`
	SliceFiles       int           `json:"slice_files"`
	SliceLOC         int           `json:"slice_loc"`
	HasBinary        bool          `json:"has_binary,omitzero"`
	Evidence         Evidence      `json:"evidence"`
	CreatedSeq       Seq           `json:"created_seq"`
	Questions        []Question    `json:"questions,omitzero"` // kept across rounds (KV-26)
}

// Question is what a worker asked before it could go on, and the answer (KV-26).
type Question struct {
	ClaimEpoch ClaimEpoch `json:"claim_epoch"`
	Family     FamilyID   `json:"family"`
	Tier       Tier       `json:"tier,omitzero"` // as reported by the worker
	Question   string     `json:"question"`
	Answer     string     `json:"answer,omitzero"`
	AnsweredBy Actor      `json:"answered_by,omitzero"`
}

// Validate checks a stored question, and its answer once it has one (KV-26).
func (q Question) Validate() error {
	switch {
	case isBlankOrPadded(q.Question):
		return errors.New("the question is empty")
	case q.Tier != 0 && !q.Tier.Valid():
		return fmt.Errorf("unknown tier %d", q.Tier)
	case q.AnsweredBy != "" && isBlankOrPadded(q.Answer):
		return errors.New("the answer is empty")
	case q.AnsweredBy == "" && q.Answer != "":
		return errors.New("the answer has no author")
	}
	return nil
}

func isBlankOrPadded(s string) bool { return s == "" || s != strings.TrimSpace(s) }

// ClearClaim removes the holder and the lease, so that nobody holds h (KV-13).
func (h *Handoff) ClearClaim() {
	h.ClaimedBy, h.ClaimedVendor, h.ClaimedAtNs, h.LeaseExpiresAtNs = nil, "", nil, nil
}

// NeedsSecondReview reports whether h is a complex change whose second review has not
// been delegated yet, although the first one has (KV-11, KV-18).
func (h Handoff) NeedsSecondReview() bool { return h.Complex && h.ChildBudget == 1 }

// HandoffPotentialTuple is the 7-component KV-23 Dershowitz-Manna element in Psi(stm)
// for a non-terminal handoff:
//
//	(R_max - round, 2 - stage, child_budget, M_questions - questions, M_reoffer - reoffer_count, phase, M_renew - renew_count)
type HandoffPotentialTuple [7]int

// PotentialTuple computes the KV-23 7-tuple for an active handoff under limits l.
func (h Handoff) PotentialTuple(l LimitsConfig) HandoffPotentialTuple {
	renewRem := 0
	if h.RenewCount <= l.MaxRenewals {
		renewRem = l.MaxRenewals - h.RenewCount
	}
	return HandoffPotentialTuple{
		l.HardMaxRounds - h.Round,
		2 - h.Kind.StageRank(),
		h.ChildBudget,
		l.QuestionLimit() - len(h.Questions),
		(l.MaxReoffers + 1) - h.ReofferCount,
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

// EventHeader carries the fields required on every KV-25 events.jsonl line (§7).
type EventHeader struct {
	Seq          Seq              `json:"seq"`
	TsNs         int64            `json:"ts_ns"`
	Verb         Verb             `json:"verb"`
	Stm          *StimulusID      `json:"stm"`
	HandoffID    *HandoffID       `json:"handoff_id"`
	Kind         *HandoffKind     `json:"kind"`
	Capability   *Capability      `json:"capability"`
	Actor        Actor            `json:"actor"`
	FromStatus   *EventStatus     `json:"from_status"`
	ToStatus     *EventStatus     `json:"to_status"`
	Round        *int             `json:"round"`
	ClaimEpoch   *ClaimEpoch      `json:"claim_epoch"`
	ReofferCount *int             `json:"reoffer_count"`
	Mode         Mode             `json:"mode"`
	StmWIP       *int             `json:"stm_wip"`
	FamilyWIP    map[FamilyID]int `json:"family_wip"`
	ClockShiftNs *int64           `json:"clock_shift_ns,omitzero"`
	ReworkBase   CommitHash       `json:"rework_base,omitzero"`
	Recovered    bool             `json:"recovered,omitzero"`
}

// Event models one JSON line in .kvasir/events.jsonl (PROTOCOL-V2.md §7, KV-25).
// Its MarshalJSON emits the exact required KV-25 field set for Verb (including explicit
// null and [] values where required, never silently dropping them via omitzero).
type Event struct {
	Seq          Seq              `json:"seq"`
	TsNs         int64            `json:"ts_ns"`
	Verb         Verb             `json:"verb"`
	Stm          *StimulusID      `json:"stm"`
	HandoffID    *HandoffID       `json:"handoff_id"`
	Kind         *HandoffKind     `json:"kind"`
	Capability   *Capability      `json:"capability"`
	Actor        Actor            `json:"actor"`
	FromStatus   *EventStatus     `json:"from_status"`
	ToStatus     *EventStatus     `json:"to_status"`
	Round        *int             `json:"round"`
	ClaimEpoch   *ClaimEpoch      `json:"claim_epoch"`
	ReofferCount *int             `json:"reoffer_count"`
	Mode         Mode             `json:"mode"`
	StmWIP       *int             `json:"stm_wip"`
	FamilyWIP    map[FamilyID]int `json:"family_wip"`
	ClockShiftNs *int64           `json:"clock_shift_ns,omitzero"`
	ReworkBase   CommitHash       `json:"rework_base,omitzero"`
	Recovered    bool             `json:"recovered,omitzero"`

	// claim-only field
	ClaimRank *int `json:"claim_rank,omitzero"`

	// ask & answer field
	Question *Question `json:"question,omitzero"`

	// resume (and optional halt) fields
	HaltConfirmed *bool   `json:"halt_confirmed,omitzero"`
	Reason        *string `json:"reason,omitzero"`

	// deliver & land fields (branch_age_s also on escalate and to_status == "dlq")
	ReadScope          []ScopeEntry `json:"read_scope,omitzero"`
	WriteScope         []ScopeEntry `json:"write_scope,omitzero"`
	TouchedRead        []string     `json:"touched_read,omitzero"`
	TouchedWrite       []string     `json:"touched_write,omitzero"`
	Evidence           *Evidence    `json:"evidence,omitzero"`
	Verdict            *Verdict     `json:"verdict,omitzero"`
	LandBase           CommitHash   `json:"land_base,omitzero"` // land only
	SetupMs            *int64       `json:"setup_ms,omitzero"`
	WallMs             *int64       `json:"wall_ms,omitzero"`
	TokensIn           *int64       `json:"tokens_in,omitzero"`
	TokensOut          *int64       `json:"tokens_out,omitzero"`
	SliceFiles         *int         `json:"slice_files,omitzero"`
	SliceLOC           *int         `json:"slice_loc,omitzero"`
	HasBinary          bool         `json:"has_binary,omitzero"`
	FirstPass          *bool        `json:"first_pass,omitzero"`
	BranchAgeS         *int64       `json:"branch_age_s,omitzero"`
	HoldoutPassed      *bool        `json:"holdout_passed,omitzero"`
	HoldoutFailedCount *int         `json:"holdout_failed_count,omitzero"`
	IntegrationPassed  *bool        `json:"integration_passed,omitzero"`
	Findings           []Finding    `json:"findings,omitzero"`
	OpenHighFindings   *int         `json:"open_high_findings,omitzero"`
}

func (e Event) header() EventHeader {
	return EventHeader{
		Seq:          e.Seq,
		TsNs:         e.TsNs,
		Verb:         e.Verb,
		Stm:          e.Stm,
		HandoffID:    e.HandoffID,
		Kind:         e.Kind,
		Capability:   e.Capability,
		Actor:        e.Actor,
		FromStatus:   e.FromStatus,
		ToStatus:     e.ToStatus,
		Round:        e.Round,
		ClaimEpoch:   e.ClaimEpoch,
		ReofferCount: e.ReofferCount,
		Mode:         e.Mode,
		StmWIP:       e.StmWIP,
		FamilyWIP:    e.FamilyWIP,
		ClockShiftNs: e.ClockShiftNs,
		ReworkBase:   e.ReworkBase,
		Recovered:    e.Recovered,
	}
}

type claimEventWire struct {
	EventHeader
	ClaimRank *int `json:"claim_rank"`
}

type questionEventWire struct {
	EventHeader
	Question *Question `json:"question"`
}

type resumeEventWire struct {
	EventHeader
	HaltConfirmed *bool   `json:"halt_confirmed"`
	Reason        *string `json:"reason"`
}

type haltEventWire struct {
	EventHeader
	Reason *string `json:"reason,omitzero"`
}

type branchAgeEventWire struct {
	EventHeader
	BranchAgeS int64 `json:"branch_age_s"`
}

type deliveryFields struct {
	ReadScope          []ScopeEntry `json:"read_scope"`
	WriteScope         []ScopeEntry `json:"write_scope"`
	TouchedRead        []string     `json:"touched_read"`
	TouchedWrite       []string     `json:"touched_write"`
	Evidence           Evidence     `json:"evidence"`
	Verdict            *Verdict     `json:"verdict"`
	SetupMs            int64        `json:"setup_ms"`
	WallMs             int64        `json:"wall_ms"`
	TokensIn           int64        `json:"tokens_in"`
	TokensOut          int64        `json:"tokens_out"`
	SliceFiles         int          `json:"slice_files"`
	SliceLOC           int          `json:"slice_loc"`
	HasBinary          bool         `json:"has_binary,omitzero"`
	FirstPass          bool         `json:"first_pass"`
	BranchAgeS         int64        `json:"branch_age_s"`
	HoldoutPassed      *bool        `json:"holdout_passed"`
	HoldoutFailedCount *int         `json:"holdout_failed_count"`
	IntegrationPassed  *bool        `json:"integration_passed"`
	Findings           []Finding    `json:"findings"`
	OpenHighFindings   int          `json:"open_high_findings"`
}

type deliveryEventWire struct {
	EventHeader
	deliveryFields
}

type landEventWire struct {
	EventHeader
	LandBase CommitHash `json:"land_base,omitzero"`
	deliveryFields
}

func (e Event) deliveryWire() deliveryFields {
	var ev Evidence
	if e.Evidence != nil {
		ev = *e.Evidence
	} else {
		ev = Evidence{Fidelity: FidelityNone, Permanence: PermanenceNone}
	}
	return deliveryFields{
		ReadScope:          e.ReadScope,
		WriteScope:         e.WriteScope,
		TouchedRead:        e.TouchedRead,
		TouchedWrite:       e.TouchedWrite,
		Evidence:           ev,
		Verdict:            e.Verdict,
		SetupMs:            derefInt64(e.SetupMs),
		WallMs:             derefInt64(e.WallMs),
		TokensIn:           derefInt64(e.TokensIn),
		TokensOut:          derefInt64(e.TokensOut),
		SliceFiles:         derefInt(e.SliceFiles),
		SliceLOC:           derefInt(e.SliceLOC),
		HasBinary:          e.HasBinary,
		FirstPass:          derefBool(e.FirstPass),
		BranchAgeS:         derefInt64(e.BranchAgeS),
		HoldoutPassed:      e.HoldoutPassed,
		HoldoutFailedCount: e.HoldoutFailedCount,
		IntegrationPassed:  e.IntegrationPassed,
		Findings:           e.Findings,
		OpenHighFindings:   derefInt(e.OpenHighFindings),
	}
}

// MarshalJSON writes the exact KV-25 §7 key set for e.Verb, preserving explicit nulls and [].
func (e Event) MarshalJSON() ([]byte, error) {
	hdr := e.header()
	switch e.Verb {
	case VerbClaim:
		return json.Marshal(claimEventWire{EventHeader: hdr, ClaimRank: e.ClaimRank})
	case VerbAsk, VerbAnswer:
		return json.Marshal(questionEventWire{EventHeader: hdr, Question: e.Question})
	case VerbResume:
		return json.Marshal(resumeEventWire{EventHeader: hdr, HaltConfirmed: e.HaltConfirmed, Reason: e.Reason})
	case VerbHalt:
		return json.Marshal(haltEventWire{EventHeader: hdr, Reason: e.Reason})
	case VerbLand:
		return json.Marshal(landEventWire{
			EventHeader:    hdr,
			LandBase:       e.LandBase,
			deliveryFields: e.deliveryWire(),
		})
	case VerbDeliver:
		return json.Marshal(deliveryEventWire{
			EventHeader:    hdr,
			deliveryFields: e.deliveryWire(),
		})
	case VerbEscalate:
		return json.Marshal(branchAgeEventWire{EventHeader: hdr, BranchAgeS: derefInt64(e.BranchAgeS)})
	case VerbOpen, VerbDelegate, VerbRenew, VerbRelease, VerbFail, VerbExpire, VerbRework, VerbReset:
		if e.ToStatus != nil && *e.ToStatus == EventStatus(HandoffDLQ) {
			return json.Marshal(branchAgeEventWire{EventHeader: hdr, BranchAgeS: derefInt64(e.BranchAgeS)})
		}
		return json.Marshal(hdr)
	default:
		return json.Marshal(hdr)
	}
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func derefBool(p *bool) bool {
	if p == nil {
		return false
	}
	return *p
}
