package bus_test

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

type dstOpKind int

const (
	opDelegate dstOpKind = iota
	opClaim
	opRenew
	opDeliver
	opRelease
	opFail
	opSettle
	opRework
	opLand
	opHalt
	opResume
	opAdvanceClock
	opReset
)

type dstStep struct {
	kind   dstOpKind
	actor  model.FamilyID
	slice  int
	commit int
	secs   int64
}

func (s dstStep) String() string {
	names := []string{
		"delegate", "claim", "renew", "deliver", "release", "fail",
		"settle", "rework", "land", "halt", "resume", "tick", "reset",
	}
	return fmt.Sprintf("%s(actor=%s,slice=%d,c=%d,s=%d)", names[s.kind], s.actor, s.slice, s.commit, s.secs)
}

func generateDSTSteps(rng *rand.Rand, n int) []dstStep {
	fams := []model.FamilyID{"gemini", "claude", "codex"}
	steps := make([]dstStep, 0, n)
	for i := range n {
		steps = append(steps, dstStep{
			kind:   dstOpKind(rng.IntN(13)),
			actor:  fams[rng.IntN(len(fams))],
			slice:  rng.IntN(3),
			commit: i + 1,
			secs:   int64(20 + rng.IntN(120)),
		})
	}
	return steps
}

// shrinkSteps is the ~15-line greedy slice-deletion shrinker (go-property-and-trace-testing Layer 2).
func shrinkSteps(steps []dstStep, fails func([]dstStep) bool) []dstStep {
	cur := append([]dstStep(nil), steps...)
	for i := 0; i < len(cur); {
		cand := append(append([]dstStep(nil), cur[:i]...), cur[i+1:]...)
		if fails(cand) {
			cur = cand
			continue
		}
		i++
	}
	return cur
}

func runDSTSequence(t *testing.T, steps []dstStep) error {
	dir := filepath.Join(t.TempDir(), ".kvasir")
	clk := newFakeClock(1_000_000_000_000)
	git := newFakeGit("c0")
	b, err := bus.Open(dir, bus.Options{
		Clock:        clk,
		Git:          git,
		ConfigLoader: fakeConfigLoader{cfg: defaultTestConfig()},
		Runner:       &fakeRunner{},
		LockWait:     200 * time.Millisecond,
	})
	if err != nil {
		return err
	}
	defer func() { _ = b.Close() }()

	ctx := t.Context()
	if _, err := b.Init(ctx, "main"); err != nil {
		return err
	}
	if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
		return err
	}
	return replayAndCheckDST(ctx, b, clk, git, dir, steps)
}

func replayAndCheckDST(
	ctx context.Context,
	b *bus.Bus,
	clk *fakeClock,
	git *fakeGit,
	dir string,
	steps []dstStep,
) error {
	prevStatus := map[model.HandoffID]model.HandoffStatus{}
	prevEpoch := map[model.HandoffID]model.ClaimEpoch{}
	for _, st := range steps {
		applyDSTStep(ctx, b, clk, git, st)
		snap, err := b.Status(ctx)
		if err != nil {
			return fmt.Errorf("status failed after %s: %w", st, err)
		}
		if err := checkDSTInvariants(snap, prevStatus, prevEpoch); err != nil {
			return fmt.Errorf("invariant failed after %s: %w", st, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		return err
	}
	return bus.ValidateTrace(bytes.NewReader(data))
}

var dstHandlers = map[dstOpKind]func(context.Context, *bus.Bus, *fakeClock, *fakeGit, model.HandoffID, dstStep){
	opDelegate: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, hid model.HandoffID, st dstStep) {
		_, _ = b.Delegate(ctx, bus.DelegateRequest{
			ID: hid, Stm: "STM-1", Actor: "claude",
			DedupeKey:  model.DedupeKey(fmt.Sprintf("k-%d", st.slice)),
			Kind:       model.KindImplement,
			Capability: "core",
			WriteScope: []model.ScopeEntry{model.MustParseScopeEntry(fmt.Sprintf("pkg/s%d.go", st.slice))},
			Priority:   model.Priority{CostOfDelay: 1 + st.slice, DurationEst: 1},
		})
	},
	opClaim: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, _ model.HandoffID, st dstStep) {
		_, _ = b.Claim(ctx, st.actor)
	},
	opRenew: applyDSTRenew,
	opDeliver: func(ctx context.Context, b *bus.Bus, _ *fakeClock, git *fakeGit, hid model.HandoffID, st dstStep) {
		applyDSTDeliver(ctx, b, git, hid, st)
	},
	opRelease: applyDSTRelease,
	opFail:    applyDSTFail,
	opSettle: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, hid model.HandoffID, _ dstStep) {
		_, _ = b.Settle(ctx, hid, "claude")
	},
	opRework: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, hid model.HandoffID, _ dstStep) {
		_, _ = b.Rework(ctx, hid, "claude")
	},
	opLand: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, _ model.HandoffID, _ dstStep) {
		_, _ = b.Land(ctx, "STM-1", "claude")
	},
	opHalt: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, _ model.HandoffID, st dstStep) {
		_, _ = b.Halt(ctx, st.actor, nil, "dst")
	},
	opResume: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, _ model.HandoffID, _ dstStep) {
		_, _ = b.Resume(ctx, model.ActorHuman, model.ModeCruise, true, "dst")
	},
	opAdvanceClock: func(_ context.Context, _ *bus.Bus, clk *fakeClock, _ *fakeGit, _ model.HandoffID, st dstStep) {
		clk.Advance(time.Duration(st.secs) * time.Second)
	},
	opReset: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, _ model.HandoffID, _ dstStep) {
		_, _ = b.Reset(ctx, model.ActorHuman)
	},
}

