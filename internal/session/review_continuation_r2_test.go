package session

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

const r2SHA256Commit = model.CommitHash("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")

type r2PIDRunner struct {
	hookRunner
	onPID func(pid int)
}

func (r *r2PIDRunner) RunWithPID(_ context.Context, _ string, args []string, dir string, env []string, onStart func(int)) ExecResult {
	if onStart != nil {
		pid := os.Getpid()
		onStart(pid)
		if r.onPID != nil {
			r.onPID(pid)
		}
	}
	return r.Run(context.Background(), "", args, dir, env)
}

type r2CloningBus struct {
	BusPort
}

func (b r2CloningBus) Status(ctx context.Context) (bus.Snapshot, error) {
	snap, err := b.BusPort.Status(ctx)
	if err != nil {
		return snap, err
	}
	snap.Handoffs = slices.Clone(snap.Handoffs)
	for i := range snap.Handoffs {
		snap.Handoffs[i].WriteScope = slices.Clone(snap.Handoffs[i].WriteScope)
	}
	return snap, nil
}

type r2FailingBuildProvider struct {
	Provider
	fail atomic.Bool
	err  error
}

func (p *r2FailingBuildProvider) BuildInvocation(req InvocationRequest) (string, []string, string, error) {
	if p.fail.Load() {
		return "", nil, "", p.err
	}
	return p.Provider.BuildInvocation(req)
}

