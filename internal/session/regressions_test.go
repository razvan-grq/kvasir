package session

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/platform"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func TestSessionKeyDoesNotCollapsePunctuation(t *testing.T) {
	k1 := Key("/repo", "claude", "STM-1", RoleVerify, "H-1")
	k2 := Key("/repo", "claude", "STM-1", RoleVerify, "H_1")
	if k1 == k2 {
		t.Fatalf("GR-52: H-1 and H_1 collapsed to identical key %q", k1)
	}
}

func TestInvocationTokenAndLiveChildBlockTakeover(t *testing.T) {
	reg, err := OpenRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	live := map[int]bool{100: true, 200: true}
	reg.aliveFn = func(pid int) bool { return live[pid] }
	reg.pidFn = func() int { return 100 }

	e1, err := reg.Acquire(Entry{LogicalName: "s1", Family: "claude", Provider: "claude", Role: RoleOwner, Stm: "STM-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetChildPID(e1.Key, e1.InvocationID, 200); err != nil {
		t.Fatal(err)
	}
	// Adapter exits (100 dead), but child (200) survives -> Clear & Acquire MUST refuse!
	live[100] = false
	if err := reg.Clear(e1.Key); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("GR-50: Clear must refuse surviving ChildPID, got %v", err)
	}
	if _, err := reg.Acquire(Entry{LogicalName: "s1", Family: "claude", Provider: "claude", Role: RoleOwner, Stm: "STM-1"}); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("GR-50: Acquire must refuse surviving ChildPID, got %v", err)
	}
	// Child exits -> successor acquires; stale token Release MUST fail.
	live[200] = false
	e2, err := reg.Acquire(Entry{LogicalName: "s1", Family: "claude", Provider: "claude", Role: RoleOwner, Stm: "STM-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Release(e1.Key, e1.InvocationID, "stale-sid"); !errors.Is(err, ErrStaleInvocation) {
		t.Fatalf("GR-50: stale Release must fail with ErrStaleInvocation, got %v", err)
	}
	if err := reg.Release(e2.Key, e2.InvocationID, "fresh-sid"); err != nil {
		t.Fatalf("successor Release failed: %v", err)
	}
}

func TestCrossProcessCapacitySharedAcrossAdapters(t *testing.T) {
	fb := &fakeBus{
		cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {MaxWIP: 1}}},
		snap:     bus.Snapshot{Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}}},
		claimRet: model.Handoff{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Round: 1, ClaimEpoch: 1},
	}
	fr := &fakeRunner{}
	ad1, cs, reg := setupAdapter(t, fb, fr, "gemini")
	prov, _ := BuiltinProvider("gemini", "")
	ad2 := NewWorkerAdapter(ad1.primaryRepo, fb, reg, cs, prov, fr)
	ad2.lookPath = func(string) (string, error) { return "/bin/true", nil }

	if err := reg.ReserveSlot("gemini", 1, "held-by-other-proc", "worker"); err != nil {
		t.Fatal(err)
	}
	err := ad2.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A", Kind: model.KindImplement, Round: 1})
	if !errors.Is(err, ErrCapacityFull) {
		t.Fatalf("GR-51: expected ErrCapacityFull across processes, got %v", err)
	}
	if fb.claims != 0 {
		t.Fatalf("GR-51: must not consume Claim when shared slot is full (claims=%d)", fb.claims)
	}
}

func TestOrdinaryFailureDoesNotDiscardSessionOrReplay(t *testing.T) {
	fb := &fakeBus{
		cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 1}}},
		snap:     bus.Snapshot{Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}}},
		claimRet: model.Handoff{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Round: 2, ClaimEpoch: 4},
	}
	fr := &fakeRunner{results: []ExecResult{{Started: true, Err: errors.New("exit status 1")}}}
	ad, cs, reg := setupAdapter(t, fb, fr, "claude")
	_, _ = cs.PublishBrief(brief.Brief{Stm: "STM-1", HandoffID: "H-A", Round: 2, ObjectiveRevision: 1, Kind: model.KindImplement, Assignment: "rework"})

	key := Key(ad.primaryRepo, "claude", "STM-1", RoleImplement, "H-A")
	e, _ := reg.Acquire(Entry{Key: key, LogicalName: LogicalName("claude", filepath.Base(ad.primaryRepo), "STM-1", RoleImplement, "H-A"), Family: "claude", Provider: "claude", Role: RoleImplement, Stm: "STM-1"})
	_ = reg.Release(key, e.InvocationID, "round1-session")

	_ = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"})
	entries, _ := reg.List()
	if len(fr.calls) != 1 || entries[0].ProviderSessionID != "round1-session" {
		t.Fatalf("GR-49: ordinary failure replayed (%d calls) or dropped session (%q)", len(fr.calls), entries[0].ProviderSessionID)
	}
	if len(fb.releases) != 0 {
		t.Fatalf("GR-59: must not release claim after worker already started, releases=%v", fb.releases)
	}
}

func TestPreflightPreventsClaimAndReleasesUnstartableSwitch(t *testing.T) {
	fb := &fakeBus{
		cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {MaxWIP: 1}}},
		snap:     bus.Snapshot{Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}}},
		claimRet: model.Handoff{ID: "H-MISSING", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Round: 2, ClaimEpoch: 5},
	}
	fr := &fakeRunner{}
	ad, _, _ := setupAdapter(t, fb, fr, "gemini")

	// Hinted handoff with missing brief is rejected BEFORE Claim (0 claims, 0 releases!).
	err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-MISSING", Kind: model.KindImplement, Round: 2})
	if !errors.Is(err, ErrContextMissing) || fb.claims != 0 || len(fb.releases) != 0 {
		t.Fatalf("GR-59: preflight should block before claim (err=%v claims=%d releases=%v)", err, fb.claims, fb.releases)
	}

	// KV-12 switch: hint H-A passes preflight, Claim returns H-MISSING (no brief) -> MUST release H-MISSING!
	err = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A", Kind: model.KindImplement, Round: 1})
	if !errors.Is(err, ErrContextMissing) || !slices.Contains(fb.releases, "H-MISSING") {
		t.Fatalf("GR-59: unstartable returned claim must be released (err=%v releases=%v)", err, fb.releases)
	}
}

