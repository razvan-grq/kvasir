package session

// Independent V-4033 round 3 verification of WorkerAdapter.Continue at
// commit bf9745153804b60cde536d2bf1a505f058c452b7 against source.json rev 1.
// Fixtures reuse internal/session/continuation_test.go (newContFixture,
// contSnapshot, contOK, contInvocation, contWriteAttempt, contAttempt,
// contPriorEntry, competingSupervisor) and execution_test.go (hookRunner,
// listExecutionIDs, mustReadAttempt). Failure cases avoid chmod-based denials
// so tests behave identically as UID 0 on Linux.

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"regexp"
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

var r3RecordNameRE = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)

type r3GuardedRunner struct {
	mu      sync.Mutex
	calls   int
	onGuard func(args []string, dir string, env []string, extraFiles []*os.File, onStart func(int)) ExecResult
}

func (r *r3GuardedRunner) Run(context.Context, string, []string, string, []string) ExecResult {
	return ExecResult{Err: errors.New("unexpected unguarded Run call")}
}

func (r *r3GuardedRunner) RunWithGuard(
	_ context.Context, _ string, args []string, dir string, env []string, extraFiles []*os.File, onStart func(int),
) ExecResult {
	r.mu.Lock()
	r.calls++
	fn := r.onGuard
	r.mu.Unlock()
	if fn != nil {
		return fn(args, dir, env, extraFiles, onStart)
	}
	return contOK("sid-guarded")
}

type r3FailBuildProvider struct {
	Provider
	err error
}

func (p r3FailBuildProvider) BuildInvocation(InvocationRequest) (string, []string, string, error) {
	return "", nil, "", p.err
}

func r3NewProviderFixture(t *testing.T, family model.FamilyID, kind model.HandoffKind, hid model.HandoffID, stdout string) *contFixture {
	t.Helper()
	h := model.Handoff{
		ID: hid, Stm: "STM-1", Kind: kind, Round: 1, ClaimEpoch: 2,
		Status: model.HandoffClaimed, ClaimedBy: famPtr(family),
		LeaseExpiresAtNs: int64Ptr(time.Now().Add(time.Hour).UnixNano()),
	}
	fb := &fakeBus{
		cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{family: {MaxWIP: 2}}},
		snap:     contSnapshot(h),
		claimRet: h,
	}
	ad, cs, reg := setupAdapter(t, fb, &fakeRunner{}, string(family))
	if _, err := cs.PublishBrief(brief.Brief{
		Stm: "STM-1", HandoffID: hid, Round: 1, ObjectiveRevision: 1,
		Kind: kind, Assignment: "do " + string(hid),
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
	_ = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: family, Stm: "STM-1"})
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 || fx.runner.calls != 1 {
		t.Fatalf("prior run for %s: ids=%v calls=%d", family, ids, fx.runner.calls)
	}
	fx.req = ContinuationRequest{
		Stm: h.Stm, HandoffID: h.ID, Family: family, Round: h.Round, Epoch: h.ClaimEpoch,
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

func r3WriteRawAttempt(
	t *testing.T, repo string, id string, attempt int,
	fam, role, stm, hid string, round int, epoch uint64,
	startNs, finishNs int64, harness execution.Harness, result string, started bool,
) {
	t.Helper()
	s := execution.Start{
		InvocationID: id, Attempt: attempt, StartedAtNS: startNs,
		Family: fam, Role: role, Stm: stm, HandoffID: hid, Round: round, Epoch: epoch,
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
		Started: started, Result: result,
	}
	if err := execution.WriteOutcome(repo, o); err != nil {
		t.Fatal(err)
	}
}

func r3AssertRefused(t *testing.T, fx *contFixture, err error) {
	t.Helper()
	if !errors.Is(err, ErrContinuationRefused) {
		t.Fatalf("got %v, want ErrContinuationRefused", err)
	}
	if strings.Contains(err.Error(), fx.dir) || strings.Contains(err.Error(), fx.ad.primaryRepo) {
		t.Fatalf("error leaked local path: %v", err)
	}
	fx.assertUntouched(t)
	fx.assertNoReservations(t)
}

func r3CheckRecordPrivacy(t *testing.T, fx *contFixture, want continuationRecord, forbidden []string) {
	t.Helper()
	names := fx.records(t)
	if len(names) != 1 || !r3RecordNameRE.MatchString(names[0]) {
		t.Fatalf("unexpected continuation record filenames: %v", names)
	}
	path := filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations", names[0])
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec continuationRecord
	if err := json.Unmarshal(raw, &rec, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("unmarshal record: %v", err)
	}
	want.SchemaVersion = 1
	want.PriorInvocationID = fx.req.PriorInvocationID
	want.InvocationID = fx.newInvocation(t)
	want.CreatedAtNs = rec.CreatedAtNs
	if rec != want || rec.CreatedAtNs <= 0 {
		t.Fatalf("record = %+v, want %+v", rec, want)
	}
	assertNoForbiddenSubstrings(t, "continuation record", raw, forbidden)
}

// TestR3ContinuationCrossAssignmentWithIncompleteAttempt1 probes whether a
// second attempt sharing PriorInvocationID but naming another assignment
// (different handoff, stimulus, round, or epoch) fails closed.
func TestR3ContinuationCrossAssignmentWithIncompleteAttempt1(t *testing.T) {
	cases := []struct {
		name   string
		stm    string
		hid    string
		round  int
		epoch  uint64
		result string
	}{
		{"different handoff incomplete", "STM-1", "H-B", 1, 2, execution.ResultIncompleteClaimed},
		{"different handoff pending", "STM-1", "H-B", 1, 2, ""},
		{"different handoff completed", "STM-1", "H-B", 1, 2, execution.ResultCompletedTransition},
		{"different stimulus", "STM-2", "H-A", 1, 2, execution.ResultIncompleteClaimed},
		{"different round", "STM-1", "H-A", 2, 2, execution.ResultIncompleteClaimed},
		{"different epoch", "STM-1", "H-A", 1, 1, execution.ResultIncompleteClaimed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			base := time.Now().Add(time.Minute).UnixNano()
			r3WriteRawAttempt(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 2,
				"claude", string(RoleImplement), tc.stm, tc.hid, tc.round, tc.epoch,
				base+30, base+40, execution.HarnessClaude, tc.result, true)
			r3AssertRefused(t, fx, fx.ad.Continue(t.Context(), fx.req))
		})
	}
}

