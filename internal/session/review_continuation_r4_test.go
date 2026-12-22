package session

// Independent adversarial review tests for (*WorkerAdapter).Continue (V-4051,
// round 1, reviewing 86b9ea1d254374cea4aa3efd3e7b88886c094000 against
// source.json revision 1).
//
// Reuses newContFixture, contSetup, contOK, contCommit, contSnapshot,
// contAttempt, contWriteAttempt, contWriteElsewhere, contOtherAssignments,
// contInvocation, contPriorEntry, competingSupervisor, assertContAdmission,
// assertContainsAll, assertNoForbiddenSubstrings, listExecutionIDs,
// mustReadAttempt, newUUIDv4, and hookRunner from continuation_test.go,
// execution_test.go, and session_test.go. Avoids chmod-based denials so tests
// behave identically on macOS, Linux as root, and Windows.

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"regexp"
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

var r4RecordFileRE = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)

func r4MustUUID(t *testing.T) string {
	t.Helper()
	id, err := newUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func r4WriteAttempt(
	t *testing.T,
	repo, id string,
	attempt int,
	fam string,
	role Role,
	stm model.StimulusID,
	hid model.HandoffID,
	round int,
	epoch model.ClaimEpoch,
	startNs, finishNs int64,
	harness execution.Harness,
	started, lost bool,
	result string,
) {
	t.Helper()
	s := execution.Start{
		InvocationID: id, Attempt: attempt, StartedAtNS: startNs,
		Family: fam, Role: string(role), Stm: string(stm), HandoffID: string(hid),
		Round: round, Epoch: uint64(epoch),
	}
	var err error
	if harness == "" {
		err = execution.WriteStart(repo, s)
	} else {
		err = execution.WriteStartWithIdentity(repo, s, execution.LaunchIdentity{
			Harness: harness, Executor: "local", SessionMode: execution.SessionModeFresh,
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	if result == "" {
		return
	}
	o := execution.Outcome{
		InvocationID: id, Attempt: attempt, FinishedAtNS: finishNs,
		Started: started, SessionLost: lost, Result: result,
	}
	if err := execution.WriteOutcome(repo, o); err != nil {
		t.Fatal(err)
	}
}

func r4AssertRefusedClean(t *testing.T, fx *contFixture, err error, maxGuards int) {
	t.Helper()
	if !errors.Is(err, ErrContinuationRefused) {
		t.Fatalf("got %v, want ErrContinuationRefused", err)
	}
	if len(fx.guards) > maxGuards {
		t.Fatalf("guard ran %d times (max %d): %v", len(fx.guards), maxGuards, fx.guards)
	}
	if strings.Contains(err.Error(), fx.dir) || strings.Contains(err.Error(), fx.ad.primaryRepo) {
		t.Fatalf("error leaked local path: %v", err)
	}
	fx.assertUntouched(t)
	fx.assertNoReservations(t)
}

func r4NewRoleFixture(t *testing.T, fam model.FamilyID, kind model.HandoffKind, hid model.HandoffID, stdout string) *contFixture {
	t.Helper()
	h := model.Handoff{
		ID: hid, Stm: "STM-1", Kind: kind, Round: 1, ClaimEpoch: 2,
		Status: model.HandoffClaimed, ClaimedBy: famPtr(fam),
		LeaseExpiresAtNs: int64Ptr(time.Now().Add(time.Hour).UnixNano()),
	}
	fb := &fakeBus{
		cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{fam: {MaxWIP: 2}}},
		snap:     contSnapshot(h),
		claimRet: h,
	}
	ad, cs, reg := setupAdapter(t, fb, &fakeRunner{}, string(fam))
	if _, err := cs.PublishBrief(brief.Brief{
		Stm: "STM-1", HandoffID: hid, Round: 1, ObjectiveRevision: 1,
		Kind: kind, Assignment: "review " + string(hid),
	}); err != nil {
		t.Fatal(err)
	}
	fx := &contFixture{ad: ad, fb: fb, cs: cs, reg: reg}
	fx.dir = worktreeDir(ad.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	if err := os.MkdirAll(fx.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fx.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		return ExecResult{Started: true, Stdout: []byte(stdout)}
	}}
	ad.runner = fx.runner
	_ = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: fam, Stm: "STM-1"})
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 || fx.runner.calls != 1 {
		t.Fatalf("prior run for %s: ids=%v calls=%d", fam, ids, fx.runner.calls)
	}
	fx.req = ContinuationRequest{
		Stm: h.Stm, HandoffID: h.ID, Family: fam, Round: h.Round, Epoch: h.ClaimEpoch,
		PriorInvocationID: ids[0], Commit: contCommit,
		Validate: func(_ context.Context, got model.Handoff, dir string) error {
			fx.guards = append(fx.guards, string(got.ID)+"|"+dir)
			return nil
		},
	}
	fx.runner.calls = 0
	fx.runner.onRun = nil
	return fx
}

// TestR4PriorIDCrossAssignmentVariants verifies F-4033-1 across attempt
// positions (1, 2, 3), all four assignment coordinates, outcome states, and
// timestamps, and confirms unrelated invocation IDs remain ignored.
func TestR4PriorIDCrossAssignmentVariants(t *testing.T) {
	const (
		rebuilding = execution.ResultSessionLostRebuilding
		incomplete = execution.ResultIncompleteClaimed
		provErr    = execution.ResultProviderError
		completed  = execution.ResultCompletedTransition
		postFail   = execution.ResultPostCheckFailed
		runnerErr  = execution.ResultRunnerError
		ownerOK    = execution.ResultOwnerExitOK
	)
	states := map[string]contAttempt{
		"incomplete":          {10, 20, true, false, incomplete},
		"pending":             {start: 10},
		"completed":           {10, 20, true, false, completed},
		"provider_error":      {10, 20, true, false, provErr},
		"rebuilding":          {10, 20, true, true, rebuilding},
		"post_check_failed":   {10, 20, true, false, postFail},
		"runner_error":        {10, 20, false, false, runnerErr},
		"owner_exit_ok":       {10, 20, true, false, ownerOK},
		"never_started_error": {10, 20, false, false, provErr},
	}
	for assignName, change := range contOtherAssignments {
		for stateName, att := range states {
			t.Run(assignName+" attempt 2 "+stateName, func(t *testing.T) {
				fx := newContFixture(t, contSetup{})
				contWriteElsewhere(t, fx, fx.req.PriorInvocationID, 2, change, att)
				r4AssertRefusedClean(t, fx, fx.ad.Continue(t.Context(), fx.req), 0)
			})
		}
	}

	t.Run("attempt 1 on other assignment before valid attempt 2", func(t *testing.T) {
		for assignName, change := range contOtherAssignments {
			t.Run(assignName, func(t *testing.T) {
				fx := newContFixture(t, contSetup{})
				id := r4MustUUID(t)
				base := time.Now().Add(time.Minute).UnixNano()
				other := fx.req
				change(&other)
				r4WriteAttempt(t, fx.ad.primaryRepo, id, 1, "claude", RoleImplement,
					other.Stm, other.HandoffID, other.Round, other.Epoch,
					base+10, base+20, execution.HarnessClaude, true, true, rebuilding)
				contWriteAttempt(t, fx, id, 2, RoleImplement, base, contAttempt{30, 40, true, false, incomplete})
				fx.req.PriorInvocationID = id
				r4AssertRefusedClean(t, fx, fx.ad.Continue(t.Context(), fx.req), 0)
			})
		}
	})

	t.Run("attempt 3 on other assignment after valid rebuild chain", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		id := r4MustUUID(t)
		base := time.Now().Add(time.Minute).UnixNano()
		contWriteAttempt(t, fx, id, 1, RoleImplement, base, contAttempt{10, 20, true, true, rebuilding})
		contWriteAttempt(t, fx, id, 2, RoleImplement, base, contAttempt{30, 40, true, false, incomplete})
		contWriteElsewhere(t, fx, id, 3, contOtherAssignments["other handoff"], contAttempt{start: 50})
		fx.req.PriorInvocationID = id
		r4AssertRefusedClean(t, fx, fx.ad.Continue(t.Context(), fx.req), 0)
	})

	t.Run("prior ID present only on another assignment", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		id := r4MustUUID(t)
		contWriteElsewhere(t, fx, id, 1, contOtherAssignments["other stimulus"], contAttempt{10, 20, true, false, incomplete})
		fx.req.PriorInvocationID = id
		r4AssertRefusedClean(t, fx, fx.ad.Continue(t.Context(), fx.req), 0)
	})

	t.Run("earlier timestamped conflict on other assignment", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		prior := mustReadAttempt(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 1)
		r4WriteAttempt(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 2, "claude", RoleImplement,
			"STM-2", fx.req.HandoffID, fx.req.Round, fx.req.Epoch,
			prior.Start.StartedAtNS-1000, prior.Start.StartedAtNS-900, execution.HarnessClaude, true, false, incomplete)
		r4AssertRefusedClean(t, fx, fx.ad.Continue(t.Context(), fx.req), 0)
	})

	t.Run("unrelated ID with pending or inverted other assignment stays ignored", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		for _, change := range contOtherAssignments {
			contWriteElsewhere(t, fx, r4MustUUID(t), 1, change, contAttempt{start: 10})
			contWriteElsewhere(t, fx, r4MustUUID(t), 1, change, contAttempt{90, 80, true, false, incomplete})
		}
		assertContAdmission(t, fx, true)
	})
}

