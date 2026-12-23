package session

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func TestLogicalNamesAndProviderFlags(t *testing.T) {
	cases := []struct {
		fam  model.FamilyID
		role Role
		hid  model.HandoffID
		want string
	}{
		{"codex", RoleOwner, "", "codex-kvasir-sdk-776-owner"},
		{"gemini", RoleImplement, "h01", "gemini-kvasir-sdk-776-implement-h01"},
		{"claude", RoleVerify, "h02", "claude-kvasir-sdk-776-verify-h02"},
		{"codex", RoleTiebreak, "h04", "codex-kvasir-sdk-776-tiebreak-h04"},
	}
	for _, tc := range cases {
		if got := LogicalName(tc.fam, "kvasir-sdk", "776", tc.role, tc.hid); got != tc.want {
			t.Fatalf("LogicalName(%s, %s) = %q, want %q", tc.fam, tc.role, got, tc.want)
		}
	}

	// Explicit session IDs only — never --last or --continue.
	for _, fam := range []string{"codex", "claude", "gemini"} {
		assertExplicitSessionFlags(t, fam)
	}
}

func assertExplicitSessionFlags(t *testing.T, fam string) {
	t.Helper()
	prov, err := BuiltinProvider(fam, "")
	if err != nil {
		t.Fatalf("BuiltinProvider(%s): %v", fam, err)
	}
	_, args, _, err := prov.BuildInvocation(InvocationRequest{
		ProviderSessionID: "explicit-id-123", WorktreeDir: "/tmp/wt", Prompt: "hello",
	})
	if err != nil {
		t.Fatalf("%s BuildInvocation: %v", fam, err)
	}
	if slices.Contains(args, "--last") || slices.Contains(args, "--continue") {
		t.Fatalf("%s must never use --last/--continue, got %v", fam, args)
	}
	if !slices.Contains(args, "explicit-id-123") {
		t.Fatalf("%s missing explicit session ID in %v", fam, args)
	}
}

func TestRegistryOneActiveInvocationAndTakeover(t *testing.T) {
	reg, err := OpenRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	reg.aliveFn = func(pid int) bool { return pid == 4242 }
	reg.pidFn = func() int { return 4242 }

	e1, err := reg.Acquire(Entry{LogicalName: "s1", Family: "claude", Provider: "claude", Role: RoleOwner, Stm: "STM-1"})
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	if _, err := reg.Acquire(Entry{LogicalName: "s1", Family: "claude", Provider: "claude", Role: RoleOwner, Stm: "STM-1"}); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("expected ErrSessionBusy, got %v", err)
	}
	if err := reg.Clear(e1.Key); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("expected Clear to refuse live PID, got %v", err)
	}
	if err := reg.Release(e1.Key, e1.InvocationID, "prov-uuid-1"); err != nil {
		t.Fatalf("Release: %v", err)
	}
	re, err := reg.Acquire(Entry{LogicalName: "s1", Family: "claude", Provider: "claude", Role: RoleOwner, Stm: "STM-1"})
	if err != nil || re.ProviderSessionID != "prov-uuid-1" {
		t.Fatalf("expected preserved provider session ID after Release, got %+v err=%v", re, err)
	}
}

type fakeBus struct {
	mu        sync.Mutex
	snap      bus.Snapshot
	cfg       model.Config
	claimRet  model.Handoff
	claims    int
	releases  []model.HandoffID
	statusErr error
}

func (f *fakeBus) Status(context.Context) (bus.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusErr != nil {
		return bus.Snapshot{}, f.statusErr
	}
	return f.snap, nil
}

func (f *fakeBus) LoadConfig(context.Context) (model.Config, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cfg, nil
}

func (f *fakeBus) Claim(context.Context, model.FamilyID) (model.Handoff, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims++
	return f.claimRet, nil
}

func (f *fakeBus) Release(_ context.Context, id model.HandoffID, _ model.FamilyID, _ model.ClaimEpoch, _ int64) (model.Handoff, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releases = append(f.releases, id)
	return model.Handoff{ID: id}, nil
}

type callRecord struct {
	args []string
	dir  string
	env  []string
}

type fakeRunner struct {
	mu      sync.Mutex
	calls   []callRecord
	results []ExecResult
}

func (r *fakeRunner) Run(_ context.Context, p Process) ExecResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, callRecord{args: p.Args, dir: p.Dir, env: p.Env})
	if len(r.results) > 0 {
		res := r.results[0]
		r.results = r.results[1:]
		return res
	}
	return ExecResult{Stdout: []byte(`{"session_id":"sid-new"}`)}
}

