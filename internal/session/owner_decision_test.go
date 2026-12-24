package session

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

type seqBus struct {
	fakeBus
	snaps    []bus.Snapshot
	errAfter int
	postErr  error
	calls    int
}

func (b *seqBus) Status(context.Context) (bus.Snapshot, error) {
	b.calls++
	if b.errAfter > 0 && b.calls >= b.errAfter {
		return bus.Snapshot{}, b.postErr
	}
	if len(b.snaps) == 0 {
		return b.snap, nil
	}
	idx := min(b.calls-1, len(b.snaps)-1)
	return b.snaps[idx], nil
}

func settledReviewSnap(mode model.Mode, verdict model.Verdict, requiresVerify bool) bus.Snapshot {
	fix := model.CommitHash("7fb5ef58b67293b91e960be8065ed745bc984f7c")
	rev := model.CommitHash("9081da6f999a5e9629def25b197384065444d6a4")
	parentID := model.HandoffID("H-0001")
	codex := model.FamilyID("codex")
	claude := model.FamilyID("claude")
	v := verdict
	return bus.Snapshot{
		Bus:     model.Bus{Seq: 14, Mode: mode},
		Stimuli: []model.Stimulus{{ID: "STM-0776", Owner: "gemini", Status: model.StimulusActive}},
		Handoffs: []model.Handoff{
			{
				ID: "H-0001", Stm: "STM-0776", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1,
				Status: model.HandoffDelivered, ClaimedBy: &codex, RequiresVerify: requiresVerify, DeliveredCommit: &fix,
			},
			{
				ID: "H-0002", Stm: "STM-0776", ParentID: &parentID, Kind: model.KindVerify, Round: 1, ClaimEpoch: 2,
				Status: model.HandoffSettled, ClaimedBy: &claude, BaseCommit: fix, DeliveredCommit: &rev, Verdict: &v,
				Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated},
			},
		},
	}
}

func settledReviewEvent() watch.WakeEvent {
	return watch.WakeEvent{
		Type: watch.WakeReviewSettled, Family: "gemini", Stm: "STM-0776",
		HandoffID: "H-0002", Kind: model.KindVerify, Round: 1, Epoch: 2,
	}
}

func readLatestDiag(t *testing.T, reg *Registry) (AttemptDiagnostic, os.FileInfo) {
	t.Helper()
	entries, err := os.ReadDir(reg.DiagnosticsDir())
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected diagnostic file, entries=%v err=%v", entries, err)
	}
	p := filepath.Join(reg.DiagnosticsDir(), entries[len(entries)-1].Name())
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var d AttemptDiagnostic
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatalf("invalid diagnostic JSON: %v", err)
	}
	return d, info
}

func TestSettledReviewZeroExitRequiresDecision(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    model.Mode
		verdict model.Verdict
		bumpSeq bool
	}{
		{"r1_reject_brief_and_decision_only", model.ModeCruise, model.VerdictReject, false},
		{"false_progress_unrelated_seq_advance", model.ModeCruise, model.VerdictReject, true},
		{"unresolved_approve", model.ModeCruise, model.VerdictApprove, false},
		{"strict_mode_reject", model.ModeStrict, model.VerdictReject, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pre := settledReviewSnap(tc.mode, tc.verdict, true)
			post := settledReviewSnap(tc.mode, tc.verdict, true)
			if tc.bumpSeq {
				post.Bus.Seq = 99
				post.Stimuli = append(post.Stimuli, model.Stimulus{ID: "STM-OTHER", Owner: "gemini", Status: model.StimulusActive})
				post.Handoffs = append(post.Handoffs, model.Handoff{ID: "H-OTHER", Stm: "STM-OTHER", Kind: model.KindImplement, Status: model.HandoffSettled})
			}
			sb := &seqBus{
				fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 1}}}},
				snaps:   []bus.Snapshot{pre, pre, post},
			}
			fr := &fakeRunner{results: []ExecResult{{Started: true, Stdout: []byte(`{"conversation_id":"conv-owner-1","status":"SUCCESS"}`)}}}
			ad, cs, reg := setupAdapter(t, &sb.fakeBus, fr, "gemini")
			ad.bus = sb
			_, _ = cs.PublishSource(brief.SourceSnapshot{Stm: "STM-0776", Revision: 1, OwnerObjective: "fix 776"})
			_, _ = cs.PublishBrief(brief.Brief{Stm: "STM-0776", HandoffID: "H-0001", Round: 2, ObjectiveRevision: 1, Kind: model.KindImplement, Assignment: "fix F-01"})
			_ = cs.AppendDecision(brief.Decision{Stm: "STM-0776", Actor: "gemini", Summary: "triggering rework"})

			err := ad.HandleWake(t.Context(), settledReviewEvent())
			assertIncompleteOwnerResult(t, err, reg)
		})
	}
}

