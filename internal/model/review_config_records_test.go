package model_test

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func TestReviewGateKV18TruthTable(t *testing.T) {
	t.Parallel()
	pid := model.HandoffID("H-IMPL-1")
	c1 := model.CommitHash("c1")
	vc := model.CommitHash("vc")
	tc := model.CommitHash("tc")
	approve, reject := model.VerdictApprove, model.VerdictReject

	impl := model.Handoff{
		ID:              pid,
		Kind:            model.KindImplement,
		Round:           1,
		Status:          model.HandoffDelivered,
		RequiresVerify:  true,
		DeliveredCommit: &c1,
	}

	// 1. When RequiresVerify == false, even a settled rejecting review does NOT gate settle.
	optImpl := impl
	optImpl.RequiresVerify = false
	rejVerify := makeReview("H-V1", pid, model.KindVerify, 1, c1, model.HandoffSettled, &reject, model.FidelityReproduced, &vc, []string{"tests/repro_test.go"})
	if !model.ReviewGateSatisfied(optImpl, []model.Handoff{rejVerify}) {
		t.Fatal("optional rejecting review must not block settle when requires_verify == false")
	}

	// 2. RequiresVerify == true with settled rejecting verify and no tiebreak -> unsatisfied; reproducer retained.
	if model.ReviewGateSatisfied(impl, []model.Handoff{rejVerify}) {
		t.Fatal("rejecting verify without tiebreak must block settle")
	}
	if rep := model.RejectingReproducerCommit(impl, []model.Handoff{rejVerify}); rep == nil || *rep != vc {
		t.Fatalf("RejectingReproducerCommit = %v, want %q", rep, vc)
	}

	// 3. Reproduced verify reject + read-only tiebreak approve -> OVERRIDDEN (gate unsatisfied!).
	readApproveTB := makeReview("H-T1", pid, model.KindTiebreak, 1, c1, model.HandoffSettled, &approve, model.FidelityRead, &tc, nil)
	if model.ReviewGateSatisfied(impl, []model.Handoff{rejVerify, readApproveTB}) {
		t.Fatal("KV-18: reproduced verify rejection must override read-only tiebreak approval")
	}

	// 4. Reproduced tiebreak approve overrides reproduced verify reject -> satisfied; commits include tc.
	reproApproveTB := readApproveTB
	reproApproveTB.Evidence.Fidelity = model.FidelityReproduced
	if !model.ReviewGateSatisfied(impl, []model.Handoff{rejVerify, reproApproveTB}) {
		t.Fatal("reproduced tiebreak approval must satisfy KV-18")
	}
	if commits := model.ApprovingReviewCommits(impl, []model.Handoff{rejVerify, reproApproveTB}); len(commits) != 1 || commits[0] != tc {
		t.Fatalf("ApprovingReviewCommits = %v, want [%q]", commits, tc)
	}

	// 5. Approving verify + tiebreak in dlq -> falls back to settled approving verify!
	appVerify := makeReview("H-V1", pid, model.KindVerify, 1, c1, model.HandoffSettled, &approve, model.FidelityRead, &vc, nil)
	dlqTB := makeReview("H-T1", pid, model.KindTiebreak, 1, c1, model.HandoffDLQ, nil, model.FidelityNone, nil, nil)
	if !model.ReviewGateSatisfied(impl, []model.Handoff{appVerify, dlqTB}) {
		t.Fatal("dlq tiebreak must fall back to settled approving verify")
	}

	// 6. A complex change needs its settled tiebreak, whatever the verify says.
	noneApproveTB := readApproveTB
	noneApproveTB.Evidence.Fidelity = model.FidelityNone
	impl.Complex = true
	for name, tc := range map[string]struct {
		reviews []model.Handoff
		want    bool
	}{
		"approving verify alone":              {[]model.Handoff{appVerify}, false},
		"tiebreak in dlq":                     {[]model.Handoff{appVerify, dlqTB}, false},
		"approving tiebreak":                  {[]model.Handoff{rejVerify, reproApproveTB}, true},
		"approving tiebreak that ran nothing": {[]model.Handoff{rejVerify, noneApproveTB}, false},
	} {
		if got := model.ReviewGateSatisfied(impl, tc.reviews); got != tc.want {
			t.Errorf("complex change with %s: gate satisfied = %v, want %v", name, got, tc.want)
		}
	}
}

