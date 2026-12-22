package bus

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

type probeClock struct{ now int64 }

func (c *probeClock) NowNs() int64            { return c.now }
func (c *probeClock) Advance(d time.Duration) { c.now += int64(d) }

type probeGit struct {
	heads     map[string]model.CommitHash
	ancestors map[string]bool
	wtErr     error
	holders   map[string][]string
	diffWrite []string
	mergeErr  error
	conflict  bool
	nextSeq   int
}

func (g *probeGit) Head(_ context.Context, ref string) (model.CommitHash, error) {
	if c, ok := g.heads[ref]; ok {
		return c, nil
	}
	return "c0", nil
}

func (g *probeGit) IsAncestor(_ context.Context, anc, desc model.CommitHash) (bool, error) {
	if anc == desc {
		return true, nil
	}
	if ok, found := g.ancestors[string(anc)+"->"+string(desc)]; found {
		return ok, nil
	}
	return true, nil
}

func (g *probeGit) Diff(_ context.Context, _, _ model.CommitHash) (DiffSummary, error) {
	paths := g.diffWrite
	if len(paths) == 0 {
		paths = []string{"a.go"}
	}
	return DiffSummary{TouchedWrite: paths, AllChangedFiles: paths, AddedOnly: true, SliceFiles: len(paths), SliceLOC: 5}, nil
}

func (g *probeGit) MergeInWorktree(_ context.Context, _ model.CommitHash, _ []model.CommitHash) (MergeResult, error) {
	if g.mergeErr != nil {
		return MergeResult{}, g.mergeErr
	}
	if g.conflict {
		return MergeResult{Conflict: true}, nil
	}
	g.nextSeq++
	return MergeResult{Commit: model.CommitHash("m" + string(rune('0'+g.nextSeq)))}, nil
}

func (g *probeGit) CASUpdateRef(_ context.Context, ref string, expected, next model.CommitHash) error {
	if g.heads[ref] != expected {
		return errors.New("cas mismatch")
	}
	g.heads[ref] = next
	return nil
}

func (g *probeGit) WorktreesWithRef(_ context.Context, ref string) ([]string, error) {
	if g.wtErr != nil {
		return nil, g.wtErr
	}
	return g.holders[ref], nil
}

func (g *probeGit) CreateWorktree(context.Context, string, model.CommitHash) error { return nil }
func (g *probeGit) RemoveWorktree(context.Context, string) error                   { return nil }
func (g *probeGit) DeleteRef(context.Context, string, model.CommitHash) error      { return nil }

type probeCfgLoader struct{ cfg model.Config }

func (l probeCfgLoader) Load(context.Context, string) (model.Config, error) { return l.cfg, nil }

func openProbeBus(t *testing.T) (*Bus, *probeClock, *probeGit) {
	t.Helper()
	dir := t.TempDir()
	clk := &probeClock{now: 100 * 1e9}
	git := &probeGit{
		heads:     map[string]model.CommitHash{"refs/heads/main": "c0"},
		ancestors: map[string]bool{},
	}
	cfg := model.Config{
		TargetBranch:   "main",
		IntegrationCmd: []string{"true"},
		Verify:         model.VerifyConfig{TestPaths: []model.TestPathPattern{}},
		Limits: model.LimitsConfig{
			MaxActiveStimuli: 4,
			DefaultClaimTTLS: 100, LeaseCapS: 400, MaxRenewals: 4,
			DefaultMaxRounds: 2, HardMaxRounds: 3, MaxReoffers: 3,
			BaseBackoffS: 5, WakeGraceS: 10, IntegrationTimeoutS: 30, DrainTriggerReoffers: 6,
		},
		Gate: model.GateConfig{
			LeakNum: 1, LeakDen: 2, Threshold: 40, MaxUnverifiedLOC: 400, MaxUnverifiedFiles: 8,
			Weights: model.SeverityWeights{Low: 10, Medium: 40, High: 100},
		},
		Families: map[model.FamilyID]model.FamilyConfig{
			"claude": {MaxWIP: 2, WakeCmd: []string{"c"}},
			"gemini": {MaxWIP: 2, WakeCmd: []string{"g"}},
		},
		Roles: model.RolesConfig{
			Implement: []model.FamilyID{"gemini", "claude"},
			Verify:    []model.FamilyID{"claude", "gemini"},
			Tiebreak:  []model.FamilyID{"claude", "gemini"},
		},
	}
	b, err := Open(dir, Options{Clock: clk, Git: git, ConfigLoader: probeCfgLoader{cfg: cfg}})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	if _, err := b.Init(t.Context(), "main"); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return b, clk, git
}

