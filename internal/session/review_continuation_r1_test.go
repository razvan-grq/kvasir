package session

// Independent adversarial review tests for (*WorkerAdapter).Continue (V-4031,
// round 1, reviewing e485bc71b4122db7e3efdcb734833a56e4b6e1ee).
//
// Reuses newContFixture, contSetup, contOK, contCommit, contPriorEntry,
// competingSupervisor, assertContainsAll, assertNoForbiddenSubstrings,
// listExecutionIDs, mustReadAttempt, symlinkOrSkip and newUUIDv4 from
// continuation_test.go, execution_test.go and session_test.go.

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func r1WriteAttempt(t *testing.T, repo, id string, attempt int, startedAt int64, fam string, role Role, stm model.StimulusID, hid model.HandoffID, round int, epoch model.ClaimEpoch, harness execution.Harness, outcome *execution.Outcome) {
	t.Helper()
	s := execution.Start{
		InvocationID: id, Attempt: attempt, StartedAtNS: startedAt,
		Family: fam, Role: string(role), Stm: string(stm), HandoffID: string(hid),
		Round: round, Epoch: uint64(epoch),
	}
	if harness == "" {
		if err := execution.WriteStart(repo, s); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := execution.WriteStartWithIdentity(repo, s, execution.LaunchIdentity{
			Harness: harness, Executor: "local", SessionMode: execution.SessionModeFresh,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if outcome != nil {
		o := *outcome
		o.InvocationID, o.Attempt = id, attempt
		if err := execution.WriteOutcome(repo, o); err != nil {
			t.Fatal(err)
		}
	}
}

func r1MustUUID(t *testing.T) string {
	t.Helper()
	id, err := newUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func r1AfterPrior(t *testing.T, fx *contFixture) int64 {
	t.Helper()
	prior := mustReadAttempt(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 1)
	return max(prior.Start.StartedAtNS, prior.Outcome.FinishedAtNS) + 1_000_000
}

func r1ReadOnlyRecord(t *testing.T, repo string, fx *contFixture) (continuationRecord, []byte) {
	t.Helper()
	names := fx.records(t)
	if len(names) != 1 || !strings.HasSuffix(names[0], ".json") {
		t.Fatalf("expected one continuation record, got %v", names)
	}
	raw, err := os.ReadFile(filepath.Join(repo, ".kvasir", "continuations", names[0]))
	if err != nil {
		t.Fatal(err)
	}
	var rec continuationRecord
	if err := json.Unmarshal(raw, &rec, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	return rec, raw
}

func r1AssertNoTmpFiles(t *testing.T, fx *contFixture) {
	t.Helper()
	for _, name := range fx.records(t) {
		if strings.HasSuffix(name, ".tmp") || strings.HasPrefix(name, ".") {
			t.Fatalf("stale temp file in continuations dir: %s", name)
		}
	}
}

func r1AssertRefused(t *testing.T, fx *contFixture, want error) {
	t.Helper()
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
	fx.assertUntouched(t)
}

func r1WriteRebuildPair(t *testing.T, fx *contFixture, id string, base int64, a1Harness execution.Harness, a1Result string, a2Outcome *execution.Outcome) {
	t.Helper()
	r1WriteAttempt(t, fx.ad.primaryRepo, id, 1, base+10, "claude", RoleImplement, "STM-1", "H-A", 1, 2, a1Harness,
		&execution.Outcome{FinishedAtNS: base + 20, Started: true, SessionLost: a1Result == execution.ResultSessionLostRebuilding, Result: a1Result})
	r1WriteAttempt(t, fx.ad.primaryRepo, id, 2, base+30, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude, a2Outcome)
}

// TestR1ContSessionStateChangeBeforeAcquire probes the TOCTOU window between
// checkSessionIdle (pre-guard) and registry.Acquire (post-guard, before launch).
// Both unreleased invocations and foreign-provider entries are rejected by
// checkSessionIdle before the guard, yet Acquire overwrites them without
// rechecking under sessions.lock (finding V4031-01).
func TestR1ContSessionStateChangeBeforeAcquire(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Entry)
		verify func(*testing.T, Entry)
	}{
		{
			name: "unreleased invocation introduced during guard",
			mutate: func(e *Entry) {
				e.InvocationID = "crashed-unreleased"
				e.ActivePID = 0
				e.ChildPID = 0
			},
			verify: func(t *testing.T, e Entry) {
				t.Helper()
				if e.InvocationID != "crashed-unreleased" {
					t.Fatalf("unreleased invocation overwritten: %+v", e)
				}
			},
		},
		{
			name: "foreign provider introduced during guard",
			mutate: func(e *Entry) {
				e.Provider = "codex"
				e.InvocationID = ""
				e.ActivePID = 0
				e.ChildPID = 0
			},
			verify: func(t *testing.T, e Entry) {
				t.Helper()
				if e.Provider != "codex" {
					t.Fatalf("foreign provider overwritten: %+v", e)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			calls := 0
			req := fx.req
			req.Validate = func(context.Context, model.Handoff, string) error {
				calls++
				if calls == 1 {
					contPriorEntry(t, fx, tc.mutate)
				}
				return nil
			}
			err := fx.ad.Continue(t.Context(), req)
			if !errors.Is(err, ErrContinuationRefused) {
				t.Fatalf("expected ErrContinuationRefused when session changed before Acquire, got %v (runner calls=%d, records=%v)",
					err, fx.runner.calls, fx.records(t))
			}
			fx.assertUntouched(t)
			entries, listErr := fx.reg.List()
			if listErr != nil || len(entries) != 1 {
				t.Fatalf("entries=%v err=%v", entries, listErr)
			}
			tc.verify(t, entries[0])
		})
	}
}

// TestR1ContPriorEvidenceAndRebuildEdgeCases probes ambiguous, partial,
// out-of-order, mismatched and pending prior execution chains.
func TestR1ContPriorEvidenceAndRebuildEdgeCases(t *testing.T) {
	refused := []struct {
		name    string
		arrange func(*testing.T, *contFixture)
	}{
		{"missing attempt 1 in rebuild chain", func(t *testing.T, fx *contFixture) {
			base := r1AfterPrior(t, fx)
			id := r1MustUUID(t)
			r1WriteAttempt(t, fx.ad.primaryRepo, id, 2, base+10, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
				&execution.Outcome{FinishedAtNS: base + 20, Started: true, Result: execution.ResultIncompleteClaimed})
			fx.req.PriorInvocationID = id
		}},
		{"gap in rebuild chain attempt 1 and 3", func(t *testing.T, fx *contFixture) {
			base := r1AfterPrior(t, fx)
			id := r1MustUUID(t)
			r1WriteAttempt(t, fx.ad.primaryRepo, id, 1, base+10, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
				&execution.Outcome{FinishedAtNS: base + 20, Started: true, SessionLost: true, Result: execution.ResultSessionLostRebuilding})
			r1WriteAttempt(t, fx.ad.primaryRepo, id, 3, base+30, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
				&execution.Outcome{FinishedAtNS: base + 40, Started: true, Result: execution.ResultIncompleteClaimed})
			fx.req.PriorInvocationID = id
		}},
		{"non-final attempt not session_lost_rebuilding", func(t *testing.T, fx *contFixture) {
			base := r1AfterPrior(t, fx)
			id := r1MustUUID(t)
			r1WriteRebuildPair(t, fx, id, base, execution.HarnessClaude, execution.ResultIncompleteClaimed,
				&execution.Outcome{FinishedAtNS: base + 40, Started: true, Result: execution.ResultIncompleteClaimed})
			fx.req.PriorInvocationID = id
		}},
		{"final attempt in rebuild chain missing outcome", func(t *testing.T, fx *contFixture) {
			base := r1AfterPrior(t, fx)
			id := r1MustUUID(t)
			r1WriteRebuildPair(t, fx, id, base, execution.HarnessClaude, execution.ResultSessionLostRebuilding, nil)
			fx.req.PriorInvocationID = id
		}},
		{"final attempt in rebuild chain completed_transition", func(t *testing.T, fx *contFixture) {
			base := r1AfterPrior(t, fx)
			id := r1MustUUID(t)
			r1WriteRebuildPair(t, fx, id, base, execution.HarnessClaude, execution.ResultSessionLostRebuilding,
				&execution.Outcome{FinishedAtNS: base + 40, Started: true, Result: execution.ResultCompletedTransition})
			fx.req.PriorInvocationID = id
		}},
		{"attempt 1 wrong harness in rebuild chain", func(t *testing.T, fx *contFixture) {
			base := r1AfterPrior(t, fx)
			id := r1MustUUID(t)
			r1WriteRebuildPair(t, fx, id, base, execution.HarnessCodex, execution.ResultSessionLostRebuilding,
				&execution.Outcome{FinishedAtNS: base + 40, Started: true, Result: execution.ResultIncompleteClaimed})
			fx.req.PriorInvocationID = id
		}},
		{"v1 start record without launch identity refused", func(t *testing.T, fx *contFixture) {
			base := r1AfterPrior(t, fx)
			id := r1MustUUID(t)
			r1WriteAttempt(t, fx.ad.primaryRepo, id, 1, base+10, "claude", RoleImplement, "STM-1", "H-A", 1, 2, "",
				&execution.Outcome{FinishedAtNS: base + 20, Started: true, Result: execution.ResultIncompleteClaimed})
			fx.req.PriorInvocationID = id
		}},
		{"earlier execution still pending refused", func(t *testing.T, fx *contFixture) {
			prior := mustReadAttempt(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 1)
			r1WriteAttempt(t, fx.ad.primaryRepo, r1MustUUID(t), 1, prior.Start.StartedAtNS-100, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude, nil)
		}},
		{"earlier execution overlapping prior start refused", func(t *testing.T, fx *contFixture) {
			prior := mustReadAttempt(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 1)
			r1WriteAttempt(t, fx.ad.primaryRepo, r1MustUUID(t), 1, prior.Start.StartedAtNS-100, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
				&execution.Outcome{FinishedAtNS: prior.Start.StartedAtNS + 1, Started: true, Result: execution.ResultIncompleteClaimed})
		}},
		{"same timestamp other execution refused", func(t *testing.T, fx *contFixture) {
			prior := mustReadAttempt(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 1)
			r1WriteAttempt(t, fx.ad.primaryRepo, r1MustUUID(t), 1, prior.Start.StartedAtNS, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
				&execution.Outcome{FinishedAtNS: prior.Start.StartedAtNS, Started: true, Result: execution.ResultIncompleteClaimed})
		}},
		{"other execution started during rebuild chain refused", func(t *testing.T, fx *contFixture) {
			base := r1AfterPrior(t, fx)
			id := r1MustUUID(t)
			r1WriteAttempt(t, fx.ad.primaryRepo, id, 1, base+100, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
				&execution.Outcome{FinishedAtNS: base + 120, Started: true, SessionLost: true, Result: execution.ResultSessionLostRebuilding})
			r1WriteAttempt(t, fx.ad.primaryRepo, id, 2, base+200, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
				&execution.Outcome{FinishedAtNS: base + 220, Started: true, Result: execution.ResultIncompleteClaimed})
			r1WriteAttempt(t, fx.ad.primaryRepo, r1MustUUID(t), 1, base+150, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
				&execution.Outcome{FinishedAtNS: base + 160, Started: true, Result: execution.ResultIncompleteClaimed})
			fx.req.PriorInvocationID = id
		}},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			tc.arrange(t, fx)
			r1AssertRefused(t, fx, ErrContinuationRefused)
		})
	}
	t.Run("rebuilt then provider_error accepted", r1TestRebuiltProviderError)
	t.Run("tiebreak continuation uses review prompt and refuses wrong kind", r1TestTiebreakContinuation)
}

func r1TestRebuiltProviderError(t *testing.T) {
	lost := ExecResult{Started: true, Stderr: []byte("Error: No conversation found with session ID: old-sid\n"), Err: errors.New("exit status 1")}
	failed := ExecResult{Started: true, Err: errors.New("exit status 2")}
	fx := newContFixture(t, contSetup{seedSID: "old-sid", prior: []ExecResult{lost, failed}})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
		return contOK("sid-fresh")
	}
	if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
		t.Fatalf("Continue: %v", err)
	}
	rec, _ := r1ReadOnlyRecord(t, fx.ad.primaryRepo, fx)
	if rec.PriorInvocationID != fx.req.PriorInvocationID || rec.InvocationID != fx.newInvocation(t) || rec.Commit != contCommit {
		t.Fatalf("unexpected record: %+v", rec)
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

func r1TestTiebreakContinuation(t *testing.T) {
	h := model.Handoff{
		ID: "H-TB", Stm: "STM-1", Kind: model.KindTiebreak, Round: 1, ClaimEpoch: 2,
		Status: model.HandoffClaimed, ClaimedBy: famPtr("claude"),
		LeaseExpiresAtNs: int64Ptr(time.Now().Add(time.Hour).UnixNano()),
	}
	fb := &fakeBus{
		cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 2}}},
		snap:     contSnapshot(h),
		claimRet: h,
	}
	ad, cs, _ := setupAdapter(t, fb, &fakeRunner{}, "claude")
	if _, err := cs.PublishBrief(brief.Brief{
		Stm: "STM-1", HandoffID: "H-TB", Round: 1, ObjectiveRevision: 1,
		Kind: model.KindTiebreak, Assignment: "tiebreak H-TB",
	}); err != nil {
		t.Fatal(err)
	}
	dir := worktreeDir(ad.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	hr := &hookRunner{onRun: func(int, []string, string, []string) ExecResult { return contOK("sid-tb-prior") }}
	ad.runner = hr
	_ = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"})
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 {
		t.Fatalf("expected 1 prior tiebreak execution, got %v", ids)
	}
	var prompt string
	hr.calls = 0
	hr.onRun = func(_ int, args []string, _ string, _ []string) ExecResult {
		prompt = args[len(args)-1]
		return contOK("sid-tb-continued")
	}
	req := ContinuationRequest{
		Stm: h.Stm, HandoffID: h.ID, Family: "claude", Round: h.Round, Epoch: h.ClaimEpoch,
		PriorInvocationID: ids[0], Commit: contCommit,
		Validate: func(context.Context, model.Handoff, string) error { return nil },
	}
	if err := ad.Continue(t.Context(), req); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("Continue: %v", err)
	}
	assertContainsAll(t, "tiebreak prompt", prompt, "Role: tiebreak (claude)", "Source-first rule", "Continuation:")
	rec, _ := r1ReadOnlyRecord(t, ad.primaryRepo, &contFixture{ad: ad})
	if rec.Kind != model.KindTiebreak || rec.HandoffID != "H-TB" {
		t.Fatalf("unexpected tiebreak record: %+v", rec)
	}
	fb.mu.Lock()
	fb.snap.Handoffs[0].Kind = model.KindVerify
	fb.mu.Unlock()
	if err := ad.Continue(t.Context(), req); !errors.Is(err, ErrContinuationRefused) {
		t.Fatalf("wrong kind got %v, want ErrContinuationRefused", err)
	}
}