func makeReview(
	id string,
	parent model.HandoffID,
	kind model.HandoffKind,
	round int,
	base model.CommitHash,
	st model.HandoffStatus,
	verdict *model.Verdict,
	fid model.Fidelity,
	deliv *model.CommitHash,
	touched []string,
) model.Handoff {
	return model.Handoff{
		ID:              model.HandoffID(id),
		ParentID:        &parent,
		Kind:            kind,
		Round:           round,
		BaseCommit:      base,
		Status:          st,
		Verdict:         verdict,
		Evidence:        model.Evidence{Fidelity: fid, Permanence: model.PermanenceNone},
		DeliveredCommit: deliv,
		TouchedWrite:    touched,
	}
}

// specConfig returns the example configuration in PROTOCOL-V2.md §2.
func specConfig() model.Config {
	tp1, _ := model.ParseTestPathPattern("**/*_test.go")
	tp2, _ := model.ParseTestPathPattern("tests/**")
	return model.Config{
		TargetBranch:   "main",
		IntegrationCmd: []string{"go", "test", "./..."},
		RiskPaths:      []model.ScopeEntry{model.MustParseScopeEntry("internal/bus/**")},
		Verify:         model.VerifyConfig{TestPaths: []model.TestPathPattern{tp1, tp2}},
		Limits: model.LimitsConfig{
			MaxActiveStimuli:     8,
			DefaultClaimTTLS:     1800,
			LeaseCapS:            7200,
			MaxRenewals:          16,
			DefaultMaxRounds:     2,
			HardMaxRounds:        3,
			MaxReoffers:          3,
			BaseBackoffS:         5,
			WakeGraceS:           15,
			IntegrationTimeoutS:  600,
			DrainTriggerReoffers: 6,
		},
		Gate: sampleGateConfig(),
		Families: map[model.FamilyID]model.FamilyConfig{
			"claude": {Vendor: "anthropic", MaxWIP: 2, WakeCmd: []string{"claude-wake"}},
			"gemini": {Vendor: "google", MaxWIP: 2, WakeCmd: []string{"gemini-wake"}},
		},
		Roles: model.RolesConfig{
			Implement: []model.FamilyID{"gemini", "claude"},
			Verify:    []model.FamilyID{"claude", "gemini"},
			Tiebreak:  []model.FamilyID{"claude", "gemini"},
		},
	}
}

func TestConfigValidationWSJFAndPotentialOrder(t *testing.T) {
	t.Parallel()
	cfg := specConfig()
	if err := cfg.Validate("main"); err != nil {
		t.Fatalf("valid spec §2 config failed: %v", err)
	}

	// KV-12 exact integer WSJF comparison (3/2 > 4/3; 6/4 == 3/2).
	p1 := model.Priority{CostOfDelay: 3, DurationEst: 2}
	p2 := model.Priority{CostOfDelay: 4, DurationEst: 3}
	p3 := model.Priority{CostOfDelay: 6, DurationEst: 4}
	if p1.CompareWSJF(p2) <= 0 || p1.CompareWSJF(p3) != 0 {
		t.Fatalf("WSJF comparison mismatch")
	}

	// KV-23 PotentialTuple strictly decreases on claim -> renew -> deliver.
	hReady := model.Handoff{Kind: model.KindImplement, Round: 1, ChildBudget: 2, Status: model.HandoffReady}
	hClaimed := hReady
	hClaimed.Status = model.HandoffClaimed
	hRenewed := hClaimed
	hRenewed.RenewCount = 1
	hDelivered := hRenewed
	hDelivered.Status = model.HandoffDelivered
	hAsked := hRenewed
	hAsked.Status, hAsked.RenewCount, hAsked.Questions = model.HandoffAsked, 0, []model.Question{{Question: "which?"}}
	hAnswered := hAsked
	hAnswered.Status = model.HandoffReady
	l := cfg.Limits
	if hClaimed.PotentialTuple(l).Compare(hReady.PotentialTuple(l)) >= 0 ||
		hRenewed.PotentialTuple(l).Compare(hClaimed.PotentialTuple(l)) >= 0 ||
		hAsked.PotentialTuple(l).Compare(hRenewed.PotentialTuple(l)) >= 0 ||
		hAnswered.PotentialTuple(l).Compare(hAsked.PotentialTuple(l)) >= 0 ||
		hDelivered.PotentialTuple(l).Compare(hRenewed.PotentialTuple(l)) >= 0 {
		t.Fatal("KV-23 potential tuple failed to strictly decrease across claim, renew, ask, answer and deliver")
	}
}