func r2NewProviderFixture(t *testing.T, fam string, kind model.HandoffKind, hid model.HandoffID, seedSID string, prior []ExecResult) *contFixture {
	t.Helper()
	if len(prior) == 0 {
		prior = []ExecResult{r2ProviderOK(fam, "sid-prior-"+fam)}
	}
	h := model.Handoff{
		ID: hid, Stm: "STM-1", Kind: kind, Round: 1, ClaimEpoch: 2,
		Status: model.HandoffClaimed, ClaimedBy: famPtr(model.FamilyID(fam)),
		LeaseExpiresAtNs: int64Ptr(time.Now().Add(time.Hour).UnixNano()),
	}
	fb := &fakeBus{
		cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{model.FamilyID(fam): {MaxWIP: 2}}},
		snap:     contSnapshot(h),
		claimRet: h,
	}
	ad, cs, reg := setupAdapter(t, fb, &fakeRunner{}, fam)
	if kind == model.KindTiebreak {
		if _, err := cs.PublishBrief(brief.Brief{
			Stm: "STM-1", HandoffID: hid, Round: 1, ObjectiveRevision: 1,
			Kind: model.KindTiebreak, Assignment: "tiebreak " + string(hid),
		}); err != nil {
			t.Fatal(err)
		}
	}
	fx := &contFixture{ad: ad, fb: fb, cs: cs, reg: reg}
	fx.dir = worktreeDir(ad.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	if err := os.MkdirAll(fx.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if seedSID != "" {
		seedPriorSession(t, ad, reg, roleForKind(kind), h.Stm, h.ID, seedSID)
	}
	fx.runner = &hookRunner{onRun: func(call int, _ []string, _ string, _ []string) ExecResult {
		return prior[min(call, len(prior))-1]
	}}
	ad.runner = fx.runner
	_ = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: model.FamilyID(fam), Stm: "STM-1"})
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 || fx.runner.calls != len(prior) {
		t.Fatalf("prior %s run: ids=%v calls=%d", fam, ids, fx.runner.calls)
	}
	fx.req = ContinuationRequest{
		Stm: h.Stm, HandoffID: h.ID, Family: model.FamilyID(fam), Round: h.Round, Epoch: h.ClaimEpoch,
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

func r2ProviderOK(fam, sid string) ExecResult {
	switch fam {
	case "codex":
		return ExecResult{Started: true, Stdout: []byte(`{"type":"thread.started","thread_id":"` + sid + `"}`)}
	case "gemini":
		return ExecResult{Started: true, Stdout: []byte(`{"conversation_id":"` + sid + `"}`)}
	default:
		return ExecResult{Started: true, Stdout: []byte(`{"session_id":"` + sid + `"}`)}
	}
}

func r2WriteStart(t *testing.T, repo, id string, attempt int, fam, role, stm, hid string, round int, epoch uint64, startNs int64, harness execution.Harness, withIdentity bool) {
	t.Helper()
	s := execution.Start{
		InvocationID: id, Attempt: attempt, StartedAtNS: startNs,
		Family: fam, Role: role, Stm: stm, HandoffID: hid, Round: round, Epoch: epoch,
	}
	if !withIdentity {
		if err := execution.WriteStart(repo, s); err != nil {
			t.Fatal(err)
		}
		return
	}
	launch := execution.LaunchIdentity{Harness: harness, Executor: "local", SessionMode: execution.SessionModeFresh}
	if err := execution.WriteStartWithIdentity(repo, s, launch); err != nil {
		t.Fatal(err)
	}
}

func r2WriteOutcome(t *testing.T, repo, id string, attempt int, finishNs int64, started, lost bool, result string) {
	t.Helper()
	o := execution.Outcome{
		InvocationID: id, Attempt: attempt, FinishedAtNS: finishNs,
		Started: started, SessionLost: lost, Result: result,
	}
	if err := execution.WriteOutcome(repo, o); err != nil {
		t.Fatal(err)
	}
}

func TestReviewContinuationCommitAndIdentifierBoundaries(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	t.Run("accepts full lowercase sha256 commit", func(t *testing.T) {
		f := newContFixture(t, contSetup{})
		f.req.Commit = r2SHA256Commit
		var prompt string
		f.runner.onRun = func(_ int, args []string, _ string, _ []string) ExecResult {
			prompt = args[len(args)-1]
			f.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
			return contOK("sid-sha256")
		}
		if err := f.ad.Continue(t.Context(), f.req); err != nil {
			t.Fatalf("Continue sha256: %v", err)
		}
		if !strings.Contains(prompt, string(r2SHA256Commit)) {
			t.Fatalf("sha256 commit missing from continuation prompt")
		}
		rec := r2ReadSingleRecord(t, f.ad.primaryRepo)
		if rec.Commit != r2SHA256Commit {
			t.Fatalf("record commit = %q, want %q", rec.Commit, r2SHA256Commit)
		}
	})

	bad := map[string]func(*ContinuationRequest){
		"uppercase sha1":          func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("A", 40)) },
		"41 hex chars":            func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("a", 41)) },
		"63 hex chars":            func(r *ContinuationRequest) { r.Commit = model.CommitHash(strings.Repeat("a", 63)) },
		"commit trailing newline": func(r *ContinuationRequest) { r.Commit = contCommit + "\n" },
		"uuid v1":                 func(r *ContinuationRequest) { r.PriorInvocationID = "11111111-2222-1333-8444-555555555555" },
		"uuid uppercase":          func(r *ContinuationRequest) { r.PriorInvocationID = strings.ToUpper(r.PriorInvocationID) },
		"uuid trailing newline":   func(r *ContinuationRequest) { r.PriorInvocationID += "\n" },
		"stm dot":                 func(r *ContinuationRequest) { r.Stm = "." },
		"stm dotdot":              func(r *ContinuationRequest) { r.Stm = ".." },
		"stm hidden":              func(r *ContinuationRequest) { r.Stm = ".hidden" },
		"handoff backslash":       func(r *ContinuationRequest) { r.HandoffID = `H\A` },
		"handoff nul":             func(r *ContinuationRequest) { r.HandoffID = "H\x00A" },
		"family dotdot":           func(r *ContinuationRequest) { r.Family = ".." },
		"negative round":          func(r *ContinuationRequest) { r.Round = -1 },
		"negative epoch":          func(r *ContinuationRequest) { r.Epoch = 0 },
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			req := fx.req
			mutate(&req)
			if err := fx.ad.Continue(t.Context(), req); !errors.Is(err, ErrContinuationRefused) {
				t.Fatalf("got %v, want ErrContinuationRefused", err)
			}
			fx.assertUntouched(t)
			fx.assertNoReservations(t)
		})
	}
}

