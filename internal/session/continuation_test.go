package session

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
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

const contCommit = model.CommitHash("0123456789abcdef0123456789abcdef01234567")

type contFixture struct {
	ad     *WorkerAdapter
	fb     *fakeBus
	cs     *brief.Store
	reg    *Registry
	runner *hookRunner
	req    ContinuationRequest
	dir    string
	guards []string
}

type contSetup struct {
	hid     model.HandoffID
	kind    model.HandoffKind
	seedSID string
	prior   []ExecResult
}

func contOK(sid string) ExecResult {
	return ExecResult{Started: true, Stdout: []byte(`{"session_id":"` + sid + `"}`)}
}

func contSnapshot(h model.Handoff) bus.Snapshot {
	return bus.Snapshot{
		Bus:      model.Bus{Mode: model.ModeCruise},
		Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}},
		Handoffs: []model.Handoff{h},
	}
}

// newContFixture interrupts a real claimed worker through the normal adapter,
// so the prior evidence is exactly what a wake records.
func newContFixture(t *testing.T, set contSetup) *contFixture {
	t.Helper()
	if set.hid == "" {
		set.hid, set.kind = "H-A", model.KindImplement
	}
	if len(set.prior) == 0 {
		set.prior = []ExecResult{contOK("sid-prior")}
	}
	h := model.Handoff{
		ID: set.hid, Stm: "STM-1", Kind: set.kind, Round: 1, ClaimEpoch: 2,
		Status: model.HandoffClaimed, ClaimedBy: famPtr("claude"),
		LeaseExpiresAtNs: int64Ptr(time.Now().Add(time.Hour).UnixNano()),
	}
	fb := &fakeBus{
		cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 2}}},
		snap:     contSnapshot(h),
		claimRet: h,
	}
	ad, cs, reg := setupAdapter(t, fb, &fakeRunner{}, "claude")
	fx := &contFixture{ad: ad, fb: fb, cs: cs, reg: reg}
	fx.dir = worktreeDir(ad.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	if err := os.MkdirAll(fx.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if set.seedSID != "" {
		seedPriorSession(t, ad, reg, roleForKind(set.kind), h.Stm, h.ID, set.seedSID)
	}
	fx.runner = &hookRunner{onRun: func(call int, _ []string, _ string, _ []string) ExecResult {
		return set.prior[min(call, len(set.prior))-1]
	}}
	ad.runner = fx.runner
	_ = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"})
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 || fx.runner.calls != len(set.prior) {
		t.Fatalf("prior run: ids=%v calls=%d", ids, fx.runner.calls)
	}
	fx.req = ContinuationRequest{
		Stm: h.Stm, HandoffID: h.ID, Family: "claude", Round: h.Round, Epoch: h.ClaimEpoch,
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

func (fx *contFixture) mutate(fn func(*bus.Snapshot)) {
	fx.fb.mu.Lock()
	defer fx.fb.mu.Unlock()
	fx.fb.snap.Handoffs = slices.Clone(fx.fb.snap.Handoffs)
	fx.fb.snap.Stimuli = slices.Clone(fx.fb.snap.Stimuli)
	fn(&fx.fb.snap)
}

func (fx *contFixture) records(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// assertUntouched checks that a refusal launched, consumed and released nothing.
func (fx *contFixture) assertUntouched(t *testing.T) {
	t.Helper()
	if fx.runner.calls != 0 {
		t.Fatalf("provider launched %d times", fx.runner.calls)
	}
	if got := fx.records(t); len(got) != 0 {
		t.Fatalf("one-shot consumed by a refusal: %v", got)
	}
	fx.assertClaimKept(t)
}

func (fx *contFixture) assertClaimKept(t *testing.T) {
	t.Helper()
	if len(fx.fb.releases) != 0 || fx.fb.claims != 1 {
		t.Fatalf("claim touched: releases=%v claims=%d", fx.fb.releases, fx.fb.claims)
	}
}

func (fx *contFixture) assertNoReservations(t *testing.T) {
	t.Helper()
	entries, err := fx.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.InvocationID != "" || e.ActivePID != 0 || e.SlotID != "" {
			t.Fatalf("abandoned session reservation: %+v", e)
		}
	}
	for _, id := range []string{"probe-1", "probe-2"} {
		if err := fx.reg.ReserveSlot("claude", 2, id, "test"); err != nil {
			t.Fatalf("abandoned capacity slot: %v", err)
		}
	}
	_ = fx.reg.ReleaseSlot("probe-1")
	_ = fx.reg.ReleaseSlot("probe-2")
}

// assertNoContinuationSlot checks only the continuation's own reservation: a
// live child keeps its slot.
func (fx *contFixture) assertNoContinuationSlot(t *testing.T) {
	t.Helper()
	slots, err := fx.reg.loadCapacityLocked()
	if err != nil || slices.ContainsFunc(slots, func(s CapacitySlot) bool { return strings.HasPrefix(s.OwnerTag, "continue:") }) {
		t.Fatalf("abandoned capacity slot: %+v err=%v", slots, err)
	}
}

func (fx *contFixture) assertStoredSession(t *testing.T, sid string) {
	t.Helper()
	entries, err := fx.reg.List()
	if err != nil || len(entries) != 1 || entries[0].ProviderSessionID != sid {
		t.Fatalf("stored provider session: %+v err=%v", entries, err)
	}
}

func (fx *contFixture) newInvocation(t *testing.T) string {
	t.Helper()
	ids := slices.DeleteFunc(listExecutionIDs(t, fx.ad.primaryRepo), func(id string) bool { return id == fx.req.PriorInvocationID })
	if len(ids) != 1 {
		t.Fatalf("expected one new execution, got %v", ids)
	}
	return ids[0]
}

func TestContinuationFreshDelivery(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	var args, env []string
	var dir string
	fx.runner.onRun = func(_ int, a []string, d string, e []string) ExecResult {
		args, dir, env = a, d, e
		fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
		return contOK("sid-continued")
	}
	if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
		t.Fatalf("Continue: %v", err)
	}
	assertFreshLaunch(t, fx, args, env, dir)
	want := "H-A|" + fx.dir
	if !slices.Equal(fx.guards, []string{want, want}) {
		t.Fatalf("guard calls = %v", fx.guards)
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
	assertContRecord(t, fx)
	entries, _ := fx.reg.List()
	if len(entries) != 1 || entries[0].ProviderSessionID != "sid-continued" {
		t.Fatalf("new provider session not stored: %+v", entries)
	}
	got := mustReadAttempt(t, fx.ad.primaryRepo, fx.newInvocation(t), 1)
	if got.LaunchIdentity.SessionMode != execution.SessionModeFresh || got.Outcome.Result != execution.ResultCompletedTransition {
		t.Fatalf("tracked execution: %+v %+v", got.LaunchIdentity, got.Outcome)
	}
}

func assertFreshLaunch(t *testing.T, fx *contFixture, args, env []string, dir string) {
	t.Helper()
	if fx.runner.calls != 1 || dir != fx.dir {
		t.Fatalf("calls=%d dir=%q", fx.runner.calls, dir)
	}
	if slices.Contains(args, "--resume") || slices.Contains(args, "sid-prior") || !slices.Contains(args, "--session-id") {
		t.Fatalf("expected a fresh provider session: %v", args)
	}
	assertContainsAll(t, "continuation", args[len(args)-1],
		"Role: implementer (claude)", "Assignment: do H-A", "Continuation:", fx.req.PriorInvocationID,
		string(contCommit), "do NOT claim again", "published report", "Rerun the required checks", "Only you decide")
	assertContainsAll(t, "env", strings.Join(env, "\n"), EnvRepo+"="+fx.ad.primaryRepo, brief.EnvContextDir+"=")
}

func assertContRecord(t *testing.T, fx *contFixture) {
	t.Helper()
	names := fx.records(t)
	if len(names) != 1 || !strings.HasSuffix(names[0], ".json") {
		t.Fatalf("records = %v", names)
	}
	raw, err := os.ReadFile(filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations", names[0]))
	if err != nil {
		t.Fatal(err)
	}
	var got continuationRecord
	if err := json.Unmarshal(raw, &got, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	want := continuationRecord{
		SchemaVersion: 1, Stm: "STM-1", HandoffID: "H-A", Kind: model.KindImplement, Family: "claude",
		Round: 1, Epoch: 2, Commit: contCommit, PriorInvocationID: fx.req.PriorInvocationID,
		InvocationID: fx.newInvocation(t), CreatedAtNs: got.CreatedAtNs,
	}
	if got != want || got.CreatedAtNs <= 0 {
		t.Fatalf("record = %+v, want %+v", got, want)
	}
	// The parent of the temporary repo is named after this test; its own base
	// name is too short to distinguish a leaked path from a UUID.
	tempName := filepath.Base(filepath.Dir(fx.ad.primaryRepo))
	assertNoForbiddenSubstrings(t, "record", raw, []string{"sid-", tempName, "Role:"})
}

// A continuation consumes the claim however it ends, and never releases it.
func TestContinuationIsOneShot(t *testing.T) {
	lost := ExecResult{Started: true, Stderr: []byte("Error: No conversation found with session ID: sid-prior\n"), Err: errors.New("exit status 1")}
	cases := []struct {
		name string
		res  ExecResult
		want func(error) bool
		sid  string // provider session ID stored afterwards
	}{
		{"second interruption", contOK("sid-2"), func(err error) bool { return errors.Is(err, ErrIncompleteTurn) }, "sid-2"},
		{"provider error", ExecResult{Started: true, Err: errors.New("exit status 2")}, func(err error) bool { return err != nil }, "sid-prior"},
		{"never started", ExecResult{Err: errors.New("exec failed")}, func(err error) bool { return err != nil }, "sid-prior"},
		{"session loss is not replayed", lost, func(err error) bool { return err != nil }, "sid-prior"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			fx.runner.onRun = func(int, []string, string, []string) ExecResult { return tc.res }
			if err := fx.ad.Continue(t.Context(), fx.req); !tc.want(err) {
				t.Fatalf("first continuation: %v", err)
			}
			next := fx.req
			next.PriorInvocationID = fx.newInvocation(t)
			next.Commit = model.CommitHash(strings.Repeat("a", 40))
			for _, req := range []ContinuationRequest{fx.req, next} {
				if err := fx.ad.Continue(t.Context(), req); !errors.Is(err, ErrContinuationUsed) || !errors.Is(err, ErrContinuationRefused) {
					t.Fatalf("second continuation: %v", err)
				}
			}
			if fx.runner.calls != 1 || len(fx.records(t)) != 1 {
				t.Fatalf("calls=%d records=%v", fx.runner.calls, fx.records(t))
			}
			fx.assertClaimKept(t)
			fx.assertNoReservations(t)
			fx.assertStoredSession(t, tc.sid)
		})
	}
}

func TestContinuationAcceptedPriorEvidence(t *testing.T) {
	failed := ExecResult{Started: true, Err: errors.New("exit status 1")}
	lost := ExecResult{Started: true, Stderr: []byte("Error: No conversation found with session ID: old-sid\n"), Err: errors.New("exit status 1")}
	cases := []struct {
		name string
		set  contSetup
		role string
	}{
		{"provider error", contSetup{prior: []ExecResult{failed}}, "implementer"},
		{"rebuilt then incomplete", contSetup{seedSID: "old-sid", prior: []ExecResult{lost, contOK("sid-prior")}}, "implementer"},
		{"verifier", contSetup{hid: "H-REV", kind: model.KindVerify}, "Source-first rule"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, tc.set)
			var prompt string
			fx.runner.onRun = func(_ int, args []string, _ string, _ []string) ExecResult {
				prompt = args[len(args)-1]
				return contOK("sid-continued")
			}
			if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrIncompleteTurn) {
				t.Fatalf("Continue: %v", err)
			}
			assertContainsAll(t, tc.name, prompt, tc.role, "Continuation:")
			fx.assertClaimKept(t)
		})
	}
}

func TestContinuationRejectsBadRequests(t *testing.T) {
	cases := map[string]func(*ContinuationRequest){
		"no validator":        func(r *ContinuationRequest) { r.Validate = nil },
		"empty stimulus":      func(r *ContinuationRequest) { r.Stm = "" },
		"handoff traversal":   func(r *ContinuationRequest) { r.HandoffID = "../H-A" },
		"family separator":    func(r *ContinuationRequest) { r.Family = "a/b" },
		"zero round":          func(r *ContinuationRequest) { r.Round = 0 },
		"zero epoch":          func(r *ContinuationRequest) { r.Epoch = 0 },
		"empty prior":         func(r *ContinuationRequest) { r.PriorInvocationID = "" },
		"prior not a UUID":    func(r *ContinuationRequest) { r.PriorInvocationID = "latest" },
		"short commit":        func(r *ContinuationRequest) { r.Commit = "0123456" },
		"symbolic commit":     func(r *ContinuationRequest) { r.Commit = "HEAD" },
		"unknown invocation":  func(r *ContinuationRequest) { r.PriorInvocationID = "11111111-2222-4333-8444-555555555555" },
		"unknown stimulus":    func(r *ContinuationRequest) { r.Stm = "STM-9" },
		"unknown handoff":     func(r *ContinuationRequest) { r.HandoffID = "H-B" },
		"stale round":         func(r *ContinuationRequest) { r.Round = 2 },
		"stale epoch":         func(r *ContinuationRequest) { r.Epoch = 1 },
		"unconfigured family": func(r *ContinuationRequest) { r.Family = "gemini" },
	}
	fx := newContFixture(t, contSetup{})
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			req := fx.req
			change(&req)
			if err := fx.ad.Continue(t.Context(), req); !errors.Is(err, ErrContinuationRefused) {
				t.Fatalf("got %v", err)
			}
			fx.assertUntouched(t)
			fx.assertNoReservations(t)
		})
	}
}