func TestConfigFamiliesAndReviewers(t *testing.T) {
	t.Parallel()
	type families = map[model.FamilyID]model.FamilyConfig
	set := func(id model.FamilyID, mutate func(*model.FamilyConfig)) func(*model.Config) {
		return func(c *model.Config) {
			fam := c.Families[id]
			mutate(&fam)
			c.Families[id] = fam
		}
	}
	for name, tc := range map[string]struct {
		mutate  func(*model.Config)
		wantErr string // empty means valid
	}{
		"no launch command":              {set("claude", func(f *model.FamilyConfig) { f.WakeCmd = nil }), ""},
		"empty launch program":           {set("claude", func(f *model.FamilyConfig) { f.WakeCmd = []string{""} }), "families.claude.wake_cmd"},
		"vendor missing":                 {set("claude", func(f *model.FamilyConfig) { f.Vendor = "" }), "families.claude.vendor is missing"},
		"vendor not lowercase":           {set("claude", func(f *model.FamilyConfig) { f.Vendor = "Anthropic" }), "lowercase"},
		"no families":                    {func(c *model.Config) { c.Families = families{} }, "unregistered family"},
		"two names for one vendor":       {set("gemini", func(f *model.FamilyConfig) { f.Vendor = "anthropic" }), "share its vendor"},
		"only the author reviews second": {func(c *model.Config) { c.Roles.Tiebreak = []model.FamilyID{"claude"} }, `by "claude"`},
		"only the author reviews first":  {func(c *model.Config) { c.Roles.Verify = []model.FamilyID{"claude"} }, ""},
		"one second reviewer from another vendor": {func(c *model.Config) {
			c.Roles.Implement, c.Roles.Tiebreak = []model.FamilyID{"gemini"}, []model.FamilyID{"claude"}
		}, ""},
		"capability without another vendor": {func(c *model.Config) {
			c.Capabilities = map[model.Capability]model.CapabilityConfig{"ui": {Tiebreak: []model.FamilyID{"gemini"}}}
		}, "capabilities.ui"},
	} {
		cfg := specConfig()
		tc.mutate(&cfg)
		err := cfg.Validate("main")
		if (err == nil) != (tc.wantErr == "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: got %v, want an error with %q", name, err, tc.wantErr)
		}
	}
}

func TestJSONV2WireFormatNilCollectionsAndForwardCompatibility(t *testing.T) {
	t.Parallel()
	h := model.Handoff{
		ID:         "H-0001",
		Stm:        "STM-0001",
		DedupeKey:  "slice-1",
		Kind:       model.KindImplement,
		Capability: "core",
		BaseCommit: "abc123",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("internal/model/**")},
		Priority:   model.Priority{CostOfDelay: 10, DurationEst: 2},
		Round:      1,
		MaxRounds:  2,
		Status:     model.HandoffReady,
		Evidence:   model.Evidence{Fidelity: model.FidelityNone, Permanence: model.PermanenceNone},
		CreatedSeq: 1,
	}
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	wire := string(raw)
	// encoding/json/v2 encodes nil slices as [] and nil pointers as null (PROTOCOL-V2.md §3).
	for _, wantSub := range []string{
		`"exclude_families":[]`,
		`"tried_families":[]`,
		`"read_scope":[]`,
		`"findings":[]`,
		`"touched_write":[]`,
		`"claimed_by":null`,
		`"verdict":null`,
		`"write_scope":["internal/model/**"]`,
	} {
		if !strings.Contains(wire, wantSub) {
			t.Errorf("wire JSON missing %s in %s", wantSub, wire)
		}
	}

	// CS-08 / SPEC-4.2 forward-compatibility: unknown future optional fields (e.g. "brief", "model_id") decode cleanly.
	withFuture := wire[:len(wire)-1] + `,"brief":"refs/kvasir/briefs/1","model_id":"gemini-pro"}`
	var roundTrip model.Handoff
	if err := json.Unmarshal([]byte(withFuture), &roundTrip); err != nil {
		t.Fatalf("forward-compatible json.Unmarshal failed: %v", err)
	}
	if len(roundTrip.WriteScope) != 1 || roundTrip.WriteScope[0].String() != "internal/model/**" {
		t.Fatalf("WriteScope round-trip mismatch: %+v", roundTrip.WriteScope)
	}
}