// TestR4PriorIDConflictDuringValidation verifies that a conflicting record
// appearing under PriorInvocationID during either guard call refuses before
// any continuation record or launch and leaves no reservations behind.
func TestR4PriorIDConflictDuringValidation(t *testing.T) {
	cases := []struct {
		name   string
		call   int
		change func(*ContinuationRequest)
		att    contAttempt
	}{
		{"first guard other stimulus pending", 1, contOtherAssignments["other stimulus"], contAttempt{start: 10}},
		{"first guard other round incomplete", 1, contOtherAssignments["other round"], contAttempt{10, 20, true, false, execution.ResultIncompleteClaimed}},
		{"second guard other epoch completed", 2, contOtherAssignments["other epoch"], contAttempt{10, 20, true, false, execution.ResultCompletedTransition}},
		{"second guard other handoff owner", 2, contOtherAssignments["other handoff"], contAttempt{10, 20, true, false, execution.ResultOwnerExitOK}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			calls := 0
			req := fx.req
			req.Validate = func(_ context.Context, got model.Handoff, dir string) error {
				calls++
				fx.guards = append(fx.guards, string(got.ID)+"|"+dir)
				if calls == tc.call {
					contWriteElsewhere(t, fx, fx.req.PriorInvocationID, 2, tc.change, tc.att)
				}
				return nil
			}
			r4AssertRefusedClean(t, fx, fx.ad.Continue(t.Context(), req), tc.call)
			if calls != tc.call {
				t.Fatalf("guard calls = %d, want %d", calls, tc.call)
			}
		})
	}
}