func TestWorkerEnvIncludesPrimaryRepoAndContext(t *testing.T) {
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {MaxWIP: 1}}},
		snap: bus.Snapshot{
			Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffDelivered}},
		},
		claimRet: model.Handoff{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Round: 1, ClaimEpoch: 1},
	}
	fr := &fakeRunner{}
	ad, _, _ := setupAdapter(t, fb, fr, "gemini")
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1"}); err != nil {
		t.Fatal(err)
	}
	wantEnv := EnvRepo + "=" + ad.primaryRepo
	if !slices.Contains(fr.calls[0].env, wantEnv) {
		t.Fatalf("GR-45: missing %q in %v", wantEnv, fr.calls[0].env)
	}
	if !slices.ContainsFunc(fr.calls[0].env, func(s string) bool { return strings.HasPrefix(s, brief.EnvContextDir+"=") }) {
		t.Fatalf("missing %s in %v", brief.EnvContextDir, fr.calls[0].env)
	}
}

func TestRegistryFirstLockCreationRaceAndPropagatesError(t *testing.T) {
	failures := 0
	for range 100 {
		repo := t.TempDir()
		errs := make(chan error, 16)
		var wg sync.WaitGroup
		for i := range 16 {
			wg.Go(func() {
				reg, err := OpenRegistry(repo)
				if err != nil {
					errs <- err
					return
				}
				defer func() { _ = reg.Close() }()
				if err := reg.ReserveSlot("claude", 64, "inv-"+string(rune('a'+i)), "probe"); err != nil {
					errs <- err
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			failures++
			if failures == 1 {
				t.Logf("first failure: %v", err)
			}
		}
	}
	if failures > 0 {
		t.Fatalf("GR-65: %d of 1600 concurrent first-use ReserveSlot calls failed", failures)
	}

	// Unrelated non-ENOENT error (lock path is a directory) must propagate immediately.
	badRepo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badRepo, ".kvasir", "sessions", sessionLockName), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRegistry(badRepo); err == nil {
		t.Fatal("GR-65: expected non-ENOENT lock open error to propagate")
	}
}

func TestSessionLostIgnoresAgentOutputAndRebuildsOnProviderStderr(t *testing.T) {
	assertSessionLossNegativeCases(t)

	claimed := model.FamilyID("claude")
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 1}}},
		snap: bus.Snapshot{
			Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 2, ClaimEpoch: 4, Status: model.HandoffClaimed, ClaimedBy: &claimed}},
		},
		claimRet: model.Handoff{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Round: 2, ClaimEpoch: 4},
	}
	incidentalCases := []ExecResult{
		{Started: true, Stdout: []byte(`{"type":"result","is_error":true,"result":"Tests fail: TestAcquire got 'session not found'"}`), Err: errors.New("exit status 1")},
		{Started: true, Stderr: []byte("fixture-parser: handled 'session not found' from example.json\n"), Err: errors.New("exit status 1")},
		{Started: true, Err: errors.New("fixture-parser: handled 'session not found' from example.json")},
		{Started: true, Err: errors.New("session expired")},
	}
	ad, cs, reg := setupAdapter(t, fb, &fakeRunner{}, "claude")
	_, _ = cs.PublishBrief(brief.Brief{Stm: "STM-1", HandoffID: "H-A", Round: 2, ObjectiveRevision: 1, Kind: model.KindImplement, Assignment: "rework"})
	key := Key(ad.primaryRepo, "claude", "STM-1", RoleImplement, "H-A")
	e, _ := reg.Acquire(Entry{Key: key, LogicalName: LogicalName("claude", filepath.Base(ad.primaryRepo), "STM-1", RoleImplement, "H-A"), Family: "claude", Provider: "claude", Role: RoleImplement, Stm: "STM-1"})
	_ = reg.Release(key, e.InvocationID, "round1-session")

	for i, res := range incidentalCases {
		fr := &fakeRunner{results: []ExecResult{res}}
		ad.runner = fr
		_ = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"})
		entries, _ := reg.List()
		if len(fr.calls) != 1 || entries[0].ProviderSessionID != "round1-session" {
			t.Fatalf("GR-66 case %d: incidental output triggered rebuild (calls=%d sid=%q)", i, len(fr.calls), entries[0].ProviderSessionID)
		}
	}

	// Positive: unambiguous anchored provider stderr matching expected session ID rebuilds once while authorized.
	// Because fakeBus keeps H-A claimed, the post-turn check reports ErrIncompleteTurn after the rebuilt exit 0.
	frPos := &fakeRunner{results: []ExecResult{
		{Started: true, Stderr: []byte("Error: No conversation found with session ID: round1-session\n"), Err: errors.New("exit status 1")},
		{Started: true, Stdout: []byte(`{"session_id":"rebuilt-session"}`)},
	}}
	ad.runner = frPos
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"}); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("GR-66/GR-78: expected explicit provider loss to rebuild once and flag incomplete claim, got %v", err)
	}
	if len(frPos.calls) != 2 {
		t.Fatalf("GR-66: expected 2 calls (resume + 1 rebuild), got %d", len(frPos.calls))
	}

	// Obsolete decision (handoff no longer claimed by claude): zero rebuilds even on genuine provider loss.
	fb.snap.Handoffs[0].Status = model.HandoffSettled
	frObs := &fakeRunner{results: []ExecResult{
		{Started: true, Stderr: []byte("Error: No conversation found with session ID: rebuilt-session\n"), Err: errors.New("exit status 1")},
	}}
	ad.runner = frObs
	_ = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"})
	if len(frObs.calls) != 1 {
		t.Fatalf("GR-66: obsolete handoff must not rebuild (calls=%d)", len(frObs.calls))
	}
}