func assertIncompleteOwnerResult(t *testing.T, err error, reg *Registry) {
	t.Helper()
	if !errors.Is(err, ErrIncompleteOwnerDecision) {
		t.Fatalf("expected ErrIncompleteOwnerDecision, got %v", err)
	}
	if !strings.Contains(err.Error(), "diagnostics") || !strings.Contains(err.Error(), "H-0002/r1/e2") {
		t.Fatalf("error must include correlation and diagnostic path, got %v", err)
	}
	assertIncompleteOwnerDiag(t, reg)
	list, _ := reg.List()
	if len(list) != 1 || list[0].ProviderSessionID != "conv-owner-1" {
		t.Fatalf("session continuity lost: %+v", list)
	}
}

func assertIncompleteOwnerDiag(t *testing.T, reg *Registry) {
	t.Helper()
	d, info := readLatestDiag(t, reg)
	if d.BusOutcome != "incomplete_owner_decision" || d.ExitCode == nil || *d.ExitCode != 0 {
		t.Fatalf("unexpected diagnostic: outcome=%q exit=%v", d.BusOutcome, d.ExitCode)
	}
	if d.HandoffID != "H-0002" || d.Round != 1 || d.Epoch != 2 {
		t.Fatalf("bad diagnostic metadata: %+v", d)
	}
	if info.Mode().Perm() != 0o600 || info.Size() > maxDiagnosticBytes {
		t.Fatalf("bad diagnostic bounds/mode: size=%d mode=%v", info.Size(), info.Mode().Perm())
	}
}

func TestSettledReviewProgressAndIdleDeliveredWake(t *testing.T) {
	t.Run("r1_idle_delivered_with_active_review", func(t *testing.T) {
		snap := settledReviewSnap(model.ModeCruise, model.VerdictReject, true)
		snap.Handoffs[1].Status = model.HandoffClaimed
		sb := &seqBus{fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 1}}}, snap: snap}}
		fr := &fakeRunner{results: []ExecResult{{Started: true, Stdout: []byte(`{"conversation_id":"conv-idle","status":"SUCCESS"}`)}}}
		ad, _, reg := setupAdapter(t, &sb.fakeBus, fr, "gemini")
		ad.bus = sb
		ev := watch.WakeEvent{Type: watch.WakeDelivered, Family: "gemini", Stm: "STM-0776", HandoffID: "H-0001", Round: 1, Epoch: 1}
		if err := ad.HandleWake(t.Context(), ev); err != nil {
			t.Fatalf("legitimate idle delivered wake must pass: %v", err)
		}
		d, _ := readLatestDiag(t, reg)
		if d.BusOutcome != "owner_exit_ok" {
			t.Fatalf("expected owner_exit_ok, got %q", d.BusOutcome)
		}
	})

	cases := []struct {
		name   string
		mutate func(*bus.Snapshot)
	}{
		{"reworked_to_round_2", func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffReady; s.Handoffs[0].Round = 2 }},
		{"settled_parent", func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffSettled }},
		{"escalated_stimulus", func(s *bus.Snapshot) { s.Stimuli[0].Status = model.StimulusEscalated }},
		{"followup_active_review", func(s *bus.Snapshot) {
			p := model.HandoffID("H-0001")
			s.Handoffs = append(s.Handoffs, model.Handoff{ID: "H-0003", Stm: "STM-0776", ParentID: &p, Kind: model.KindTiebreak, Round: 1, Status: model.HandoffReady})
		}},
		{"land_failed", func(s *bus.Snapshot) {
			base := model.CommitHash("t1")
			s.Handoffs[0].FailedLandBase = &base
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pre := settledReviewSnap(model.ModeCruise, model.VerdictReject, true)
			post := settledReviewSnap(model.ModeCruise, model.VerdictReject, true)
			tc.mutate(&post)
			sb := &seqBus{
				fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 1}}}},
				snaps:   []bus.Snapshot{pre, pre, post},
			}
			fr := &fakeRunner{results: []ExecResult{{Started: true, Stdout: []byte(`{"conversation_id":"conv-ok","status":"SUCCESS"}`)}}}
			ad, _, reg := setupAdapter(t, &sb.fakeBus, fr, "gemini")
			ad.bus = sb
			if err := ad.HandleWake(t.Context(), settledReviewEvent()); err != nil {
				t.Fatalf("%s should clear cleanly, got %v", tc.name, err)
			}
			d, _ := readLatestDiag(t, reg)
			if d.BusOutcome != "owner_exit_ok" {
				t.Fatalf("expected owner_exit_ok, got %q", d.BusOutcome)
			}
		})
	}
}