func TestR3ContinuationPriorChainVariants(t *testing.T) {
	const (
		rebuilding = execution.ResultSessionLostRebuilding
		incomplete = execution.ResultIncompleteClaimed
		provErr    = execution.ResultProviderError
		completed  = execution.ResultCompletedTransition
	)
	type spec struct {
		name   string
		build  func(t *testing.T, fx *contFixture, base int64) string
		accept bool
	}
	cases := []spec{
		{"rebuild then provider_error", func(t *testing.T, fx *contFixture, base int64) string {
			return contInvocation(t, fx, RoleImplement, base,
				contAttempt{10, 20, true, true, rebuilding},
				contAttempt{30, 40, true, false, provErr})
		}, true},
		{"signal-killed provider_error nil exit", func(t *testing.T, fx *contFixture, base int64) string {
			id, err := newUUIDv4()
			if err != nil {
				t.Fatal(err)
			}
			r3WriteRawAttempt(t, fx.ad.primaryRepo, id, 1, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2,
				base+10, base+20, execution.HarnessClaude, provErr, true)
			return id
		}, true},
		{"attempt 2 only missing attempt 1", func(t *testing.T, fx *contFixture, base int64) string {
			id, err := newUUIDv4()
			if err != nil {
				t.Fatal(err)
			}
			contWriteAttempt(t, fx, id, 2, RoleImplement, base, contAttempt{10, 20, true, false, incomplete})
			return id
		}, false},
		{"attempt gap 1 and 3", func(t *testing.T, fx *contFixture, base int64) string {
			id, err := newUUIDv4()
			if err != nil {
				t.Fatal(err)
			}
			contWriteAttempt(t, fx, id, 1, RoleImplement, base, contAttempt{10, 20, true, true, rebuilding})
			contWriteAttempt(t, fx, id, 3, RoleImplement, base, contAttempt{30, 40, true, false, incomplete})
			return id
		}, false},
		{"rebuild then pending attempt 2", func(t *testing.T, fx *contFixture, base int64) string {
			return contInvocation(t, fx, RoleImplement, base,
				contAttempt{10, 20, true, true, rebuilding},
				contAttempt{30, 0, false, false, ""})
		}, false},
		{"rebuild then unstarted attempt 2", func(t *testing.T, fx *contFixture, base int64) string {
			return contInvocation(t, fx, RoleImplement, base,
				contAttempt{10, 20, true, true, rebuilding},
				contAttempt{30, 40, false, false, provErr})
		}, false},
		{"rebuild then completed attempt 2", func(t *testing.T, fx *contFixture, base int64) string {
			return contInvocation(t, fx, RoleImplement, base,
				contAttempt{10, 20, true, true, rebuilding},
				contAttempt{30, 40, true, false, completed})
		}, false},
		{"incomplete then incomplete", func(t *testing.T, fx *contFixture, base int64) string {
			return contInvocation(t, fx, RoleImplement, base,
				contAttempt{10, 20, true, false, incomplete},
				contAttempt{30, 40, true, false, incomplete})
		}, false},
		{"v1 start without launch identity", func(t *testing.T, fx *contFixture, base int64) string {
			id, err := newUUIDv4()
			if err != nil {
				t.Fatal(err)
			}
			r3WriteRawAttempt(t, fx.ad.primaryRepo, id, 1, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2,
				base+10, base+20, "", incomplete, true)
			return id
		}, false},
		{"family mismatch with matching harness", func(t *testing.T, fx *contFixture, base int64) string {
			id, err := newUUIDv4()
			if err != nil {
				t.Fatal(err)
			}
			r3WriteRawAttempt(t, fx.ad.primaryRepo, id, 1, "codex", string(RoleImplement), "STM-1", "H-A", 1, 2,
				base+10, base+20, execution.HarnessClaude, incomplete, true)
			return id
		}, false},
		{"attempt 2 different harness", func(t *testing.T, fx *contFixture, base int64) string {
			id, err := newUUIDv4()
			if err != nil {
				t.Fatal(err)
			}
			contWriteAttempt(t, fx, id, 1, RoleImplement, base, contAttempt{10, 20, true, true, rebuilding})
			r3WriteRawAttempt(t, fx.ad.primaryRepo, id, 2, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2,
				base+30, base+40, execution.HarnessCodex, incomplete, true)
			return id
		}, false},
		{"attempt 2 different family", func(t *testing.T, fx *contFixture, base int64) string {
			id, err := newUUIDv4()
			if err != nil {
				t.Fatal(err)
			}
			contWriteAttempt(t, fx, id, 1, RoleImplement, base, contAttempt{10, 20, true, true, rebuilding})
			r3WriteRawAttempt(t, fx.ad.primaryRepo, id, 2, "codex", string(RoleImplement), "STM-1", "H-A", 1, 2,
				base+30, base+40, execution.HarnessClaude, incomplete, true)
			return id
		}, false},
		{"attempt 2 different role", func(t *testing.T, fx *contFixture, base int64) string {
			id, err := newUUIDv4()
			if err != nil {
				t.Fatal(err)
			}
			contWriteAttempt(t, fx, id, 1, RoleImplement, base, contAttempt{10, 20, true, true, rebuilding})
			r3WriteRawAttempt(t, fx.ad.primaryRepo, id, 2, "claude", string(RoleVerify), "STM-1", "H-A", 1, 2,
				base+30, base+40, execution.HarnessClaude, incomplete, true)
			return id
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			fx.req.PriorInvocationID = tc.build(t, fx, time.Now().Add(time.Minute).UnixNano())
			assertContAdmission(t, fx, tc.accept)
		})
	}
}