func assertSessionLossNegativeCases(t *testing.T) {
	t.Helper()
	claudeProv, _ := BuiltinProvider("claude", "")
	codexProv, _ := BuiltinProvider("codex", "")
	neg := []ExecResult{
		{Err: errors.New("exit status 1"), Stdout: []byte("FAIL TestRejectedInput: expected invalid session key")},
		{Err: errors.New("exit status 1"), Stderr: []byte("FAIL TestFoo: session not found")},
		{Err: errors.New("exit status 1"), Stderr: []byte("fixture-parser: handled 'session not found' from example.json")},
		{Err: errors.New("exit status 1"), Stderr: []byte("Error: session not found")},
		{Err: errors.New("exit status 1"), Stderr: []byte("Error: No conversation found")},
		{Err: errors.New("exit status 1"), Stderr: []byte("Error: No conversation found with session ID: config.json")},
		{Err: errors.New("session expired")},
		{Err: nil, Stderr: []byte("Error: No conversation found with session ID: round1-session")},
	}
	for i, res := range neg {
		if claudeProv.IsSessionLost(res) {
			t.Fatalf("GR-66 negative %d falsely matched claude session loss: %+v", i, res)
		}
	}
	matcher := claudeProv.(LossMatcher)
	if matcher.IsSessionLostFor("round1-session", ExecResult{Err: errors.New("exit status 1"), Stderr: []byte("Error: No conversation found with session ID: other-session\n")}) {
		t.Fatal("GR-66: mismatched session ID falsely matched")
	}
	if codexProv.IsSessionLost(ExecResult{Err: errors.New("exit status 1"), Stderr: []byte("Error: No conversation found with session ID: round1-session\n")}) {
		t.Fatal("GR-66: wrong provider format falsely matched codex")
	}
}

func TestOwnerDecisionRevalidatedBeforeLaunchAndRebuild(t *testing.T) {
	// Case 1: stimulus settled between failed resume and rebuild -> no replay.
	fb := &fakeBus{
		cfg:  model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 1}}},
		snap: bus.Snapshot{Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusSettled}}},
	}
	fr := &fakeRunner{results: []ExecResult{{Started: true, Stderr: []byte("Error: No conversation found with session ID: old-owner-sid\n"), Err: errors.New("exit status 1")}}}
	ad, _, reg := setupAdapter(t, fb, fr, "claude")
	e, err := reg.Acquire(Entry{LogicalName: "s", Family: "claude", Role: RoleOwner, Stm: "STM-1"})
	if err != nil {
		t.Fatal(err)
	}
	e.ProviderSessionID = "old-owner-sid"
	_ = ad.invoke(t.Context(), &attemptRun{entry: e, dir: ad.primaryRepo, ev: watch.WakeEvent{Stm: "STM-1", Family: "claude"}}, "old decision")
	if len(fr.calls) != 1 {
		t.Fatalf("GR-69: settled stimulus replayed owner turn (%d calls)", len(fr.calls))
	}

	// Case 2: active stimulus, stale delivered hint (handoff already settled) -> zero calls before launch.
	fb.snap = bus.Snapshot{
		Bus:      model.Bus{Mode: model.ModeCruise},
		Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
		Handoffs: []model.Handoff{{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffSettled, Round: 1, ClaimEpoch: 1}},
	}
	fr.calls = nil
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeDelivered, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}); err != nil {
		t.Fatalf("GR-69: stale owner hint should discard cleanly, got %v", err)
	}
	if len(fr.calls) != 0 {
		t.Fatalf("GR-69: stale delivered hint still launched owner (%d calls)", len(fr.calls))
	}

	// Case 3: valid delivered decision with a saved owner session recovers via one rebuild.
	seedOwnerSessionID(t, reg, "claude", "old-owner-sid")
	fb.snap.Handoffs[0].Status = model.HandoffDelivered
	frValid := &fakeRunner{results: []ExecResult{
		{Started: true, Stderr: []byte("Error: No conversation found with session ID: old-owner-sid\n"), Err: errors.New("exit status 1")},
		{Started: true, Stdout: []byte(`{"session_id":"owner-rebuilt"}`)},
	}}
	ad.runner = frValid
	// A different delivery at rebuild must bind the second attempt.
	rebuilt := fb.snap
	rebuilt.Handoffs = slices.Clone(fb.snap.Handoffs)
	commit := model.CommitHash("c2")
	rebuilt.Handoffs[0].DeliveredCommit = &commit
	ad.bus = &seqBus{fakeBus: fakeBus{cfg: fb.cfg}, snaps: []bus.Snapshot{fb.snap, fb.snap, rebuilt, rebuilt}}
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeDelivered, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}); !errors.Is(err, ErrIncompleteOwnerDecision) {
		t.Fatalf("GR-69: rebuilt session should report the unchanged delivered decision, got %v", err)
	}
	if len(frValid.calls) != 2 {
		t.Fatalf("GR-69: expected 2 calls (resume + valid rebuild), got %d", len(frValid.calls))
	}
}

func mustOpenRegistryAndCtx(t *testing.T, repo string) (*Registry, *brief.Store) {
	t.Helper()
	reg, err := OpenRegistry(repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	cs, err := brief.Open(repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return reg, cs
}

func TestRepoAliasExclusivityAndIndependentForks(t *testing.T) {
	realRepo := t.TempDir()
	aliasRepo := filepath.Join(t.TempDir(), "alias-repo")
	if err := os.Symlink(realRepo, aliasRepo); err != nil {
		t.Fatal(err)
	}
	forkRepo := filepath.Join(t.TempDir(), filepath.Base(realRepo))
	if err := os.MkdirAll(forkRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if Key(realRepo, "claude", "STM-1", RoleOwner, "") != Key(aliasRepo, "claude", "STM-1", RoleOwner, "") {
		t.Fatal("GR-70: real path and symlink alias produced different keys")
	}
	if Key(realRepo, "claude", "STM-1", RoleOwner, "") == Key(forkRepo, "claude", "STM-1", RoleOwner, "") {
		t.Fatal("GR-70: independent fork collapsed onto primary repo key")
	}

	regReal, cs := mustOpenRegistryAndCtx(t, realRepo)
	regAlias, _ := mustOpenRegistryAndCtx(t, aliasRepo)
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 2}}},
		snap: bus.Snapshot{
			Bus:      model.Bus{Mode: model.ModeCruise},
			Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1, ClaimEpoch: 1}},
		},
	}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	br := &blockingRunner{entered: entered, release: release}
	prov, _ := BuiltinProvider("claude", "")
	adReal := NewWorkerAdapter(realRepo, fb, regReal, cs, prov, br)
	adAlias := NewWorkerAdapter(aliasRepo, fb, regAlias, cs, prov, br)
	adReal.lookPath = func(string) (string, error) { return "/bin/true", nil }
	adAlias.lookPath = func(string) (string, error) { return "/bin/true", nil }

	ev := watch.WakeEvent{Type: watch.WakeDelivered, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}
	errs := make(chan error, 2)
	go func() { errs <- adReal.HandleWake(t.Context(), ev) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("GR-70: first owner wake never entered runner")
	}
	go func() { errs <- adAlias.HandleWake(t.Context(), ev) }()
	errAlias := <-errs
	close(release)
	errReal := <-errs
	if !errors.Is(errAlias, ErrSessionBusy) {
		t.Fatalf("GR-70: alias owner invocation must fail with ErrSessionBusy, got alias=%v real=%v", errAlias, errReal)
	}
}

