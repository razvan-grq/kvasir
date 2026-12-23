package bus_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

// deliverSTM opens STM-1 with the slice H-1 and delivers commit, which starts from c0.
func deliverSTM(t *testing.T, b *bus.Bus, git *fakeGit, commit model.CommitHash) {
	t.Helper()
	ctx := t.Context()
	if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Delegate(ctx, bus.DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k1",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("pkg/**")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	}); err != nil {
		t.Fatal(err)
	}
	c, err := b.Claim(ctx, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	git.addCommit("c0", commit, bus.DiffSummary{TouchedWrite: []string{"pkg/a.go"}, AllChangedFiles: []string{"pkg/a.go"}, SliceFiles: 1, SliceLOC: 5})
	if _, err := b.Deliver(ctx, bus.DeliverRequest{
		ID: "H-1", Actor: "gemini", Epoch: c.ClaimEpoch, DeliveredCommit: commit,
		Evidence: model.DefaultImplementEvidenceFloor,
	}); err != nil {
		t.Fatal(err)
	}
}

func requireLanded(t *testing.T, b *bus.Bus, git *fakeGit, commits ...model.CommitHash) {
	t.Helper()
	h, err := b.Land(t.Context(), "STM-1", "claude")
	if err != nil || h.Status != model.HandoffSettled {
		t.Fatalf("land: %s, %v", h.Status, err)
	}
	snap, err := b.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	head := git.refs["refs/heads/main"]
	stm := snap.Stimuli[0]
	if stm.Status != model.StimulusSettled || stm.PendingHead != nil || stm.LandedCommit == nil || *stm.LandedCommit != head {
		t.Fatalf("stimulus after landing %s: %+v", head, stm)
	}
	for _, c := range commits {
		if ok, _ := git.IsAncestor(t.Context(), c, head); !ok {
			t.Fatalf("landed %s lacks %s", head, c)
		}
	}
}

func TestLandChecksOnceOnCurrentTarget(t *testing.T) {
	t.Parallel()
	b, _, git, runner, dir := openTestBus(t)
	deliverSTM(t, b, git, "c1")
	git.push("other")
	requireLanded(t, b, git, "c1", "other")
	if len(runner.ranCmds) != 1 {
		t.Fatalf("ran the checks %d times, want once", len(runner.ranCmds))
	}
	assertValidTrace(t, dir)
}

func TestLandRefusesWhenTargetMovesDuringChecks(t *testing.T) {
	t.Parallel()
	b, _, git, _, dir := openTestBus(t)
	deliverSTM(t, b, git, "c1")
	git.onMerge = func() {
		git.onMerge = nil
		git.push("pushed")
	}
	before := readBusDir(t, dir)
	if _, err := b.Land(t.Context(), "STM-1", "claude"); bus.ExitCodeOf(err) != bus.ExitConflict {
		t.Fatalf("land over a moved target = %v, want a conflict", err)
	}
	if head := git.refs["refs/heads/main"]; head != "pushed" || !bytes.Equal(before, readBusDir(t, dir)) {
		t.Fatalf("refusal changed the target (%s) or the bus", head)
	}
	requireLanded(t, b, git, "c1", "pushed")
	assertValidTrace(t, dir)
}

func TestFailedLandReworksOnCurrentTarget(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(*fakeGit, *fakeRunner){
		"checks fail":    func(_ *fakeGit, r *fakeRunner) { r.err = errors.New("clashes with other") },
		"merge conflict": func(g *fakeGit, _ *fakeRunner) { g.mergeConflict = true },
	} {
		t.Run(name, func(t *testing.T) {
			b, _, git, runner, dir := openTestBus(t)
			ctx := t.Context()
			deliverSTM(t, b, git, "c1")
			git.push("other")
			fail(git, runner)
			h, err := b.Land(ctx, "STM-1", "claude")
			if err != nil || h.Status != model.HandoffDelivered || h.FailedLandBase == nil || *h.FailedLandBase != "other" {
				t.Fatalf("failed land: %+v, %v", h, err)
			}
			if head := git.refs["refs/heads/main"]; head != "other" {
				t.Fatalf("failed land moved the target to %s", head)
			}
			git.push("later")
			runner.err, git.mergeConflict = nil, false
			if _, err := b.Land(ctx, "STM-1", "claude"); bus.ExitCodeOf(err) != bus.ExitConflict {
				t.Fatalf("repeat without rework = %v, want a conflict", err)
			}
			if _, err := b.Delegate(ctx, bus.DelegateRequest{
				ID: "V-1", Stm: "STM-1", Actor: "claude", DedupeKey: "late", Kind: model.KindVerify, Capability: "core",
				ParentID: new(model.HandoffID("H-1")), ExcludeFamilies: []model.FamilyID{"gemini"}, Priority: model.Priority{CostOfDelay: 1, DurationEst: 1},
			}); bus.ExitCodeOf(err) != bus.ExitConflict || !strings.Contains(err.Error(), "failed to land") {
				t.Fatalf("review of a failed round = %v, want a conflict", err)
			}
			assertLandReplayRules(t, readEvents(t, dir))
			if h, err := b.Rework(ctx, "H-1", "claude"); err != nil || h.BaseCommit != "later" || h.FailedLandBase != nil {
				t.Fatalf("rework base %s, want the current target: %v", h.BaseCommit, err)
			}
			if log := readEvents(t, dir); strings.Count(log, `"land_base":"other"`) != 1 {
				t.Fatalf("log does not name the base that failed:\n%s", log)
			}
			assertValidTrace(t, dir)
		})
	}
}

// assertLandReplayRules takes a log that ends in a failed land and adds events that cannot follow.
func assertLandReplayRules(t *testing.T, log string) {
	t.Helper()
	lines := strings.SplitAfter(strings.TrimSpace(log)+"\n", "\n")
	lines = lines[:len(lines)-1]
	last := lines[len(lines)-1]
	next := strings.Replace(last, fmt.Sprintf(`"seq":%d,`, len(lines)), fmt.Sprintf(`"seq":%d,`, len(lines)+1), 1)
	passed := strings.Replace(last, `"integration_passed":false`, `"integration_passed":true`, 1)
	if next == last || passed == last {
		t.Fatalf("not a failed land: %s", last)
	}
	head := strings.Join(lines[:len(lines)-1], "")
	for name, events := range map[string]string{"second land without rework": log + next, "delivered after passing": head + passed} {
		if err := bus.ValidateTrace(strings.NewReader(events)); err == nil || !strings.Contains(err.Error(), "land of H-1") {
			t.Errorf("replay of a %s = %v, want a land error", name, err)
		}
	}
}

// A check that never ran proves nothing about the slice, so the same land can be retried.
func TestUnrunnableCheckRecordsNoFailure(t *testing.T) {
	t.Parallel()
	b, _, git, runner, dir := openTestBus(t)
	deliverSTM(t, b, git, "c1")
	before := readBusDir(t, dir)
	runner.onRun = func([]string, bool) error { return errors.New("executable file not found") }
	if _, err := b.Land(t.Context(), "STM-1", "claude"); !bus.IsKind(err, bus.KindConfig) {
		t.Fatalf("want a config error, got %v", err)
	}
	if !bytes.Equal(before, readBusDir(t, dir)) {
		t.Fatal("a check that could not run changed the bus")
	}
	runner.onRun = nil
	requireLanded(t, b, git, "c1")
	assertValidTrace(t, dir)
}

func TestStimulusHasOneSlice(t *testing.T) {
	t.Parallel()
	b, _, git, _, _ := openTestBus(t)
	deliverSTM(t, b, git, "c1")
	_, err := b.Delegate(t.Context(), bus.DelegateRequest{
		ID: "H-2", Stm: "STM-1", Actor: "claude", DedupeKey: "k2",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("other/**")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	})
	if bus.ExitCodeOf(err) != bus.ExitConflict || !strings.Contains(err.Error(), "H-1") {
		t.Fatalf("second slice = %v, want a conflict naming H-1", err)
	}
}

func readBusDir(t *testing.T, dir string) []byte {
	t.Helper()
	var out []byte
	for _, name := range []string{"bus.json", "events.jsonl", filepath.Join("stimuli", "STM-1.json"), filepath.Join("handoffs", "H-1.json")} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, raw...)
	}
	return out
}