// TestR1ContRebuildAnomalies verifies checkPriorAttempts and allFinishedBefore
// against a non-final session_lost_rebuilding lacking Started/SessionLost
// (finding V4031-03) and an out-of-order timestamped rebuild chain overlapped
// by another invocation (finding V4031-02).
func TestR1ContRebuildAnomalies(t *testing.T) {
	t.Run("non-final rebuild lacking started and session_lost", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		base := r1AfterPrior(t, fx)
		id := r1MustUUID(t)
		r1WriteAttempt(t, fx.ad.primaryRepo, id, 1, base+100, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
			&execution.Outcome{FinishedAtNS: base + 110, Started: false, SessionLost: false, Result: execution.ResultSessionLostRebuilding})
		r1WriteAttempt(t, fx.ad.primaryRepo, id, 2, base+120, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
			&execution.Outcome{FinishedAtNS: base + 130, Started: true, Result: execution.ResultIncompleteClaimed})
		fx.req.PriorInvocationID = id
		if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationRefused) {
			t.Errorf("BUG: accepted non-final session_lost_rebuilding with Started=false, SessionLost=false: err=%v calls=%d", err, fx.runner.calls)
		}
	})
	t.Run("clock-skewed rebuild overlapped by other invocation", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		base := r1AfterPrior(t, fx)
		id := r1MustUUID(t)
		// Attempt 1 has a later timestamp than Attempt 2 (clock skew).
		r1WriteAttempt(t, fx.ad.primaryRepo, id, 1, base+300, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
			&execution.Outcome{FinishedAtNS: base + 350, Started: true, SessionLost: true, Result: execution.ResultSessionLostRebuilding})
		r1WriteAttempt(t, fx.ad.primaryRepo, id, 2, base+100, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
			&execution.Outcome{FinishedAtNS: base + 150, Started: true, Result: execution.ResultIncompleteClaimed})
		// Other invocation overlaps Attempt 2 (base+110..base+120), but precedes Attempt 1 (base+300).
		r1WriteAttempt(t, fx.ad.primaryRepo, r1MustUUID(t), 1, base+110, "claude", RoleImplement, "STM-1", "H-A", 1, 2, execution.HarnessClaude,
			&execution.Outcome{FinishedAtNS: base + 120, Started: true, Result: execution.ResultIncompleteClaimed})
		fx.req.PriorInvocationID = id
		if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationRefused) {
			t.Errorf("BUG: accepted clock-skewed rebuild chain overlapped by another invocation: err=%v calls=%d", err, fx.runner.calls)
		}
	})
}

