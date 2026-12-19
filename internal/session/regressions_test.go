package session

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