func TestReviewContinuationProvidersFreshAndNoReplay(t *testing.T) {
	cases := []struct {
		fam         string
		forbidden   []string
		lossStderr  string
		freshSID    string
		priorSeedID string
	}{
		{"codex", []string{"resume", "--last"}, "Error: No rollout found for thread id: sid-prior-codex\n", "thr-fresh", "sid-prior-codex"},
		{"claude", []string{"--resume", "--continue"}, "Error: No conversation found with session ID: sid-prior-claude\n", "sid-fresh", "sid-prior-claude"},
		{"gemini", []string{"--conversation", "--continue"}, "Error: No conversation found with conversation id: sid-prior-gemini\n", "conv-fresh", "sid-prior-gemini"},
	}
	for _, tc := range cases {
		t.Run(tc.fam+" fresh delivery", func(t *testing.T) {
			fx := r2NewProviderFixture(t, tc.fam, model.KindImplement, "H-A", "", nil)
			var args []string
			fx.runner.onRun = func(_ int, a []string, _ string, _ []string) ExecResult {
				args = a
				fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
				return r2ProviderOK(tc.fam, tc.freshSID)
			}
			if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
				t.Fatalf("Continue(%s): %v", tc.fam, err)
			}
			r2AssertNoFlags(t, args, append(tc.forbidden, tc.priorSeedID)...)
			fx.assertStoredSession(t, tc.freshSID)
			fx.assertClaimKept(t)
			fx.assertNoReservations(t)
			r2AssertRecordHygiene(t, fx, tc.priorSeedID, tc.freshSID)
		})
		t.Run(tc.fam+" session loss never replays", func(t *testing.T) {
			fx := r2NewProviderFixture(t, tc.fam, model.KindImplement, "H-A", "", nil)
			fx.runner.onRun = func(int, []string, string, []string) ExecResult {
				return ExecResult{Started: true, Stderr: []byte(tc.lossStderr), Err: errors.New("exit status 1")}
			}
			if err := fx.ad.Continue(t.Context(), fx.req); err == nil {
				t.Fatalf("expected error from %s continuation", tc.fam)
			}
			if fx.runner.calls != 1 {
				t.Fatalf("%s session-loss replayed: calls=%d", tc.fam, fx.runner.calls)
			}
			fx.assertStoredSession(t, tc.priorSeedID)
			if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
				t.Fatalf("second continuation got %v, want ErrContinuationUsed", err)
			}
			fx.assertClaimKept(t)
			fx.assertNoReservations(t)
		})
	}
}

func TestReviewContinuationTiebreakRolePrompt(t *testing.T) {
	fx := r2NewProviderFixture(t, "claude", model.KindTiebreak, "H-TB", "", nil)
	var prompt string
	fx.runner.onRun = func(_ int, args []string, _ string, _ []string) ExecResult {
		prompt = args[len(args)-1]
		return contOK("sid-tb-2")
	}
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("Continue tiebreak: %v", err)
	}
	assertContainsAll(t, "tiebreak", prompt, "Role: tiebreak (claude)", "Source-first rule", "Continuation:", fx.req.PriorInvocationID, "Only you decide")
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

