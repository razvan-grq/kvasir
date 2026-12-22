package bus_test

import (
	"encoding/json/v2"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func requireNoDrift(t *testing.T, b *bus.Bus) (bus.Snapshot, int) {
	t.Helper()
	snap, events, err := b.Diagnose(t.Context())
	if err != nil {
		t.Fatalf("Diagnose: %v", err)
	}
	return snap, events
}

// editRecord hand-edits one saved JSON record without touching events.jsonl.
func editRecord[T any](t *testing.T, dir, rel string, edit func(*T)) {
	t.Helper()
	file := filepath.Join(dir, filepath.FromSlash(rel))
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var rec T
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	edit(&rec)
	if data, err = json.Marshal(rec); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	for _, pattern := range []string{"*.json", "*.jsonl", "*/*"} {
		names, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			files[name] = string(data)
		}
	}
	return files
}

func delegateAndClaim(t *testing.T, b *bus.Bus, id model.HandoffID, stm model.StimulusID) model.Handoff {
	t.Helper()
	if _, err := b.Delegate(t.Context(), bus.DelegateRequest{
		ID: id, Stm: stm, Actor: "claude", DedupeKey: model.DedupeKey(id),
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry(string(id) + ".go")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	}); err != nil {
		t.Fatal(err)
	}
	h, err := claimByAny(t.Context(), b)
	if err != nil || h.ID != id {
		t.Fatalf("claim got %s, %v; want %s", h.ID, err, id)
	}
	return h
}

// driftFixture has a settled handoff in STM-1, a claimed one in STM-2, and strict mode
// reached through halt and resume.
func driftFixture(t *testing.T) (*bus.Bus, string) {
	t.Helper()
	b, _, dir := setupSettledBus(t)
	ctx := t.Context()
	if _, err := b.OpenStimulus(ctx, "STM-2", "claude"); err != nil {
		t.Fatal(err)
	}
	delegateAndClaim(t, b, "H-2", "STM-2")
	if _, err := b.Halt(ctx, "claude", nil, "check"); err != nil {
		t.Fatal(err)
	}
	if snap, _ := requireNoDrift(t, b); snap.Bus.Mode != model.ModeIncident {
		t.Fatalf("mode %s after halt", snap.Bus.Mode)
	}
	if _, err := b.Resume(ctx, model.ActorHuman, model.ModeStrict, true, "done"); err != nil {
		t.Fatal(err)
	}
	snap, events := requireNoDrift(t, b)
	if snap.Bus.Mode != model.ModeStrict || int(snap.Bus.Seq) != events || len(snap.Stimuli) != 2 || len(snap.Handoffs) != 2 {
		t.Fatalf("unexpected fixture: %+v with %d events", snap, events)
	}
	return b, dir
}