type blockingRunner struct {
	entered chan struct{}
	release chan struct{}
}

func (b *blockingRunner) Run(context.Context, Process) ExecResult {
	b.entered <- struct{}{}
	<-b.release
	return ExecResult{Started: true}
}

type runnerFunc func(context.Context, Process) ExecResult

func (f runnerFunc) Run(ctx context.Context, p Process) ExecResult { return f(ctx, p) }

func TestSurvivingChildKeepsCapacity(t *testing.T) {
	reg, err := OpenRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reg.Close() }()
	pid := 10
	childAlive := true
	reg.pidFn = func() int { return pid }
	reg.aliveFn = func(p int) bool { return p == pid || (p == 20 && childAlive) }

	if err := reg.ReserveSlot("claude", 1, "one", "owner:STM-1"); err != nil {
		t.Fatal(err)
	}
	e, err := reg.Acquire(Entry{LogicalName: "s", Family: "claude", Role: RoleOwner, Stm: "STM-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetChildPID(e.Key, e.InvocationID, 20); err != nil {
		t.Fatal(err)
	}
	// Wrapper PID 10 dies while child PID 20 survives -> slot remains held.
	pid = 30
	if err := reg.ReserveSlot("claude", 1, "two", "owner:STM-2"); !errors.Is(err, ErrCapacityFull) {
		t.Fatalf("GR-71: expected ErrCapacityFull while child 20 lives, got %v", err)
	}
	// Child exits -> next reservation succeeds without manual registry edits.
	childAlive = false
	if err := reg.ReserveSlot("claude", 1, "two", "owner:STM-2"); err != nil {
		t.Fatalf("GR-71: expected slot recovery after child exit, got %v", err)
	}
}

func TestSetChildPIDFailureKillsChild(t *testing.T) {
	canceled := false
	ad, _, _ := setupAdapter(t, &fakeBus{}, &fakeRunner{}, "claude")
	ad.runner = runnerFunc(func(ctx context.Context, p Process) ExecResult {
		p.OnStart(4242)
		canceled = ctx.Err() != nil
		return ExecResult{Started: true, Err: ctx.Err()}
	})
	staleEntry := Entry{Key: "missing", InvocationID: "00000000-0000-4000-8000-00000000dead", LogicalName: "s"}
	err := ad.invoke(t.Context(), &attemptRun{entry: staleEntry, dir: ad.primaryRepo}, "p")
	if !canceled || err == nil {
		t.Fatalf("GR-71: expected child cancel and error on SetChildPID failure (canceled=%v err=%v)", canceled, err)
	}
}

func mustOpenReg(t *testing.T, repo string) *Registry {
	t.Helper()
	r, err := OpenRegistry(repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func TestInterruptedPIDPublicationReconcilesCapacity(t *testing.T) {
	repo := t.TempDir()
	r := mustOpenReg(t, repo)
	r.pidFn = func() int { return 10 }
	if err := r.ReserveSlot("claude", 1, "slot1", "owner:STM-1"); err != nil {
		t.Fatal(err)
	}
	e, err := r.Acquire(Entry{LogicalName: "owner", Family: "claude", Role: RoleOwner, Stm: "STM-1", SlotID: "slot1"})
	if err != nil {
		t.Fatal(err)
	}
	capPath := filepath.Join(repo, ".kvasir", "sessions", capacityFileName)
	before, err := os.ReadFile(capPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SetChildPID(e.Key, e.InvocationID, 20); err != nil {
		t.Fatal(err)
	}
	// Simulate wrapper crash between registry.json write and capacity.json write.
	if err := os.WriteFile(capPath, before, 0o600); err != nil {
		t.Fatal(err)
	}
	next := mustOpenReg(t, repo)
	next.pidFn = func() int { return 30 }
	alive := true
	next.aliveFn = func(p int) bool { return p == 30 || (p == 20 && alive) }
	if err := next.ReserveSlot("claude", 1, "slot2", "owner:STM-2"); !errors.Is(err, ErrCapacityFull) {
		t.Fatalf("GR-71: interrupted PID publication admitted competing task: %v", err)
	}
	alive = false
	if err := next.ReserveSlot("claude", 1, "slot2", "owner:STM-2"); err != nil {
		t.Fatalf("GR-71: expected automatic recovery after child exit: %v", err)
	}
}

func TestStartupGuardProtectsCapacityBeforeChildPIDPersisted(t *testing.T) {
	repo := t.TempDir()
	reg := mustOpenReg(t, repo)
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	reg.pidFn = func() int { return dead.Process.Pid }
	if err := reg.ReserveSlot("claude", 1, "slot-startup", "owner:STM-1"); err != nil {
		t.Fatal(err)
	}
	guard, err := reg.AcquireSlotLock("slot-startup")
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command("sleep", "5")
	child.ExtraFiles = []*os.File{guard.File()}
	if err := child.Start(); err != nil {
		_ = guard.Close()
		t.Fatal(err)
	}
	// Parent closes its guard fd WITHOUT calling SetChildPID — simulates wrapper SIGKILL before durable PID save.
	_ = guard.Close()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})

	next := mustOpenReg(t, repo)
	if err := next.ReserveSlot("claude", 1, "slot-2", "owner:STM-2"); !errors.Is(err, ErrCapacityFull) {
		t.Fatalf("GR-71: child running before ChildPID persisted did not hold slot: %v", err)
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	if err := next.ReserveSlot("claude", 1, "slot-2", "owner:STM-2"); err != nil {
		t.Fatalf("GR-71: slot did not recover after startup child exited: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".kvasir", "sessions", "slot-slot-startup.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GR-71: expected reaped startup lock file removed, got %v", err)
	}
}

func TestStrictModeOwnerExecutionAndIncidentSuppression(t *testing.T) {
	ev := watch.WakeEvent{Type: watch.WakeDelivered, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 1}}},
		snap: bus.Snapshot{
			Bus:      model.Bus{Mode: model.ModeStrict},
			Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1, ClaimEpoch: 1}},
		},
	}
	fr := &fakeRunner{results: []ExecResult{{Started: true, Stdout: []byte(`{"session_id":"strict-sid"}`)}}}
	ad, _, _ := setupAdapter(t, fb, fr, "claude")
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteOwnerDecision) || len(fr.calls) != 1 {
		t.Fatalf("GR-74: strict mode initial owner wake failed (err=%v calls=%d)", err, len(fr.calls))
	}

	frRebuild := &fakeRunner{results: []ExecResult{
		{Started: true, Stderr: []byte("Error: No conversation found with session ID: strict-sid\n"), Err: errors.New("exit status 1")},
		{Started: true, Stdout: []byte(`{"session_id":"strict-rebuilt"}`)},
	}}
	ad.runner = frRebuild
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteOwnerDecision) || len(frRebuild.calls) != 2 {
		t.Fatalf("GR-74: strict mode authorized rebuild failed (err=%v calls=%d)", err, len(frRebuild.calls))
	}

	fb.snap.Bus.Mode = model.ModeIncident
	frInc := &fakeRunner{}
	ad.runner = frInc
	if err := ad.HandleWake(t.Context(), ev); err != nil || len(frInc.calls) != 0 {
		t.Fatalf("GR-74: incident mode must suppress owner wake (err=%v calls=%d)", err, len(frInc.calls))
	}
	assertStrictStaleAndResolved(t, ad, fb, ev)
}