func setupAdapter(t *testing.T, fb *fakeBus, fr *fakeRunner, fam string) (*WorkerAdapter, *brief.Store, *Registry) {
	t.Helper()
	repo := t.TempDir()
	cs, err := brief.Open(repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	reg, err := OpenRegistry(repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	prov, err := BuiltinProvider(fam, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = cs.PublishSource(brief.SourceSnapshot{
		Stm: "STM-1", Provenance: "local://test", OwnerObjective: "Fix", AcceptanceCases: []string{"ok"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, hid := range []model.HandoffID{"H-A", "H-B"} {
		_, err = cs.PublishBrief(brief.Brief{
			Stm: "STM-1", HandoffID: hid, Round: 1, ObjectiveRevision: 1,
			Kind: model.KindImplement, Assignment: "do " + string(hid),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = cs.PublishBrief(brief.Brief{
		Stm: "STM-1", HandoffID: "H-REV", Round: 1, ObjectiveRevision: 1,
		Kind: model.KindVerify, Assignment: "review H-REV",
	}); err != nil {
		t.Fatal(err)
	}
	ad := NewWorkerAdapter(repo, fb, reg, cs, prov, fr)
	ad.lookPath = func(string) (string, error) { return "/bin/true", nil }
	return ad, cs, reg
}

func TestWakeForAClaimsBAndOwnerNeverClaimsAndReleaseOnFailure(t *testing.T) {
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 2}, "codex": {Vendor: "openai", MaxWIP: 2}}},
		snap: bus.Snapshot{
			Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{
				{ID: "H-A", Stm: "STM-1", Status: model.HandoffReady},
				{ID: "H-B", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 3, Status: model.HandoffDelivered},
			},
		},
		// KV-12 returns H-B even though wake hint named H-A!
		claimRet: model.Handoff{ID: "H-B", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Round: 1, ClaimEpoch: 3},
	}
	fr := &fakeRunner{}
	ad, _, reg := setupAdapter(t, fb, fr, "gemini")

	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}); err != nil {
		t.Fatalf("HandleWake ready: %v", err)
	}
	wantWT := "kvasir__STM-1__H-B__e3"
	if len(fr.calls) != 1 || !strings.Contains(fr.calls[0].dir, wantWT) {
		t.Fatalf("expected binding to returned H-B worktree %q, got %+v", wantWT, fr.calls)
	}
	hasCtx := slices.ContainsFunc(fr.calls[0].env, func(s string) bool { return strings.HasPrefix(s, brief.EnvContextDir+"=") })
	if !hasCtx {
		t.Fatalf("missing %s env var in %v", brief.EnvContextDir, fr.calls[0].env)
	}

	// Busy session on H-B releases claim immediately instead of queuing.
	reg.aliveFn = func(pid int) bool { return pid == 999 }
	reg.pidFn = func() int { return 999 }
	hbKey := Key(ad.primaryRepo, "gemini", "STM-1", RoleImplement, "H-B")
	_, _ = reg.Acquire(Entry{Key: hbKey, LogicalName: LogicalName("gemini", filepath.Base(ad.primaryRepo), "STM-1", RoleImplement, "H-B"), Family: "gemini", Provider: "gemini", Role: RoleImplement, Stm: "STM-1"})
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("expected ErrSessionBusy, got %v", err)
	}
	if !slices.Contains(fb.releases, "H-B") {
		t.Fatalf("expected claim H-B to be released when session busy, releases=%v", fb.releases)
	}

	// Owner wake must NEVER call Claim.
	claimsBefore := fb.claims
	reg.aliveFn = func(int) bool { return false }
	ownerAd, _, _ := setupAdapter(t, fb, fr, "codex")
	if err := ownerAd.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeFailedLand, Family: "codex", Stm: "STM-1", HandoffID: "H-B", FailedLandBase: "h1"}); err != nil {
		t.Fatalf("HandleWake owner: %v", err)
	}
	if fb.claims != claimsBefore {
		t.Fatalf("owner wake must never call Claim (before=%d after=%d)", claimsBefore, fb.claims)
	}
}