func contSetHandoff(fn func(*model.Handoff)) func(*testing.T, *contFixture) {
	return func(_ *testing.T, fx *contFixture) {
		fx.mutate(func(s *bus.Snapshot) { fn(&s.Handoffs[0]) })
	}
}

// contOutcome replaces the prior outcome; an empty result leaves it missing.
func contOutcome(result string) func(*testing.T, *contFixture) {
	return func(t *testing.T, fx *contFixture) {
		t.Helper()
		id := fx.req.PriorInvocationID
		if err := os.Remove(filepath.Join(fx.ad.primaryRepo, ".kvasir", "executions", id+"-a1.outcome.json")); err != nil {
			t.Fatal(err)
		}
		if result == "" {
			return
		}
		o := execution.Outcome{InvocationID: id, Attempt: 1, FinishedAtNS: time.Now().UnixNano(), Started: true, Result: result}
		if err := execution.WriteOutcome(fx.ad.primaryRepo, o); err != nil {
			t.Fatal(err)
		}
	}
}

// contNeverStarted is what a wake records just before it releases the claim.
func contNeverStarted(t *testing.T, fx *contFixture) {
	t.Helper()
	contOutcome("")(t, fx)
	o := execution.Outcome{
		InvocationID: fx.req.PriorInvocationID, Attempt: 1, FinishedAtNS: time.Now().UnixNano(),
		Result: execution.ResultProviderError,
	}
	if err := execution.WriteOutcome(fx.ad.primaryRepo, o); err != nil {
		t.Fatal(err)
	}
}

