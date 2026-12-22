package bus_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func deliverOn(t *testing.T, b *bus.Bus, git *fakeGit, id model.HandoffID, base, commit model.CommitHash) {
	t.Helper()
	file := string(id) + ".go"
	if _, err := b.Delegate(t.Context(), bus.DelegateRequest{
		ID: id, Stm: "STM-1", Actor: "claude", DedupeKey: model.DedupeKey(id), Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry(file)}, Priority: model.Priority{CostOfDelay: 1, DurationEst: 1},
	}); err != nil {
		t.Fatal(err)
	}
	c, err := b.Claim(t.Context(), "gemini")
	if err != nil {
		t.Fatal(err)
	}
	git.addCommit(base, commit, bus.DiffSummary{TouchedWrite: []string{file}, AllChangedFiles: []string{file}, SliceFiles: 1, SliceLOC: 1})
	if _, err := b.Deliver(t.Context(), bus.DeliverRequest{
		ID: id, Actor: "gemini", Epoch: c.ClaimEpoch, DeliveredCommit: commit, Evidence: model.DefaultImplementEvidenceFloor,
	}); err != nil {
		t.Fatal(err)
	}
}

func moveTarget(t *testing.T, git *fakeGit, parent, commit model.CommitHash) {
	t.Helper()
	git.addCommit(parent, commit, bus.DiffSummary{})
	_ = git.UpdateRef(t.Context(), "refs/heads/main", commit)
}

func TestFirstSettleRunsOnCurrentTarget(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		movesAgain bool
		wantRuns   int
	}{
		"target unchanged after settle":   {false, 1},
		"target moves again after settle": {true, 2},
	} {
		t.Run(name, func(t *testing.T) {
			b, _, git, runner, dir := openTestBus(t)
			ctx := t.Context()
			if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
				t.Fatal(err)
			}
			deliverOn(t, b, git, "H-1", "c0", "c1")
			moveTarget(t, git, "c0", "other")
			if h, err := b.Settle(ctx, "H-1", "claude"); err != nil || h.Status != model.HandoffSettled {
				t.Fatalf("settle: %s, %v", h.Status, err)
			}
			if tc.movesAgain {
				moveTarget(t, git, "other", "later")
			}
			if stm, err := b.Land(ctx, "STM-1", "claude"); err != nil || stm.Status != model.StimulusSettled {
				t.Fatalf("land: %s, %v", stm.Status, err)
			}
			if len(runner.ranCmds) != tc.wantRuns {
				t.Fatalf("ran the checks %d times, want %d", len(runner.ranCmds), tc.wantRuns)
			}
			head, _ := git.Head(ctx, "refs/heads/main")
			for _, c := range []model.CommitHash{"c1", "other"} {
				if ok, _ := git.IsAncestor(ctx, c, head); !ok {
					t.Fatalf("landed %s lacks %s", head, c)
				}
			}
			assertValidTrace(t, dir)
		})
	}
}

func TestFailedFirstSettleReworksOnCurrentTarget(t *testing.T) {
	t.Parallel()
	b, _, git, runner, dir := openTestBus(t)
	ctx := t.Context()
	if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
		t.Fatal(err)
	}
	deliverOn(t, b, git, "H-1", "c0", "c1")
	moveTarget(t, git, "c0", "other")
	runner.err = errors.New("clashes with other")
	h, base, err := b.SettleWithBase(ctx, "H-1", "claude")
	if err != nil || base != "other" || h.FailedSettleHead == nil || *h.FailedSettleHead != "c0" {
		t.Fatalf("failed settle on %s: %+v, %v", base, h.FailedSettleHead, err)
	}
	moveTarget(t, git, "other", "later")
	if _, err := b.Settle(ctx, "H-1", "claude"); bus.ExitCodeOf(err) != bus.ExitConflict {
		t.Fatalf("repeat without rework = %v, want a conflict", err)
	}
	if h, err := b.Rework(ctx, "H-1", "claude"); err != nil || h.BaseCommit != "later" {
		t.Fatalf("rework base %s, want the current target: %v", h.BaseCommit, err)
	}
	log, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil || strings.Count(string(log), `"settle_base":"other"`) != 1 {
		t.Fatalf("log does not name the base that failed: %v\n%s", err, log)
	}
	assertValidTrace(t, dir)
}

func TestLaterSettleStaysOnIntegration(t *testing.T) {
	t.Parallel()
	b, _, git, _, _ := openTestBus(t)
	ctx := t.Context()
	if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
		t.Fatal(err)
	}
	deliverOn(t, b, git, "H-1", "c0", "c1")
	if _, err := b.Settle(ctx, "H-1", "claude"); err != nil {
		t.Fatal(err)
	}
	first, _ := git.Head(ctx, "refs/heads/kvasir/STM-1/integration")
	deliverOn(t, b, git, "H-2", first, "c2")
	moveTarget(t, git, "c0", "other")
	if _, err := b.Settle(ctx, "H-2", "claude"); err != nil {
		t.Fatal(err)
	}
	second, _ := git.Head(ctx, "refs/heads/kvasir/STM-1/integration")
	if ok, _ := git.IsAncestor(ctx, first, second); !ok {
		t.Fatal("second settle dropped the first slice")
	}
}

func TestSettleRefusesUnrecordedIntegrationHead(t *testing.T) {
	t.Parallel()
	b, _, git, runner, dir := openTestBus(t)
	ctx := t.Context()
	if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
		t.Fatal(err)
	}
	deliverOn(t, b, git, "H-1", "c0", "c1")
	const ref = "refs/heads/kvasir/STM-1/integration"
	git.addCommit("c0", "by-hand", bus.DiffSummary{})
	_ = git.UpdateRef(ctx, ref, "by-hand")
	before, _ := b.Status(ctx)
	if _, err := b.Settle(ctx, "H-1", "claude"); bus.ExitCodeOf(err) != bus.ExitConflict {
		t.Fatalf("settle = %v, want a conflict", err)
	}
	after, _ := b.Status(ctx)
	if head, _ := git.Head(ctx, ref); head != "by-hand" || len(runner.ranCmds) != 0 {
		t.Fatalf("integration head = %s after %d checks", head, len(runner.ranCmds))
	}
	if !reflect.DeepEqual(before.Handoffs, after.Handoffs) || before.Bus.Seq != after.Bus.Seq {
		t.Fatalf("refusal changed the bus: %+v -> %+v", before, after)
	}
	assertValidTrace(t, dir)
}