// TestR4IdentityFamilyRoleHarnessChecks confirms same-assignment attempts with
// mismatched family, role, harness, or missing launch identity are refused.
func TestR4IdentityFamilyRoleHarnessChecks(t *testing.T) {
	const (
		rebuilding = execution.ResultSessionLostRebuilding
		incomplete = execution.ResultIncompleteClaimed
	)
	cases := []struct {
		name    string
		fam     string
		role    Role
		harness execution.Harness
		onFirst bool
	}{
		{"attempt 2 other family", "codex", RoleImplement, execution.HarnessClaude, false},
		{"attempt 2 other role", "claude", RoleVerify, execution.HarnessClaude, false},
		{"attempt 2 other harness", "claude", RoleImplement, execution.HarnessCodex, false},
		{"attempt 2 missing launch identity", "claude", RoleImplement, "", false},
		{"attempt 1 other family", "codex", RoleImplement, execution.HarnessClaude, true},
		{"attempt 1 other role", "claude", RoleVerify, execution.HarnessClaude, true},
		{"attempt 1 other harness", "claude", RoleImplement, execution.HarnessAgy, true},
		{"attempt 1 missing launch identity", "claude", RoleImplement, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			id := r4MustUUID(t)
			base := time.Now().Add(time.Minute).UnixNano()
			if tc.onFirst {
				r4WriteAttempt(t, fx.ad.primaryRepo, id, 1, tc.fam, tc.role,
					fx.req.Stm, fx.req.HandoffID, fx.req.Round, fx.req.Epoch,
					base+10, base+20, tc.harness, true, true, rebuilding)
				contWriteAttempt(t, fx, id, 2, RoleImplement, base, contAttempt{30, 40, true, false, incomplete})
			} else {
				contWriteAttempt(t, fx, id, 1, RoleImplement, base, contAttempt{10, 20, true, true, rebuilding})
				r4WriteAttempt(t, fx.ad.primaryRepo, id, 2, tc.fam, tc.role,
					fx.req.Stm, fx.req.HandoffID, fx.req.Round, fx.req.Epoch,
					base+30, base+40, tc.harness, true, false, incomplete)
			}
			fx.req.PriorInvocationID = id
			r4AssertRefusedClean(t, fx, fx.ad.Continue(t.Context(), fx.req), 0)
		})
	}
}