func applyDSTStep(ctx context.Context, b *bus.Bus, clk *fakeClock, git *fakeGit, st dstStep) {
	hid := model.HandoffID(fmt.Sprintf("H-%d", st.slice))
	if fn, ok := dstHandlers[st.kind]; ok {
		fn(ctx, b, clk, git, hid, st)
	}
}

func applyDSTRenew(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, hid model.HandoffID, st dstStep) {
	if snap, err := b.Status(ctx); err == nil {
		if h := findByID(snap.Handoffs, hid); h != nil {
			_, _ = b.Renew(ctx, hid, st.actor, h.ClaimEpoch)
		}
	}
}

func applyDSTRelease(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, hid model.HandoffID, st dstStep) {
	if snap, err := b.Status(ctx); err == nil {
		if h := findByID(snap.Handoffs, hid); h != nil {
			_, _ = b.Release(ctx, hid, st.actor, h.ClaimEpoch, 5)
		}
	}
}

func applyDSTFail(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, hid model.HandoffID, st dstStep) {
	if snap, err := b.Status(ctx); err == nil {
		if h := findByID(snap.Handoffs, hid); h != nil {
			_, _ = b.Fail(ctx, hid, st.actor, h.ClaimEpoch)
		}
	}
}

func applyDSTDeliver(ctx context.Context, b *bus.Bus, git *fakeGit, hid model.HandoffID, st dstStep) {
	snap, err := b.Status(ctx)
	if err != nil {
		return
	}
	h := findByID(snap.Handoffs, hid)
	if h == nil || h.Status != model.HandoffClaimed {
		return
	}
	parent := h.BaseCommit
	if h.DeliveredCommit != nil {
		parent = *h.DeliveredCommit
	}
	cmt := model.CommitHash(fmt.Sprintf("c-%d-%d", st.slice, st.commit))
	rel := fmt.Sprintf("pkg/s%d.go", st.slice)
	git.addCommit(parent, cmt, bus.DiffSummary{
		TouchedWrite:    []string{rel},
		AllChangedFiles: []string{rel},
		SliceFiles:      1,
		SliceLOC:        5,
	})
	_, _ = b.Deliver(ctx, bus.DeliverRequest{
		ID: hid, Actor: st.actor, Epoch: h.ClaimEpoch,
		DeliveredCommit: cmt, Evidence: model.DefaultImplementEvidenceFloor,
	})
}

func checkDSTInvariants(
	snap bus.Snapshot,
	prevStatus map[model.HandoffID]model.HandoffStatus,
	prevEpoch map[model.HandoffID]model.ClaimEpoch,
) error {
	for i := range snap.Handoffs {
		h := snap.Handoffs[i]
		// L14: ready records always have claimed_by == null.
		if h.Status == model.HandoffReady && h.ClaimedBy != nil {
			return fmt.Errorf("ready handoff %s has non-nil claimed_by %q", h.ID, *h.ClaimedBy)
		}
		// KV-22: terminals are absorbing and claim_epoch is monotonic.
		if prev, ok := prevStatus[h.ID]; ok && prev.IsTerminal() && h.Status != prev {
			return fmt.Errorf("terminal handoff %s transitioned %s -> %s", h.ID, prev, h.Status)
		}
		if pe, ok := prevEpoch[h.ID]; ok && h.ClaimEpoch < pe {
			return fmt.Errorf("handoff %s epoch regressed %d -> %d", h.ID, pe, h.ClaimEpoch)
		}
		prevStatus[h.ID] = h.Status
		prevEpoch[h.ID] = h.ClaimEpoch
	}
	return nil
}

func findByID(all []model.Handoff, id model.HandoffID) *model.Handoff {
	for i := range all {
		if all[i].ID == id {
			return &all[i]
		}
	}
	return nil
}

// TestStatefulModelDST exercises 25 seeded multi-actor sequences against the real *os.Root bus
// with the built-in ~15-line greedy slice-deletion shrinker and KV-25 trace conformance check.
func TestStatefulModelDST(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 25; seed++ {
		rng := rand.New(rand.NewPCG(seed, 42))
		steps := generateDSTSteps(rng, 24)
		if err := runDSTSequence(t, steps); err != nil {
			minSteps := shrinkSteps(steps, func(cand []dstStep) bool {
				return runDSTSequence(t, cand) != nil
			})
			t.Fatalf("DST seed=%d failed: %v\nminimized (%d/%d steps): %v", seed, err, len(minSteps), len(steps), minSteps)
		}
	}
}