func TestSettledReviewStaleConcurrentAndKV18Cases(t *testing.T) {
	approve := model.VerdictApprove
	parentID := model.HandoffID("H-0001")
	fix := model.CommitHash("7fb5ef58b67293b91e960be8065ed745bc984f7c")
	tbCommit := model.CommitHash("1111111111111111111111111111111111111111")

	cases := []struct {
		name    string
		opt     bool
		mutate  func(*bus.Snapshot)
		wantErr error
	}{
		{"optional_review_does_not_gate", false, func(*bus.Snapshot) {}, nil},
		{"governing_tiebreak_supersedes_verify", true, func(s *bus.Snapshot) {
			s.Handoffs = append(s.Handoffs, model.Handoff{ID: "H-0003", Stm: "STM-0776", ParentID: &parentID, Kind: model.KindTiebreak, Round: 1, Status: model.HandoffSettled, BaseCommit: fix, DeliveredCommit: &tbCommit, Verdict: &approve, Evidence: model.Evidence{Fidelity: model.FidelityReproduced}})
			// KV-18 gives the tiebreak precedence even if verify appears last.
			s.Handoffs[1], s.Handoffs[2] = s.Handoffs[2], s.Handoffs[1]
		}, nil},
		{"dlq_tiebreak_falls_back_to_verify", true, func(s *bus.Snapshot) {
			s.Handoffs = append(s.Handoffs, model.Handoff{ID: "H-0003", Stm: "STM-0776", ParentID: &parentID, Kind: model.KindTiebreak, Round: 1, Status: model.HandoffDLQ, BaseCommit: fix})
		}, ErrIncompleteOwnerDecision},
		{"newer_settled_verify_supersedes_old", true, func(s *bus.Snapshot) {
			s.Handoffs = append(s.Handoffs, model.Handoff{ID: "H-0003", Stm: "STM-0776", ParentID: &parentID, Kind: model.KindVerify, Round: 1, Status: model.HandoffSettled, BaseCommit: fix, DeliveredCommit: &tbCommit, Verdict: &approve})
		}, nil},
		{"owner_changed_concurrently", true, func(s *bus.Snapshot) { s.Stimuli[0].Owner = "codex" }, nil},
		{"mode_changed_to_incident", true, func(s *bus.Snapshot) { s.Bus.Mode = model.ModeIncident }, nil},
		{"delivered_commit_changed", true, func(s *bus.Snapshot) {
			nc := model.CommitHash("2222222222222222222222222222222222222222")
			s.Handoffs[0].DeliveredCommit = &nc
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pre := settledReviewSnap(model.ModeCruise, model.VerdictReject, tc.opt)
			post := settledReviewSnap(model.ModeCruise, model.VerdictReject, tc.opt)
			tc.mutate(&post)
			sb := &seqBus{
				fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 1}}}},
				snaps:   []bus.Snapshot{pre, pre, post},
			}
			fr := &fakeRunner{results: []ExecResult{{Started: true, Stdout: []byte(`{"conversation_id":"conv-kv18","status":"SUCCESS"}`)}}}
			ad, _, _ := setupAdapter(t, &sb.fakeBus, fr, "gemini")
			ad.bus = sb
			err := ad.HandleWake(t.Context(), settledReviewEvent())
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s: want %v, got %v", tc.name, tc.wantErr, err)
			}
		})
	}

	t.Run("read_tiebreak_override_governing_tiebreak_still_actionable", func(t *testing.T) {
		pre := settledReviewSnap(model.ModeCruise, model.VerdictReject, true)
		pre.Handoffs = append(pre.Handoffs, model.Handoff{
			ID: "H-0003", Stm: "STM-0776", ParentID: &parentID, Kind: model.KindTiebreak, Round: 1, ClaimEpoch: 1,
			Status: model.HandoffSettled, BaseCommit: fix, DeliveredCommit: &tbCommit, Verdict: &approve,
			Evidence: model.Evidence{Fidelity: model.FidelityRead},
		})
		sb := &seqBus{
			fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 1}}}, snap: pre},
		}
		fr := &fakeRunner{results: []ExecResult{{Started: true, Stdout: []byte(`{"conversation_id":"conv-tb","status":"SUCCESS"}`)}}}
		ad, _, _ := setupAdapter(t, &sb.fakeBus, fr, "gemini")
		ad.bus = sb
		ev := watch.WakeEvent{Type: watch.WakeReviewSettled, Family: "gemini", Stm: "STM-0776", HandoffID: "H-0003", Kind: model.KindTiebreak, Round: 1, Epoch: 1}
		if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteOwnerDecision) {
			t.Fatalf("governing overridden tiebreak must fail if unresolved, got %v", err)
		}
	})
}