func TestEnumStatusesAndDecodeRejection(t *testing.T) {
	t.Parallel()
	if model.FamilyActor("claude") != "claude" {
		t.Fatal("FamilyActor mismatch")
	}
	if !model.StimulusSettled.IsTerminal() || model.StimulusActive.IsTerminal() {
		t.Fatal("StimulusStatus.IsTerminal mismatch")
	}
	if !model.HandoffClaimed.IsActive() || !model.HandoffDLQ.IsTerminal() {
		t.Fatal("HandoffStatus active/terminal mismatch")
	}

	badPayloads := []struct {
		raw string
		dst any
	}{
		{`"turbo"`, new(model.Mode)},
		{`"paused"`, new(model.StimulusStatus)},
		{`"archived"`, new(model.HandoffStatus)},
		{`"plan"`, new(model.HandoffKind)},
		{`"maybe"`, new(model.Verdict)},
		{`"critical"`, new(model.Severity)},
		{`"guessed"`, new(model.Fidelity)},
		{`"forever"`, new(model.Permanence)},
		{`"../escape"`, new(model.ScopeEntry)},
		{`"**/*bad/slash"`, new(model.TestPathPattern)},
	}
	for _, bp := range badPayloads {
		if err := json.Unmarshal([]byte(bp.raw), bp.dst); err == nil {
			t.Errorf("expected error unmarshaling %s into %T", bp.raw, bp.dst)
		}
	}
}

func TestHasActiveReviewAndConfigPaths(t *testing.T) {
	t.Parallel()
	var tp model.TestPathPattern
	if err := json.Unmarshal([]byte(`"**/*_test.go"`), &tp); err != nil {
		t.Fatalf("TestPathPattern JSON unmarshal: %v", err)
	}
	if rawTP, err := json.Marshal(tp); err != nil || string(rawTP) != `"**/*_test.go"` {
		t.Fatalf("TestPathPattern JSON marshal: %s, %v", rawTP, err)
	}
	if err := (model.Finding{ID: "", Severity: model.SeverityLow}).Validate(); err == nil {
		t.Fatal("expected empty finding ID error")
	}

	pid := model.HandoffID("H-1")
	impl := model.Handoff{ID: pid, Kind: model.KindImplement, Round: 2}
	activeV := model.Handoff{ID: "V-2", ParentID: &pid, Kind: model.KindVerify, Round: 2, Status: model.HandoffClaimed}
	staleV := model.Handoff{ID: "V-1", ParentID: &pid, Kind: model.KindVerify, Round: 1, Status: model.HandoffReady}
	if model.HasActiveReview(impl, []model.Handoff{staleV}) {
		t.Fatal("stale round review must not count as active for round 2")
	}
	if !model.HasActiveReview(impl, []model.Handoff{staleV, activeV}) {
		t.Fatal("expected claimed round-2 verify to count as active")
	}
	for _, kind := range []model.HandoffKind{model.KindVerify, model.KindTiebreak} {
		for status, want := range map[model.HandoffStatus]bool{
			model.HandoffReady: true, model.HandoffClaimed: true, model.HandoffAsked: true, model.HandoffSettled: false, model.HandoffDLQ: false,
		} {
			activeV.Kind, activeV.Status = kind, status
			if got := model.HasActiveReview(impl, []model.Handoff{activeV}); got != want {
				t.Errorf("%s in %s counts as active: %v", kind, status, got)
			}
		}
	}
	if !model.TouchesKvasirConfig([]model.ScopeEntry{model.MustParseScopeEntry("KVASIR.TOML")}, nil) {
		t.Fatal("expected case-folded kvasir.toml scope to trigger TouchesKvasirConfig")
	}
	if !model.ScopeOverlapsAnyPath([]model.ScopeEntry{model.MustParseScopeEntry("auth/**")}, []string{"AUTH/jwt.go"}) {
		t.Fatal("expected ScopeOverlapsAnyPath match")
	}
}