func assertStrictStaleAndResolved(t *testing.T, ad *WorkerAdapter, fb *fakeBus, ev watch.WakeEvent) {
	t.Helper()
	fb.snap.Bus.Mode = model.ModeStrict
	fb.snap.Handoffs[0].Status = model.HandoffSettled
	frStale := &fakeRunner{}
	ad.runner = frStale
	if err := ad.HandleWake(t.Context(), ev); err != nil || len(frStale.calls) != 0 {
		t.Fatalf("GR-74: strict mode stale handoff must launch 0 times (err=%v calls=%d)", err, len(frStale.calls))
	}
	reg := mustOpenReg(t, ad.primaryRepo)
	e, err := reg.Acquire(Entry{LogicalName: "s", Family: "claude", Role: RoleOwner, Stm: "STM-1"})
	if err != nil {
		t.Fatal(err)
	}
	e.ProviderSessionID = "strict-rebuilt"
	frObs := &fakeRunner{results: []ExecResult{
		{Started: true, Stderr: []byte("Error: No conversation found with session ID: strict-rebuilt\n"), Err: errors.New("exit status 1")},
	}}
	ad.runner = frObs
	_ = ad.invoke(t.Context(), &attemptRun{entry: e, dir: ad.primaryRepo, ev: ev}, "old")
	if len(frObs.calls) != 1 {
		t.Fatalf("GR-74: strict mode resolved-before-replay must not rebuild (calls=%d)", len(frObs.calls))
	}
}

func TestGeminiPrintFlagBoundToPrompt(t *testing.T) {
	prov, err := BuiltinProvider("gemini", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"", "00000000-0000-4000-8000-0000000000aa"} {
		_, args, _, err := prov.BuildInvocation(InvocationRequest{
			ProviderSessionID: sid,
			WorktreeDir:       "/tmp/wt",
			Prompt:            "-leading-dash reply ok",
		})
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(args, "--print") {
			t.Fatalf("GR-75: bare --print flag must not be emitted (takes next flag as prompt): %v", args)
		}
		if !slices.Contains(args, "--print=-leading-dash reply ok") {
			t.Fatalf("GR-75: prompt must be bound to --print=: %v", args)
		}
	}
}

func TestCapturedProviderSessionLossPatterns(t *testing.T) {
	const id = "00000000-0000-4000-8000-0000000000aa"
	const (
		codexLine  = "Error: thread/resume: thread/resume failed: no rollout found for thread id " + id + " (code -32600)\n"
		geminiLine = "error: conversation \"" + id + "\" not found\n"
		claudeLine = "No conversation found with session ID: " + id + "\n"
	)
	cases := []struct {
		fam  string
		line string
		want bool
	}{
		{"codex", codexLine, true},
		{"gemini", geminiLine, true},
		{"claude", claudeLine, true},
		{"codex", "Reading additional input from stdin. Close stdin to start the turn.\nWARN plugin sync failed\n" + codexLine, true},
		{"codex", "no rollout found for thread id \"" + id + "\" (code 123)", true},
		{"codex", "no rollout found for thread id" + id, false},
		{"codex", "no rollout found for thread id " + id + " (code NaN)", false},
		{"gemini", "conversation " + id + " not found", true},
		{"gemini", "conversation " + id + "\" not found", false},
		{"claude", "wrapper: " + claudeLine, false},
		{"codex", claudeLine, false},
		{"claude", codexLine, false},
		{"gemini", codexLine, false},
		{"gemini", "error: conversation \"" + id + " not found\n", false},
		{"gemini", "wrapper: " + geminiLine, false},
		{"codex", "Error: thread/resume: thread/resume failed: no rollout found for thread id " + id + " (code -32600) extra\n", false},
		{"gemini", `{"conversation_id":"` + id + `","status":"ERROR","error":"conversation \"` + id + `\" not found"}` + "\n", false},
	}
	for i, tc := range cases {
		p, err := BuiltinProvider(tc.fam, "")
		if err != nil {
			t.Fatal(err)
		}
		m := p.(LossMatcher)
		failure := errors.New("exit status 1")
		res := ExecResult{Err: failure, Stderr: []byte(tc.line)}
		if got := m.IsSessionLostFor(id, res); got != tc.want {
			t.Errorf("case %d (%s): got %v want %v for %q", i, tc.fam, got, tc.want, tc.line)
		}
		if !tc.want {
			continue
		}
		if m.IsSessionLostFor("another-session", res) || m.IsSessionLostFor(strings.ToUpper(id), res) {
			t.Errorf("case %d (%s): wrong session ID matched", i, tc.fam)
		}
		if m.IsSessionLostFor(id, ExecResult{Err: failure, Stdout: res.Stderr}) || m.IsSessionLostFor(id, ExecResult{Stderr: res.Stderr}) {
			t.Errorf("case %d (%s): stdout or successful exit triggered recovery", i, tc.fam)
		}
	}
}

