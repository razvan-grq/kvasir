package bus_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func requireLandState(t *testing.T, b *bus.Bus, want model.LandState) bus.Snapshot {
	t.Helper()
	snap, err := b.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.LandState(snap.Stimuli[0]); got != want {
		t.Fatalf("land state=%v, want %v: %+v heads=%+v", got, want, snap.Stimuli[0], snap.IntegrationHeads)
	}
	return snap
}

func TestStatusObservesFailedLandHead(t *testing.T) {
	b, _, git, runner, dir := openTestBus(t)
	settleSlice(t, b, git, "H-1", "c1")
	requireLandState(t, b, model.LandEligible)

	git.addCommit("c0", "c_ext", bus.DiffSummary{})
	if err := git.UpdateRef(t.Context(), "refs/heads/main", "c_ext"); err != nil {
		t.Fatal(err)
	}
	runner.err = errors.New("red integration run")
	if _, err := b.Land(t.Context(), "STM-1", "claude"); err != nil {
		t.Fatal(err)
	}
	snap := requireLandState(t, b, model.LandFailed)
	stm := snap.Stimuli[0]
	ref := "refs/heads/kvasir/STM-1/integration"
	if *stm.FailedLandCommit != git.refs[ref] || stm.TestedCommit == *stm.FailedLandCommit {
		t.Fatalf("red land must move only the integration ref: %+v refs=%v", stm, git.refs)
	}

	assertObservationReadOnly(t, b, dir)

	delete(git.refs, ref)
	snap = requireLandState(t, b, model.LandHeadUnverified)
	if snap.IntegrationHead(stm).Err == nil {
		t.Fatal("missing ref must keep its read error")
	}
	git.refs[ref] = *stm.FailedLandCommit

	runner.err = nil
	settleSlice(t, b, git, "H-2", "c2")
	snap = requireLandState(t, b, model.LandEligible)
	if snap.Stimuli[0].FailedLandCommit == nil {
		t.Fatal("test needs the recorded failure to remain")
	}
	landed, err := b.Land(t.Context(), "STM-1", "claude")
	if err != nil || landed.Status != model.StimulusSettled {
		t.Fatalf("corrected land: %+v err=%v", landed, err)
	}
	assertValidTrace(t, dir)
}

// A check that never ran proves nothing about the head, so the same settle or land can be retried.
func TestUnrunnableCheckRecordsNoFailure(t *testing.T) {
	b, _, git, runner, dir := openTestBus(t)
	missing := func([]string, bool) error { return errors.New("executable file not found") }
	refuse := func(name string, call func() error) {
		t.Helper()
		before := readBusDir(t, dir)
		runner.onRun = missing
		if err := call(); !bus.IsKind(err, bus.KindConfig) {
			t.Fatalf("%s: want a config error, got %v", name, err)
		}
		if !bytes.Equal(before, readBusDir(t, dir)) {
			t.Fatalf("%s: a check that could not run changed the bus", name)
		}
		runner.onRun = nil
	}
	deliverOnly(t, b, git, "H-1", "c1")
	refuse("settle", func() error { _, err := b.Settle(t.Context(), "H-1", "claude"); return err })
	if _, err := b.Settle(t.Context(), "H-1", "claude"); err != nil {
		t.Fatalf("retry settle: %v", err)
	}
	git.addCommit("c0", "c_ext", bus.DiffSummary{})
	if err := git.UpdateRef(t.Context(), "refs/heads/main", "c_ext"); err != nil {
		t.Fatal(err)
	}
	refuse("land", func() error { _, err := b.Land(t.Context(), "STM-1", "claude"); return err })
	if landed, err := b.Land(t.Context(), "STM-1", "claude"); err != nil || landed.Status != model.StimulusSettled {
		t.Fatalf("retry land: %+v err=%v", landed, err)
	}
	assertValidTrace(t, dir)
}

// assertObservationReadOnly checks that ref reads change no bus file and stay out of JSON.
func assertObservationReadOnly(t *testing.T, b *bus.Bus, dir string) {
	t.Helper()
	before := readBusDir(t, dir)
	snap := requireLandState(t, b, model.LandFailed)
	if !bytes.Equal(before, readBusDir(t, dir)) {
		t.Fatal("Status changed bus files")
	}
	raw, err := json.Marshal(snap)
	if err != nil || bytes.Contains(raw, []byte("IntegrationHeads")) {
		t.Fatalf("snapshot JSON exposes ref reads: %s err=%v", raw, err)
	}
}

// TestStatusReadsLandHeadsWithoutBusLock takes bus.lock from inside the ref read.
func TestStatusReadsLandHeadsWithoutBusLock(t *testing.T) {
	b, git, dir := setupSettledBus(t)
	probe := &lockProbeGit{fakeGit: git}
	other, err := bus.Open(dir, bus.Options{Git: probe, ConfigLoader: fakeConfigLoader{cfg: defaultTestConfig()}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	probe.onHead = func(ctx context.Context) error {
		_, err := b.Status(ctx)
		return err
	}
	requireLandState(t, other, model.LandEligible)
	if probe.heads != 1 {
		t.Fatalf("integration ref reads=%d, want 1", probe.heads)
	}
}

type lockProbeGit struct {
	*fakeGit
	onHead func(context.Context) error
	heads  int
}

func (g *lockProbeGit) Head(ctx context.Context, ref string) (model.CommitHash, error) {
	g.heads++
	if err := g.onHead(ctx); err != nil {
		return "", err
	}
	return g.fakeGit.Head(ctx, ref)
}

func TestLandStateWithoutObservationUsesTestedCommit(t *testing.T) {
	head := model.CommitHash("h")
	stm := model.Stimulus{ID: "S", TestedCommit: head}
	if got := (bus.Snapshot{}).LandState(stm); got != model.LandEligible {
		t.Fatalf("unobserved land state=%v", got)
	}
	stm.FailedLandCommit = &head
	if got := (bus.Snapshot{}).LandState(stm); got != model.LandFailed {
		t.Fatalf("unobserved failed land state=%v", got)
	}
}

// settleSlice opens STM-1 if needed, then delivers and settles one implementation.
func settleSlice(t *testing.T, b *bus.Bus, git *fakeGit, id model.HandoffID, commit model.CommitHash) {
	t.Helper()
	deliverOnly(t, b, git, id, commit)
	if _, err := b.Settle(t.Context(), id, "claude"); err != nil {
		t.Fatal(err)
	}
}

func deliverOnly(t *testing.T, b *bus.Bus, git *fakeGit, id model.HandoffID, commit model.CommitHash) {
	t.Helper()
	ctx := t.Context()
	if id == "H-1" {
		if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
			t.Fatal(err)
		}
	}
	h, err := b.Delegate(ctx, bus.DelegateRequest{
		ID: id, Stm: "STM-1", Actor: "claude", DedupeKey: model.DedupeKey(id),
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("pkg/**")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := b.Claim(ctx, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	git.addCommit(h.BaseCommit, commit, bus.DiffSummary{TouchedWrite: []string{"pkg/a.go"}, AllChangedFiles: []string{"pkg/a.go"}, SliceFiles: 1, SliceLOC: 5})
	if _, err := b.Deliver(ctx, bus.DeliverRequest{
		ID: id, Actor: "gemini", Epoch: c.ClaimEpoch, DeliveredCommit: commit,
		Evidence: model.DefaultImplementEvidenceFloor,
	}); err != nil {
		t.Fatal(err)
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