// TestR4TimestampOrderingAndEqualityBoundaries checks exact 1ns ordering edges
// on both single-invocation chains and competing executions of the assignment.
func TestR4TimestampOrderingAndEqualityBoundaries(t *testing.T) {
	const (
		rebuilding = execution.ResultSessionLostRebuilding
		incomplete = execution.ResultIncompleteClaimed
	)
	rebuild := func(s, f int64) contAttempt { return contAttempt{s, f, true, true, rebuilding} }
	ended := func(s, f int64) contAttempt { return contAttempt{s, f, true, false, incomplete} }
	cases := []struct {
		name   string
		chain  []contAttempt
		other  []contAttempt
		accept bool
	}{
		{"other ends exactly at prior start", []contAttempt{ended(100, 120)}, []contAttempt{ended(80, 100)}, true},
		{"other starts at prior start zero length", []contAttempt{ended(100, 120)}, []contAttempt{ended(100, 100)}, false},
		{"other ends 1ns after prior start", []contAttempt{ended(100, 120)}, []contAttempt{ended(99, 101)}, false},
		{"other inverted by 1ns", []contAttempt{ended(100, 120)}, []contAttempt{ended(50, 49)}, false},
		{"chain equal timestamps", []contAttempt{rebuild(100, 100), ended(100, 100)}, nil, true},
		{"chain overlaps by 1ns", []contAttempt{rebuild(100, 102), ended(101, 103)}, nil, false},
		{"chain attempt 1 inverted by 1ns", []contAttempt{rebuild(101, 100), ended(102, 103)}, nil, false},
		{"chain attempt 2 inverted by 1ns", []contAttempt{rebuild(100, 101), ended(102, 101)}, nil, false},
		{"other touches inside chain gap", []contAttempt{rebuild(100, 120), ended(140, 150)}, []contAttempt{ended(120, 140)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			base := time.Now().Add(time.Minute).UnixNano()
			fx.req.PriorInvocationID = contInvocation(t, fx, RoleImplement, base, tc.chain...)
			if len(tc.other) > 0 {
				contInvocation(t, fx, RoleImplement, base, tc.other...)
			}
			assertContAdmission(t, fx, tc.accept)
		})
	}
}

// TestR4RecordPrivacyDistinctKeysAndEpochIsolation checks record schema,
// absence of session IDs/paths/payloads, key separation for punctuation/case
// and epochs, and one-shot consumption.
func TestR4RecordPrivacyDistinctKeysAndEpochIsolation(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		return ExecResult{Started: true, Stdout: []byte(`{"session_id":"sid-new-secret","payload":"RAW_PROVIDER_OUTPUT"}`)}
	}
	err := fx.ad.Continue(t.Context(), fx.req)
	if !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("Continue: %v", err)
	}
	r4AssertRecordSchemaAndPrivacy(t, fx)
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) || !errors.Is(err, ErrContinuationRefused) {
		t.Fatalf("second call = %v, want ErrContinuationUsed", err)
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
	r4AssertDistinctContinuationKeys(t)
}