func TestDiagnoseRefusesDrift(t *testing.T) {
	t.Parallel()
	rename := func(from, to string) func(*testing.T, string) {
		return func(t *testing.T, dir string) { moveRecord(t, dir, from, to) }
	}
	remove := func(rel string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, rel)); err != nil {
				t.Fatal(err)
			}
		}
	}
	copyAs := func(from, to string, id model.StimulusID) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			copyRecord(t, dir, from, to)
			editRecord(t, dir, to, func(s *model.Stimulus) { s.ID = id })
		}
	}
	for _, tc := range []struct {
		name  string
		drift func(*testing.T, string)
		want  []string
	}{
		{"higher seq", func(t *testing.T, dir string) {
			editRecord(t, dir, "bus.json", func(s *model.Bus) { s.Seq += 5 })
		}, []string{"bus.json seq is 15, last event is 10"}},
		{"lower seq", func(t *testing.T, dir string) {
			editRecord(t, dir, "bus.json", func(s *model.Bus) { s.Seq-- })
		}, []string{"bus.json seq is 9, last event is 10"}},
		{"changed mode", func(t *testing.T, dir string) {
			editRecord(t, dir, "bus.json", func(s *model.Bus) { s.Mode = model.ModeCruise })
		}, []string{`bus.json mode is "cruise", events give "strict"`}},
		{"stimulus status", func(t *testing.T, dir string) {
			editRecord(t, dir, "stimuli/STM-1.json", func(s *model.Stimulus) { s.Status = model.StimulusSettled })
		}, []string{`stimulus "STM-1" is "settled", events give "active"`}},
		{"handoff status", func(t *testing.T, dir string) {
			editRecord(t, dir, "handoffs/H-1.json", func(h *model.Handoff) { h.Status = model.HandoffDelivered })
		}, []string{`handoff "H-1" is "delivered", events give "settled"`}},
		{"handoff parent", func(t *testing.T, dir string) {
			editRecord(t, dir, "handoffs/H-2.json", func(h *model.Handoff) { h.Stm = "STM-1" })
		}, []string{`handoff "H-2" belongs to stimulus "STM-1", events give "STM-2"`}},
		{"claim epoch", func(t *testing.T, dir string) {
			editRecord(t, dir, "handoffs/H-2.json", func(h *model.Handoff) { h.ClaimEpoch = 4 })
		}, []string{`handoff "H-2" claim_epoch is 4, events give 1`}},
		{"missing stimulus", remove("stimuli/STM-2.json"), []string{`stimulus "STM-2" has events but no saved record`}},
		{"missing handoff", remove("handoffs/H-2.json"), []string{`handoff "H-2" has events but no saved record`}},
		{"extra stimulus", copyAs("stimuli/STM-1.json", "stimuli/STM-9.json", "STM-9"), []string{`stimulus "STM-9" is saved but has no event`}},
		{"repeated stimulus", copyAs("stimuli/STM-1.json", "stimuli/STM-9.json", "STM-1"), []string{`stimulus "STM-1" is saved more than once`}},
		{"changed handoff id", func(t *testing.T, dir string) {
			editRecord(t, dir, "handoffs/H-2.json", func(h *model.Handoff) { h.ID = "H-9" })
		}, []string{`handoff "H-9" is saved but has no event`, `handoff "H-2" has events but no saved record`}},
		{"renamed stimulus", rename("stimuli/STM-1.json", "stimuli/STM-9.json"), []string{`stimulus "STM-1" is not saved under its own filename`}},
		{"renamed handoff", rename("handoffs/H-1.json", "handoffs/H-9.json"), []string{`handoff "H-1" is not saved under its own filename`}},
		{"lost trace", remove("events.jsonl"), []string{"last event is 0", `stimulus "STM-1" is saved but has no event`, `handoff "H-2" is saved but has no event`}},
		{"several at once", func(t *testing.T, dir string) {
			editRecord(t, dir, "bus.json", func(s *model.Bus) { s.Seq, s.Mode = 99, model.ModeIncident })
		}, []string{"seq is 99", `mode is "incident"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, dir := driftFixture(t)
			tc.drift(t, dir)
			requireDrift(t, b, dir, tc.want)
		})
	}
}

// requireDrift expects a conflict naming each mismatch and no change on disk.
func requireDrift(t *testing.T, b *bus.Bus, dir string, wants []string) {
	t.Helper()
	before := readTree(t, dir)
	_, _, err := b.Diagnose(t.Context())
	if !bus.IsKind(err, bus.KindConflict) {
		t.Fatalf("want a conflict, got %v", err)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	assertTreeUnchanged(t, before, readTree(t, dir))
}

func moveRecord(t *testing.T, dir, from, to string) {
	t.Helper()
	if err := os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)); err != nil {
		t.Fatal(err)
	}
}

func copyRecord(t *testing.T, dir, from, to string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, from))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, to), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// liveAndDeadFixture has H-1 in the DLQ and H-2 claimed, both in STM-1.
func liveAndDeadFixture(t *testing.T) (*bus.Bus, string) {
	t.Helper()
	b, clk, _, _, dir := openTestBus(t)
	if _, err := b.OpenStimulus(t.Context(), "STM-1", "claude"); err != nil {
		t.Fatal(err)
	}
	failUntilDLQ(t, b, clk, delegateAndClaim(t, b, "H-1", "STM-1"))
	clk.Advance(time.Hour)
	delegateAndClaim(t, b, "H-2", "STM-1")
	requireNoDrift(t, b)
	return b, dir
}

// Listing prefers dlq/ over handoffs/, so these edits are invisible to a plain snapshot.
func TestDiagnoseRefusesMisplacedHandoffs(t *testing.T) {
	t.Parallel()
	const live, dead = "handoffs/H-2.json", "dlq/H-1.json"
	setStatus := func(t *testing.T, dir, rel string, status model.HandoffStatus) {
		editRecord(t, dir, rel, func(h *model.Handoff) { h.Status = status })
	}
	for _, tc := range []struct {
		name  string
		drift func(*testing.T, string)
		want  []string
	}{
		{"live record in dlq", func(t *testing.T, dir string) {
			moveRecord(t, dir, live, "dlq/H-2.json")
		}, []string{`handoff "H-2" is in dlq/, events place it in handoffs/`}},
		{"dead record in handoffs", func(t *testing.T, dir string) {
			moveRecord(t, dir, dead, "handoffs/H-1.json")
		}, []string{`handoff "H-1" is in handoffs/, events place it in dlq/`}},
		{"identical copy of a live record", func(t *testing.T, dir string) {
			copyRecord(t, dir, live, "dlq/H-2.json")
		}, []string{`handoff "H-2" is saved more than once`, `handoff "H-2" is in dlq/`}},
		{"identical copy of a dead record", func(t *testing.T, dir string) {
			copyRecord(t, dir, dead, "handoffs/H-1.json")
		}, []string{`handoff "H-1" is saved more than once`, `handoff "H-1" is in handoffs/`}},
		{"shadowed live record with another status", func(t *testing.T, dir string) {
			copyRecord(t, dir, live, "dlq/H-2.json")
			setStatus(t, dir, live, model.HandoffSettled)
		}, []string{`handoff "H-2" is "settled", events give "claimed"`, `handoff "H-2" is saved more than once`}},
		{"live copy of a dead record", func(t *testing.T, dir string) {
			copyRecord(t, dir, dead, "handoffs/H-1.json")
			setStatus(t, dir, "handoffs/H-1.json", model.HandoffReady)
		}, []string{`handoff "H-1" is "ready", events give "dlq"`, `handoff "H-1" is saved more than once`}},
		{"dlq copy with a dlq status", func(t *testing.T, dir string) {
			copyRecord(t, dir, live, "dlq/H-2.json")
			setStatus(t, dir, "dlq/H-2.json", model.HandoffDLQ)
		}, []string{`handoff "H-2" is "dlq", events give "claimed"`, `handoff "H-2" is saved more than once`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, dir := liveAndDeadFixture(t)
			tc.drift(t, dir)
			requireDrift(t, b, dir, tc.want)
		})
	}
}

// Listing matches *.json exactly, but a case-insensitive volume opens H-1.JSON when a verb
// asks for H-1.json. Where the volume tells them apart, no verb reads the copy.
func TestDiagnoseMixedCaseFilenames(t *testing.T) {
	t.Parallel()
	const live, dead = "handoffs/H-2.json", "dlq/H-1.json"
	for _, tc := range []struct {
		name     string
		from, to string
		status   model.HandoffStatus
		want     []string
	}{
		{"live record copied to dlq", live, "dlq/H-2.JSON", model.HandoffClaimed, []string{`handoff "H-2" is saved more than once`, `handoff "H-2" is in dlq/`, "dlq/H-2.JSON"}},
		{"live record copied to dlq as dead", live, "dlq/H-2.JSON", model.HandoffDLQ, []string{`handoff "H-2" is saved more than once`, `handoff "H-2" is "dlq", events give "claimed"`}},
		{"dead record copied to handoffs", dead, "handoffs/H-1.JSON", model.HandoffDLQ, []string{`handoff "H-1" is saved more than once`, `handoff "H-1" is in handoffs/`}},
		{"dead record copied to handoffs as ready", dead, "handoffs/H-1.Json", model.HandoffReady, []string{`handoff "H-1" is saved more than once`, `handoff "H-1" is "ready", events give "dlq"`}},
		{"lower-case name", live, "dlq/h-2.JSON", model.HandoffDLQ, []string{`handoff "H-2" is saved more than once`, "dlq/h-2.JSON"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, dir := liveAndDeadFixture(t)
			copyRecord(t, dir, tc.from, tc.to)
			editRecord(t, dir, tc.to, func(h *model.Handoff) { h.Status = tc.status })
			if resolvesAs(t, dir, tc.to, strings.TrimSuffix(tc.to, filepath.Ext(tc.to))+".json") {
				requireDrift(t, b, dir, tc.want)
			} else {
				requireNoDrift(t, b)
			}
		})
	}
}

// A lone or unknown record under such a name can be opened by ID but never listed.
func TestDiagnoseRefusesUnlistedRecords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drift func(*testing.T, string)
		file  string
		// Without the renamed file the record is missing on every volume.
		always bool
	}{
		{"only handoff copy", func(t *testing.T, dir string) { moveRecord(t, dir, "handoffs/H-2.json", "handoffs/H-2.JSON") }, "handoffs/H-2", true},
		{"only stimulus copy", func(t *testing.T, dir string) { moveRecord(t, dir, "stimuli/STM-1.json", "stimuli/STM-1.JSON") }, "stimuli/STM-1", true},
		{"unknown handoff", func(t *testing.T, dir string) {
			copyRecord(t, dir, "handoffs/H-2.json", "dlq/H-9.JSON")
			editRecord(t, dir, "dlq/H-9.JSON", func(h *model.Handoff) { h.ID = "H-9" })
		}, "dlq/H-9", false},
		{"unknown stimulus", func(t *testing.T, dir string) {
			copyRecord(t, dir, "stimuli/STM-1.json", "stimuli/STM-9.JSON")
			editRecord(t, dir, "stimuli/STM-9.JSON", func(s *model.Stimulus) { s.ID = "STM-9" })
		}, "stimuli/STM-9", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, dir := liveAndDeadFixture(t)
			tc.drift(t, dir)
			switch {
			case resolvesAs(t, dir, tc.file+".JSON", tc.file+".json"):
				requireDrift(t, b, dir, []string{tc.file + ".JSON is opened by ID but skipped by listing"})
			case tc.always:
				requireDrift(t, b, dir, []string{"has events but no saved record"})
			default:
				requireNoDrift(t, b)
			}
		})
	}
}

// resolvesAs reports whether this volume opens the file saved as name when asked for want.
func resolvesAs(t *testing.T, dir, name, want string) bool {
	t.Helper()
	saved, err := os.Stat(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	opened, err := os.Stat(filepath.Join(dir, want))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil && os.SameFile(saved, opened)
}

func assertTreeUnchanged(t *testing.T, before, after map[string]string) {
	t.Helper()
	if len(before) != len(after) {
		t.Errorf("diagnosis changed the file count: %d -> %d", len(before), len(after))
	}
	for name, data := range before {
		if after[name] != data {
			t.Errorf("diagnosis changed %s", name)
		}
	}
}

func TestDiagnoseEmptyTrace(t *testing.T) {
	t.Parallel()
	b, _, _, _, dir := openTestBus(t)
	if _, events := requireNoDrift(t, b); events != 0 {
		t.Fatalf("%d events after init", events)
	}
	// No event records the initial mode, so another starting mode is not drift.
	editRecord(t, dir, "bus.json", func(s *model.Bus) { s.Mode = model.ModeStrict })
	requireNoDrift(t, b)
	if _, err := b.OpenStimulus(t.Context(), "STM-1", "claude"); err != nil {
		t.Fatal(err)
	}
	requireNoDrift(t, b)
	editRecord(t, dir, "bus.json", func(s *model.Bus) { s.Mode = model.ModeCruise })
	if _, _, err := b.Diagnose(t.Context()); !bus.IsKind(err, bus.KindConflict) {
		t.Fatalf("accepted a mode the first event contradicts: %v", err)
	}
}

func TestDiagnoseEmptyTraceRefusesSeq(t *testing.T) {
	t.Parallel()
	b, _, _, _, dir := openTestBus(t)
	editRecord(t, dir, "bus.json", func(s *model.Bus) { s.Seq = 3 })
	if _, _, err := b.Diagnose(t.Context()); !bus.IsKind(err, bus.KindConflict) {
		t.Fatalf("accepted seq 3 without events: %v", err)
	}
}

func TestDiagnoseTerminalRecords(t *testing.T) {
	t.Parallel()
	b, clk, _, _, dir := openTestBus(t)
	ctx := t.Context()
	if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
		t.Fatal(err)
	}
	failUntilDLQ(t, b, clk, delegateAndClaim(t, b, "H-1", "STM-1"))
	requireNoDrift(t, b)
	clk.Advance(time.Hour)
	delegateAndClaim(t, b, "H-2", "STM-1")
	// Escalation records one event for the stimulus and moves its live handoffs with it.
	if _, err := b.Escalate(ctx, "STM-1", nil, model.ActorHuman, nil); err != nil {
		t.Fatal(err)
	}
	snap, _ := requireNoDrift(t, b)
	for id, want := range map[model.HandoffID]model.HandoffStatus{"H-1": model.HandoffDLQ, "H-2": model.HandoffEscalated} {
		if h := findByID(snap.Handoffs, id); h == nil || h.Status != want {
			t.Errorf("%s is %+v, want %s", id, h, want)
		}
	}
	if err := os.Remove(filepath.Join(dir, "dlq", "H-1.json")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Diagnose(ctx); !bus.IsKind(err, bus.KindConflict) {
		t.Errorf("accepted a missing DLQ record: %v", err)
	}
}

func TestDiagnoseAcceptsGeneratedHistories(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 10; seed++ {
		b, clk, git, _, _ := openTestBus(t)
		if _, err := b.OpenStimulus(t.Context(), "STM-1", "claude"); err != nil {
			t.Fatal(err)
		}
		for i, step := range generateDSTSteps(rand.New(rand.NewPCG(seed, 6008)), 24) {
			applyDSTStep(t.Context(), b, clk, git, step)
			if _, _, err := b.Diagnose(t.Context()); err != nil {
				t.Fatalf("seed %d step %d %s: %v", seed, i, step, err)
			}
		}
	}
}

func toggleMode(t *testing.T, b *bus.Bus, rounds int) {
	for range rounds {
		if _, err := b.Halt(t.Context(), "claude", nil, "race"); err != nil {
			t.Errorf("Halt: %v", err)
		}
		if _, err := b.Resume(t.Context(), model.ActorHuman, model.ModeCruise, true, "race"); err != nil {
			t.Errorf("Resume: %v", err)
		}
	}
}

func openAndEscalate(t *testing.T, b *bus.Bus, rounds int) {
	for i := range rounds {
		// Opening is refused while the other writer holds the bus in incident mode.
		stm := model.StimulusID(fmt.Sprintf("STM-%d", i))
		if _, err := b.OpenStimulus(t.Context(), stm, "claude"); bus.IsKind(err, bus.KindConflict) {
			continue
		} else if err != nil {
			t.Errorf("OpenStimulus: %v", err)
		}
		if _, err := b.Escalate(t.Context(), stm, nil, model.ActorHuman, nil); err != nil {
			t.Errorf("Escalate: %v", err)
		}
	}
}

func TestDiagnoseDuringConcurrentWrites(t *testing.T) {
	t.Parallel()
	// A loaded machine can hold bus.lock well past the usual wait.
	const lockWait = time.Minute
	b, _, git, _, dir := openTestBus(t, func(o *bus.Options) { o.BusLockWait = lockWait })
	writer, err := bus.Open(dir, bus.Options{
		Clock: newFakeClock(1_000_000_000_000), Git: git,
		ConfigLoader: fakeConfigLoader{cfg: defaultTestConfig()}, BusLockWait: lockWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()

	const rounds = 8
	var wg sync.WaitGroup
	wg.Go(func() { toggleMode(t, writer, rounds) })
	wg.Go(func() { openAndEscalate(t, writer, rounds) })
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	for running := true; running; {
		select {
		case <-done:
			running = false
		case <-time.After(15 * time.Millisecond): // Longer than the lock poll, so writers get a turn.
		}
		if _, _, err := b.Diagnose(t.Context()); err != nil {
			t.Errorf("Diagnose during writes: %v", err)
		}
	}
	if _, events := requireNoDrift(t, b); events < 2*rounds {
		t.Errorf("only %d events written", events)
	}
}