// contAttempt is one synthetic attempt. Times are offsets in nanoseconds from a
// base after the fixture's real run; an empty result leaves the outcome missing.
type contAttempt struct {
	start, finish int64
	started, lost bool
	result        string
}

func contWriteAttempt(t *testing.T, fx *contFixture, id string, number int, role Role, base int64, att contAttempt) {
	t.Helper()
	s := execution.Start{
		InvocationID: id, Attempt: number, StartedAtNS: base + att.start, Family: "claude", Role: string(role),
		Stm: string(fx.req.Stm), HandoffID: string(fx.req.HandoffID), Round: fx.req.Round, Epoch: uint64(fx.req.Epoch),
	}
	launch := execution.LaunchIdentity{Harness: execution.HarnessClaude, Executor: "local", SessionMode: execution.SessionModeFresh}
	if err := execution.WriteStartWithIdentity(fx.ad.primaryRepo, s, launch); err != nil {
		t.Fatal(err)
	}
	if att.result == "" {
		return
	}
	o := execution.Outcome{
		InvocationID: id, Attempt: number, FinishedAtNS: base + att.finish,
		Started: att.started, SessionLost: att.lost, Result: att.result,
	}
	if err := execution.WriteOutcome(fx.ad.primaryRepo, o); err != nil {
		t.Fatal(err)
	}
}