// TestR1ContRequestValidationEdgeCases checks canonical UUIDv4, SHA-1/SHA-256
// commit IDs, punctuation-distinct record names and identifier edge cases.
func TestR1ContRequestValidationEdgeCases(t *testing.T) {
	sha256Commit := model.CommitHash(strings.Repeat("b", 64))
	t.Run("accepts 64-hex SHA-256 commit", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		fx.req.Commit = sha256Commit
		fx.runner.onRun = func(int, []string, string, []string) ExecResult {
			fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
			return contOK("sid-sha256")
		}
		if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
			t.Fatalf("SHA-256 commit refused: %v", err)
		}
		rec, _ := r1ReadOnlyRecord(t, fx.ad.primaryRepo, fx)
		if rec.Commit != sha256Commit {
			t.Fatalf("record commit = %q, want %q", rec.Commit, sha256Commit)
		}
	})
	t.Run("rejects malformed UUIDs commits and segments", r1TestMalformedRequests)
	t.Run("distinct record names for H-1 and H_1", func(t *testing.T) {
		n1, err1 := continuationFileName("STM-1", "H-1", 1, 2)
		n2, err2 := continuationFileName("STM-1", "H_1", 1, 2)
		if err1 != nil || err2 != nil || n1 == n2 || strings.Contains(n1, "H-1") || strings.Contains(n1, "STM-1") {
			t.Fatalf("bad record names: n1=%q (%v) n2=%q (%v)", n1, err1, n2, err2)
		}
	})
}