func TestR3ContinuationOtherExecutionAmbiguity(t *testing.T) {
	const (
		rebuilding = execution.ResultSessionLostRebuilding
		incomplete = execution.ResultIncompleteClaimed
	)
	cases := []struct {
		name   string
		role   Role
		other  []contAttempt
		accept bool
	}{
		{"earlier pending other", RoleImplement, []contAttempt{{10, 0, false, false, ""}}, false},
		{"earlier overlapping other", RoleImplement, []contAttempt{{50, 120, true, false, incomplete}}, false},
		{"earlier rebuild straddling prior start", RoleImplement, []contAttempt{{10, 20, true, true, rebuilding}, {110, 130, true, false, incomplete}}, false},
		{"earlier owner with inverted times", RoleOwner, []contAttempt{{50, 40, true, false, execution.ResultOwnerExitOK}}, false},
		{"earlier verify finishing after prior start", RoleVerify, []contAttempt{{50, 120, true, false, incomplete}}, false},
		{"earlier ordered verify", RoleVerify, []contAttempt{{10, 50, true, false, incomplete}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			base := time.Now().Add(time.Minute).UnixNano()
			fx.req.PriorInvocationID = contInvocation(t, fx, RoleImplement, base, contAttempt{100, 140, true, false, incomplete})
			contInvocation(t, fx, tc.role, base, tc.other...)
			assertContAdmission(t, fx, tc.accept)
		})
	}
}