// contInvocation records one execution of the fixture's assignment.
func contInvocation(t *testing.T, fx *contFixture, role Role, base int64, attempts ...contAttempt) string {
	t.Helper()
	id, err := newUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	for i, att := range attempts {
		contWriteAttempt(t, fx, id, i+1, role, base, att)
	}
	return id
}

// contLaterRun records another execution after the fixture's real run.
func contLaterRun(t *testing.T, fx *contFixture, role Role, result string) {
	t.Helper()
	base := time.Now().Add(time.Minute).UnixNano()
	contInvocation(t, fx, role, base, contAttempt{finish: 1, started: true, result: result})
}

func contLater(role Role, result string) func(*testing.T, *contFixture) {
	return func(t *testing.T, fx *contFixture) {
		t.Helper()
		contLaterRun(t, fx, role, result)
	}
}

func contOtherProvider(family string) func(*testing.T, *contFixture) {
	return func(t *testing.T, fx *contFixture) {
		t.Helper()
		prov, err := BuiltinProvider(family, "")
		if err != nil {
			t.Fatal(err)
		}
		fx.ad.provider = prov
	}
}

func contLinkWorktree(t *testing.T, fx *contFixture) {
	t.Helper()
	if err := os.Remove(fx.dir); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, t.TempDir(), fx.dir)
}

