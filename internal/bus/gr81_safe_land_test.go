package bus_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func setupDeliveredBus(t *testing.T) (*bus.Bus, *fakeGit, string) {
	t.Helper()
	b, _, git, _, dir := openTestBus(t)
	deliverSTM(t, b, git, "c1")
	return b, git, dir
}

func TestLandRefusesCheckedOutAndRetries(t *testing.T) {
	ctx := t.Context()
	b, git, dir := setupDeliveredBus(t)
	wt := "/tmp/my worktree with spaces"
	git.checkedOut = map[string][]string{"refs/heads/main": {wt}}

	_, err := b.Land(ctx, "STM-1", "claude")
	if bus.ExitCodeOf(err) != bus.ExitConflict || !strings.Contains(err.Error(), "refs/heads/main") || !strings.Contains(err.Error(), wt) {
		t.Fatalf("expected KV-19 conflict naming target and worktree, got %v", err)
	}
	assertActiveUnchanged(t, b, git, dir, "c0")

	// Free target branch -> retry same stimulus succeeds with single land event.
	delete(git.checkedOut, "refs/heads/main")
	landed, err := b.Land(ctx, "STM-1", "claude")
	if err != nil || landed.Status != model.HandoffSettled {
		t.Fatalf("expected retry land to succeed, got %+v err=%v", landed, err)
	}
	if got := git.refs["refs/heads/main"]; got != "m1" {
		t.Fatalf("expected target at m1, got %s", got)
	}
	assertLandEventCount(t, dir, 1)
	assertValidTrace(t, dir)
}

func TestLandRefusesAttachDuringTestsAndInspectionErr(t *testing.T) {
	ctx := t.Context()
	b, git, dir := setupDeliveredBus(t)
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
	assertActiveUnchanged(t, b, git, dir, "t1")

	// Inspection error fails safely without moving ref or persisting pending_head.
	git.onMerge = nil
	git.wtErr = errors.New("git worktree list failed")
	if _, err := b.Land(ctx, "STM-1", "claude"); err == nil || !strings.Contains(err.Error(), "failed to inspect git worktrees") {
		t.Fatalf("expected safe refusal on inspection error, got %v", err)
	}
	assertActiveUnchanged(t, b, git, dir, "t1")

	// Divergent green sync land succeeds once inspection works and branch is free.
	git.wtErr = nil
	git.checkedOut = nil
	landed, err := b.Land(ctx, "STM-1", "claude")
	if err != nil || landed.Status != model.HandoffSettled {
		t.Fatalf("expected divergent green land to succeed, got %+v err=%v", landed, err)
	}
	if git.refs["refs/heads/main"] == "t1" {
		t.Fatal("expected target to advance on divergent green land")
	}
	assertLandEventCount(t, dir, 1)
	assertValidTrace(t, dir)
}