func TestSettledReviewPostCheckFailureRebuildAndMarkers(t *testing.T) {
	t.Run("status_error_returns_post_check_failed", assertOwnerStatusErrorPostCheck)
	t.Run("rebuild_then_incomplete_still_detected", assertOwnerRebuildThenIncomplete)
	t.Run("ordinary_error_with_marker_preserves_owner_error", assertOwnerOrdinaryErrorWithMarker)
}

func assertOwnerStatusErrorPostCheck(t *testing.T) {
	pre := settledReviewSnap(model.ModeCruise, model.VerdictReject, true)
	sb := &seqBus{
		fakeBus:  fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 1}}}, snap: pre},
		errAfter: 3,
		postErr:  errors.New("bus read I/O error"),
	}
	fr := &fakeRunner{results: []ExecResult{{Started: true, Stdout: []byte(`{"conversation_id":"conv-io","status":"SUCCESS"}`)}}}
	ad, _, reg := setupAdapter(t, &sb.fakeBus, fr, "gemini")
	ad.bus = sb
	err := ad.HandleWake(t.Context(), settledReviewEvent())
	if !errors.Is(err, ErrOwnerPostCheckFailed) {
		t.Fatalf("expected ErrOwnerPostCheckFailed, got %v", err)
	}
	d, _ := readLatestDiag(t, reg)
	if d.BusOutcome != "owner_post_check_failed" || d.ExitCode == nil || *d.ExitCode != 0 {
		t.Fatalf("unexpected diagnostic: outcome=%q exit=%v", d.BusOutcome, d.ExitCode)
	}
	list, _ := reg.List()
	if len(list) != 1 || list[0].ProviderSessionID != "conv-io" {
		t.Fatalf("session ID must survive post-check error: %+v", list)
	}
}

func assertOwnerRebuildThenIncomplete(t *testing.T) {
	pre := settledReviewSnap(model.ModeCruise, model.VerdictReject, true)
	sb := &seqBus{fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 1}}}, snap: pre}}
	fr := &fakeRunner{results: []ExecResult{
		{Started: true, Stderr: []byte("error: conversation \"old-conv-1\" not found\n"), Err: errors.New("exit status 1")},
		{Started: true, Stdout: []byte(`{"conversation_id":"new-conv-2","status":"SUCCESS"}`)},
	}}
	ad, _, reg := setupAdapter(t, &sb.fakeBus, fr, "gemini")
	ad.bus = sb
	key := Key(ad.primaryRepo, "gemini", "STM-0776", RoleOwner, "")
	e, _ := reg.Acquire(Entry{Key: key, LogicalName: "gemini-owner", Family: "gemini", Provider: "gemini", Role: RoleOwner, Stm: "STM-0776"})
	_ = reg.Release(key, e.InvocationID, "old-conv-1")

	err := ad.HandleWake(t.Context(), settledReviewEvent())
	if !errors.Is(err, ErrIncompleteOwnerDecision) || len(fr.calls) != 2 {
		t.Fatalf("expected 1 rebuild then ErrIncompleteOwnerDecision, calls=%d err=%v", len(fr.calls), err)
	}
}