func contRecordsPath(link bool) func(*testing.T, *contFixture) {
	return func(t *testing.T, fx *contFixture) {
		t.Helper()
		path := filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations")
		if link {
			symlinkOrSkip(t, t.TempDir(), path)
			return
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestContinuationRefusesUnsafeState(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(*testing.T, *contFixture)
	}{
		{"incident mode", func(_ *testing.T, fx *contFixture) {
			fx.mutate(func(s *bus.Snapshot) { s.Bus.Mode = model.ModeIncident })
		}},
		{"inactive stimulus", func(_ *testing.T, fx *contFixture) {
			fx.mutate(func(s *bus.Snapshot) { s.Stimuli[0].Status = model.StimulusEscalated })
		}},
		{"delivered", contSetHandoff(func(h *model.Handoff) { h.Status = model.HandoffDelivered })},
		{"ready again", contSetHandoff(func(h *model.Handoff) { h.Status = model.HandoffReady })},
		{"other holder", contSetHandoff(func(h *model.Handoff) { h.ClaimedBy = famPtr("codex") })},
		{"no holder", contSetHandoff(func(h *model.Handoff) { h.ClaimedBy = nil })},
		{"new epoch", contSetHandoff(func(h *model.Handoff) { h.ClaimEpoch = 3 })},
		{"no lease", contSetHandoff(func(h *model.Handoff) { h.LeaseExpiresAtNs = nil })},
		{"expired lease", contSetHandoff(func(h *model.Handoff) { h.LeaseExpiresAtNs = int64Ptr(time.Now().UnixNano() - 1) })},
		{"lease behind bus clock", func(_ *testing.T, fx *contFixture) {
			fx.mutate(func(s *bus.Snapshot) { s.Bus.LastNowNs = *s.Handoffs[0].LeaseExpiresAtNs })
		}},
		{"unreadable bus", func(_ *testing.T, fx *contFixture) { fx.fb.statusErr = errors.New("locked") }},
		{"missing worktree", func(_ *testing.T, fx *contFixture) { _ = os.Remove(fx.dir) }},
		{"worktree is a file", func(t *testing.T, fx *contFixture) {
			t.Helper()
			if err := errors.Join(os.Remove(fx.dir), os.WriteFile(fx.dir, nil, 0o600)); err != nil {
				t.Fatal(err)
			}
		}},
		{"linked worktree", contLinkWorktree},
		{"missing outcome", contOutcome("")},
		{"successful outcome", contOutcome(execution.ResultCompletedTransition)},
		{"post-check uncertainty", contOutcome(execution.ResultPostCheckFailed)},
		{"runner error", contOutcome(execution.ResultRunnerError)},
		{"provider never started", contNeverStarted},
		{"unfinished rebuild", contOutcome(execution.ResultSessionLostRebuilding)},
		{"newer execution", contLater(RoleImplement, execution.ResultIncompleteClaimed)},
		{"newer pending execution", contLater(RoleImplement, "")},
		{"newer owner execution", contLater(RoleOwner, execution.ResultOwnerExitOK)},
		{"codex provider", contOtherProvider("codex")},
		{"gemini provider", contOtherProvider("gemini")},
		{"corrupt ledger", func(t *testing.T, fx *contFixture) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(fx.ad.primaryRepo, ".kvasir", "executions", "junk"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"records path is a file", contRecordsPath(false)},
		{"records path is a link", contRecordsPath(true)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			tc.arrange(t, fx)
			err := fx.ad.Continue(t.Context(), fx.req)
			if !errors.Is(err, ErrContinuationRefused) || strings.Contains(err.Error(), fx.dir) {
				t.Fatalf("got %v", err)
			}
			if fx.runner.calls != 0 || len(fx.guards) != 0 {
				t.Fatalf("calls=%d guards=%v", fx.runner.calls, fx.guards)
			}
			fx.assertClaimKept(t)
			fx.assertNoReservations(t)
		})
	}
}

// The role recorded at launch must be the role of the assignment.
func TestContinuationRefusesOtherRoleEvidence(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Kind = model.KindVerify })
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationRefused) {
		t.Fatalf("got %v", err)
	}
	fx.assertUntouched(t)
}

// contPriorEntry edits the registry entry left by the interrupted run.
func contPriorEntry(t *testing.T, fx *contFixture, fn func(*Entry)) {
	t.Helper()
	entries, err := fx.reg.List()
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
	if err := fx.reg.mutateOwned(entries[0].Key, "", fn); err != nil {
		t.Fatal(err)
	}
}

func TestContinuationRefusesUnavailableLaunch(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(*testing.T, *contFixture)
		want    error
	}{
		{"live supervisor", func(t *testing.T, fx *contFixture) {
			t.Helper()
			contPriorEntry(t, fx, func(e *Entry) { e.InvocationID, e.ActivePID = "other", os.Getpid() })
		}, ErrSessionBusy},
		{"live child", func(t *testing.T, fx *contFixture) {
			t.Helper()
			contPriorEntry(t, fx, func(e *Entry) { e.ChildPID = os.Getpid() })
		}, ErrSessionBusy},
		{"unreleased session", func(t *testing.T, fx *contFixture) {
			t.Helper()
			contPriorEntry(t, fx, func(e *Entry) { e.InvocationID = "crashed" })
		}, ErrContinuationRefused},
		{"session of another provider", func(t *testing.T, fx *contFixture) {
			t.Helper()
			contPriorEntry(t, fx, func(e *Entry) { e.Provider = "codex" })
		}, ErrContinuationRefused},
		{"capacity full", func(t *testing.T, fx *contFixture) {
			t.Helper()
			for _, id := range []string{"busy-1", "busy-2"} {
				if err := fx.reg.ReserveSlot("claude", 2, id, "test"); err != nil {
					t.Fatal(err)
				}
			}
		}, ErrCapacityFull},
		{"missing CLI", func(_ *testing.T, fx *contFixture) {
			fx.ad.lookPath = func(string) (string, error) { return "", os.ErrNotExist }
		}, ErrMissingCLI},
		{"invalid tier model", func(_ *testing.T, fx *contFixture) {
			fx.ad.SetLaunchOverride(LaunchOptions{Model: "gpt-other"})
		}, ErrInvalidLaunch},
		{"missing brief", func(t *testing.T, fx *contFixture) {
			t.Helper()
			if err := os.RemoveAll(filepath.Join(fx.ad.primaryRepo, ".kvasir", "context", "STM-1", "briefs")); err != nil {
				t.Fatal(err)
			}
		}, ErrContextMissing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			tc.arrange(t, fx)
			if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			fx.assertUntouched(t)
		})
	}
}