func TestReviewContinuationAttributionAndAmbiguousHistories(t *testing.T) {
	const (
		rebuilding = execution.ResultSessionLostRebuilding
		incomplete = execution.ResultIncompleteClaimed
		provErr    = execution.ResultProviderError
	)
	cases := []struct {
		name   string
		build  func(*testing.T, *contFixture, int64) string
		accept bool
	}{
		{"rebuild then provider_error", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			return contInvocation(t, fx, RoleImplement, base,
				contAttempt{10, 20, true, true, rebuilding},
				contAttempt{30, 40, true, false, provErr},
			)
		}, true},
		{"rebuild then unstarted provider_error", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			return contInvocation(t, fx, RoleImplement, base,
				contAttempt{10, 20, true, true, rebuilding},
				contAttempt{30, 40, false, false, provErr},
			)
		}, false},
		{"attempt 2 without attempt 1", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			id, _ := newUUIDv4()
			r2WriteStart(t, fx.ad.primaryRepo, id, 2, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2, base+10, execution.HarnessClaude, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, id, 2, base+20, true, false, incomplete)
			return id
		}, false},
		{"gap attempt 1 and 3", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			id, _ := newUUIDv4()
			r2WriteStart(t, fx.ad.primaryRepo, id, 1, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2, base+10, execution.HarnessClaude, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, id, 1, base+20, true, true, rebuilding)
			r2WriteStart(t, fx.ad.primaryRepo, id, 3, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2, base+30, execution.HarnessClaude, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, id, 3, base+40, true, false, incomplete)
			return id
		}, false},
		{"attempt 1 incomplete before attempt 2", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			return contInvocation(t, fx, RoleImplement, base,
				contAttempt{10, 20, true, false, incomplete},
				contAttempt{30, 40, true, false, incomplete},
			)
		}, false},
		{"rebuild attempt 2 wrong harness", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			id, _ := newUUIDv4()
			r2WriteStart(t, fx.ad.primaryRepo, id, 1, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2, base+10, execution.HarnessClaude, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, id, 1, base+20, true, true, rebuilding)
			r2WriteStart(t, fx.ad.primaryRepo, id, 2, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2, base+30, execution.HarnessCodex, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, id, 2, base+40, true, false, incomplete)
			return id
		}, false},
		{"rebuild attempt 2 wrong family", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			id, _ := newUUIDv4()
			r2WriteStart(t, fx.ad.primaryRepo, id, 1, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2, base+10, execution.HarnessClaude, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, id, 1, base+20, true, true, rebuilding)
			r2WriteStart(t, fx.ad.primaryRepo, id, 2, "codex", string(RoleImplement), "STM-1", "H-A", 1, 2, base+30, execution.HarnessClaude, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, id, 2, base+40, true, false, incomplete)
			return id
		}, false},
		{"rebuild attempt 2 wrong role", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			id, _ := newUUIDv4()
			r2WriteStart(t, fx.ad.primaryRepo, id, 1, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2, base+10, execution.HarnessClaude, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, id, 1, base+20, true, true, rebuilding)
			r2WriteStart(t, fx.ad.primaryRepo, id, 2, "claude", string(RoleVerify), "STM-1", "H-A", 1, 2, base+30, execution.HarnessClaude, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, id, 2, base+40, true, false, incomplete)
			return id
		}, false},
		{"v1 start without launch identity", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			id, _ := newUUIDv4()
			r2WriteStart(t, fx.ad.primaryRepo, id, 1, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2, base+10, execution.HarnessUnknown, false)
			r2WriteOutcome(t, fx.ad.primaryRepo, id, 1, base+20, true, false, incomplete)
			return id
		}, false},
		{"other family run after prior", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			id := contInvocation(t, fx, RoleImplement, base, contAttempt{10, 20, true, false, incomplete})
			otherID, _ := newUUIDv4()
			r2WriteStart(t, fx.ad.primaryRepo, otherID, 1, "codex", string(RoleImplement), "STM-1", "H-A", 1, 2, base+25, execution.HarnessCodex, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, otherID, 1, base+35, true, false, incomplete)
			return id
		}, false},
		{"other execution starts at exact prior start", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			id := contInvocation(t, fx, RoleImplement, base, contAttempt{100, 120, true, false, incomplete})
			contInvocation(t, fx, RoleImplement, base, contAttempt{100, 100, true, false, incomplete})
			return id
		}, false},
		{"other execution finishes at exact prior start", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			id := contInvocation(t, fx, RoleImplement, base, contAttempt{100, 120, true, false, incomplete})
			contInvocation(t, fx, RoleImplement, base, contAttempt{80, 100, true, false, incomplete})
			return id
		}, true},
		{"other epoch and round do not block", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			id := contInvocation(t, fx, RoleImplement, base, contAttempt{10, 20, true, false, incomplete})
			otherEpoch, _ := newUUIDv4()
			r2WriteStart(t, fx.ad.primaryRepo, otherEpoch, 1, "claude", string(RoleImplement), "STM-1", "H-A", 1, 3, base+50, execution.HarnessClaude, true)
			otherRound, _ := newUUIDv4()
			r2WriteStart(t, fx.ad.primaryRepo, otherRound, 1, "claude", string(RoleImplement), "STM-1", "H-A", 2, 2, base+60, execution.HarnessClaude, true)
			return id
		}, true},
		{"owner outcome rejected", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			return contInvocation(t, fx, RoleImplement, base, contAttempt{10, 20, true, false, execution.ResultOwnerExitOK})
		}, false},
		{"incomplete owner decision rejected", func(t *testing.T, fx *contFixture, base int64) string {
			t.Helper()
			return contInvocation(t, fx, RoleImplement, base, contAttempt{10, 20, true, false, execution.ResultIncompleteOwnerDecision})
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			base := time.Now().Add(time.Minute).UnixNano()
			fx.req.PriorInvocationID = tc.build(t, fx, base)
			assertContAdmission(t, fx, tc.accept)
		})
	}
}