func assertOwnerOrdinaryErrorWithMarker(t *testing.T) {
	pre := settledReviewSnap(model.ModeCruise, model.VerdictReject, true)
	sb := &seqBus{fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 1}}}, snap: pre}}
	fr := &fakeRunner{results: []ExecResult{{Started: true, Stderr: []byte("INCOMPLETE_OWNER_DECISION quoted\n"), Err: errors.New("exit status 1")}}}
	ad, _, reg := setupAdapter(t, &sb.fakeBus, fr, "gemini")
	ad.bus = sb
	err := ad.HandleWake(t.Context(), settledReviewEvent())
	if err == nil || errors.Is(err, ErrIncompleteOwnerDecision) || errors.Is(err, ErrOwnerPostCheckFailed) {
		t.Fatalf("ordinary failure must not map to incomplete owner error, got %v", err)
	}
	d, _ := readLatestDiag(t, reg)
	if d.BusOutcome != "owner_error" {
		t.Fatalf("expected owner_error, got %q", d.BusOutcome)
	}
}

func ownerWakeFixture(typ watch.WakeType) (watch.WakeEvent, bus.Snapshot) {
	s := settledReviewSnap(model.ModeCruise, model.VerdictApprove, true)
	ev := watch.WakeEvent{Type: typ, Family: s.Stimuli[0].Owner, Stm: s.Stimuli[0].ID}
	s.Handoffs = s.Handoffs[:1]
	h := &s.Handoffs[0]
	// Deliberately omit optional wake fields. The live tuple binds the check.
	ev.HandoffID = h.ID
	if typ == watch.WakeFailedLand {
		base := model.CommitHash("t1")
		h.FailedLandBase = &base
	}
	if typ == watch.WakeDLQ {
		h.Status, h.DeliveredCommit = model.HandoffDLQ, nil
	}
	return ev, s
}

func checkOwnerExit(t *testing.T, ev watch.WakeEvent, pre, post bus.Snapshot, want error) {
	t.Helper()
	sb := &seqBus{
		fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 1}}}},
		snaps:   []bus.Snapshot{pre, pre, post},
	}
	fr := &fakeRunner{results: []ExecResult{{Started: true}}}
	ad, _, reg := setupAdapter(t, &sb.fakeBus, fr, "gemini")
	ad.bus = sb
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, want) || len(fr.calls) != 1 {
		t.Fatalf("want one invocation and %v, got %d calls and %v", want, len(fr.calls), err)
	}
	d, _ := readLatestDiag(t, reg)
	if want != nil && (d.BusOutcome != "incomplete_owner_decision" || d.HandoffID != ev.HandoffID) {
		t.Fatalf("missing incomplete owner diagnostic for %s: %+v", ev.Type, d)
	}
}

func TestOwnerZeroExitRequiresDecision(t *testing.T) {
	for _, typ := range []watch.WakeType{watch.WakeDelivered, watch.WakeDLQ, watch.WakeFailedLand} {
		t.Run(string(typ), func(t *testing.T) {
			ev, pre := ownerWakeFixture(typ)
			_, post := ownerWakeFixture(typ)
			post.Bus.Seq++
			post.Handoffs = append(post.Handoffs, model.Handoff{ID: "OTHER", Stm: "OTHER", Kind: model.KindImplement, Status: model.HandoffReady})
			checkOwnerExit(t, ev, pre, post, ErrIncompleteOwnerDecision)
		})
	}
}

func TestOwnerDecisionProgress(t *testing.T) {
	for _, tc := range []struct {
		name   string
		typ    watch.WakeType
		change func(*bus.Snapshot)
	}{
		{"new_delivery_epoch", watch.WakeDelivered, func(s *bus.Snapshot) { s.Handoffs[0].ClaimEpoch++ }},
		{"new_delivery_commit", watch.WakeDelivered, func(s *bus.Snapshot) { c := model.CommitHash("other"); s.Handoffs[0].DeliveredCommit = &c }},
		{"landed", watch.WakeDelivered, func(s *bus.Snapshot) {
			s.Stimuli[0].Status, s.Handoffs[0].Status = model.StimulusSettled, model.HandoffSettled
		}},
		{"land_failed", watch.WakeDelivered, func(s *bus.Snapshot) { base := model.CommitHash("t1"); s.Handoffs[0].FailedLandBase = &base }},
		{"failed_land_reworked", watch.WakeFailedLand, func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffReady; s.Handoffs[0].Round++ }},
		{"failed_land_escalated", watch.WakeFailedLand, func(s *bus.Snapshot) { s.Stimuli[0].Status = model.StimulusEscalated }},
		{"dlq_escalated", watch.WakeDLQ, func(s *bus.Snapshot) { s.Stimuli[0].Status = model.StimulusEscalated }},
		{"review_delegated", watch.WakeDelivered, func(s *bus.Snapshot) {
			*s = settledReviewSnap(model.ModeCruise, model.VerdictApprove, true)
			s.Handoffs[1].Status = model.HandoffReady
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev, pre := ownerWakeFixture(tc.typ)
			_, post := ownerWakeFixture(tc.typ)
			tc.change(&post)
			checkOwnerExit(t, ev, pre, post, nil)
		})
	}
}