func r1TestMalformedRequests(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	bad := map[string]func(*ContinuationRequest){
		"uppercase UUID":        func(r *ContinuationRequest) { r.PriorInvocationID = strings.ToUpper(r.PriorInvocationID) },
		"UUIDv1":                func(r *ContinuationRequest) { r.PriorInvocationID = "11111111-2222-1333-8444-555555555555" },
		"UUID bad variant":      func(r *ContinuationRequest) { r.PriorInvocationID = "11111111-2222-4333-0444-555555555555" },
		"UUID trailing newline": func(r *ContinuationRequest) { r.PriorInvocationID += "\n" },
		"uppercase commit":      func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("A", 40)) },
		"39-hex commit":         func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("a", 39)) },
		"41-hex commit":         func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("a", 41)) },
		"63-hex commit":         func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("a", 63)) },
		"65-hex commit":         func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("a", 65)) },
		"commit trailing nl":    func(r *ContinuationRequest) { r.Commit += "\n" },
		"negative round":        func(r *ContinuationRequest) { r.Round = -1 },
		"dot stm":               func(r *ContinuationRequest) { r.Stm = ".STM-1" },
		"backslash handoff":     func(r *ContinuationRequest) { r.HandoffID = `H\A` },
		"nul family":            func(r *ContinuationRequest) { r.Family = "cla\x00ude" },
	}
	for name, change := range bad {
		t.Run(name, func(t *testing.T) {
			req := fx.req
			change(&req)
			if err := fx.ad.Continue(t.Context(), req); !errors.Is(err, ErrContinuationRefused) {
				t.Fatalf("got %v, want ErrContinuationRefused", err)
			}
			fx.assertUntouched(t)
		})
	}
}