func TestReworkTierStartsNewSessionThenResumesIt(t *testing.T) {
	fb := &fakeBus{
		cfg: model.Config{
			Families: map[model.FamilyID]model.FamilyConfig{"codex": {Vendor: "openai", MaxWIP: 1, Tiers: map[string]model.TierConfig{
				"2": {Model: "mid"}, "3": {Model: "big"},
			}}},
			Roles: model.RolesConfig{Tiers: model.KindTiers{Implement: model.Tier2, Rework: model.Tier3}},
		},
		snap: bus.Snapshot{Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}}},
	}
	fr := &fakeRunner{}
	ad, cs, _ := setupAdapter(t, fb, fr, "codex")
	for i, want := range []struct{ model, resumed string }{
		{"mid", ""},
		{"big", ""},
		{"big", "thread-2"},
	} {
		round := i + 1
		if round > 1 {
			if _, err := cs.PublishBrief(brief.Brief{Stm: "STM-1", HandoffID: "H-A", Round: round, ObjectiveRevision: 1, Kind: model.KindImplement, Assignment: "rework"}); err != nil {
				t.Fatal(err)
			}
		}
		h := model.Handoff{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Round: round, ClaimEpoch: model.ClaimEpoch(round), Status: model.HandoffDelivered}
		fb.claimRet, fb.snap.Handoffs = h, []model.Handoff{h}
		fr.results = []ExecResult{{Started: true, Stdout: fmt.Appendf(nil, `{"thread_id":"thread-%d"}`, round)}}
		if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "codex", Stm: "STM-1"}); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		args := fr.calls[i].args
		if !containsInOrder(args, []string{"--model", want.model}) {
			t.Errorf("round %d: want model %s, got %v", round, want.model, args)
		}
		if slices.Contains(args, "resume") != (want.resumed != "") || (want.resumed != "" && !slices.Contains(args, want.resumed)) {
			t.Errorf("round %d: want resumed session %q, got %v", round, want.resumed, args)
		}
	}
}

// A reviewer that claims again may have read the other review in its earlier claim.
func TestOnlyReviewsStartFreshOnEachClaim(t *testing.T) {
	for _, role := range []Role{RoleVerify, RoleTiebreak, RoleImplement} {
		_, _, reg := setupAdapter(t, &fakeBus{}, &fakeRunner{}, "codex")
		for i, want := range []string{"", "first claim", ""} {
			meta := Entry{LogicalName: "n", Family: "codex", Provider: "codex", Role: role, Stm: "STM-1", HandoffID: "H-1", Epoch: model.ClaimEpoch(1 + i/2)}
			if role == RoleImplement && i == 2 {
				want = "first claim"
			}
			e, err := reg.Acquire(meta)
			if err != nil || e.ProviderSessionID != want {
				t.Fatalf("%s epoch %d resumes %q, %v, want %q", role, meta.Epoch, e.ProviderSessionID, err, want)
			}
			if err := reg.Release(e.Key, e.InvocationID, "first claim"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func famPtr(f model.FamilyID) *model.FamilyID { return &f }

func TestLostSessionRebuildAndReviewPromptNoRationale(t *testing.T) {
	fb := &fakeBus{
		cfg:      model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {Vendor: "anthropic", MaxWIP: 2}}},
		snap:     bus.Snapshot{Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}}},
		claimRet: model.Handoff{ID: "H-REV", Stm: "STM-1", Kind: model.KindVerify, Capability: "core", Round: 1, ClaimEpoch: 1, BaseCommit: "c1"},
	}
	fr := &fakeRunner{results: []ExecResult{
		{Started: true, Stderr: []byte("Error: No conversation found with session ID: stale-old-id\n"), Err: errors.New("exit status 1")},
		{Started: true, Stdout: []byte(`{"session_id":"sid-rebuilt"}`)},
	}}
	ad, _, reg := setupAdapter(t, fb, fr, "claude")
	key := Key(ad.primaryRepo, "claude", "STM-1", RoleVerify, "H-REV")
	e, _ := reg.Acquire(Entry{Key: key, LogicalName: LogicalName("claude", filepath.Base(ad.primaryRepo), "STM-1", RoleVerify, "H-REV"), Family: "claude", Provider: "claude", Role: RoleVerify, Stm: "STM-1", Epoch: 1})
	_ = reg.Release(key, e.InvocationID, "stale-old-id")

	// Add live H-REV entry to fakeBus so reverifyBeforeRebuild confirms ownership.
	fb.snap.Handoffs = []model.Handoff{{
		ID: "H-REV", Stm: "STM-1", Kind: model.KindVerify, Capability: "core",
		Round: 1, ClaimEpoch: 1, Status: model.HandoffClaimed,
		ClaimedBy: famPtr("claude"), BaseCommit: "c1",
	}}
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"}); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("expected rebuild to run and flag the still-claimed handoff, got %v", err)
	}
	if len(fr.calls) != 2 {
		t.Fatalf("expected 2 invocations (expired resume + fresh rebuild), got %d", len(fr.calls))
	}
	if slices.Contains(fr.calls[1].args, "stale-old-id") {
		t.Fatalf("rebuilt invocation must not reuse expired session ID: %v", fr.calls[1].args)
	}
	prompt := fr.calls[1].args[len(fr.calls[1].args)-1]
	if !strings.Contains(prompt, "Source-first rule") {
		t.Fatalf("review prompt missing source-first instruction: %s", prompt)
	}
}