func TestDelegateAfterDrainAndReleaseBackoff(t *testing.T) {
	b, clk, _ := openProbeBus(t)
	ctx := t.Context()

	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	_, _ = b.Delegate(ctx, DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k1",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("a.go")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	})
	_, _ = b.Claim(ctx, "gemini")
	if _, err := b.Reset(ctx, model.ActorHuman); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	// Advance past 100s drain window with no events in between.
	clk.Advance(1000 * time.Second)
	_, _ = b.OpenStimulus(ctx, "STM-2", "claude")
	if _, err := b.Delegate(ctx, DelegateRequest{
		ID: "H-2", Stm: "STM-2", Actor: "claude", DedupeKey: "k2",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("b.go")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	}); err != nil {
		t.Fatalf("GR-19: delegate after drain elapsed failed: %v", err)
	}

	// Probe 2: release backoff starts at fresh bus_now_ns, not previous event's time.
	clk.Advance(50 * time.Second)
	wantNow := clk.NowNs()
	h, err := b.Release(ctx, "H-1", "gemini", 1, 30)
	if err != nil {
		t.Fatalf("Release: %v", err)
	}
	if h.ReadySinceNs != wantNow || h.ReadyAfterNs != wantNow+30*1e9 {
		t.Fatalf("GR-19: got ready_since=%d ready_after=%d, want %d / %d",
			h.ReadySinceNs, h.ReadyAfterNs, wantNow, wantNow+30*1e9)
	}
	if _, err := b.ValidateTraceFile(ctx); err != nil {
		t.Fatalf("ValidateTraceFile: %v", err)
	}
}

func TestGitErrorRecordsNoFailedLand(t *testing.T) {
	b, _, git := openProbeBus(t)
	ctx := t.Context()

	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	_, _ = b.Delegate(ctx, DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k1",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("a.go")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	})
	_, _ = b.Claim(ctx, "gemini")
	_, _ = b.Deliver(ctx, DeliverRequest{
		ID: "H-1", Actor: "gemini", Epoch: 1, DeliveredCommit: "d1",
		Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated},
	})

	git.mergeErr = errors.New("index.lock exists")
	if _, err := b.Land(ctx, "STM-1", "claude"); err == nil {
		t.Fatal("expected land git error")
	}
	snap, _ := b.Status(ctx)
	if snap.Handoffs[0].FailedLandBase != nil || snap.Stimuli[0].Status != model.StimulusActive {
		t.Fatalf("GR-20: transient git error changed the slice: %+v", snap.Handoffs[0])
	}
	git.mergeErr = nil
	if h, err := b.Land(ctx, "STM-1", "claude"); err != nil || h.Status != model.HandoffSettled {
		t.Fatalf("Land after transient cleared: %+v, %v", h, err)
	}
}

func TestTxnCrashRecovery(t *testing.T) {
	b, _, git := openProbeBus(t)
	ctx := t.Context()

	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	// Inject crash right after txn.json commit point (write #2 fails).
	b.store.crashAfterN = 2
	_, err := b.Delegate(ctx, DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k1",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("a.go")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	})
	if !errors.Is(err, errInjectedCrash) {
		t.Fatalf("expected injected crash, got %v", err)
	}
	// Next verb entry replays txn.json cleanly with valid contiguous trace.
	snap, err := b.Status(ctx)
	if err != nil || len(snap.Handoffs) != 1 || snap.Handoffs[0].ID != "H-1" {
		t.Fatalf("GR-21: expected replayed H-1, got %+v err=%v", snap.Handoffs, err)
	}
	if _, err := b.ValidateTraceFile(ctx); err != nil {
		t.Fatalf("GR-21: trace invalid after recovery: %v", err)
	}

	b.git = lockProbe{probeGit: git, b: b, t: t}
	if _, err := b.Claim(ctx, "gemini"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Deliver(ctx, DeliverRequest{
		ID: "H-1", Actor: "gemini", Epoch: 1, DeliveredCommit: "d1",
		Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Land(ctx, "STM-1", "claude"); err != nil {
		t.Fatal(err)
	}
}

func TestTornEventTailRecovery(t *testing.T) {
	b, _, _ := openProbeBus(t)
	ctx := t.Context()

	if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
		t.Fatalf("OpenStimulus: %v", err)
	}
	appendRaw := func(s string) {
		if err := b.store.writeJSONAtomic(txnFileName, newTxn()); err != nil {
			t.Fatal(err)
		}
		f, err := b.store.root.OpenFile(eventsFileName, os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			t.Fatalf("open events: %v", err)
		}
		if _, err := f.WriteString(s); err != nil {
			_ = f.Close()
			t.Fatalf("write torn tail: %v", err)
		}
		_ = f.Close()
	}

	// Case 1: unterminated partial line (no newline).
	appendRaw(`{"seq":2,"ts_ns":10`)
	if _, err := b.Delegate(ctx, DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k1",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("a.go")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	}); err != nil {
		t.Fatalf("GR-36: Delegate after unterminated tail failed: %v", err)
	}
	// Case 2: terminated corrupt last line.
	appendRaw(`{"seq":3,"ts_ns":10` + "\n")
	if _, err := b.Status(ctx); err != nil {
		t.Fatalf("GR-36: Status after terminated corrupt tail failed: %v", err)
	}
	if _, err := b.ValidateTraceFile(ctx); err != nil {
		t.Fatalf("GR-36: ValidateTraceFile failed after repair: %v", err)
	}
}