// Reproducer for inconsistent timestamps in another execution for the same
// assignment tuple: allFinishedBefore checks StartedAtNS >= startNs and
// FinishedAtNS > startNs, but omits FinishedAtNS < StartedAtNS.
func TestReviewContinuationOtherAttemptInvertedTimestamps(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	base := time.Now().Add(time.Minute).UnixNano()
	fx.req.PriorInvocationID = contInvocation(t, fx, RoleImplement, base,
		contAttempt{100, 120, true, false, execution.ResultIncompleteClaimed},
	)
	contInvocation(t, fx, RoleImplement, base,
		contAttempt{50, 40, true, false, execution.ResultIncompleteClaimed},
	)
	assertContAdmission(t, fx, false)
}

func TestReviewContinuationStateChangesUnderOwnership(t *testing.T) {
	cases := []struct {
		name   string
		change func(*testing.T, *contFixture, model.Handoff)
		want   error
	}{
		{"worktree replaced with symlink", func(t *testing.T, fx *contFixture, _ model.Handoff) {
			t.Helper()
			contLinkWorktree(t, fx)
		}, ErrContinuationRefused},
		{"continuations dir replaced with symlink", func(t *testing.T, fx *contFixture, _ model.Handoff) {
			t.Helper()
			if err := os.RemoveAll(filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations")); err != nil {
				t.Fatal(err)
			}
			contRecordsPath(true)(t, fx)
		}, ErrContinuationRefused},
		{"record created by another writer", func(t *testing.T, fx *contFixture, h model.Handoff) {
			t.Helper()
			id, _ := newUUIDv4()
			if err := writeContinuationRecord(fx.ad.primaryRepo, continuationRecord{
				SchemaVersion: 1, Stm: h.Stm, HandoffID: h.ID, Kind: h.Kind,
				Family: fx.req.Family, Round: h.Round, Epoch: h.ClaimEpoch,
				Commit: fx.req.Commit, PriorInvocationID: fx.req.PriorInvocationID, InvocationID: id,
			}); err != nil {
				t.Fatal(err)
			}
		}, ErrContinuationUsed},
		{"bus enters incident mode", func(_ *testing.T, fx *contFixture, _ model.Handoff) {
			fx.mutate(func(s *bus.Snapshot) { s.Bus.Mode = model.ModeIncident })
		}, ErrContinuationRefused},
		{"stimulus escalated", func(_ *testing.T, fx *contFixture, _ model.Handoff) {
			fx.mutate(func(s *bus.Snapshot) { s.Stimuli[0].Status = model.StimulusEscalated })
		}, ErrContinuationRefused},
		{"holder changed", func(_ *testing.T, fx *contFixture, _ model.Handoff) {
			fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].ClaimedBy = famPtr("codex") })
		}, ErrContinuationRefused},
		{"epoch bumped", func(_ *testing.T, fx *contFixture, _ model.Handoff) {
			fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].ClaimEpoch = 3 })
		}, ErrContinuationRefused},
		{"base commit changed", func(_ *testing.T, fx *contFixture, _ model.Handoff) {
			fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].BaseCommit = contCommit })
		}, ErrContinuationRefused},
		{"write scope changed", func(_ *testing.T, fx *contFixture, _ model.Handoff) {
			fx.mutate(func(s *bus.Snapshot) {
				s.Handoffs[0].WriteScope = []model.ScopeEntry{model.MustParseScopeEntry("internal/other/**")}
			})
		}, ErrContinuationRefused},
		{"callback mutates write scope slice", func(_ *testing.T, _ *contFixture, got model.Handoff) {
			got.WriteScope[0] = model.MustParseScopeEntry("internal/tampered/**")
		}, ErrContinuationRefused},
		{"new attempt appended to prior invocation", func(t *testing.T, fx *contFixture, _ model.Handoff) {
			t.Helper()
			base := time.Now().Add(time.Minute).UnixNano()
			r2WriteStart(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 2, "claude", string(RoleImplement), "STM-1", "H-A", 1, 2, base, execution.HarnessClaude, true)
			r2WriteOutcome(t, fx.ad.primaryRepo, fx.req.PriorInvocationID, 2, base+10, true, false, execution.ResultIncompleteClaimed)
		}, ErrContinuationRefused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newContFixture(t, contSetup{})
			fx.ad.bus = r2CloningBus{BusPort: fx.fb}
			if strings.Contains(tc.name, "write scope") {
				fx.mutate(func(s *bus.Snapshot) {
					s.Handoffs[0].WriteScope = []model.ScopeEntry{model.MustParseScopeEntry("internal/session/**")}
				})
			}
			calls := 0
			req := fx.req
			req.Validate = func(_ context.Context, got model.Handoff, _ string) error {
				calls++
				if calls == 2 {
					tc.change(t, fx, got)
				}
				return nil
			}
			err := fx.ad.Continue(t.Context(), req)
			if !errors.Is(err, tc.want) || calls != 2 {
				t.Fatalf("got %v after %d calls, want %v", err, calls, tc.want)
			}
			if fx.runner.calls != 0 {
				t.Fatalf("provider launched %d times", fx.runner.calls)
			}
			fx.assertClaimKept(t)
			fx.assertNoReservations(t)
		})
	}
}