func TestCapabilityOverridesAndDefensiveRanked(t *testing.T) {
	t.Parallel()
	capMin := model.Evidence{Fidelity: model.FidelityLive, Permanence: model.PermanenceRuntime}
	cfg := model.Config{
		Roles: model.RolesConfig{
			Implement: []model.FamilyID{"gemini", "claude"},
			Verify:    []model.FamilyID{"claude", "gemini"},
			Tiebreak:  []model.FamilyID{"claude", "gemini"},
		},
		Capabilities: map[model.Capability]model.CapabilityConfig{
			"crypto": {
				Implement:   []model.FamilyID{"claude", "gemini"},
				MinEvidence: &capMin,
			},
		},
	}
	ranked := cfg.Ranked("crypto", model.KindImplement)
	if len(ranked) != 2 || ranked[0] != "claude" {
		t.Fatalf("Ranked(crypto, implement) = %v", ranked)
	}
	ranked[0] = "mutated"
	if cfg.Ranked("crypto", model.KindImplement)[0] != "claude" {
		t.Fatal("Ranked must return a defensive copy")
	}
	fallback := cfg.Ranked("crypto", model.KindVerify)
	if len(fallback) != 2 || fallback[0] != "claude" {
		t.Fatalf("Ranked fallback = %v", fallback)
	}
	if got := cfg.MinEvidenceFor(model.KindImplement, "crypto", false); got != capMin {
		t.Fatalf("MinEvidenceFor(crypto) = %+v, want %+v", got, capMin)
	}
}

func TestZeroValueEnumMarshalRejectedAndEventWireKeys(t *testing.T) {
	t.Parallel()
	// Encoding invalid zero-value structs/enums must fail before disk write.
	badVals := []any{
		model.Bus{},
		model.Stimulus{},
		model.Handoff{},
		model.Event{},
		model.Evidence{},
		model.Mode(""),
		model.Verb(""),
		model.EventStatus(""),
	}
	for _, v := range badVals {
		if _, err := json.Marshal(v); err == nil {
			t.Errorf("expected json.Marshal(%T{}) zero value to fail", v)
		}
	}

	// Deliver/settle/land events must emit all required KV-25 §7 keys (null / [] when empty).
	ev := model.Event{
		Seq:       1,
		TsNs:      100,
		Verb:      model.VerbDeliver,
		Actor:     "gemini",
		Mode:      model.ModeCruise,
		FamilyWIP: map[model.FamilyID]int{},
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal deliver event: %v", err)
	}
	wire := string(raw)
	for _, want := range []string{
		`"verdict":null`,
		`"holdout_passed":null`,
		`"holdout_failed_count":null`,
		`"integration_passed":null`,
		`"findings":[]`,
		`"read_scope":[]`,
		`"write_scope":[]`,
		`"touched_read":[]`,
		`"touched_write":[]`,
		`"open_high_findings":0`,
	} {
		if !strings.Contains(wire, want) {
			t.Errorf("deliver Event JSON missing %s in %s", want, wire)
		}
	}
}

func TestWSJFOverflowSafety(t *testing.T) {
	t.Parallel()
	// A large cost_of_delay must not wrap int64 in CompareWSJF.
	big := model.Priority{CostOfDelay: 1<<62 + 1, DurationEst: 1}
	two := model.Priority{CostOfDelay: 1<<62 + 1, DurationEst: 2}
	if big.CompareWSJF(two) <= 0 {
		t.Fatal("CompareWSJF overflowed on large int64 inputs")
	}
}