func TestR3ContinuationCodexGeminiAndTiebreak(t *testing.T) {
	t.Run("codex fresh delivery", r3TestCodexFreshDelivery)
	t.Run("gemini fresh delivery", r3TestGeminiFreshDelivery)
	t.Run("tiebreak continuation prompt and record", r3TestTiebreakFreshDelivery)
}

func r3AssertFreshArgsAndPrompt(t *testing.T, args []string, forbiddenFlags []string, wantPrompt ...string) {
	t.Helper()
	for _, flag := range forbiddenFlags {
		if slices.Contains(args, flag) {
			t.Fatalf("expected fresh launch without %q, got %v", flag, args)
		}
	}
	assertContainsAll(t, "prompt", args[len(args)-1], wantPrompt...)
}

func r3TestCodexFreshDelivery(t *testing.T) {
	fx := r3NewProviderFixture(t, "codex", model.KindImplement, "H-CX", `{"thread_id":"codex-prior"}`)
	var args []string
	fx.runner.onRun = func(_ int, a []string, _ string, _ []string) ExecResult {
		args = a
		fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
		return ExecResult{Started: true, Stdout: []byte(`{"thread_id":"codex-fresh"}`)}
	}
	if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
		t.Fatalf("Continue codex: %v", err)
	}
	r3AssertFreshArgsAndPrompt(t, args,
		[]string{"resume", "--last", "--continue", "codex-prior"},
		"Role: implementer (codex)", "Continuation:", fx.req.PriorInvocationID)
	fx.assertStoredSession(t, "codex-fresh")
	r3CheckRecordPrivacy(t, fx, continuationRecord{
		Stm: "STM-1", HandoffID: "H-CX", Kind: model.KindImplement, Family: "codex", Round: 1, Epoch: 2, Commit: contCommit,
	}, []string{"codex-prior", "codex-fresh", filepath.Base(filepath.Dir(fx.ad.primaryRepo)), "Role:"})
}

func r3TestGeminiFreshDelivery(t *testing.T) {
	fx := r3NewProviderFixture(t, "gemini", model.KindImplement, "H-GM", `{"conversation_id":"gem-prior"}`)
	var args []string
	fx.runner.onRun = func(_ int, a []string, _ string, _ []string) ExecResult {
		args = a
		fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
		return ExecResult{Started: true, Stdout: []byte(`{"conversation_id":"gem-fresh"}`)}
	}
	if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
		t.Fatalf("Continue gemini: %v", err)
	}
	r3AssertFreshArgsAndPrompt(t, args,
		[]string{"--conversation", "--continue", "gem-prior"},
		"Role: implementer (gemini)", "Continuation:", fx.req.PriorInvocationID)
	fx.assertStoredSession(t, "gem-fresh")
	r3CheckRecordPrivacy(t, fx, continuationRecord{
		Stm: "STM-1", HandoffID: "H-GM", Kind: model.KindImplement, Family: "gemini", Round: 1, Epoch: 2, Commit: contCommit,
	}, []string{"gem-prior", "gem-fresh", filepath.Base(filepath.Dir(fx.ad.primaryRepo)), "Role:"})
}