func TestReviewContinuationRecordConfinementAndDistinctKeys(t *testing.T) {
	t.Run("dangling symlink occupies record path", r2TestDanglingSymlinkRecord)
	t.Run("directory occupies record path", r2TestDirectoryRecord)
	t.Run("distinct keys do not collide", r2TestDistinctRecordKeys)
	t.Run("kvasir dir is symlink", r2TestKvasirDirSymlink)
	t.Run("next epoch can be continued once", r2TestNextEpochContinuation)
}

func r2TestDanglingSymlinkRecord(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	name, err := continuationFileName(fx.req.Stm, fx.req.HandoffID, fx.req.Round, fx.req.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, filepath.Join(t.TempDir(), "missing.json"), filepath.Join(dir, name))
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
		t.Fatalf("got %v, want ErrContinuationUsed", err)
	}
	if fx.runner.calls != 0 {
		t.Fatalf("provider launched %d times", fx.runner.calls)
	}
	fx.assertNoReservations(t)
}

func r2TestDirectoryRecord(t *testing.T) {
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
	fx.assertNoReservations(t)
}

func r2TestDistinctRecordKeys(t *testing.T) {
	names := make(map[string]string)
	tuples := []struct {
		stm   model.StimulusID
		hid   model.HandoffID
		round int
		epoch model.ClaimEpoch
	}{
		{"STM-1", "H-A", 1, 2},
		{"STM-1", "H-A", 1, 3},
		{"STM-1", "H-A", 2, 2},
		{"STM-1", "H_A", 1, 2},
		{"STM-2", "H-A", 1, 2},
	}
	for _, tup := range tuples {
		name, err := continuationFileName(tup.stm, tup.hid, tup.round, tup.epoch)
		if err != nil {
			t.Fatal(err)
		}
		if prev, dup := names[name]; dup {
			t.Fatalf("collision between %+v and %s on %s", tup, prev, name)
		}
		names[name] = string(tup.stm) + "/" + string(tup.hid)
		for _, forbidden := range []string{"STM-1", "STM-2", "H-A", "H_A"} {
			if strings.Contains(name, forbidden) {
				t.Fatalf("record filename leaked identifier %q: %s", forbidden, name)
			}
		}
	}
}

func r2TestKvasirDirSymlink(t *testing.T) {
	base := t.TempDir()
	realKvasir := filepath.Join(t.TempDir(), ".kvasir")
	if err := os.MkdirAll(realKvasir, 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, realKvasir, filepath.Join(base, ".kvasir"))
	err := writeContinuationRecord(base, continuationRecord{
		SchemaVersion: 1, Stm: "STM-1", HandoffID: "H-A", Kind: model.KindImplement,
		Round: 1, Epoch: 2, InvocationID: "11111111-2222-4333-8444-555555555555",
	})
	if !errors.Is(err, ErrContinuationRefused) {
		t.Fatalf("got %v, want ErrContinuationRefused", err)
	}
}