func r4AssertRecordSchemaAndPrivacy(t *testing.T, fx *contFixture) {
	t.Helper()
	names := fx.records(t)
	if len(names) != 1 || !r4RecordFileRE.MatchString(names[0]) {
		t.Fatalf("record names = %v", names)
	}
	raw, err := os.ReadFile(filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations", names[0]))
	if err != nil {
		t.Fatal(err)
	}
	var rec continuationRecord
	if err := json.Unmarshal(raw, &rec, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("decode record: %v", err)
	}
	want := continuationRecord{
		SchemaVersion: 1, Stm: "STM-1", HandoffID: "H-A", Kind: model.KindImplement, Family: "claude",
		Round: 1, Epoch: 2, Commit: contCommit, PriorInvocationID: fx.req.PriorInvocationID,
		InvocationID: fx.newInvocation(t), CreatedAtNs: rec.CreatedAtNs,
	}
	if rec != want || rec.CreatedAtNs <= 0 {
		t.Fatalf("record = %+v, want %+v", rec, want)
	}
	assertNoForbiddenSubstrings(t, "continuation record", raw, []string{
		"sid-prior", "sid-new-secret", "RAW_PROVIDER_OUTPUT",
		filepath.Base(filepath.Dir(fx.ad.primaryRepo)), "Role:", "Continuation:",
	})
}

func r4AssertDistinctContinuationKeys(t *testing.T) {
	t.Helper()
	tuples := []struct {
		stm   model.StimulusID
		hid   model.HandoffID
		round int
		epoch model.ClaimEpoch
	}{
		{"STM-1", "H-1", 1, 2},
		{"STM-1", "H_1", 1, 2},
		{"STM-1", "H-a", 1, 2},
		{"STM-1", "H-A", 1, 2},
		{"STM-1", "H-1", 2, 2},
		{"STM-1", "H-1", 1, 3},
	}
	seen := make(map[string]struct{}, len(tuples))
	for _, tup := range tuples {
		name, err := continuationFileName(tup.stm, tup.hid, tup.round, tup.epoch)
		if err != nil {
			t.Fatal(err)
		}
		if _, dup := seen[name]; dup {
			t.Fatalf("continuation key collision on %+v (%q)", tup, name)
		}
		seen[name] = struct{}{}
	}
}

// TestR4NonClaudeRolesAndCrossAssignment checks codex verify and gemini
// tiebreak continuations launch fresh, persist proper metadata, and reject
// cross-assignment conflicts before invoking the callback.
func TestR4NonClaudeRolesAndCrossAssignment(t *testing.T) {
	cases := []struct {
		name      string
		fam       model.FamilyID
		kind      model.HandoffKind
		hid       model.HandoffID
		priorOut  string
		freshOut  string
		roleMark  string
		badArg    string
		freshMark string
	}{
		{
			name:      "codex verify",
			fam:       "codex",
			kind:      model.KindVerify,
			hid:       "V-1",
			priorOut:  `{"type":"thread.started","thread_id":"thr-prior"}` + "\n",
			freshOut:  `{"type":"thread.started","thread_id":"thr-fresh"}` + "\n",
			roleMark:  "Source-first rule",
			badArg:    "resume",
			freshMark: "Continuation:",
		},
		{
			name:      "gemini tiebreak",
			fam:       "gemini",
			kind:      model.KindTiebreak,
			hid:       "T-1",
			priorOut:  `{"session_id":"gem-prior"}`,
			freshOut:  `{"session_id":"gem-fresh"}`,
			roleMark:  "Role: tiebreak (gemini)",
			badArg:    "--conversation",
			freshMark: "Continuation:",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name+" fresh", func(t *testing.T) {
			fx := r4NewRoleFixture(t, tc.fam, tc.kind, tc.hid, tc.priorOut)
			var args []string
			fx.runner.onRun = func(_ int, a []string, _ string, _ []string) ExecResult {
				args = a
				fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
				return ExecResult{Started: true, Stdout: []byte(tc.freshOut)}
			}
			if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
				t.Fatalf("Continue: %v", err)
			}
			if fx.runner.calls != 1 || slices.Contains(args, tc.badArg) {
				t.Fatalf("calls=%d args=%v", fx.runner.calls, args)
			}
			assertContainsAll(t, tc.name, args[len(args)-1], tc.roleMark, tc.freshMark, fx.req.PriorInvocationID)
			fx.assertClaimKept(t)
			fx.assertNoReservations(t)
		})
		t.Run(tc.name+" cross assignment refused", func(t *testing.T) {
			fx := r4NewRoleFixture(t, tc.fam, tc.kind, tc.hid, tc.priorOut)
			r4WriteAttempt(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 2, string(tc.fam), roleForKind(tc.kind),
				"STM-1", "H-OTHER", fx.req.Round, fx.req.Epoch,
				time.Now().Add(time.Minute).UnixNano(), 0, launchHarness(string(tc.fam)), false, false, "")
			r4AssertRefusedClean(t, fx, fx.ad.Continue(t.Context(), fx.req), 0)
		})
	}
}

