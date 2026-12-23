package bus_test

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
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
	opVendor
	opAsk
	opAnswer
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
		"rework", "land", "push", "halt", "resume", "tick", "reset", "vendor", "ask", "answer",
	}
	return fmt.Sprintf("%s(actor=%s,slice=%d,c=%d,s=%d)", names[s.kind], s.actor, s.slice, s.commit, s.secs)
}

// dstWeights keeps halts and lost claims rare, so that sequences get as far as landing.
var dstWeights = map[dstOpKind]int{
	opDelegate: 6, opClaim: 10, opRenew: 2, opDeliver: 12, opReview: 36, opRelease: 1, opFail: 1,
	opRework: 2, opLand: 8, opPush: 2, opHalt: 1, opResume: 12, opAdvanceClock: 2, opReset: 1, opVendor: 12, opAsk: 2, opAnswer: 12,
}

func dstMix() []dstOpKind {
	var mix []dstOpKind
	for kind := opDelegate; kind <= opAnswer; kind++ {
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

// dstCounts tells whether the sequences got far enough to prove anything.
type dstCounts struct{ passed, failed, complexLands, answers int }

func runDSTSequence(t *testing.T, steps []dstStep, counts *dstCounts) error {
	dir := filepath.Join(t.TempDir(), ".kvasir")
	clk := newFakeClock(1_000_000_000_000)
	git, cfg := newFakeGit("c0"), defaultTestConfig()
	b, err := bus.Open(dir, bus.Options{
		Clock:        clk,
		Git:          git,
		ConfigLoader: fakeConfigLoader{cfg: cfg},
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
	return replayAndCheckDST(ctx, b, clk, git, cfg, dir, steps, counts)
}

func replayAndCheckDST(
	ctx context.Context,
	b *bus.Bus,
	clk *fakeClock,
	git *fakeGit,
	cfg model.Config,
	dir string,
	steps []dstStep,
	counts *dstCounts,
) error {
	prevStatus := map[model.HandoffID]model.HandoffStatus{}
	prevEpoch := map[model.HandoffID]model.ClaimEpoch{}
	vendors := map[model.HandoffID]model.Vendor{}
	for _, st := range steps {
		if st.kind == opVendor {
			changeDSTVendor(cfg, st)
		}
		applyDSTStep(ctx, b, clk, git, st)
		snap, err := b.Status(ctx)
		if err != nil {
			return fmt.Errorf("status failed after %s: %w", st, err)
		}
		for _, h := range snap.Handoffs {
			if h.ClaimEpoch != prevEpoch[h.ID] {
				if h.ClaimedBy != nil {
					vendors[h.ID] = cfg.Families[*h.ClaimedBy].Vendor
				}
			}
		}
		if err := checkDSTSecondReviews(snap, vendors); err != nil {
			return fmt.Errorf("invariant failed after %s: %w", st, err)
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
	counts.passed += bytes.Count(data, []byte(`"integration_passed":true`))
	counts.failed += bytes.Count(data, []byte(`"integration_passed":false`))
	counts.answers += bytes.Count(data, []byte(`"verb":"answer"`))
	if snap, err := b.Status(ctx); err == nil {
		for _, h := range snap.Handoffs {
			if h.Kind == model.KindImplement && h.Status == model.HandoffSettled && h.Complex {
				counts.complexLands++
			}
		}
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
			Complex:    st.secs%2 == 0,
		})
	},
	opClaim: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, _ model.HandoffID, st dstStep) {
		_, _ = b.Claim(ctx, st.actor)
	},
	opRenew: applyDSTRenew,
	opDeliver: func(ctx context.Context, b *bus.Bus, _ *fakeClock, git *fakeGit, hid model.HandoffID, st dstStep) {
		applyDSTDeliver(ctx, b, git, hid, st)
	},
	opReview: applyDSTReview,
	opAsk: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, _ model.HandoffID, st dstStep) {
		snap, _ := b.Status(ctx)
		for _, h := range snap.Handoffs {
			if h.Status == model.HandoffClaimed && *h.ClaimedBy == st.actor {
				_, _ = b.Ask(ctx, bus.AskRequest{ID: h.ID, Actor: st.actor, Epoch: h.ClaimEpoch, Text: "which?"})
				return
			}
		}
	},
	opAnswer: func(ctx context.Context, b *bus.Bus, _ *fakeClock, _ *fakeGit, _ model.HandoffID, _ dstStep) {
		snap, _ := b.Status(ctx)
		for _, h := range snap.Handoffs {
			if h.Status == model.HandoffAsked {
				_, _ = b.Answer(ctx, bus.AnswerRequest{ID: h.ID, Actor: model.ActorHuman, Epoch: h.ClaimEpoch, Text: "this one"})
				return
			}
		}
	},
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

// applyDSTReview moves the reviews of a delivered slice one step on: ask for the next one,
// claim it as whichever family the step names, or deliver it.
func applyDSTReview(ctx context.Context, b *bus.Bus, _ *fakeClock, git *fakeGit, hid model.HandoffID, st dstStep) {
	snap, err := b.Status(ctx)
	if err != nil {
		return
	}
	h := findByID(snap.Handoffs, hid)
	if h == nil || h.Status != model.HandoffDelivered {
		return
	}
	for _, r := range snap.Handoffs {
		if r.ParentID == nil || *r.ParentID != hid || r.Round != h.Round {
			continue
		}
		if r.Status == model.HandoffReady {
			_, _ = b.Claim(ctx, st.actor)
			return
		}
		if r.Status == model.HandoffClaimed {
			verdict := model.VerdictApprove
			if st.secs%6 == 0 {
				verdict = model.VerdictReject
			}
			cmt := model.CommitHash(fmt.Sprintf("r-%d", st.commit))
			git.addCommit(*h.DeliveredCommit, cmt, bus.DiffSummary{AddedOnly: true})
			_, _ = b.Deliver(ctx, bus.DeliverRequest{
				ID: r.ID, Actor: *r.ClaimedBy, Epoch: r.ClaimEpoch, DeliveredCommit: cmt,
				Verdict: &verdict, Evidence: model.DefaultImplementEvidenceFloor,
			})
			return
		}
	}
	kind := model.KindVerify
	if h.ChildBudget < 2 {
		kind = model.KindTiebreak
	}
	id := model.HandoffID(fmt.Sprintf("R-%d", st.commit))
	_, _ = b.Delegate(ctx, bus.DelegateRequest{
		ID: id, Stm: h.Stm, Actor: "claude", DedupeKey: model.DedupeKey(id), Kind: kind, Capability: "core",
		ParentID: &hid, Priority: model.Priority{CostOfDelay: 9, DurationEst: 1},
	})
}

// changeDSTVendor moves a family to another vendor, as a landed config change does. It keeps
// the config valid, because the bus refuses to run on any other.
func changeDSTVendor(cfg model.Config, st dstStep) {
	fam := cfg.Families[st.actor]
	old := fam
	fam.Vendor = []model.Vendor{"anthropic", "openai", "google"}[st.secs%3]
	cfg.Families[st.actor] = fam
	if cfg.Validate("main") != nil {
		cfg.Families[st.actor] = old
	}
}

// checkDSTSecondReviews checks every landed complex change against vendors, which the test
// itself noted at each claim.
func checkDSTSecondReviews(snap bus.Snapshot, vendors map[model.HandoffID]model.Vendor) error {
	for _, h := range snap.Handoffs {
		if h.Kind != model.KindImplement || h.Status != model.HandoffSettled || !h.Complex {
			continue
		}
		i := slices.IndexFunc(snap.Handoffs, func(r model.Handoff) bool {
			return r.Kind == model.KindTiebreak && *r.ParentID == h.ID && r.Round == h.Round && r.Status == model.HandoffSettled && *r.Verdict == model.VerdictApprove
		})
		if i < 0 {
			return fmt.Errorf("complex %s landed without an approving second review", h.ID)
		}
		if second := snap.Handoffs[i]; vendors[second.ID] == vendors[h.ID] {
			return fmt.Errorf("complex %s landed with a second review %s from its own vendor %q", h.ID, second.ID, vendors[h.ID])
		}
	}
	return nil
}

func checkDSTInvariants(
	snap bus.Snapshot,
	prevStatus map[model.HandoffID]model.HandoffStatus,
	prevEpoch map[model.HandoffID]model.ClaimEpoch,
) error {
	for i := range snap.Handoffs {
		h := snap.Handoffs[i]
		// Ready records always have claimed_by == null.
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
		if h.Status != model.HandoffSettled || h.Kind != model.KindImplement {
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

// TestStatefulModelDST runs seeded random sequences of several families on three stimuli against
// the real bus and its files. Families change vendor on the way. It checks every step and the
// final trace, and shrinks a failing sequence.
func TestStatefulModelDST(t *testing.T) {
	t.Parallel()
	const seeds, length = 64, 260
	counts, failures := make([]dstCounts, seeds), make([]string, seeds)
	var wg sync.WaitGroup
	for i := range seeds {
		wg.Go(func() {
			steps := generateDSTSteps(rand.New(rand.NewPCG(uint64(i+1), 42)), length)
			if err := runDSTSequence(t, steps, &counts[i]); err != nil {
				var ignored dstCounts
				minSteps := shrinkSteps(steps, func(cand []dstStep) bool { return runDSTSequence(t, cand, &ignored) != nil })
				failures[i] = fmt.Sprintf("seed %d: %v\nminimized (%d/%d steps): %v", i+1, err, len(minSteps), len(steps), minSteps)
			}
		})
	}
	wg.Wait()
	var total dstCounts
	for i, c := range counts {
		if failures[i] != "" {
			t.Fatal(failures[i])
		}
		total.passed, total.failed, total.complexLands = total.passed+c.passed, total.failed+c.failed, total.complexLands+c.complexLands
		total.answers += c.answers
	}
	if total.passed < 5 || total.failed < 5 || total.complexLands < 5 || total.answers < 20 {
		t.Fatalf("sequences reached too few lands to prove anything: %+v", total)
	}
	t.Logf("%+v", total)
}