func r2TestNextEpochContinuation(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("epoch 2 continue: %v", err)
	}
	// Simulate a fresh claim at epoch 3 with its own worktree and execution.
	fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].ClaimEpoch = 3 })
	e3Dir := worktreeDir(fx.ad.primaryRepo, "STM-1", "H-A", 3)
	if err := os.MkdirAll(e3Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(time.Minute).UnixNano()
	e3ID, _ := newUUIDv4()
	r2WriteStart(t, fx.ad.primaryRepo, e3ID, 1, "claude", string(RoleImplement), "STM-1", "H-A", 1, 3, base, execution.HarnessClaude, true)
	r2WriteOutcome(t, fx.ad.primaryRepo, e3ID, 1, base+10, true, false, execution.ResultIncompleteClaimed)
	e3Req := fx.req
	e3Req.Epoch = 3
	e3Req.PriorInvocationID = e3ID
	if err := fx.ad.Continue(t.Context(), e3Req); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("epoch 3 continue: %v", err)
	}
	if len(fx.records(t)) != 2 {
		t.Fatalf("expected 2 distinct records, got %v", fx.records(t))
	}
}

func TestReviewContinuationCompetingSupervisorsFailureAndCleanup(t *testing.T) {
	t.Run("loser releases its own slot when winner fails", r2TestLoserReleasesSlotOnWinnerFailure)
	t.Run("post-check error consumes record", r2TestPostCheckConsumesRecord)
	t.Run("build invocation failure after record write consumes one shot", r2TestBuildFailureConsumesOneShot)
	t.Run("pid callback runner sets and clears child pid", r2TestPIDCallbackRunner)
	t.Run("live slot lock with zero pids refuses busy", r2TestLiveSlotLockZeroPIDs)
	t.Run("context cancelled after guard leaves claim retryable", r2TestContextCancelRetryable)
	t.Run("capacity full from competing wake refuses cleanly", r2TestCapacityFullCompetingWake)
}

func r2TestLoserReleasesSlotOnWinnerFailure(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	release := make(chan struct{})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		<-release
		return ExecResult{Started: true, Err: errors.New("exit status 2")}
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
	if !errors.Is(loser, ErrSessionBusy) || winner == nil {
		t.Fatalf("loser=%v winner=%v", loser, winner)
	}
	if fx.runner.calls != 1 || len(fx.records(t)) != 1 {
		t.Fatalf("calls=%d records=%v", fx.runner.calls, fx.records(t))
	}
	// Late third caller sees ErrContinuationUsed after winner released.
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
		t.Fatalf("late caller got %v, want ErrContinuationUsed", err)
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

func r2TestPostCheckConsumesRecord(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	fx.runner.onRun = func(int, []string, string, []string) ExecResult {
		fx.fb.mu.Lock()
		fx.fb.statusErr = errors.New("bus unavailable")
		fx.fb.mu.Unlock()
		return contOK("sid-post-err")
	}
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrPostCheckFailed) {
		t.Fatalf("got %v, want ErrPostCheckFailed", err)
	}
	fx.fb.mu.Lock()
	fx.fb.statusErr = nil
	fx.fb.mu.Unlock()
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
		t.Fatalf("retry got %v, want ErrContinuationUsed", err)
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

func r2TestBuildFailureConsumesOneShot(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	prov := &r2FailingBuildProvider{Provider: fx.ad.provider, err: errors.New("build boom")}
	prov.fail.Store(true)
	fx.ad.provider = prov
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, prov.err) {
		t.Fatalf("got %v, want %v", err, prov.err)
	}
	if len(fx.records(t)) != 1 {
		t.Fatalf("expected one-shot record written before launch, got %v", fx.records(t))
	}
	prov.fail.Store(false)
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrContinuationUsed) {
		t.Fatalf("retry got %v, want ErrContinuationUsed", err)
	}
	fx.assertClaimKept(t)
	fx.assertNoReservations(t)
}

func r2TestPIDCallbackRunner(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	var seenChild int
	pr := &r2PIDRunner{}
	pr.onPID = func(pid int) {
		entries, err := fx.reg.List()
		if err != nil || len(entries) != 1 || entries[0].ChildPID != pid {
			t.Errorf("child pid not recorded: entries=%+v err=%v want=%d", entries, err, pid)
		}
		seenChild = pid
	}
	pr.onRun = func(int, []string, string, []string) ExecResult {
		fx.mutate(func(s *bus.Snapshot) { s.Handoffs[0].Status = model.HandoffDelivered })
		return contOK("sid-pid")
	}
	fx.ad.runner = pr
	if err := fx.ad.Continue(t.Context(), fx.req); err != nil {
		t.Fatalf("Continue: %v", err)
	}
	if seenChild != os.Getpid() {
		t.Fatalf("seenChild = %d, want %d", seenChild, os.Getpid())
	}
	fx.assertNoReservations(t)
}

