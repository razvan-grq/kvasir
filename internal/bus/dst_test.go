package bus_test

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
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
	opReview
	opRelease
	opFail
	opRework
	opLand
	opPush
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
		"delegate", "claim", "renew", "deliver", "review", "release", "fail",
		"rework", "land", "push", "halt", "resume", "tick", "reset",
	}
	return fmt.Sprintf("%s(actor=%s,slice=%d,c=%d,s=%d)", names[s.kind], s.actor, s.slice, s.commit, s.secs)
}

// dstWeights keeps halts and lost claims rare, so that sequences get as far as landing.
var dstWeights = map[dstOpKind]int{
	opDelegate: 6, opClaim: 8, opRenew: 2, opDeliver: 10, opReview: 5, opRelease: 1, opFail: 1,
	opRework: 2, opLand: 10, opPush: 2, opHalt: 1, opResume: 4, opAdvanceClock: 2, opReset: 1,
}

func dstMix() []dstOpKind {
	var mix []dstOpKind
	for kind := opDelegate; kind <= opReset; kind++ {
		mix = append(mix, slices.Repeat([]dstOpKind{kind}, dstWeights[kind])...)
	}
	return mix
}

func generateDSTSteps(rng *rand.Rand, n int) []dstStep {
	fams := []model.FamilyID{"gemini", "claude", "codex"}
	mix := dstMix()
	steps := make([]dstStep, 0, n)
	for i := range n {
		steps = append(steps, dstStep{
			kind:   mix[rng.IntN(len(mix))],
			actor:  fams[rng.IntN(len(fams))],
			slice:  rng.IntN(3),
			commit: i + 1,
			secs:   int64(20 + rng.IntN(120)),
		})
	}
	return steps
}

// shrinkSteps is the ~15-line greedy slice-deletion shrinker.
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

func runDSTSequence(t *testing.T, steps []dstStep, lands map[bool]int) error {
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
	for _, stm := range []model.StimulusID{"STM-0", "STM-1", "STM-2"} {
		if _, err := b.OpenStimulus(ctx, stm, "claude"); err != nil {
			return err
		}
	}
	return replayAndCheckDST(ctx, b, clk, git, dir, steps, lands)
}