func r3TestTiebreakFreshDelivery(t *testing.T) {
	fx := r3NewProviderFixture(t, "claude", model.KindTiebreak, "H-TB", `{"session_id":"sid-tb-prior"}`)
	var args []string
	fx.runner.onRun = func(_ int, a []string, _ string, _ []string) ExecResult {
		args = a
		fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
		return contOK("sid-tb-fresh")
	}
	if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
		t.Fatalf("Continue tiebreak: %v", err)
	}
	r3AssertFreshArgsAndPrompt(t, args,
		[]string{"--resume", "sid-tb-prior"},
		"Role: tiebreak (claude)", "Source-first rule", "Continuation:", "Only you decide")
	r3CheckRecordPrivacy(t, fx, continuationRecord{
		Stm: "STM-1", HandoffID: "H-TB", Kind: model.KindTiebreak, Family: "claude", Round: 1, Epoch: 2, Commit: contCommit,
	}, []string{"sid-tb-prior", "sid-tb-fresh", "Source-first rule"})
}

func TestR3ContinuationRequestAndModeBoundaries(t *testing.T) {
	sha256Commit := model.CommitHash(strings.Repeat("b", 64))
	t.Run("sha256 commit accepted and persisted", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		fx.req.Commit = sha256Commit
		fx.runner.onRun = func(int, []string, string, []string) ExecResult {
			fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
			return contOK("sid-sha256")
		}
		if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
			t.Fatalf("Continue sha256: %v", err)
		}
		r3CheckRecordPrivacy(t, fx, continuationRecord{
			Stm: "STM-1", HandoffID: "H-A", Kind: model.KindImplement, Family: "claude", Round: 1, Epoch: 2, Commit: sha256Commit,
		}, []string{"sid-prior", "sid-sha256"})
	})

	t.Run("strict mode accepted", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		fx.mutate(func(s *bus.Snapshot) { s.Bus.Mode = model.ModeStrict })
		assertContAdmission(t, fx, true)
	})

	invalidReqs := map[string]func(*ContinuationRequest){
		"uppercase uuid":   func(r *ContinuationRequest) { r.PriorInvocationID = strings.ToUpper(r.PriorInvocationID) },
		"uuid v1":          func(r *ContinuationRequest) { r.PriorInvocationID = "11111111-2222-1333-8444-555555555555" },
		"uppercase commit": func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("A", 40)) },
		"41-char commit":   func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("a", 41)) },
		"63-char commit":   func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("a", 63)) },
		"negative round":   func(r *ContinuationRequest) { r.Round = -1 },
		"zero epoch":       func(r *ContinuationRequest) { r.Epoch = 0 },
		"dot-prefixed stm": func(r *ContinuationRequest) { r.Stm = ".STM-1" },
		"dotdot handoff":   func(r *ContinuationRequest) { r.HandoffID = ".." },
		"backslash family": func(r *ContinuationRequest) { r.Family = `cl\aude` },
		"nul byte handoff": func(r *ContinuationRequest) { r.HandoffID = "H\x00A" },
	}
	for name, change := range invalidReqs {
		t.Run(name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			change(&fx.req)
			r3AssertRefused(t, fx, fx.ad.Continue(t.Context(), fx.req))
		})
	}

	unsafeStates := []struct {
		name   string
		mutate func(*bus.Snapshot)
	}{
		{"unknown mode", func(s *bus.Snapshot) { s.Bus.Mode = "maintenance" }},
		{"settled stimulus", func(s *bus.Snapshot) { s.Stimuli[0].Status = model.StimulusSettled }},
		{"settled handoff", func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffSettled }},
		{"dlq handoff", func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDLQ }},
		{"lease equals bus clock", func(s *bus.Snapshot) { s.Bus.LastNowNs = *s.Handoffs[0].LeaseExpiresAtNs }},
	}
	for _, tc := range unsafeStates {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			fx.mutate(tc.mutate)
			r3AssertRefused(t, fx, fx.ad.Continue(t.Context(), fx.req))
		})
	}
}