// Denials and changes seen by either guard call stop the launch without
// consuming the claim, so the operator may retry once the cause is fixed.
func TestContinuationGuardAndRecheck(t *testing.T) {
	denied := errors.New("report mismatch")
	cases := []struct {
		name string
		call int
		act  func(*testing.T, *contFixture, context.CancelFunc) error
	}{
		{"denied first", 1, func(*testing.T, *contFixture, context.CancelFunc) error { return denied }},
		{"denied under ownership", 2, func(*testing.T, *contFixture, context.CancelFunc) error { return denied }},
		{"delivered during guard", 2, func(t *testing.T, fx *contFixture, _ context.CancelFunc) error {
			t.Helper()
			contSetHandoff(func(h *model.Handoff) { h.Status = model.HandoffDelivered })(t, fx)
			return nil
		}},
		{"renewed during guard", 1, func(t *testing.T, fx *contFixture, _ context.CancelFunc) error {
			t.Helper()
			contSetHandoff(func(h *model.Handoff) { h.RenewCount++ })(t, fx)
			return nil
		}},
		{"expired during guard", 2, func(t *testing.T, fx *contFixture, _ context.CancelFunc) error {
			t.Helper()
			contSetHandoff(func(h *model.Handoff) { h.LeaseExpiresAtNs = int64Ptr(1) })(t, fx)
			return nil
		}},
		{"new execution during guard", 2, func(t *testing.T, fx *contFixture, _ context.CancelFunc) error {
			t.Helper()
			contLaterRun(t, fx, RoleImplement, execution.ResultIncompleteClaimed)
			return nil
		}},
		{"inverted execution during first guard", 1, contInvertedEarlier},
		{"inverted execution during second guard", 2, contInvertedEarlier},
		{"conflicting assignment during first guard", 1, contConflictDuringGuard},
		{"conflicting assignment during second guard", 2, contConflictDuringGuard},
		{"cancelled during guard", 2, func(_ *testing.T, _ *contFixture, cancel context.CancelFunc) error {
			cancel()
			return nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			req := fx.req
			req.Validate = func(context.Context, model.Handoff, string) error {
				if calls++; calls == tc.call {
					return tc.act(t, fx, cancel)
				}
				return nil
			}
			err := fx.ad.Continue(ctx, req)
			if !errors.Is(err, ErrContinuationRefused) || calls < tc.call {
				t.Fatalf("got %v after %d guard calls", err, calls)
			}
			fx.assertUntouched(t)
			fx.assertNoReservations(t)
		})
	}
}

func TestContinuationMayRetryAfterRefusal(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	denied := errors.New("dirty worktree")
	req := fx.req
	req.Validate = func(context.Context, model.Handoff, string) error { return denied }
	if err := fx.ad.Continue(t.Context(), req); !errors.Is(err, denied) {
		t.Fatalf("got %v", err)
	}
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrIncompleteTurn) || fx.runner.calls != 1 {
		t.Fatalf("retry: err=%v calls=%d", err, fx.runner.calls)
	}
}

