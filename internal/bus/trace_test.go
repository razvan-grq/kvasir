package bus

import (
	"errors"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func TestReplayEmptyTrace(t *testing.T) {
	ts, err := replayTrace(strings.NewReader("\n"))
	if err != nil || ts.lastSeq() != 0 || ts.mode != "" || len(ts.stimuli) != 0 {
		t.Fatalf("empty trace replayed to %+v, %v", ts, err)
	}
}

func TestReplayTraceFinalState(t *testing.T) {
	b, _, _ := openProbeBus(t)
	_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
	h := claimFixture(t, b, "H-1")
	if _, err := b.Halt(t.Context(), "claude", nil, "check"); err != nil {
		t.Fatal(err)
	}
	events, err := b.store.readEvents()
	if err != nil {
		t.Fatal(err)
	}
	ts, err := replayTrace(encodedTrace(t, events))
	if err != nil {
		t.Fatal(err)
	}
	if ts.lastSeq() != 4 || ts.mode != model.ModeIncident || ts.stimuli["STM-1"] != "active" {
		t.Errorf("replayed to %+v", ts)
	}
	if ts.handoffs[h.ID] != "claimed" || ts.epochs[h.ID] != 1 || ts.parents[h.ID] != "STM-1" {
		t.Errorf("replayed %s to %+v", h.ID, ts)
	}
}

// A crash after the commit point leaves records and trace apart until recovery runs.
func TestDiagnoseAfterInterruptedWrite(t *testing.T) {
	for write := 1; write <= 5; write++ {
		b, _, _ := openProbeBus(t)
		_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
		// Delegation writes txn.json, three records and then the event.
		b.store.crashAfterN = write
		_, err := b.Delegate(t.Context(), DelegateRequest{
			ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k1",
			Kind: model.KindImplement, Capability: "core",
			WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("a.go")},
			Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
		})
		if !errors.Is(err, errInjectedCrash) {
			t.Fatalf("write %d: expected injected crash, got %v", write, err)
		}
		want := 2
		if write == 1 {
			want = 1 // Nothing was committed.
		}
		if _, events, err := b.Diagnose(t.Context()); err != nil || events != want {
			t.Errorf("write %d: %d events, want %d: %v", write, events, want, err)
		}
	}
}

// Moving a handoff to dlq/ writes the new copy before deleting the old one.
func TestDiagnoseAfterInterruptedDLQMove(t *testing.T) {
	b, _, _ := openProbeBus(t)
	_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
	h := claimFixture(t, b, "H-1")
	h.ReofferCount = b.configs.(probeCfgLoader).cfg.Limits.MaxReoffers
	if err := b.store.writeJSONAtomic("handoffs/H-1.json", h); err != nil {
		t.Fatal(err)
	}
	b.store.crashAfterN = 3 // txn.json, dlq/H-1.json, then bus.json fails.
	if _, err := b.Fail(t.Context(), h.ID, "gemini", h.ClaimEpoch); !errors.Is(err, errInjectedCrash) {
		t.Fatalf("expected injected crash, got %v", err)
	}
	for _, name := range []string{"handoffs/H-1.json", "dlq/H-1.json"} {
		if _, err := b.store.root.Stat(name); err != nil {
			t.Fatalf("crash did not leave both copies: %v", err)
		}
	}
	snap, _, err := b.Diagnose(t.Context())
	if err != nil || len(snap.Handoffs) != 1 || snap.Handoffs[0].Status != model.HandoffDLQ {
		t.Fatalf("after recovery: %+v, %v", snap.Handoffs, err)
	}
}