func assertActiveUnchanged(t *testing.T, b *bus.Bus, git *fakeGit, dir string, wantTarget model.CommitHash) {
	t.Helper()
	snap, err := b.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stm := snap.Stimuli[0]
	if stm.Status != model.StimulusActive || stm.PendingHead != nil || snap.Handoffs[0].Status != model.HandoffDelivered || snap.Handoffs[0].FailedLandBase != nil {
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

func readRawStimulus(t *testing.T, dir string) model.Stimulus {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "stimuli", "STM-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stm model.Stimulus
	if err := json.Unmarshal(raw, &stm); err != nil {
		t.Fatal(err)
	}
	return stm
}

func TestLandSecondInspectionRefusalClearsPending(t *testing.T) {
	ctx := t.Context()
	b, git, dir := setupDeliveredBus(t)

	cases := []struct {
		name string
		err  error
		want string
	}{
		{"late_attach", &bus.RefUpdateRefusedError{Ref: "refs/heads/main", Holders: []string{"/tmp/late attach"}}, "/tmp/late attach"},
		{"second_inspection_err", &bus.RefUpdateRefusedError{Ref: "refs/heads/main", Err: errors.New("inspection boom")}, "inspection boom"},
	}
	for _, tc := range cases {
		assertSecondRefusalCase(t, b, git, dir, tc.name, tc.err, tc.want)
	}

	git.casErr = nil
	if landed, err := b.Land(ctx, "STM-1", "claude"); err != nil || landed.Status != model.HandoffSettled {
		t.Fatalf("retry after refusal failed: %+v err=%v", landed, err)
	}
	assertLandEventCount(t, dir, 1)
	assertValidTrace(t, dir)
}

func assertSecondRefusalCase(t *testing.T, b *bus.Bus, git *fakeGit, dir, name string, casErr error, want string) {
	t.Helper()
	git.casErr = casErr
	_, err := b.Land(t.Context(), "STM-1", "claude")
	var busErr *bus.Error
	if !errors.As(err, &busErr) || busErr.Rule != "KV-19" || bus.ExitCodeOf(err) != bus.ExitConflict {
		t.Fatalf("%s: want KV-19 conflict exit 5, got %v", name, err)
	}
	if !strings.Contains(err.Error(), "refs/heads/main") || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: missing target/detail in %v", name, err)
	}
	// Inspect on-disk stimulus BEFORE any bus read runs KV-03 recovery.
	stm := readRawStimulus(t, dir)
	if stm.Status != model.StimulusActive || stm.PendingHead != nil || stm.LandedCommit != nil {
		t.Fatalf("%s: dirty on-disk stimulus before status: %+v", name, stm)
	}
	assertLandEventCount(t, dir, 0)
}

func TestLandUncertainCASErrorPreservesPendingRecovery(t *testing.T) {
	b, git, dir := setupDeliveredBus(t)
	assertStaleCASPreservesPending(t, b, git, dir)
	assertPostUpdateErrorRecovers(t, b, git, dir)
}

func assertStaleCASPreservesPending(t *testing.T, b *bus.Bus, git *fakeGit, dir string) {
	t.Helper()
	git.casErr = errors.New("cas failed: stale ref")
	if _, err := b.Land(t.Context(), "STM-1", "claude"); bus.ExitCodeOf(err) != bus.ExitInternal {
		t.Fatalf("want exit 1 on generic CAS failure, got %v", err)
	}
	if stm := readRawStimulus(t, dir); stm.PendingHead == nil {
		t.Fatal("GR-81.1: generic CAS failure must preserve pending_head for recovery")
	}
	git.refs["refs/heads/main"] = "ext1"
	if snap, err := b.Status(t.Context()); err != nil || snap.Stimuli[0].Status != model.StimulusActive || snap.Stimuli[0].PendingHead != nil {
		t.Fatalf("expected recovery to clear stale pending_head, got %+v err=%v", snap, err)
	}
	if git.refs["refs/heads/main"] != "ext1" {
		t.Fatalf("external target change overwritten: %s", git.refs["refs/heads/main"])
	}
}

func assertPostUpdateErrorRecovers(t *testing.T, b *bus.Bus, git *fakeGit, dir string) {
	t.Helper()
	git.refs["refs/heads/main"] = "c0"
	git.casAdvance = true
	git.casErr = errors.New("post-update io error")
	if _, err := b.Land(t.Context(), "STM-1", "claude"); bus.ExitCodeOf(err) != bus.ExitInternal {
		t.Fatalf("want exit 1 on post-update failure, got %v", err)
	}
	if stm := readRawStimulus(t, dir); stm.PendingHead == nil {
		t.Fatal("GR-81.1: post-update error must preserve pending_head for recovery")
	}
	if snap, err := b.Status(t.Context()); err != nil || snap.Stimuli[0].Status != model.StimulusSettled || snap.Handoffs[0].Status != model.HandoffSettled {
		t.Fatalf("expected recovery to settle advanced land, got %+v err=%v", snap, err)
	}
	assertLandEventCount(t, dir, 1)
	assertValidTrace(t, dir)
}