func TestContinuationAttemptChains(t *testing.T) {
	const rebuilding, incomplete = execution.ResultSessionLostRebuilding, execution.ResultIncompleteClaimed
	rebuild := func(start, finish int64) contAttempt { return contAttempt{start, finish, true, true, rebuilding} }
	ended := func(start, finish int64) contAttempt { return contAttempt{start, finish, true, false, incomplete} }
	cases := []struct {
		name         string
		chain, other []contAttempt
		accept       bool
	}{
		{"ordered rebuild", []contAttempt{rebuild(10, 20), ended(30, 40)}, nil, true},
		{"equal timestamps", []contAttempt{rebuild(10, 10), ended(10, 10)}, nil, true},
		{"session lost without rebuild", []contAttempt{{10, 20, true, true, execution.ResultProviderError}}, nil, true},
		{"other execution finished earlier", []contAttempt{rebuild(10, 20), ended(30, 40)}, []contAttempt{ended(1, 5)}, true},
		{"rebuild not started", []contAttempt{{10, 20, false, true, rebuilding}, ended(30, 40)}, nil, false},
		{"rebuild without session loss", []contAttempt{{10, 20, true, false, rebuilding}, ended(30, 40)}, nil, false},
		{"rebuild with neither flag", []contAttempt{{10, 20, false, false, rebuilding}, ended(30, 40)}, nil, false},
		{"attempts overlap", []contAttempt{rebuild(10, 30), ended(20, 40)}, nil, false},
		{"second attempt timestamped first", []contAttempt{rebuild(300, 350), ended(100, 150)}, nil, false},
		{"skewed chain overlapped by another", []contAttempt{rebuild(300, 350), ended(100, 150)}, []contAttempt{ended(110, 120)}, false},
		{"rebuild ends before it starts", []contAttempt{rebuild(20, 10), ended(30, 40)}, nil, false},
		{"final ends before it starts", []contAttempt{rebuild(10, 20), ended(40, 30)}, nil, false},
		{"only attempt ends before it starts", []contAttempt{ended(20, 10)}, nil, false},
		{"other execution between attempts", []contAttempt{rebuild(100, 120), ended(200, 220)}, []contAttempt{ended(150, 160)}, false},
		{"two rebuilds", []contAttempt{rebuild(10, 20), rebuild(30, 40), ended(50, 60)}, nil, false},
		// Another execution of the assignment must be provably earlier.
		{"other execution in order", []contAttempt{ended(100, 120)}, []contAttempt{ended(40, 50)}, true},
		{"other execution of no length", []contAttempt{ended(100, 120)}, []contAttempt{ended(50, 50)}, true},
		{"other execution ends at the chain start", []contAttempt{ended(100, 120)}, []contAttempt{ended(50, 100)}, true},
		{"other execution starts at the chain start", []contAttempt{ended(100, 120)}, []contAttempt{ended(100, 100)}, false},
		{"other execution ends before it starts", []contAttempt{ended(100, 120)}, []contAttempt{ended(50, 40)}, false},
		{"other rebuild ends before it starts", []contAttempt{ended(100, 120)}, []contAttempt{rebuild(50, 40), ended(60, 70)}, false},
		{"other final ends before it starts", []contAttempt{ended(100, 120)}, []contAttempt{rebuild(40, 50), ended(70, 60)}, false},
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

// contOtherAssignments each change one field of the fixture's assignment.
var contOtherAssignments = map[string]func(*ContinuationRequest){
	"other stimulus": func(r *ContinuationRequest) { r.Stm = "STM-2" },
	"other handoff":  func(r *ContinuationRequest) { r.HandoffID = "H-B" },
	"other round":    func(r *ContinuationRequest) { r.Round = 2 },
	"other epoch":    func(r *ContinuationRequest) { r.Epoch = 1 },
}

// contWriteElsewhere records an attempt of execution id under the assignment
// that change describes.
func contWriteElsewhere(t *testing.T, fx *contFixture, id string, number int, change func(*ContinuationRequest), att contAttempt) {
	t.Helper()
	own := fx.req
	change(&fx.req)
	contWriteAttempt(t, fx, id, number, RoleImplement, time.Now().Add(time.Minute).UnixNano(), att)
	fx.req = own
}

func TestContinuationIgnoresOtherAssignments(t *testing.T) {
	for name, change := range contOtherAssignments {
		t.Run(name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			id, err := newUUIDv4()
			if err != nil {
				t.Fatal(err)
			}
			contWriteElsewhere(t, fx, id, 1, change, contAttempt{50, 40, true, false, execution.ResultIncompleteClaimed})
			assertContAdmission(t, fx, true)
		})
	}
}

// One invocation ID names one assignment, so a record of the prior ID under any
// other one refuses. The same record under its own ID is unrelated and ignored.
func TestContinuationPriorIDNamesOneAssignment(t *testing.T) {
	states := map[string]contAttempt{
		"incomplete": {10, 20, true, false, execution.ResultIncompleteClaimed},
		"pending":    {start: 10},
		"completed":  {10, 20, true, false, execution.ResultCompletedTransition},
	}
	for name, change := range contOtherAssignments {
		for state, att := range states {
			t.Run(name+" "+state+" under the prior ID", func(t *testing.T) {
				fx := newContFixture(t, contSetup{})
				contWriteElsewhere(t, fx, fx.req.PriorInvocationID, 2, change, att)
				assertContAdmission(t, fx, false)
			})
			t.Run(name+" "+state+" under another ID", func(t *testing.T) {
				fx := newContFixture(t, contSetup{})
				id, err := newUUIDv4()
				if err != nil {
					t.Fatal(err)
				}
				contWriteElsewhere(t, fx, id, 1, change, att)
				assertContAdmission(t, fx, true)
			})
		}
	}
}

// contConflictDuringGuard records, while a guard runs, an attempt of the prior
// execution under another handoff.
func contConflictDuringGuard(t *testing.T, fx *contFixture, _ context.CancelFunc) error {
	t.Helper()
	contWriteElsewhere(t, fx, fx.req.PriorInvocationID, 2, contOtherAssignments["other handoff"],
		contAttempt{start: 10})
	return nil
}

// contInvertedEarlier records, while a guard runs, another execution that began
// before the prior one and claims to have ended before it began.
func contInvertedEarlier(t *testing.T, fx *contFixture, _ context.CancelFunc) error {
	t.Helper()
	prior := mustReadAttempt(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 1)
	contInvocation(t, fx, RoleImplement, prior.Start.StartedAtNS-1000,
		contAttempt{50, 40, true, false, execution.ResultIncompleteClaimed})
	return nil
}

// assertContAdmission expects one launch, or a refusal before the guard.
func assertContAdmission(t *testing.T, fx *contFixture, accept bool) {
	t.Helper()
	err := fx.ad.Continue(t.Context(), fx.req)
	if accept {
		if !errors.Is(err, ErrIncompleteTurn) || fx.runner.calls != 1 {
			t.Fatalf("expected one launch, got calls=%d err=%v", fx.runner.calls, err)
		}
		return
	}
	if !errors.Is(err, ErrContinuationRefused) || len(fx.guards) != 0 {
		t.Fatalf("got %v, guards=%v", err, fx.guards)
	}
	fx.assertUntouched(t)
	fx.assertNoReservations(t)
}

// The session can change while the guard runs, after it was first found idle.
func TestContinuationSessionChangedDuringGuard(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Entry)
		want   error
	}{
		{"unreleased invocation", func(e *Entry) { e.InvocationID = "crashed" }, ErrContinuationRefused},
		{"foreign provider", func(e *Entry) { e.Provider = "codex" }, ErrContinuationRefused},
		{"live child", func(e *Entry) { e.ChildPID = os.Getpid() }, ErrSessionBusy},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			var changed []Entry
			req := fx.req
			req.Validate = func(context.Context, model.Handoff, string) error {
				contPriorEntry(t, fx, tc.change)
				changed, _ = fx.reg.List()
				return nil
			}
			if err := fx.ad.Continue(t.Context(), req); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if entries, err := fx.reg.List(); err != nil || !slices.Equal(entries, changed) {
				t.Fatalf("session entry overwritten: %+v, was %+v (err=%v)", entries, changed, err)
			}
			fx.assertUntouched(t)
			fx.assertNoContinuationSlot(t)
		})
	}
}