func TestR3ContinuationTierEnvAndPostCheckFailure(t *testing.T) {
	t.Run("resolved tier propagated", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		fx.fb.cfg = model.Config{
			Families: map[model.FamilyID]model.FamilyConfig{
				"claude": {
					MaxWIP: 2,
					Tiers: map[string]model.TierConfig{
						"3": {Model: "opus", Effort: "high"},
					},
				},
			},
			Roles: model.RolesConfig{Tiers: model.KindTiers{Implement: model.Tier3}},
		}
		var args, env []string
		fx.runner.onRun = func(_ int, a []string, _ string, e []string) ExecResult {
			args, env = a, e
			fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
			return contOK("sid-tier3")
		}
		if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
			t.Fatalf("Continue tier3: %v", err)
		}
		assertContainsAll(t, "tier args", strings.Join(args, " "), "--model opus", "--effort high")
		assertContainsAll(t, "tier env", strings.Join(env, "\n"), EnvTier+"=3")
		got := mustReadAttempt(t, fx.ad.primaryRepo, fx.newInvocation(t), 1)
		if got.Start.RequestedModel != "opus" || got.Start.Effort != "high" {
			t.Fatalf("execution start launch metadata: %+v", got.Start)
		}
	})

	t.Run("post check failure consumes one-shot and keeps claim", func(t *testing.T) {
		fx := newContFixture(t, contSetup{})
		fx.runner.onRun = func(int, []string, string, []string) ExecResult {
			fx.fb.mu.Lock()
			fx.fb.statusErr = errors.New("bus unavailable")
			fx.fb.mu.Unlock()
			return contOK("sid-postfail")
		}
		if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrPostCheckFailed) {
			t.Fatalf("got %v, want ErrPostCheckFailed", err)
		}
		fx.fb.mu.Lock()
		fx.fb.statusErr = nil
		fx.fb.mu.Unlock()
		if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
			t.Fatalf("second Continue got %v, want ErrContinuationUsed", err)
		}
		fx.assertClaimKept(t)
		fx.assertNoReservations(t)
	})
}

func TestR3ContinuationBuildFailureConsumesOneShotWithoutRelease(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	buildErr := errors.New("build boom")
	fx.ad.provider = r3FailBuildProvider{Provider: fx.ad.provider, err: buildErr}
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, buildErr) {
		t.Fatalf("got %v, want %v", err, buildErr)
	}
	if len(fx.records(t)) != 1 {
		t.Fatalf("expected one-shot consumed, records=%v", fx.records(t))
	}
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
		t.Fatalf("retry got %v, want ErrContinuationUsed", err)
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

func TestR3ContinuationNewRoundAllowedAndPunctuationDistinct(t *testing.T) {
	t.Run("rework round has independent one-shot", r3TestReworkRoundAllowed)
	t.Run("H-1 and H_1 produce distinct record names", r3TestPunctuationDistinct)
}

func r3TestReworkRoundAllowed(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult { return contOK("sid-r1") }
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("r1 Continue: %v", err)
	}
	if _, err := fx.cs.PublishBrief(brief.Brief{
		Stm: "STM-1", HandoffID: "H-A", Round: 2, ObjectiveRevision: 1,
		Kind: model.KindImplement, Assignment: "rework H-A",
	}); err != nil {
		t.Fatal(err)
	}
	r2 := model.Handoff{
		ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 2, ClaimEpoch: 3,
		Status: model.HandoffClaimed, ClaimedBy: famPtr("claude"),
		LeaseExpiresAtNs: int64Ptr(time.Now().Add(time.Hour).UnixNano()),
	}
	if err := os.MkdirAll(worktreeDir(fx.ad.primaryRepo, r2.Stm, r2.ID, r2.ClaimEpoch), 0o755); err != nil {
		t.Fatal(err)
	}
	fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0] = r2 })
	r2Prior, err := newUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(time.Minute).UnixNano()
	r3WriteRawAttempt(t, fx.ad.primaryRepo, r2Prior, 1, "claude", string(RoleImplement),
		"STM-1", "H-A", 2, 3, base, base+10, execution.HarnessClaude, execution.ResultIncompleteClaimed, true)
	req2 := fx.req
	req2.Round, req2.Epoch, req2.PriorInvocationID = 2, 3, r2Prior
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
		return contOK("sid-r2")
	}
	if err := fx.ad.Continue(t.Context(), req2); err != nil {
		t.Fatalf("r2 Continue: %v", err)
	}
	if len(fx.records(t)) != 2 {
		t.Fatalf("expected 2 distinct records, got %v", fx.records(t))
	}
}

