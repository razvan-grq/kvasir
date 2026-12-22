package bus

import (
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func deliverSlice(t *testing.T, b *Bus, g *probeGit, h model.Handoff, commit model.CommitHash) {
	t.Helper()
	g.diffWrite = []string{string(h.ID) + ".go"}
	_, err := b.Deliver(t.Context(), DeliverRequest{ID: h.ID, Actor: "gemini", Epoch: h.ClaimEpoch, DeliveredCommit: commit, Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReworkAfterPeerLanding(t *testing.T) {
	b, _, g := openProbeBus(t)
	ctx := t.Context()
	a := claimFixture(t, b, "H-1")
	h := claimFixture(t, b, "H-2")
	deliverSlice(t, b, g, a, "a")
	deliverSlice(t, b, g, h, "b")
	if _, err := b.Land(ctx, a.Stm, "claude"); err != nil {
		t.Fatal(err)
	}
	peer := g.heads["refs/heads/main"]
	g.conflict = true
	red, err := b.Land(ctx, h.Stm, "claude")
	if err != nil || red.FailedLandBase == nil || *red.FailedLandBase != peer {
		t.Fatalf("expected a land that failed on %s: %+v, %v", peer, red.FailedLandBase, err)
	}
	ready, err := b.Rework(ctx, h.ID, "claude")
	if err != nil || ready.BaseCommit != peer || ready.DeliveredCommit == nil || *ready.DeliveredCommit != "b" {
		t.Fatalf("base %s want %s and prior b, err %v", ready.BaseCommit, peer, err)
	}
	checkAdvancedDelivery(t, b, g, peer)
}

func checkAdvancedDelivery(t *testing.T, b *Bus, g *probeGit, peer model.CommitHash) {
	t.Helper()
	h, err := b.Claim(t.Context(), "gemini")
	if err != nil {
		t.Fatal(err)
	}
	req := DeliverRequest{ID: h.ID, Actor: "gemini", Epoch: h.ClaimEpoch, DeliveredCommit: "fix", Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}}
	g.diffWrite = []string{"H-2.go"}
	for _, base := range []model.CommitHash{"b", peer} {
		key := string(base) + "->fix"
		g.ancestors[key] = false
		if _, err := b.Deliver(t.Context(), req); !IsKind(err, KindConflict) {
			t.Fatalf("lost ancestry %s: %v", base, err)
		}
		g.ancestors[key] = true
	}
	g.diffWrite = []string{"H-1.go"}
	if _, err := b.Deliver(t.Context(), req); !IsKind(err, KindConflict) {
		t.Fatalf("accepted peer edit: %v", err)
	}
	deliverSlice(t, b, g, h, "fix")
	if _, err := b.ValidateTraceFile(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestResetTranslatesLiveDeadlines(t *testing.T) {
	b, clock, _ := openProbeBus(t)
	ctx := t.Context()
	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	const jump = int64(24 * 60 * 60 * 1e9)
	clock.now += jump
	claimed := claimFixture(t, b, "H-1")
	h := claimFixture(t, b, "H-2")
	ready, err := b.Release(ctx, h.ID, "gemini", h.ClaimEpoch, 0)
	if err != nil {
		t.Fatal(err)
	}
	clock.now -= jump
	if _, err := b.Reset(ctx, model.ActorHuman); err != nil {
		t.Fatal(err)
	}
	live, err := b.store.loadHandoff(claimed.ID)
	if err != nil || *live.LeaseExpiresAtNs != *claimed.LeaseExpiresAtNs-jump || *live.ClaimedAtNs != *claimed.ClaimedAtNs-jump {
		t.Errorf("stranded lease: %v, %v", live.LeaseExpiresAtNs, err)
	}
	next, err := b.store.loadHandoff(ready.ID)
	if err != nil || next.ReadyAfterNs != ready.ReadyAfterNs-jump {
		t.Errorf("stranded ready deadline: %d %v", next.ReadyAfterNs, err)
	}
	if _, err := b.ValidateTraceFile(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestProtocol13TraceChecks(t *testing.T) {
	b, clock, _ := openProbeBus(t)
	ctx := t.Context()
	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	h := claimFixture(t, b, "H-1")
	clock.now -= 50
	if _, err := b.Reset(ctx, model.ActorHuman); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Renew(ctx, h.ID, "gemini", h.ClaimEpoch); err != nil {
		t.Fatal(err)
	}
	events, err := b.store.readEvents()
	if err != nil {
		t.Fatal(err)
	}
	last := len(events) - 1
	if events[last-1].ClockShiftNs == nil || *events[last-1].ClockShiftNs != 50 {
		t.Fatal("missing recorded shift")
	}
	events[last].TsNs--
	rejectTrace(t, events)
	events[last-1].ClockShiftNs = nil // Same regression permitted after a 0.1.2 reset.
	acceptLegacyTrace(t, events)
	events[last].ReworkBase = "not-a-rework"
	rejectTrace(t, events)
}

func TestResetTranslatesWakeGrace(t *testing.T) {
	b, clock, _ := openProbeBus(t)
	ctx := t.Context()
	old := clock.now
	clock.now += 24 * 60 * 60 * 1e9
	if _, err := b.Halt(ctx, "claude", nil, "jump"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Resume(ctx, model.ActorHuman, model.ModeCruise, true, "recovered"); err != nil {
		t.Fatal(err)
	}
	clock.now = old
	state, err := b.Reset(ctx, model.ActorHuman)
	if err != nil || state.ResumedAtNs != old {
		t.Fatalf("wake grace stranded at %d: %v", state.ResumedAtNs, err)
	}
}