func TestOwnerDeliveredWithSettledReview(t *testing.T) {
	ev, _ := ownerWakeFixture(watch.WakeDelivered)
	s := settledReviewSnap(model.ModeCruise, model.VerdictApprove, true)
	checkOwnerExit(t, ev, s, s, nil)
	s.Handoffs[0].RequiresVerify = false
	checkOwnerExit(t, ev, s, s, ErrIncompleteOwnerDecision)
}

func TestOwnerDLQReviewParentRework(t *testing.T) {
	ev := settledReviewEvent()
	ev.Type = watch.WakeDLQ
	pre := settledReviewSnap(model.ModeCruise, model.VerdictApprove, true)
	pre.Handoffs[1].Status = model.HandoffDLQ
	pre.Handoffs[1].DeliveredCommit, pre.Handoffs[1].Verdict = nil, nil
	checkOwnerExit(t, ev, pre, pre, ErrIncompleteOwnerDecision)
	post := pre
	post.Handoffs = []model.Handoff{pre.Handoffs[0], pre.Handoffs[1]}
	post.Handoffs = append(post.Handoffs, model.Handoff{
		ID: "H-0003", Stm: ev.Stm, Kind: model.KindImplement, Round: 1, Status: model.HandoffReady,
	})
	checkOwnerExit(t, ev, pre, post, ErrIncompleteOwnerDecision)
	post.Handoffs[0].FailedLandBase = new(model.CommitHash("t1")) // The owner landed it and has a new wake.
	checkOwnerExit(t, ev, pre, post, nil)
	post.Handoffs[0].FailedLandBase = nil
	post.Handoffs[0].Round++
	post.Handoffs[0].Status = model.HandoffReady
	checkOwnerExit(t, ev, pre, post, nil)
}

func TestOwnerPromptShowsWhatReportsLeaveUnchecked(t *testing.T) {
	for _, tc := range []struct {
		verdict  model.Verdict
		wantRule bool
	}{{model.VerdictApprove, false}, {model.VerdictReject, true}} {
		snap := settledReviewSnap(model.ModeCruise, tc.verdict, true)
		ad, cs, _ := setupAdapter(t, &fakeBus{snap: snap}, &fakeRunner{}, "gemini")
		r := brief.ReportKey(snap.Handoffs[0], *snap.Handoffs[0].DeliveredCommit)
		r.Rationale, r.Results, r.Uncertainties = "done", "ok", []string{"the Docker suite did not run"}
		if _, err := cs.PublishReport(r); err != nil {
			t.Fatal(err)
		}
		prompt, ok := ad.ownerPrompt(snap, settledReviewEvent(), "ctx")
		if !ok {
			t.Fatal("live decision has no prompt")
		}
		assertContainsAll(t, "owner", prompt, `"H-0001: the Docker suite did not run"`, `"H-0002: no matching report`)
		if got := strings.Contains(prompt, "lint rule or test"); got != tc.wantRule {
			t.Errorf("%s: asks for a rule = %v, want %v", tc.verdict, got, tc.wantRule)
		}
	}
}