func r3TestPunctuationDistinct(t *testing.T) {
	a, err := continuationFileName("STM-1", "H-1", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	b, err := continuationFileName("STM-1", "H_1", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if a == b || !r3RecordNameRE.MatchString(a) || !r3RecordNameRE.MatchString(b) {
		t.Fatalf("names collided or malformed: %q vs %q", a, b)
	}
}

func TestR3ContinuationConfinementAndPermissions(t *testing.T) {
	t.Run("symlink record target refused without writing target", r3TestSymlinkRecordRefused)
	t.Run("directory at record name refused", r3TestDirAtRecordNameRefused)
	t.Run("unix perms and no leftover temp files", r3TestUnixPermsAndNoTmp)
}

func r3TestSymlinkRecordRefused(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	recDir := filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations")
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	name, err := continuationFileName(fx.req.Stm, fx.req.HandoffID, fx.req.Round, fx.req.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "must-not-exist.json")
	symlinkOrSkip(t, target, filepath.Join(recDir, name))
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
		t.Fatalf("got %v, want ErrContinuationUsed", err)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlink target created or stat failed: %v", err)
	}
	if fx.runner.calls != 0 {
		t.Fatalf("launched despite symlink record")
	}
}

func r3TestDirAtRecordNameRefused(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	name, err := continuationFileName(fx.req.Stm, fx.req.HandoffID, fx.req.Round, fx.req.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations", name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
		t.Fatalf("got %v, want ErrContinuationUsed", err)
	}
	if fx.runner.calls != 0 {
		t.Fatalf("launched despite directory at record name")
	}
}

func r3TestUnixPermsAndNoTmp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	fx := newContFixture(t, contSetup{})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
		return contOK("sid-perms")
	}
	if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
		t.Fatalf("Continue: %v", err)
	}
	recDir := filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations")
	dinfo, err := os.Stat(recDir)
	if err != nil || dinfo.Mode().Perm() != 0o700 {
		t.Fatalf("continuations dir perm = %v (err=%v), want 700", dinfo, err)
	}
	names := fx.records(t)
	if len(names) != 1 || !r3RecordNameRE.MatchString(names[0]) {
		t.Fatalf("unexpected entries (leftover tmp?): %v", names)
	}
	finfo, err := os.Stat(filepath.Join(recDir, names[0]))
	if err != nil || finfo.Mode().Perm() != 0o600 {
		t.Fatalf("continuation record perm = %v (err=%v), want 600", finfo, err)
	}
}

func TestR3ContinuationGuardedRunnerAndCompetingWake(t *testing.T) {
	t.Run("guarded runner holds slot lock and blocks competitor", r3TestGuardedRunner)
	t.Run("record created during guard stops launch and cleans up", r3TestRecordRaceDuringGuard)
	t.Run("four competing supervisors with distinct commits launch once", r3TestFourCompetingSupervisors)
	t.Run("brief env and repo env present in continuation", r3TestEnvPresent)
	t.Run("held slot lock with cleared PIDs blocks continuation", r3TestHeldSlotLockBlocks)
	t.Run("competing normal wake blocked while continue owns session", r3TestCompetingWakeBlocked)
}

func r3TestGuardedRunner(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	compErrCh := make(chan error, 1)
	other := competingSupervisor(t, fx)
	gr := &r3GuardedRunner{
		onGuard: func(_ []string, _ string, _ []string, extraFiles []*os.File, onStart func(int)) ExecResult {
			if len(extraFiles) != 1 || extraFiles[0] == nil {
				return ExecResult{Err: errors.New("missing slot lock extra file")}
			}
			onStart(os.Getpid())
			compErrCh <- other.Continue(t.Context(), fx.req)
			fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
			return contOK("sid-guarded-ok")
		},
	}
	fx.ad.runner = gr
	if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
		t.Fatalf("Continue guarded: %v", err)
	}
	if compErr := <-compErrCh; !errors.Is(compErr, ErrContinuationUsed) {
		t.Fatalf("competitor got %v, want ErrContinuationUsed", compErr)
	}
	fx.assertNoReservations(t)
	fx.assertClaimKept(t)
	fx.assertStoredSession(t, "sid-guarded-ok")
}

