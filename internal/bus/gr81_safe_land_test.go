package bus_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func setupGR81SettledBus(t *testing.T) (*bus.Bus, *fakeGit, string) {
	t.Helper()
	b, _, git, _, dir := openTestBus(t)
	ctx := t.Context()
	if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Delegate(ctx, bus.DelegateRequest{
		Stm: "STM-1", ID: "H-1", DedupeKey: "d1", Kind: model.KindImplement,
		Capability: "core", WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("app.go")},
		Priority: model.Priority{CostOfDelay: 10, DurationEst: 1},
		Actor:    "claude",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Claim(ctx, "gemini"); err != nil {
		t.Fatal(err)
	}
	git.addCommit("c0", "c1", bus.DiffSummary{TouchedWrite: []string{"app.go"}, AllChangedFiles: []string{"app.go"}, SliceFiles: 1, SliceLOC: 2})
	if _, err := b.Deliver(ctx, bus.DeliverRequest{
		ID: "H-1", Actor: "gemini", Epoch: 1, DeliveredCommit: "c1",
		Evidence: model.DefaultImplementEvidenceFloor,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Settle(ctx, "H-1", "claude"); err != nil {
		t.Fatal(err)
	}
	return b, git, dir
}

func TestGR81LandRefusesCheckedOutAndRetries(t *testing.T) {
	ctx := t.Context()
	b, git, dir := setupGR81SettledBus(t)
	wt := "/tmp/my worktree with spaces"
	git.checkedOut = map[string][]string{"refs/heads/main": {wt}}

	_, err := b.Land(ctx, "STM-1", "claude")
	if bus.ExitCodeOf(err) != bus.ExitConflict || !strings.Contains(err.Error(), "refs/heads/main") || !strings.Contains(err.Error(), wt) {
		t.Fatalf("expected KV-19 conflict naming target and worktree, got %v", err)
	}
	assertGR81ActiveUnchanged(t, b, git, dir, "c0", "m1")

	// Free target branch -> retry same stimulus succeeds with single land event.
	delete(git.checkedOut, "refs/heads/main")
	landed, err := b.Land(ctx, "STM-1", "claude")
	if err != nil || landed.Status != model.StimulusSettled {
		t.Fatalf("expected retry land to succeed, got stm=%+v err=%v", landed, err)
	}
	if got := git.refs["refs/heads/main"]; got != "m1" {
		t.Fatalf("expected target at m1, got %s", got)
	}
	assertLandEventCount(t, dir, 1)
	assertValidTrace(t, dir)
}

func TestGR81LandRefusesAttachDuringTestsAndInspectionErr(t *testing.T) {
	ctx := t.Context()
	b, git, dir := setupGR81SettledBus(t)
	// Make target divergent so Land runs unlocked sync merge + tests.
	git.addCommit("c0", "t1", bus.DiffSummary{TouchedWrite: []string{"other.go"}})
	git.refs["refs/heads/main"] = "t1"
	git.onMerge = func() {
		git.mu.Lock()
		git.checkedOut = map[string][]string{"refs/heads/main": {"/tmp/attached during merge"}}
		git.mu.Unlock()
	}

	if _, err := b.Land(ctx, "STM-1", "claude"); err == nil || !strings.Contains(err.Error(), "attached during merge") {
		t.Fatalf("expected refusal when target attached during merge, got %v", err)
	}
	assertGR81ActiveUnchanged(t, b, git, dir, "t1", "m1")

	// Inspection error fails safely without moving ref or persisting pending_head.
	git.onMerge = nil
	git.wtErr = errors.New("git worktree list failed")
	if _, err := b.Land(ctx, "STM-1", "claude"); err == nil || !strings.Contains(err.Error(), "failed to inspect git worktrees") {
		t.Fatalf("expected safe refusal on inspection error, got %v", err)
	}
	assertGR81ActiveUnchanged(t, b, git, dir, "t1", "m1")

	// Divergent green sync land succeeds once inspection works and branch is free.
	git.wtErr = nil
	git.checkedOut = nil
	landed, err := b.Land(ctx, "STM-1", "claude")
	if err != nil || landed.Status != model.StimulusSettled {
		t.Fatalf("expected divergent green land to succeed, got %+v err=%v", landed, err)
	}
	if git.refs["refs/heads/main"] == "t1" {
		t.Fatal("expected target to advance on divergent green land")
	}
	assertLandEventCount(t, dir, 1)
	assertValidTrace(t, dir)
}

func assertGR81ActiveUnchanged(t *testing.T, b *bus.Bus, git *fakeGit, dir string, wantTarget, wantTested model.CommitHash) {
	t.Helper()
	snap, err := b.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stm := snap.Stimuli[0]
	if stm.Status != model.StimulusActive || stm.PendingHead != nil || stm.FailedLandCommit != nil || stm.TestedCommit != wantTested {
		t.Fatalf("unexpected stimulus state after refusal: %+v", stm)
	}
	if git.refs["refs/heads/main"] != wantTarget {
		t.Fatalf("target moved after refusal: got %s want %s", git.refs["refs/heads/main"], wantTarget)
	}
	assertLandEventCount(t, dir, 0)
}

func assertLandEventCount(t *testing.T, dir string, want int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	count := bytes.Count(data, []byte(`"verb":"land"`))
	if count != want {
		t.Fatalf("land event count = %d, want %d\n%s", count, want, data)
	}
}