func TestEachProviderRebuildsOnceOnCapturedLossLine(t *testing.T) {
	const id = "00000000-0000-4000-8000-0000000000aa"
	cases := []struct {
		fam    model.FamilyID
		stderr string
	}{
		{"codex", "Error: thread/resume: thread/resume failed: no rollout found for thread id " + id + " (code -32600)\n"},
		{"gemini", "error: conversation \"" + id + "\" not found\n"},
		{"claude", "No conversation found with session ID: " + id + "\n"},
	}
	for _, tc := range cases {
		t.Run(string(tc.fam), func(t *testing.T) {
			fb := &fakeBus{
				cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{tc.fam: {MaxWIP: 1}}},
				snap: bus.Snapshot{
					Bus:      model.Bus{Mode: model.ModeStrict},
					Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: tc.fam, Status: model.StimulusActive}},
					Handoffs: []model.Handoff{{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1, ClaimEpoch: 1}},
				},
			}
			fr := &fakeRunner{results: []ExecResult{
				{Started: true, Stderr: []byte(tc.stderr), Err: errors.New("exit status 1")},
				{Started: true, Stdout: []byte(`{"session_id":"rebuilt-1","conversation_id":"rebuilt-1","thread_id":"rebuilt-1"}`)},
			}}
			ad, _, reg := setupAdapter(t, fb, fr, string(tc.fam))
			seedOwnerSessionID(t, reg, tc.fam, id)
			ev := watch.WakeEvent{Type: watch.WakeDelivered, Family: tc.fam, Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}
			if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteOwnerDecision) || len(fr.calls) != 2 {
				t.Fatalf("GR-76 (%s): expected 1 authorized rebuild (2 calls), got err=%v calls=%d", tc.fam, err, len(fr.calls))
			}
			if !slices.Contains(fr.calls[0].args, id) || slices.Contains(fr.calls[1].args, id) {
				t.Fatalf("expected a resume with %s followed by a fresh invocation", id)
			}
			entries, err := reg.List()
			if err != nil || len(entries) != 1 || entries[0].ProviderSessionID != "rebuilt-1" {
				t.Fatalf("expected a stored replacement session, got %+v, err=%v", entries, err)
			}
		})
	}
}

func seedOwnerSessionID(t *testing.T, reg *Registry, fam model.FamilyID, sid string) {
	t.Helper()
	e, err := reg.Acquire(Entry{LogicalName: "owner", Family: fam, Role: RoleOwner, Stm: "STM-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Release(e.Key, e.InvocationID, sid); err != nil {
		t.Fatal(err)
	}
}

func TestFailedResumePreservesStoredIDOnConflictingStdout(t *testing.T) {
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 1}}},
		snap: bus.Snapshot{
			Bus:      model.Bus{Mode: model.ModeStrict},
			Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1, ClaimEpoch: 1}},
		},
	}
	failure := errors.New("exit status 1")
	fr := &fakeRunner{results: []ExecResult{
		{
			Started: true,
			Err:     failure,
			Stderr:  []byte("fixture-parser: handled 'session not found' from example.json\n"),
			Stdout:  []byte(`{"type":"result","is_error":true,"session_id":"different","result":"session not found"}`),
		},
		{Started: true, Err: failure},
	}}
	ad, _, reg := setupAdapter(t, fb, fr, "claude")
	seedOwnerSessionID(t, reg, "claude", "saved-id")
	ev := watch.WakeEvent{Type: watch.WakeDelivered, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, failure) || len(fr.calls) != 1 {
		t.Fatalf("GR-66: first wake err=%v calls=%d", err, len(fr.calls))
	}
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, failure) || len(fr.calls) != 2 {
		t.Fatalf("GR-66: second wake err=%v calls=%d", err, len(fr.calls))
	}
	assertResumeArg(t, fr.calls[1].args, "saved-id")
	entries, err := reg.List()
	if err != nil || len(entries) != 1 || entries[0].ProviderSessionID != "saved-id" {
		t.Fatalf("GR-66: stored ID changed on failed resume: %+v err=%v", entries, err)
	}
}

func assertResumeArg(t *testing.T, args []string, want string) {
	t.Helper()
	idx := slices.Index(args, "--resume")
	if idx < 0 || idx+1 >= len(args) || args[idx+1] != want {
		t.Fatalf("GR-66: expected --resume %s, got %v", want, args)
	}
}

type rebuildCrashRunner struct{}

func (rebuildCrashRunner) Run(ctx context.Context, p Process) ExecResult {
	if slices.Contains(p.Args, "--resume") {
		p.Bin, p.Args = "/bin/sh", []string{"-c", "echo 'Error: No conversation found with session ID: saved-id' >&2; exit 1"}
		return OSRunner{}.Run(ctx, p)
	}
	p.Bin, p.Args = "/bin/sleep", []string{"2"}
	p.OnStart = func(pid int) {
		_, _ = os.Stdout.WriteString(strconv.Itoa(pid) + "\n")
		self, err := os.FindProcess(os.Getpid())
		if err != nil {
			panic(err)
		}
		if err := self.Kill(); err != nil {
			panic(err)
		}
	}
	return OSRunner{}.Run(ctx, p)
}