// TestR1ContMutationsUnderOwnership verifies that bus, worktree, ledger,
// continuation-record and context changes occurring under session ownership
// stop the launch without consuming the claim or leaving reservations.
func TestR1ContMutationsUnderOwnership(t *testing.T) {
	cases := []struct {
		name string
		act  func(*testing.T, *contFixture, context.CancelFunc)
		want error
	}{
		{"mode becomes incident", func(_ *testing.T, fx *contFixture, _ context.CancelFunc) {
			fx.mutate(func(s *bus.Snapshot) { s.Bus.Mode = model.ModeIncident })
		}, ErrContinuationRefused},
		{"stimulus settles", func(_ *testing.T, fx *contFixture, _ context.CancelFunc) {
			fx.mutate(func(s *bus.Snapshot) { s.Stimuli[0].Status = model.StimulusSettled })
		}, ErrContinuationRefused},
		{"worktree replaced with symlink", func(t *testing.T, fx *contFixture, _ context.CancelFunc) {
			t.Helper()
			if err := os.Remove(fx.dir); err != nil {
				t.Fatal(err)
			}
			symlinkOrSkip(t, t.TempDir(), fx.dir)
		}, ErrContinuationRefused},
		{"execution ledger corrupted", func(t *testing.T, fx *contFixture, _ context.CancelFunc) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(fx.ad.primaryRepo, ".kvasir", "executions", "bad"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, ErrContinuationRefused},
		{"continuation record appears externally", func(t *testing.T, fx *contFixture, _ context.CancelFunc) {
			t.Helper()
			if err := writeContinuationRecord(fx.ad.primaryRepo, continuationRecord{
				SchemaVersion: 1, Stm: fx.req.Stm, HandoffID: fx.req.HandoffID, Kind: model.KindImplement,
				Family: fx.req.Family, Round: fx.req.Round, Epoch: fx.req.Epoch,
				Commit: fx.req.Commit, PriorInvocationID: fx.req.PriorInvocationID, InvocationID: r1MustUUID(t),
			}); err != nil {
				t.Fatal(err)
			}
		}, ErrContinuationUsed},
		{"context cancelled right after guard 2", func(_ *testing.T, _ *contFixture, cancel context.CancelFunc) {
			cancel()
		}, ErrContinuationRefused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r1RunOwnershipMutationCase(t, tc.act, tc.want)
		})
	}
}