func r3TestRecordRaceDuringGuard(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	calls := 0
	req := fx.req
	req.Validate = func(context.Context, model.Handoff, string) error {
		calls++
		if calls != 2 {
			return nil
		}
		id, err := newUUIDv4()
		if err != nil {
			return err
		}
		return writeContinuationRecord(fx.ad.primaryRepo, continuationRecord{
			SchemaVersion: 1, Stm: req.Stm, HandoffID: req.HandoffID, Kind: model.KindImplement,
			Family: req.Family, Round: req.Round, Epoch: req.Epoch, Commit: req.Commit,
			PriorInvocationID: req.PriorInvocationID, InvocationID: id, CreatedAtNs: time.Now().UnixNano(),
		})
	}
	if err := fx.ad.Continue(t.Context(), req); !errors.Is(err, ErrContinuationUsed) {
		t.Fatalf("got %v, want ErrContinuationUsed", err)
	}
	if fx.runner.calls != 0 {
		t.Fatalf("launched %d times", fx.runner.calls)
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

func r3TestFourCompetingSupervisors(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	fx.fb.cfg = model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 4}}}
	release := make(chan struct{})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		<-release
		fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
		return contOK("sid-winner")
	}
	const n = 4
	var ready sync.WaitGroup
	ready.Add(n)
	goCh := make(chan struct{})
	errs := make(chan error, n)
	for i := range n {
		ad := competingSupervisor(t, fx)
		req := fx.req
		req.Commit = model.CommitHash(strings.Repeat(string(rune('a'+i)), 40))
		first := true
		req.Validate = func(context.Context, model.Handoff, string) error {
			if first {
				first = false
				ready.Done()
				<-goCh
			}
			return nil
		}
		go func() { errs <- ad.Continue(t.Context(), req) }()
	}
	ready.Wait()
	close(goCh)
	for range n - 1 {
		if err := <-errs; !errors.Is(err, ErrSessionBusy) && !errors.Is(err, ErrContinuationUsed) {
			t.Fatalf("loser unexpected error: %v", err)
		}
	}
	close(release)
	if err := <-errs; err != nil {
		t.Fatalf("winner error: %v", err)
	}
	if fx.runner.calls != 1 || len(fx.records(t)) != 1 {
		t.Fatalf("calls=%d records=%v", fx.runner.calls, fx.records(t))
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

func r3TestEnvPresent(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	var env []string
	fx.runner.onRun = func(_ int, _ []string, _ string, e []string) ExecResult {
		env = e
		return contOK("sid-env")
	}
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("got %v, want ErrIncompleteTurn", err)
	}
	ctxDir, err := fx.cs.StimulusDir("STM-1")
	if err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, "env", strings.Join(env, "\n"),
		EnvRepo+"="+fx.ad.primaryRepo,
		brief.EnvContextDir+"="+ctxDir)
}

func r3TestHeldSlotLockBlocks(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	const slotID = "orphan-slot-lock"
	if err := fx.reg.ReserveSlot("claude", 2, slotID, "orphan"); err != nil {
		t.Fatal(err)
	}
	guard, err := fx.reg.AcquireSlotLock(slotID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = guard.Close() }()
	contPriorEntry(t, fx, func(e *Entry) {
		e.InvocationID, e.ActivePID, e.ChildPID, e.SlotID = "", 0, 0, slotID
	})
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("got %v, want ErrSessionBusy", err)
	}
	fx.assertUntouched(t)
	fx.assertNoContinuationSlot(t)
}

func r3TestCompetingWakeBlocked(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	var wakeErr error
	calls := 0
	req := fx.req
	req.Validate = func(context.Context, model.Handoff, string) error {
		calls++
		if calls == 2 {
			other := competingSupervisor(t, fx)
			wakeErr = other.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"})
			return errors.New("abort after wake check")
		}
		return nil
	}
	if err := fx.ad.Continue(t.Context(), req); !errors.Is(err, ErrContinuationRefused) {
		t.Fatalf("Continue got %v, want ErrContinuationRefused", err)
	}
	if !errors.Is(wakeErr, ErrSessionBusy) {
		t.Fatalf("competing HandleWake got %v, want ErrSessionBusy", wakeErr)
	}
	fx.assertNoReservations(t)
}