// Admission and reservation are one step: of many callers exactly one wins, and
// the stored provider session ID is carried like Acquire carries it.
func TestContinuationAcquireIsExclusive(t *testing.T) {
	reg := mustOpenReg(t, t.TempDir())
	meta := Entry{
		Key:    Key(reg.RepoPath(), "claude", "STM-1", RoleImplement, "H-A"),
		Family: "claude", Provider: "claude", Role: RoleImplement, Stm: "STM-1", HandoffID: "H-A",
	}
	type result struct {
		entry Entry
		err   error
	}
	results := make(chan result, 8)
	for range cap(results) {
		go func() {
			entry, err := reg.acquireIdle(meta)
			results <- result{entry, err}
		}()
	}
	var won []Entry
	for range cap(results) {
		switch got := <-results; {
		case got.err == nil:
			won = append(won, got.entry)
		case !errors.Is(got.err, ErrSessionBusy):
			t.Fatalf("unexpected error: %v", got.err)
		}
	}
	if len(won) != 1 {
		t.Fatalf("winners = %+v", won)
	}
	if err := reg.Release(meta.Key, won[0].InvocationID, "sid-stored"); err != nil {
		t.Fatal(err)
	}
	again, err := reg.acquireIdle(meta)
	if err != nil || again.ProviderSessionID != "sid-stored" || again.InvocationID == won[0].InvocationID {
		t.Fatalf("reacquire: %+v err=%v", again, err)
	}
}

// competingSupervisor is a second adapter with its own registry handle.
func competingSupervisor(t *testing.T, fx *contFixture) *WorkerAdapter {
	t.Helper()
	other := NewWorkerAdapter(fx.ad.primaryRepo, fx.fb, mustOpenReg(t, fx.ad.primaryRepo), fx.cs, fx.ad.provider, fx.runner)
	other.lookPath = fx.ad.lookPath
	return other
}

func TestContinuationCompetingSupervisors(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	release := make(chan struct{})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		<-release
		return contOK("sid-continued")
	}
	// Both pass the first checks before either takes the session.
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
	if !errors.Is(loser, ErrSessionBusy) || !errors.Is(winner, ErrIncompleteTurn) {
		t.Fatalf("loser=%v winner=%v", loser, winner)
	}
	if fx.runner.calls != 1 || len(fx.records(t)) != 1 {
		t.Fatalf("calls=%d records=%v", fx.runner.calls, fx.records(t))
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

func TestContinuationRecordIsExclusive(t *testing.T) {
	repo := t.TempDir()
	mustOpenReg(t, repo) // creates .kvasir
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			id, err := newUUIDv4()
			if err == nil {
				err = writeContinuationRecord(repo, continuationRecord{
					Stm: "STM-1", HandoffID: "H-A", Kind: model.KindImplement, Round: 1, Epoch: 2, InvocationID: id,
				})
			}
			results <- err
		}()
	}
	won := 0
	for range cap(results) {
		switch err := <-results; {
		case err == nil:
			won++
		case !errors.Is(err, ErrContinuationUsed):
			t.Fatalf("unexpected error: %v", err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(repo, ".kvasir", "continuations"))
	if err != nil || won != 1 || len(entries) != 1 {
		t.Fatalf("winners=%d entries=%v err=%v", won, entries, err)
	}
}

type guardedRunner struct {
	mu      sync.Mutex
	calls   int
	onGuard func(args []string, dir string, env []string, extraFiles []*os.File, onStart func(int)) ExecResult
}

func (r *guardedRunner) Run(context.Context, string, []string, string, []string) ExecResult {
	return ExecResult{Err: errors.New("unexpected unguarded Run call")}
}

func (r *guardedRunner) RunWithGuard(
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

func TestContinuationPassesResolvedTier(t *testing.T) {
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
}

func TestContinuationGuardedRunnerBlocksCompetitor(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	compErrCh := make(chan error, 1)
	other := competingSupervisor(t, fx)
	gr := &guardedRunner{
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

func TestContinuationRefusesHeldSlotLock(t *testing.T) {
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