func r1RunOwnershipMutationCase(t *testing.T, act func(*testing.T, *contFixture, context.CancelFunc), want error) {
	t.Helper()
	fx := newContFixture(t, contSetup{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	req := fx.req
	req.Validate = func(context.Context, model.Handoff, string) error {
		calls++
		if calls == 2 {
			act(t, fx, cancel)
		}
		return nil
	}
	err := fx.ad.Continue(ctx, req)
	if !errors.Is(err, want) || calls != 2 || fx.runner.calls != 0 {
		t.Fatalf("got err=%v calls=%d runner=%d, want %v", err, calls, fx.runner.calls, want)
	}
	if !errors.Is(want, ErrContinuationUsed) && len(fx.records(t)) != 0 {
		t.Fatalf("one-shot unexpectedly consumed: %v", fx.records(t))
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
	r1AssertNoTmpFiles(t, fx)
}

// TestR1ContRecordConfinementAndNoLeaks verifies permissions, symlink/corrupt
// record refusal, and that secrets, paths, prompts and provider session IDs
// never enter the continuation record or refusal errors.
func TestR1ContRecordConfinementAndNoLeaks(t *testing.T) {
	t.Run("record modes and no canary leaks", r1TestRecordModesAndNoLeaks)
	t.Run("pre-existing corrupt file fails closed", func(t *testing.T) {
		r1TestExistingRecordPath(t, false)
	})
	t.Run("pre-existing symlink fails closed", func(t *testing.T) {
		r1TestExistingRecordPath(t, true)
	})
}

func r1TestRecordModesAndNoLeaks(t *testing.T) {
	fx := newContFixture(t, contSetup{seedSID: "sid-secret-prior"})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		return ExecResult{
			Started: true,
			Stdout:  []byte(`{"session_id":"sid-secret-new","payload":"CANARY_PAYLOAD_XYZ"}`),
			Stderr:  []byte("CANARY_STDERR_SECRET"),
		}
	}
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("Continue: %v", err)
	}
	rec, raw := r1ReadOnlyRecord(t, fx.ad.primaryRepo, fx)
	if rec.SchemaVersion != 1 || rec.PriorInvocationID != fx.req.PriorInvocationID || rec.InvocationID != fx.newInvocation(t) {
		t.Fatalf("unexpected record: %+v", rec)
	}
	r1AssertNoTmpFiles(t, fx)
	assertNoForbiddenSubstrings(t, "continuation record", raw, []string{
		"sid-secret", "CANARY_PAYLOAD_XYZ", "CANARY_STDERR_SECRET",
		"Role:", "Continuation:", filepath.Base(filepath.Dir(fx.ad.primaryRepo)),
	})
	if runtime.GOOS != "windows" {
		r1AssertMode(t, filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations"), 0o700)
		r1AssertMode(t, filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations", fx.records(t)[0]), 0o600)
	}
}

func r1AssertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != want {
		t.Fatalf("%s perm = %o, want %o", path, perm, want)
	}
}

func r1TestExistingRecordPath(t *testing.T, link bool) {
	fx := newContFixture(t, contSetup{})
	recDir := filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations")
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	recName, err := continuationFileName(fx.req.Stm, fx.req.HandoffID, fx.req.Round, fx.req.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	recPath := filepath.Join(recDir, recName)
	if link {
		symlinkOrSkip(t, filepath.Join(t.TempDir(), "target"), recPath)
	} else if err := os.WriteFile(recPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
		t.Fatalf("got %v, want ErrContinuationUsed", err)
	}
	if fx.runner.calls != 0 {
		t.Fatalf("provider launched %d times", fx.runner.calls)
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

// TestR1ContPostCheckFailureConsumesOneShotAndKeepsClaim verifies that when the
// launched continuation exits 0 and post-check fails, the one-shot record is
// preserved, the claim is kept and retries are refused.
func TestR1ContPostCheckFailureConsumesOneShotAndKeepsClaim(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		fx.fb.mu.Lock()
		fx.fb.statusErr = errors.New("bus unreadable")
		fx.fb.mu.Unlock()
		return contOK("sid-postfail")
	}
	err := fx.ad.Continue(t.Context(), fx.req)
	if !errors.Is(err, ErrPostCheckFailed) {
		t.Fatalf("got %v, want ErrPostCheckFailed", err)
	}
	fx.fb.mu.Lock()
	fx.fb.statusErr = nil
	fx.fb.mu.Unlock()
	if retryErr := fx.ad.Continue(t.Context(), fx.req); !errors.Is(retryErr, ErrContinuationUsed) {
		t.Fatalf("retry got %v, want ErrContinuationUsed", retryErr)
	}
	if fx.runner.calls != 1 {
		t.Fatalf("calls=%d, want 1", fx.runner.calls)
	}
	att := mustReadAttempt(t, fx.ad.primaryRepo, fx.newInvocation(t), 1)
	if att.LaunchIdentity == nil || att.LaunchIdentity.SessionMode != execution.SessionModeFresh || att.Outcome == nil || att.Outcome.Result != execution.ResultPostCheckFailed {
		t.Fatalf("unexpected continuation attempt: identity=%+v outcome=%+v", att.LaunchIdentity, att.Outcome)
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

// TestR1ContCompetingSupervisorAfterFirstFailure verifies that a second
// supervisor blocked past guard call 1 sees ErrContinuationUsed (not a second
// launch) after the first supervisor finishes with provider_error and releases
// its session and slot.
func TestR1ContCompetingSupervisorAfterFirstFailure(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	other := competingSupervisor(t, fx)
	providerErr := errors.New("exit status 2")
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		return ExecResult{Started: true, Err: providerErr}
	}

	// Let the other supervisor pass the idle check before the first takes the
	// session. Run the first to completion while the other is still in its guard.
	var first sync.Once
	var firstErr error
	req := fx.req
	req.Validate = func(context.Context, model.Handoff, string) error {
		first.Do(func() { firstErr = fx.ad.Continue(t.Context(), fx.req) })
		return nil
	}
	otherErr := other.Continue(t.Context(), req)
	if !errors.Is(firstErr, providerErr) || !errors.Is(otherErr, ErrContinuationUsed) {
		t.Fatalf("first=%v other=%v, want provider failure then ErrContinuationUsed", firstErr, otherErr)
	}
	if fx.runner.calls != 1 || len(fx.records(t)) != 1 {
		t.Fatalf("calls=%d records=%v", fx.runner.calls, fx.records(t))
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

// TestR1ContNonClaudeFreshLaunchAndRegistrySID tests fresh-launch flags and
// records what happens to the stored ProviderSessionID when codex or gemini
// exits 0 without emitting a new session ID on stdout.
func TestR1ContNonClaudeFreshLaunchAndRegistrySID(t *testing.T) {
	cases := []struct {
		family      string
		forbiddenFl string
	}{
		{"codex", "resume"},
		{"gemini", "--conversation"},
	}
	for _, tc := range cases {
		t.Run(tc.family, func(t *testing.T) {
			h := model.Handoff{
				ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2,
				Status: model.HandoffClaimed, ClaimedBy: famPtr(model.FamilyID(tc.family)),
				LeaseExpiresAtNs: int64Ptr(time.Now().Add(time.Hour).UnixNano()),
			}
			fb := &fakeBus{
				cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{model.FamilyID(tc.family): {MaxWIP: 2}}},
				snap:     contSnapshot(h),
				claimRet: h,
			}
			ad, _, reg := setupAdapter(t, fb, &fakeRunner{}, tc.family)
			dir := worktreeDir(ad.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			seedPriorSession(t, ad, reg, RoleImplement, h.Stm, h.ID, "sid-prior-old")
			hr := &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
				return ExecResult{Started: true, Stdout: []byte(`{}`)}
			}}
			ad.runner = hr
			_ = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: model.FamilyID(tc.family), Stm: "STM-1"})
			ids := listExecutionIDs(t, ad.primaryRepo)
			if len(ids) != 1 {
				t.Fatalf("expected 1 prior execution, got %v", ids)
			}
			var args []string
			hr.calls = 0
			hr.onRun = func(_ int, a []string, _ string, _ []string) ExecResult {
				args = a
				return ExecResult{Started: true, Stdout: []byte(`{}`)}
			}
			req := ContinuationRequest{
				Stm: h.Stm, HandoffID: h.ID, Family: model.FamilyID(tc.family),
				Round: h.Round, Epoch: h.ClaimEpoch, PriorInvocationID: ids[0], Commit: contCommit,
				Validate: func(context.Context, model.Handoff, string) error { return nil },
			}
			if err := ad.Continue(t.Context(), req); !errors.Is(err, ErrIncompleteTurn) {
				t.Fatalf("Continue: %v", err)
			}
			if slices.Contains(args, tc.forbiddenFl) || slices.Contains(args, "sid-prior-old") {
				t.Fatalf("expected fresh launch without prior session ID: %v", args)
			}
			entries, err := reg.List()
			if err != nil || len(entries) != 1 {
				t.Fatalf("entries=%v err=%v", entries, err)
			}
			t.Logf("%s post-continuation registry ProviderSessionID=%q", tc.family, entries[0].ProviderSessionID)
		})
	}
}