func TestRebuildStartupGuardHelper(t *testing.T) {
	repo := os.Getenv("KVASIR_REBUILD_CRASH_REPO")
	if repo == "" {
		t.Skip("subprocess helper")
	}
	ad, ev := buildCrashAdapter(t, repo, rebuildCrashRunner{})
	e, err := ad.registry.Acquire(Entry{LogicalName: "owner", Family: "claude", Role: RoleOwner, Stm: "STM-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := ad.registry.Release(e.Key, e.InvocationID, "saved-id"); err != nil {
		t.Fatal(err)
	}
	t.Fatalf("unexpected survival: %v", ad.HandleWake(t.Context(), ev))
}

func buildCrashAdapter(t *testing.T, repo string, runner Runner) (*WorkerAdapter, watch.WakeEvent) {
	t.Helper()
	reg, cs := mustOpenRegistryAndCtx(t, repo)
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 1}}},
		snap: bus.Snapshot{
			Bus:      model.Bus{Mode: model.ModeStrict},
			Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1, ClaimEpoch: 1}},
		},
	}
	p, err := BuiltinProvider("claude", filepath.Join(repo, "fake-provider"))
	if err != nil {
		t.Fatal(err)
	}
	ev := watch.WakeEvent{Type: watch.WakeDelivered, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}
	return NewWorkerAdapter(repo, fb, reg, cs, p, runner), ev
}

func TestRebuildStartupGuardHoldsCapacityAfterWrapperKill(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for processes")
	}
	repo := t.TempDir()
	marker := filepath.Join(repo, "competitor")
	if err := os.WriteFile(filepath.Join(repo, "fake-provider"), []byte("#!/bin/sh\necho launched >> "+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ad, ev := buildCrashAdapter(t, repo, nil)
	pid := spawnKilledRebuildWrapper(t, repo)
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrCapacityFull) {
		t.Fatalf("GR-71: competing wake during rebuild startup got %v, want ErrCapacityFull", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GR-71: competitor launched while rebuild child %d survived", pid)
	}
	waitPIDExit(t, pid)
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteOwnerDecision) {
		t.Fatalf("GR-71: wake did not recover after rebuild child exited: %v", err)
	}
}

func spawnKilledRebuildWrapper(t *testing.T, repo string) int {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestRebuildStartupGuardHelper$")
	cmd.Env = append(os.Environ(), "KVASIR_REBUILD_CRASH_REPO="+repo)
	out, err := cmd.Output()
	var x *exec.ExitError
	if !errors.As(err, &x) || x.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("wrapper err=%v stdout=%s", err, out)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || !platform.PIDAlive(pid) {
		t.Fatalf("replacement child pid=%d err=%v", pid, err)
	}
	return pid
}

func waitPIDExit(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for platform.PIDAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if platform.PIDAlive(pid) {
		t.Fatalf("child %d did not exit in time", pid)
	}
}

func TestProvidersPassTierModelAndEffort(t *testing.T) {
	const sid = "00000000-0000-4000-8000-0000000000bb"
	opts := LaunchOptions{Tier: 3, Model: "m-1", Effort: "high"}
	cases := []struct {
		fam        string
		resume     bool
		wantSubseq []string
	}{
		{"claude", false, []string{"--model", "m-1", "--effort", "high", "--session-id"}},
		{"claude", true, []string{"--model", "m-1", "--effort", "high", "--resume", sid, "do it"}},
		{"codex", false, []string{"exec", "--json", "--model", "m-1", "--config", `model_reasoning_effort="high"`, "do it"}},
		{"codex", true, []string{"exec", "resume", "--json", "--model", "m-1", "--config", `model_reasoning_effort="high"`, sid, "do it"}},
		{"gemini", true, []string{"--model", "m-1", "--effort", "high", "--conversation", sid, "--print=do it"}},
	}
	for _, tc := range cases {
		p, err := BuiltinProvider(tc.fam, "")
		if err != nil {
			t.Fatal(err)
		}
		req := InvocationRequest{Prompt: "do it", Launch: opts}
		if tc.resume {
			req.ProviderSessionID = sid
		}
		_, args, _, err := p.BuildInvocation(req)
		if err != nil {
			t.Fatal(err)
		}
		if !containsInOrder(args, tc.wantSubseq) {
			t.Errorf("%s resume=%v: args %q lack %q in order", tc.fam, tc.resume, args, tc.wantSubseq)
		}
		if got := args[len(args)-1]; !strings.HasSuffix(got, "do it") {
			t.Errorf("%s: prompt must stay last, got %q", tc.fam, got)
		}
	}
}

func TestDefaultProvidersPassNoModelOrEffort(t *testing.T) {
	for _, fam := range []string{"claude", "codex", "gemini"} {
		p, _ := BuiltinProvider(fam, "")
		_, args, _, _ := p.BuildInvocation(InvocationRequest{Prompt: "x"})
		if slices.ContainsFunc(args, func(a string) bool { return a == "--model" || a == "--effort" || a == "--config" }) {
			t.Errorf("%s: default provider passed a model or effort flag: %q", fam, args)
		}
	}
}

func containsInOrder(args, want []string) bool {
	i := 0
	for _, a := range args {
		if i < len(want) && a == want[i] {
			i++
		}
	}
	return i == len(want)
}

