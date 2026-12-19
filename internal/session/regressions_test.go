package session

import (
	"context"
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
	"github.com/razvan-grq/kvasir/internal/model"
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

func TestGR59PreflightPreventsClaimAndReleasesUnstartableSwitch(t *testing.T) {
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

func TestGR45PrimaryRepoExported(t *testing.T) {
	fb := &fakeBus{
		cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {MaxWIP: 1}}},
		snap:     bus.Snapshot{Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}}},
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
	// Negative: stdout transcript and echoed test/tool output must never trigger session loss.
	claudeProv, _ := BuiltinProvider("claude", "")
	if claudeProv.IsSessionLost(ExecResult{Err: errors.New("exit status 1"), Stdout: []byte("FAIL TestRejectedInput: expected invalid session key")}) {
		t.Fatal("GR-66: stdout test output falsely flagged as session loss")
	}
	if claudeProv.IsSessionLost(ExecResult{Err: errors.New("exit status 1"), Stderr: []byte("FAIL TestFoo: session not found")}) {
		t.Fatal("GR-66: echoed stderr test line falsely flagged as session loss")
	}

	claimed := model.FamilyID("claude")
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 1}}},
		snap: bus.Snapshot{
			Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 2, ClaimEpoch: 4, Status: model.HandoffClaimed, ClaimedBy: &claimed}},
		},
		claimRet: model.Handoff{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Round: 2, ClaimEpoch: 4},
	}
	out := []byte(`{"type":"result","is_error":true,"result":"Tests fail: TestAcquire got 'session not found'"}`)
	fr := &fakeRunner{results: []ExecResult{{Started: true, Stdout: out, Err: errors.New("exit status 1")}}}
	ad, cs, reg := setupAdapter(t, fb, fr, "claude")
	_, _ = cs.PublishBrief(brief.Brief{Stm: "STM-1", HandoffID: "H-A", Round: 2, ObjectiveRevision: 1, Kind: model.KindImplement, Assignment: "rework"})
	key := Key(ad.primaryRepo, "claude", "STM-1", RoleImplement, "H-A")
	e, _ := reg.Acquire(Entry{Key: key, LogicalName: LogicalName("claude", filepath.Base(ad.primaryRepo), "STM-1", RoleImplement, "H-A"), Family: "claude", Provider: "claude", Role: RoleImplement, Stm: "STM-1"})
	_ = reg.Release(key, e.InvocationID, "round1-session")

	_ = ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"})
	entries, _ := reg.List()
	if len(fr.calls) != 1 || entries[0].ProviderSessionID != "round1-session" {
		t.Fatalf("GR-66: stdout triggered rebuild (calls=%d sid=%q)", len(fr.calls), entries[0].ProviderSessionID)
	}

	// Positive: explicit provider stderr rebuilds once while still authorized.
	fr2 := &fakeRunner{results: []ExecResult{
		{Started: true, Stderr: []byte("Error: No conversation found with session ID: round1-session\n"), Err: errors.New("exit status 1")},
		{Started: true, Stdout: []byte(`{"session_id":"rebuilt-session"}`)},
	}}
	ad.runner = fr2
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"}); err != nil {
		t.Fatalf("GR-66: expected explicit provider loss to rebuild once, got %v", err)
	}
	if len(fr2.calls) != 2 {
		t.Fatalf("GR-66: expected 2 calls (resume + 1 rebuild), got %d", len(fr2.calls))
	}
}

func TestOwnerDecisionRevalidatedBeforeLaunchAndRebuild(t *testing.T) {
	// Case 1: stimulus settled between failed resume and rebuild -> no replay.
	fb := &fakeBus{
		cfg:  model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {MaxWIP: 1}}},
		snap: bus.Snapshot{Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusSettled}}},
	}
	fr := &fakeRunner{results: []ExecResult{{Started: true, Stderr: []byte("No conversation found\n"), Err: errors.New("exit status 1")}}}
	ad, _, reg := setupAdapter(t, fb, fr, "claude")
	e, err := reg.Acquire(Entry{LogicalName: "s", Family: "claude", Role: RoleOwner, Stm: "STM-1"})
	if err != nil {
		t.Fatal(err)
	}
	e.ProviderSessionID = "old-owner-sid"
	_, _ = ad.invokeWithRebuild(t.Context(), e, ad.primaryRepo, "", watch.WakeEvent{Stm: "STM-1", Family: "claude"}, "old decision", nil)
	if len(fr.calls) != 1 {
		t.Fatalf("GR-69: settled stimulus replayed owner turn (%d calls)", len(fr.calls))
	}

	// Case 2: active stimulus, stale delivered hint (handoff already settled) -> zero calls before launch.
	fb.snap = bus.Snapshot{
		Bus:      model.Bus{Mode: model.ModeCruise},
		Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive, TestedCommit: "c1"}},
		Handoffs: []model.Handoff{{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffSettled, Round: 1, ClaimEpoch: 1}},
	}
	fr.calls = nil
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeDelivered, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}); err != nil {
		t.Fatalf("GR-69: stale owner hint should discard cleanly, got %v", err)
	}
	if len(fr.calls) != 0 {
		t.Fatalf("GR-69: stale delivered hint still launched owner (%d calls)", len(fr.calls))
	}

	// Case 3: valid delivered decision recovers via one rebuild.
	fb.snap.Handoffs[0].Status = model.HandoffDelivered
	frValid := &fakeRunner{results: []ExecResult{
		{Started: true, Stderr: []byte("Error: No conversation found\n"), Err: errors.New("exit status 1")},
		{Started: true, Stdout: []byte(`{"session_id":"owner-rebuilt"}`)},
	}}
	ad.runner = frValid
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeDelivered, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}); err != nil {
		t.Fatalf("GR-69: valid decision should recover, got %v", err)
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
			Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive, TestedCommit: "c1"}},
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

func (b *blockingRunner) Run(context.Context, string, []string, string, []string) ExecResult {
	b.entered <- struct{}{}
	<-b.release
	return ExecResult{Started: true}
}

type pidFailRunner struct {
	canceled bool
}

func (p *pidFailRunner) Run(context.Context, string, []string, string, []string) ExecResult {
	return ExecResult{Started: true}
}

func (p *pidFailRunner) RunWithPID(ctx context.Context, _ string, _ []string, _ string, _ []string, onStart func(int)) ExecResult {
	onStart(4242)
	p.canceled = ctx.Err() != nil
	return ExecResult{Started: true, Err: ctx.Err()}
}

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
	pr := &pidFailRunner{}
	ad, _, _ := setupAdapter(t, &fakeBus{}, &fakeRunner{}, "claude")
	ad.runner = pr
	staleEntry := Entry{Key: "missing", InvocationID: "stale", LogicalName: "s"}
	_, err := ad.invokeWithRebuild(t.Context(), staleEntry, ad.primaryRepo, "", watch.WakeEvent{}, "p", nil)
	if !pr.canceled || err == nil {
		t.Fatalf("GR-71: expected child cancel and error on SetChildPID failure (canceled=%v err=%v)", pr.canceled, err)
	}
}