func replayAndCheckDST(
	ctx context.Context,
	b *bus.Bus,
	clk *fakeClock,
	git *fakeGit,
	dir string,
	steps []dstStep,
	lands map[bool]int,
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
		if err := checkDSTLandings(ctx, snap, git); err != nil {
			return fmt.Errorf("invariant failed after %s: %w", st, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		return err
	}
	for _, passed := range []bool{true, false} {
		lands[passed] += bytes.Count(data, fmt.Appendf(nil, `"integration_passed":%t`, passed))
	}
	return bus.ValidateTrace(bytes.NewReader(data))
}

var dstHandlers = map[dstOpKind]func(context.Context, *bus.Bus, *fakeClock, *fakeGit, model.HandoffID, dstStep){
	opDelegate: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, hid model.HandoffID, st dstStep) {
		_, _ = b.Delegate(ctx, bus.DelegateRequest{
			ID: hid, Stm: dstStimulus(st), Actor: "claude",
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
	opReview:  applyDSTReview,
	opRelease: applyDSTRelease,
	opFail:    applyDSTFail,
	opRework: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, hid model.HandoffID, _ dstStep) {
		_, _ = b.Rework(ctx, hid, "claude")
	},
	opLand: func(ctx context.Context, b *bus.Bus, _ *fakeClock, git *fakeGit, _ model.HandoffID, st dstStep) {
		// A third of the lands conflict, and a third see a push arrive during the checks.
		git.mergeConflict = st.secs%3 == 0
		if st.secs%3 == 1 {
			git.onMerge = func() { git.push(model.CommitHash(fmt.Sprintf("push-%d", st.commit))) }
		}
		_, _ = b.Land(ctx, dstStimulus(st), "claude")
		git.mergeConflict, git.onMerge = false, nil
	},
	opPush: func(_ context.Context, _ *bus.Bus, _ *fakeClock, git *fakeGit, _ model.HandoffID, st dstStep) {
		git.push(model.CommitHash(fmt.Sprintf("push-%d", st.commit)))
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

func dstStimulus(st dstStep) model.StimulusID {
	return model.StimulusID(fmt.Sprintf("STM-%d", st.slice))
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
	// Mostly the holder delivers, sometimes another family tries.
	actor := *h.ClaimedBy
	if st.secs%5 == 0 {
		actor = st.actor
	}
	_, _ = b.Deliver(ctx, bus.DeliverRequest{
		ID: hid, Actor: actor, Epoch: h.ClaimEpoch,
		DeliveredCommit: cmt, Evidence: model.DefaultImplementEvidenceFloor,
	})
}

// applyDSTReview approves a delivered slice, unless the claim gets other work.
func applyDSTReview(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, hid model.HandoffID, st dstStep) {
	snap, err := b.Status(ctx)
	if err != nil {
		return
	}
	h := findByID(snap.Handoffs, hid)
	if h == nil || h.Status != model.HandoffDelivered {
		return
	}
	author, reviewer := *h.ClaimedBy, model.FamilyID("codex")
	if author == reviewer {
		reviewer = "gemini"
	}
	id := model.HandoffID(fmt.Sprintf("V-%d", st.commit))
	_, _ = b.Delegate(ctx, bus.DelegateRequest{
		ID: id, Stm: h.Stm, Actor: "claude", DedupeKey: model.DedupeKey(id), Kind: model.KindVerify, Capability: "core",
		ParentID: &hid, ExcludeFamilies: []model.FamilyID{author}, Priority: model.Priority{CostOfDelay: 9, DurationEst: 1},
	})
	if r, err := b.Claim(ctx, reviewer); err == nil && r.ID == id {
		_, _ = b.Deliver(ctx, bus.DeliverRequest{
			ID: id, Actor: reviewer, Epoch: r.ClaimEpoch, DeliveredCommit: *h.DeliveredCommit,
			Verdict: new(model.VerdictApprove), Evidence: model.DefaultImplementEvidenceFloor,
		})
	}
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

// checkDSTLandings checks that the target keeps every push and holds exactly the settled stimuli.
func checkDSTLandings(ctx context.Context, snap bus.Snapshot, git *fakeGit) error {
	target := git.refs["refs/heads/main"]
	for _, pushed := range git.pushed {
		if ok, _ := git.IsAncestor(ctx, pushed, target); !ok {
			return fmt.Errorf("target lost outside push %s", pushed)
		}
	}
	settled := map[model.StimulusID]bool{}
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		if h.Status != model.HandoffSettled {
			continue
		}
		settled[h.Stm] = true
		if ok, _ := git.IsAncestor(ctx, *h.DeliveredCommit, target); !ok {
			return fmt.Errorf("landed %s is not on the target", h.ID)
		}
	}
	for _, stm := range snap.Stimuli {
		if (stm.Status == model.StimulusSettled) != settled[stm.ID] {
			return fmt.Errorf("stimulus %s is %s while its slice settled=%v", stm.ID, stm.Status, settled[stm.ID])
		}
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

// TestStatefulModelDST exercises 25 seeded multi-actor sequences on three stimuli against the real *os.Root bus
// with the built-in ~15-line greedy slice-deletion shrinker and KV-25 trace conformance check.
func TestStatefulModelDST(t *testing.T) {
	t.Parallel()
	lands := map[bool]int{}
	for seed := uint64(1); seed <= 25; seed++ {
		rng := rand.New(rand.NewPCG(seed, 42))
		steps := generateDSTSteps(rng, 100)
		if err := runDSTSequence(t, steps, lands); err != nil {
			minSteps := shrinkSteps(steps, func(cand []dstStep) bool {
				return runDSTSequence(t, cand, lands) != nil
			})
			t.Fatalf("DST seed=%d failed: %v\nminimized (%d/%d steps): %v", seed, err, len(minSteps), len(steps), minSteps)
		}
	}
	if lands[true] < 5 || lands[false] < 5 {
		t.Fatalf("sequences reached too few lands to prove anything: %v", lands)
	}
}