// TestR4CompetingSupervisorsPostCheckAndExpiry checks concurrent supervisor
// races, post-check failure cleanup, and lease expiry boundary conditions.
func TestR4CompetingSupervisorsPostCheckAndExpiry(t *testing.T) {
	t.Run("concurrent supervisors race past first guard", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		release := make(chan struct{})
		fx.runner.onRun = func(int, []string, string, []string) ExecResult {
			<-release
			fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
			return contOK("sid-win")
		}
		var arrived sync.WaitGroup
		arrived.Add(2)
		results := make(chan error, 2)
		for _, ad := range []*WorkerAdapter{fx.ad, competingSupervisor(t, fx)} {
			req := fx.req
			first := true
			req.Validate = func(context.Context, model.Handoff, string) error {
				if first {
					first = false
					arrived.Done()
					arrived.Wait()
				}
				return nil
			}
			go func() { results <- ad.Continue(t.Context(), req) }()
		}
		loser := <-results
		close(release)
		winner := <-results
		if !errors.Is(loser, ErrSessionBusy) || winner != nil {
			t.Fatalf("loser=%v winner=%v", loser, winner)
		}
		if fx.runner.calls != 1 || len(fx.records(t)) != 1 {
			t.Fatalf("calls=%d records=%v", fx.runner.calls, fx.records(t))
		}
		fx.assertClaimKept(t)
		fx.assertNoReservations(t)
	})

	t.Run("post check failure consumes one shot without release", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		fx.runner.onRun = func(int, []string, string, []string) ExecResult {
			fx.fb.mu.Lock()
			fx.fb.statusErr = errors.New("bus unreadable")
			fx.fb.mu.Unlock()
			return contOK("sid-after")
		}
		if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrPostCheckFailed) {
			t.Fatalf("got %v, want ErrPostCheckFailed", err)
		}
		fx.assertClaimKept(t)
		fx.assertNoReservations(t)
		fx.fb.mu.Lock()
		fx.fb.statusErr = nil
		fx.fb.mu.Unlock()
		if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
			t.Fatalf("retry got %v, want ErrContinuationUsed", err)
		}
	})

	t.Run("lease expiry against bus LastNowNs boundary", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		future := time.Now().Add(time.Minute).UnixNano()
		fx.mutate(func(s *bus.Snapshot) {
			s.Handoffs[0].LeaseExpiresAtNs = int64Ptr(future)
			s.Bus.LastNowNs = future
		})
		r4AssertRefusedClean(t, fx, fx.ad.Continue(t.Context(), fx.req), 0)
		fx.mutate(func(s *bus.Snapshot) {
			s.Bus.LastNowNs = future - 1
		})
		assertContAdmission(t, fx, true)
	})
}

// TestR4NoAutoReplayOnSessionLossAndSessionCleanup confirms a session-loss
// error during continuation does not trigger rebuild replay and leaves the
// stored provider ID intact and reservations cleared.
func TestR4NoAutoReplayOnSessionLossAndSessionCleanup(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		return ExecResult{
			Started: true,
			Stderr:  []byte("Error: No conversation found with session ID: sid-prior\n"),
			Err:     errors.New("exit status 1"),
		}
	}
	if err := fx.ad.Continue(t.Context(), fx.req); err == nil {
		t.Fatal("expected provider error")
	}
	if fx.runner.calls != 1 || len(fx.records(t)) != 1 {
		t.Fatalf("calls=%d records=%v", fx.runner.calls, fx.records(t))
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
	fx.assertStoredSession(t, "sid-prior")
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
		t.Fatalf("retry got %v, want ErrContinuationUsed", err)
	}
	if entries, err := fx.reg.List(); err != nil || len(entries) != 1 || entries[0].InvocationID != "" {
		t.Fatalf("registry left dirty: %+v err=%v", entries, err)
	}
}
