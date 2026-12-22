package bus

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/platform"
)

func claimFixture(t *testing.T, b *Bus, id model.HandoffID) model.Handoff {
	t.Helper()
	ctx := t.Context()
	_, err := b.Delegate(ctx, DelegateRequest{ID: id, Stm: "STM-1", Actor: "claude", DedupeKey: model.DedupeKey(id), Kind: model.KindImplement, Capability: "core", WriteScope: []model.ScopeEntry{model.MustParseScopeEntry(string(id) + ".go")}, Priority: model.Priority{DurationEst: 1}})
	if err != nil {
		t.Fatal(err)
	}
	h, err := b.Claim(ctx, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestRenewAfterExpiry(t *testing.T) {
	b, clock, _ := openProbeBus(t)
	_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
	h := claimFixture(t, b, "H-1")
	clock.now = *h.LeaseExpiresAtNs
	if _, err := b.Renew(t.Context(), h.ID, "gemini", h.ClaimEpoch); !IsKind(err, KindConflict) {
		t.Fatalf("renewed at expiry: %v", err)
	}
}

type brokenAncestor struct {
	*probeGit
	err error
}

func (g brokenAncestor) IsAncestor(context.Context, model.CommitHash, model.CommitHash) (bool, error) {
	return false, g.err
}

func TestLandPropagatesAncestryError(t *testing.T) {
	b, _, git := openProbeBus(t)
	failure := errors.New("cannot establish ancestry")
	b.git = brokenAncestor{git, failure}
	_, _, _, _, err := b.runLandMergeAndTests(t.Context(), landSnapshot{})
	if !errors.Is(err, failure) || git.nextSeq != 0 {
		t.Fatalf("merge count %d err %v", git.nextSeq, err)
	}
}

func TestDrainUsesPendingEvents(t *testing.T) {
	for _, batch := range []bool{false, true} {
		b, clock, _ := openProbeBus(t)
		cfg := b.configs.(probeCfgLoader)
		cfg.cfg.Limits.DrainTriggerReoffers = 1
		if batch {
			cfg.cfg.Limits.DrainTriggerReoffers = 2
		}
		b.configs = cfg
		_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
		first := claimFixture(t, b, "H-1")
		second := claimFixture(t, b, "H-2")
		if batch {
			clock.now = *second.LeaseExpiresAtNs
			_, _ = b.Claim(t.Context(), "gemini")
		} else if _, err := b.Fail(t.Context(), first.ID, "gemini", first.ClaimEpoch); err != nil {
			t.Fatal(err)
		}
		checkDrain(t, b, batch)
	}
}

func checkDrain(t *testing.T, b *Bus, batch bool) {
	state, err := b.store.loadBus()
	if err != nil {
		t.Fatal(err)
	}
	events, err := b.store.readEvents()
	if err != nil {
		t.Fatal(err)
	}
	want := 1
	ids := []model.HandoffID{"H-1"}
	if batch {
		want = 0
		ids = append(ids, "H-2")
	}
	last := events[len(events)-1]
	if state.DrainUntilNs <= state.LastNowNs || last.Verb != model.VerbReset || last.FamilyWIP["gemini"] != want {
		t.Errorf("batch=%v drain=%d last=%s wip=%v", batch, state.DrainUntilNs, last.Verb, last.FamilyWIP)
	}
	checkReoffers(t, b, state, events, ids)
}

func checkReoffers(t *testing.T, b *Bus, state model.Bus, events []model.Event, ids []model.HandoffID) {
	for i, id := range ids {
		h, err := b.store.loadHandoff(id)
		if err != nil || h.ReadyAfterNs < state.DrainUntilNs || events[len(events)-1-len(ids)+i].FamilyWIP["gemini"] != 1-i {
			t.Errorf("%s wrong backoff or WIP: %d %v", id, h.ReadyAfterNs, err)
		}
	}
}

func TestRecoveryKeepsUnjournaledCorruption(t *testing.T) {
	b, _, _ := openProbeBus(t)
	_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
	if err := b.store.root.WriteFile(eventsFileName, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ValidateTraceFile(t.Context()); err == nil {
		t.Error("accepted corrupt tail")
	} else if !strings.Contains(err.Error(), "back up") || !strings.Contains(err.Error(), "restore") {
		t.Errorf("no recovery hint: %v", err)
	}
	data, err := b.store.root.ReadFile(eventsFileName)
	if err != nil || string(data) != "{broken" {
		t.Fatalf("lost evidence: %q, %v", data, err)
	}
}

func TestPendingLandAdvancedTarget(t *testing.T) {
	b, _, g := openProbeBus(t)
	stm, err := b.OpenStimulus(t.Context(), "STM-1", "claude")
	if err != nil {
		t.Fatal(err)
	}
	stm.PendingHead = &model.PendingHead{Ref: "refs/heads/main", Commit: "landed"}
	g.heads[stm.PendingHead.Ref] = "descendant"
	b.git = lockProbe{probeGit: g, b: b, t: t}
	if err := b.store.saveStimulus(stm); err != nil {
		t.Fatal(err)
	}
	snap, err := b.Status(t.Context())
	if err != nil || snap.Stimuli[0].Status != model.StimulusSettled {
		t.Fatalf("lost landed target: %v", err)
	}
}

type lockProbe struct {
	*probeGit
	b      *Bus
	t      *testing.T
	onDiff func()
}

func (g lockProbe) unlocked(op string) {
	f, err := g.b.store.root.Open(busLockName)
	if err != nil {
		g.t.Fatal(err)
	}
	defer releaseLock(f)
	if ok, err := platform.TryLock(f); !ok || err != nil {
		g.t.Fatalf("%s holds bus.lock: %v", op, err)
	}
}

func (g lockProbe) CreateWorktree(context.Context, string, model.CommitHash) error {
	g.unlocked("worktree add")
	return nil
}

func (g lockProbe) IsAncestor(ctx context.Context, a, d model.CommitHash) (bool, error) {
	g.unlocked("merge-base")
	return g.probeGit.IsAncestor(ctx, a, d)
}

func (g lockProbe) WorktreesWithRef(ctx context.Context, ref string) ([]string, error) {
	g.unlocked("worktree list")
	return g.probeGit.WorktreesWithRef(ctx, ref)
}

func (g lockProbe) Diff(ctx context.Context, a, d model.CommitHash) (DiffSummary, error) {
	g.unlocked("diff")
	if g.onDiff != nil {
		g.onDiff()
	}
	return g.probeGit.Diff(ctx, a, d)
}

func TestUnlockedGitAndStaleDelivery(t *testing.T) {
	b, _, g := openProbeBus(t)
	ctx := t.Context()
	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	probe := lockProbe{probeGit: g, b: b, t: t}
	b.git = probe
	h := claimFixture(t, b, "H-1")
	g.diffWrite = []string{"H-1.go"}
	probe.onDiff = func() {
		if _, err := b.Release(ctx, h.ID, "gemini", h.ClaimEpoch, 0); err != nil {
			t.Fatal(err)
		}
	}
	b.git = probe
	_, err := b.Deliver(ctx, DeliverRequest{ID: h.ID, Actor: "gemini", Epoch: h.ClaimEpoch, DeliveredCommit: "d1", Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}})
	if err == nil {
		t.Fatal("stale delivery committed")
	}
}

func TestDoctorRejectsMissingEventDelimiter(t *testing.T) {
	b, _, _ := openProbeBus(t)
	_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
	data, err := b.store.root.ReadFile(eventsFileName)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.store.root.WriteFile(eventsFileName, data[:len(data)-1], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ValidateTraceFile(t.Context()); err == nil {
		t.Fatal("accepted a log that cannot be extended")
	}
}