func TestLaunchForTierPrecedence(t *testing.T) {
	cfg := model.Config{
		Families: map[model.FamilyID]model.FamilyConfig{
			"claude": {WakeTier: model.Tier1, Tiers: map[string]model.TierConfig{
				"1": {Model: "small", Effort: "low"},
				"2": {Model: "mid"},
				"3": {Model: "big", Effort: "high"},
			}},
		},
		Roles: model.RolesConfig{Tiers: model.KindTiers{Verify: model.Tier3, Rework: model.Tier2}},
		Capabilities: map[model.Capability]model.CapabilityConfig{
			"logs": {Tier: model.Tier1}, "core": {}, "locks": {Tier: model.Tier3},
		},
	}
	rework := func(c model.Capability) *model.Handoff {
		return &model.Handoff{Kind: model.KindImplement, Capability: c, Round: 2}
	}
	impl := &model.Handoff{Kind: model.KindImplement, Capability: "core", Round: 1}
	verify := &model.Handoff{Kind: model.KindVerify, Capability: "core"}
	logsVerify := &model.Handoff{Kind: model.KindVerify, Capability: "logs"}
	cases := []struct {
		name     string
		override LaunchOptions
		h        *model.Handoff
		want     LaunchOptions
	}{
		{"owner uses wake_tier", LaunchOptions{}, nil, LaunchOptions{Tier: 1, Model: "small", Effort: "low"}},
		{"implement without kind tier uses wake_tier", LaunchOptions{}, impl, LaunchOptions{Tier: 1, Model: "small", Effort: "low"}},
		{"roles.tiers.verify", LaunchOptions{}, verify, LaunchOptions{Tier: 3, Model: "big", Effort: "high"}},
		{"capability beats kind", LaunchOptions{}, logsVerify, LaunchOptions{Tier: 1, Model: "small", Effort: "low"}},
		{"--tier beats capability", LaunchOptions{Tier: 2}, logsVerify, LaunchOptions{Tier: 2, Model: "mid"}},
		{"rework raises wake_tier", LaunchOptions{}, rework("core"), LaunchOptions{Tier: 2, Model: "mid"}},
		{"rework raises a low capability", LaunchOptions{}, rework("logs"), LaunchOptions{Tier: 2, Model: "mid"}},
		{"rework never lowers a tier", LaunchOptions{}, rework("locks"), LaunchOptions{Tier: 3, Model: "big", Effort: "high"}},
		{"--tier beats rework", LaunchOptions{Tier: 1}, rework("core"), LaunchOptions{Tier: 1, Model: "small", Effort: "low"}},
		{"round 2 review keeps its tier", LaunchOptions{}, &model.Handoff{Kind: model.KindVerify, Capability: "logs", Round: 2}, LaunchOptions{Tier: 1, Model: "small", Effort: "low"}},
		{"--effort overrides one value", LaunchOptions{Effort: "max"}, verify, LaunchOptions{Tier: 3, Model: "big", Effort: "max"}},
	}
	for _, tc := range cases {
		a := &WorkerAdapter{override: tc.override}
		if got := a.launchFor(cfg, "claude", tc.h); got != tc.want {
			t.Errorf("%s: got %+v want %+v", tc.name, got, tc.want)
		}
	}
	if got := (&WorkerAdapter{}).launchFor(cfg, "gemini", verify); got != (LaunchOptions{Tier: 3}) {
		t.Errorf("family without tiers keeps CLI defaults at the resolved tier, got %+v", got)
	}
}

func TestAttemptDiagnosticRecordsLaunch(t *testing.T) {
	e := Entry{
		InvocationID: "inv", Family: "claude", Provider: "claude", Role: RoleOwner, Stm: "STM-1",
		Launch: LaunchOptions{Tier: 3, Model: "big", Effort: "high"},
	}
	d := buildAttemptDiagnostic(&attemptRun{entry: e, res: ExecResult{Started: true}}, "owner_exit_ok")
	if d.Tier != 3 || d.Model != "big" || d.Effort != "high" {
		t.Fatalf("diagnostic launch = %d %q %q", d.Tier, d.Model, d.Effort)
	}
}

func TestStartupSlotFencesSession(t *testing.T) {
	repo := t.TempDir()
	r := mustOpenReg(t, repo)
	if err := r.ReserveSlot("claude", 2, "startup", "owner"); err != nil {
		t.Fatal(err)
	}
	meta := Entry{Key: "same", Family: "claude", SlotID: "startup", Role: RoleOwner, Stm: "STM-1"}
	if _, err := r.Acquire(meta); err != nil {
		t.Fatal(err)
	}
	guard, err := r.AcquireSlotLock(meta.SlotID)
	if err != nil {
		t.Fatal(err)
	}
	next := mustOpenReg(t, repo)
	next.aliveFn = func(int) bool { return false }
	if err = next.ReserveSlot("claude", 2, "other", "owner"); err != nil {
		t.Fatal(err)
	}
	meta.SlotID = "other"
	for _, err := range []error{next.Clear(meta.Key), next.ResetProviderID(meta.Key, "")} {
		if !errors.Is(err, ErrSessionBusy) {
			t.Errorf("takeover during startup: %v", err)
		}
	}
	if _, err = next.Acquire(meta); !errors.Is(err, ErrSessionBusy) {
		t.Errorf("duplicate acquire: %v", err)
	}
	if err = guard.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = next.Acquire(meta); err != nil {
		t.Fatal(err)
	}
}

func TestProviderDrift(t *testing.T) {
	raw := []byte("banner\n{\n  \"session_id\": \"Mixed_42.x\",\n  \"status\":\"ok\"\n}\n")
	for _, name := range []string{"codex", "claude", "gemini"} {
		p, _ := BuiltinProvider(name, "")
		if id := p.ExtractSessionID(raw); id != "Mixed_42.x" {
			t.Errorf("%s lost session id: %q", name, id)
		}
		_, args, _, err := p.BuildInvocation(InvocationRequest{Prompt: "--help"})
		if err != nil || name != "gemini" && args[len(args)-2] != "--" {
			t.Errorf("%s option-shaped prompt: %q", name, args)
		}
	}
	var diag AttemptDiagnostic
	extractStdoutSignals(&diag, raw)
	if diag.ProviderStatus != "ok" {
		t.Errorf("status missing: %+v", diag)
	}
	res := ExecResult{Err: errors.New("failed"), Stderr: []byte("\033[31mthread not found: Mixed_42.x\033[0m\n")}
	if !(codexProvider{}).IsSessionLostFor("Mixed_42.x", res) {
		t.Error("missed colored loss diagnostic")
	}
}

func TestListRegistryDoesNotWrite(t *testing.T) {
	r, err := OpenRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if _, err := r.List(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.root.Stat(registryFileName); !os.IsNotExist(err) {
		t.Errorf("List created registry: %v", err)
	}
}