func r2TestLiveSlotLockZeroPIDs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tryLockFile always reports true on Windows (GR-56)")
	}
	fx := newContFixture(t, contSetup{})
	const slotID = "live-orphan-slot"
	if err := fx.reg.ReserveSlot("claude", 2, slotID, "other"); err != nil {
		t.Fatal(err)
	}
	guard, err := fx.reg.AcquireSlotLock(slotID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = guard.Close()
		_ = fx.reg.ReleaseSlot(slotID)
	}()
	contPriorEntry(t, fx, func(e *Entry) {
		e.InvocationID = ""
		e.ActivePID = 0
		e.ChildPID = 0
		e.SlotID = slotID
	})
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("got %v, want ErrSessionBusy", err)
	}
	fx.assertUntouched(t)
}

func r2TestContextCancelRetryable(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	req := fx.req
	req.Validate = func(context.Context, model.Handoff, string) error {
		calls++
		if calls == 2 {
			cancel()
		}
		return nil
	}
	if err := fx.ad.Continue(ctx, req); !errors.Is(err, ErrContinuationRefused) {
		t.Fatalf("got %v, want ErrContinuationRefused", err)
	}
	fx.assertUntouched(t)
	fx.assertNoReservations(t)
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrIncompleteTurn) || fx.runner.calls != 1 {
		t.Fatalf("retry: err=%v calls=%d", err, fx.runner.calls)
	}
}

func r2TestCapacityFullCompetingWake(t *testing.T) {
	fx := newContFixture(t, contSetup{})
	fx.fb.cfg.Families["claude"] = model.FamilyConfig{MaxWIP: 1}
	if err := fx.reg.ReserveSlot("claude", 1, "other-wake", "ready:H-B"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fx.reg.ReleaseSlot("other-wake") }()
	if err := fx.ad.Continue(t.Context(), fx.req); !errors.Is(err, ErrCapacityFull) {
		t.Fatalf("got %v, want ErrCapacityFull", err)
	}
	fx.assertUntouched(t)
}

func r2ReadSingleRecord(t *testing.T, repo string) continuationRecord {
	t.Helper()
	dir := filepath.Join(repo, ".kvasir", "continuations")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("continuations entries=%v err=%v", entries, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var rec continuationRecord
	if err := json.Unmarshal(raw, &rec, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	return rec
}

func r2AssertNoFlags(t *testing.T, args []string, forbidden ...string) {
	t.Helper()
	for _, flag := range forbidden {
		if flag != "" && slices.Contains(args, flag) {
			t.Fatalf("fresh continuation must not contain %q: %v", flag, args)
		}
	}
}

func r2AssertRecordHygiene(t *testing.T, fx *contFixture, forbidden ...string) {
	t.Helper()
	dir := filepath.Join(fx.ad.primaryRepo, ".kvasir", "continuations")
	names := fx.records(t)
	if len(names) != 1 || len(names[0]) != 64+len(".json") {
		t.Fatalf("unexpected record filename(s): %v", names)
	}
	recPath := filepath.Join(dir, names[0])
	raw, err := os.ReadFile(recPath)
	if err != nil {
		t.Fatal(err)
	}
	tempName := filepath.Base(filepath.Dir(fx.ad.primaryRepo))
	assertNoForbiddenSubstrings(t, "continuation record", raw, append(forbidden, tempName, "Role:", "Continuation:"))
	if runtime.GOOS == "windows" {
		return
	}
	dInfo, err := os.Stat(dir)
	if err != nil || dInfo.Mode().Perm() != 0o700 {
		t.Fatalf("continuations dir perm = %v err=%v, want 0700", dInfo.Mode().Perm(), err)
	}
	fInfo, err := os.Stat(recPath)
	if err != nil || fInfo.Mode().Perm() != 0o600 {
		t.Fatalf("continuation record perm = %v err=%v, want 0600", fInfo.Mode().Perm(), err)
	}
}
