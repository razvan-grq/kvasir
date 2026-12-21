package bus

import (
	"bytes"
	"encoding/json/v2"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func TestTraceRejectsInvalidTransitions(t *testing.T) {
	b, _, _ := openProbeBus(t)
	_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
	h := claimFixture(t, b, "H-1")
	events, err := b.store.readEvents()
	if err != nil {
		t.Fatal(err)
	}
	claim := events[2]
	claim.FromStatus = nil
	rejectTrace(t, append(events[:2:2], claim))
	claim = events[2]
	epoch := h.ClaimEpoch + 1
	claim.ClaimEpoch = &epoch
	rejectTrace(t, append(events[:2:2], claim))
	escalated := model.Event{Seq: 3, Verb: model.VerbEscalate, Mode: events[0].Mode, Stm: &h.Stm, TsNs: events[2].TsNs, Actor: model.ActorHuman, FromStatus: evStatus("active"), ToStatus: evStatus("escalated")}
	claim = events[2]
	claim.Seq++
	rejectTrace(t, append(events[:2:2], escalated, claim))
}

func rejectTrace(t *testing.T, events []model.Event) {
	t.Helper()
	var data []byte
	for i := range events {
		line, err := json.Marshal(events[i])
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, line...)
		data = append(data, '\n')
	}
	if err := ValidateTrace(bytes.NewReader(data)); err == nil {
		t.Errorf("accepted illegal event at %d", len(events))
	}
}