// The first review of a complex change is never the last word, so the owner is told to ask for
// the second. Its reviewer cannot see how the first one ended.
func TestComplexChangePromptsForReconcilingSecondReview(t *testing.T) {
	const ask = "delegate the second one before you land or rework"
	for _, isComplex := range []bool{false, true} {
		snap := settledReviewSnap(model.ModeCruise, model.VerdictReject, true)
		snap.Handoffs[0].Complex, snap.Handoffs[0].ChildBudget = isComplex, 1
		ad, cs, _ := setupAdapter(t, &fakeBus{snap: snap}, &fakeRunner{}, "codex")
		prompt, ok := ad.ownerPrompt(snap, settledReviewEvent(), "ctx")
		if !ok || strings.Contains(prompt, ask) != isComplex {
			t.Errorf("complex=%v: owner prompt:\n%s", isComplex, prompt)
		}
		if _, err := cs.PublishSource(brief.SourceSnapshot{
			Stm: "STM-0776", Provenance: "local://test", OwnerObjective: "Fix", AcceptanceCases: []string{"ok"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := cs.PublishBrief(brief.Brief{
			Stm: "STM-0776", HandoffID: "H-0003", Round: 1, ObjectiveRevision: 1, Kind: model.KindTiebreak, Assignment: "second review",
		}); err != nil {
			t.Fatal(err)
		}
		// The first review was claimed at event 5. Its claim time is far ahead, as after a clock
		// that went back, and must not matter.
		snap.Handoffs[1].FirstClaimedSeq, snap.Handoffs[1].ClaimedAtNs = 5, new(time.Now().Add(time.Hour).UnixNano())
		for _, d := range []brief.Decision{
			{BusSeq: 4, Summary: "keep the old flag"},
			{BusSeq: 5, Summary: "the first reviewer is right"},
			{BusSeq: 9, Summary: "it paused and went on"},
			{Summary: "recorded without an order"},
		} {
			d.Stm, d.Actor = "STM-0776", "gemini"
			if err := cs.AppendDecision(d); err != nil {
				t.Fatal(err)
			}
		}
		second := model.Handoff{
			ID: "H-0003", Stm: "STM-0776", ParentID: snap.Handoffs[1].ParentID, Kind: model.KindTiebreak, Round: 1, ClaimEpoch: 1, BaseCommit: snap.Handoffs[1].BaseCommit,
		}
		_, prompt, err := ad.prepareWorkerPrompt(t.Context(), "codex", second)
		if err != nil {
			t.Fatal(err)
		}
		assertContainsAll(t, "second review", prompt, "Finish the whole review", "keep the old flag", "kvasir context first-review --id H-0003 --actor codex --epoch 1", "proposed fix", "Put your handoff ID H-0003")
		for _, leak := range []string{"H-0002", "claude", string(*snap.Handoffs[1].DeliveredCommit), "the first reviewer is right", "it paused and went on", "recorded without an order"} {
			if strings.Contains(prompt, leak) {
				t.Errorf("the prompt gives away the first review: %q", leak)
			}
		}
		requireFreshSecondReview(t, ad, cs, snap, second)
	}
}

// requireFreshSecondReview lets the second reviewer ask once before and once after it has seen
// the first review. Only the first question may reach the prompt of the next claim.
func requireFreshSecondReview(t *testing.T, ad *WorkerAdapter, cs *brief.Store, snap bus.Snapshot, second model.Handoff) {
	t.Helper()
	const early, late = "is empty input valid?", "the first review rejects, do you agree?"
	next := func(question string) string {
		second.Questions = append(second.Questions, model.Question{
			ClaimEpoch: second.ClaimEpoch, Family: "codex", Question: question, Answer: "yes", AnsweredBy: model.ActorHuman,
		})
		second.ClaimEpoch++
		ad.bus.(*fakeBus).snap.Handoffs = append(slices.Clone(snap.Handoffs), second)
		_, prompt, err := ad.prepareWorkerPrompt(t.Context(), "codex", second)
		if err != nil {
			t.Fatal(err)
		}
		return prompt
	}
	assertContainsAll(t, "early question", next(early), early, "stopped to ask a question")
	if _, err := cs.ShowFirstReview(snap, second, brief.Report{Rationale: "mine"}); err != nil {
		t.Fatal(err)
	}
	prompt := next(late)
	assertContainsAll(t, "late question", prompt, early)
	if strings.Contains(prompt, late) || strings.Contains(prompt, "stopped to ask a question") {
		t.Errorf("the prompt gives away what followed the first review:\n%s", prompt)
	}
	view, err := cs.ShowFirstReview(snap, second, brief.Report{Rationale: "mine again"})
	if err != nil || len(view.Earlier) != 1 || view.Earlier[0].Question != late {
		t.Errorf("after the new review: %+v, %v", view.Earlier, err)
	}
}
