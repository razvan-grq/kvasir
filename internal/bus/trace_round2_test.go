package bus

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"strings"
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

func encodedTrace(t *testing.T, events []model.Event) *bytes.Reader {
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
	return bytes.NewReader(data)
}

func acceptLegacyTrace(t *testing.T, events []model.Event) {
	t.Helper()
	if err := ValidateTrace(encodedTrace(t, events)); err != nil {
		t.Fatal(err)
	}
}

func rejectTrace(t *testing.T, events []model.Event) {
	t.Helper()
	if err := ValidateTrace(encodedTrace(t, events)); err == nil {
		t.Errorf("accepted illegal event at %d", len(events))
	}
}

func TestEventModeMatchesReplay(t *testing.T) {
	b, _, _ := openProbeBus(t)
	_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
	_ = claimFixture(t, b, "H-1")
	events, err := b.store.readEvents()
	if err != nil {
		t.Fatal(err)
	}
	events[2].Mode = model.ModeIncident
	rejectTrace(t, events)
}

func TestDrainReadsOnlyRecentSuffix(t *testing.T) {
	b, _, _ := openProbeBus(t)
	cfg := b.configs.(probeCfgLoader).cfg
	cfg.Limits.DrainTriggerReoffers = 2
	now := cfg.Limits.DefaultClaimTTLS*1e9 + 20
	old := []byte("{\"seq\":1,\"ts_ns\":1,\"verb\":\"fail\"}\n")
	data := bytes.Repeat(old, 1000)
	for seq := 1001; seq <= 1002; seq++ {
		data = fmt.Appendf(data, "{\"seq\":%d,\"ts_ns\":%d,\"verb\":\"fail\",\"padding\":\"%s\"}\n", seq, now, strings.Repeat("x", 9100))
	}
	if err := b.store.root.WriteFile(eventsFileName, data, 0o600); err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(2, func() {
		state := model.Bus{LastNowNs: now}
		if err := b.maybeAutoDrain(reoffers{txn: newTxn(), state: &state, cfg: cfg}); err != nil || state.DrainUntilNs <= now {
			t.Fatalf("missed spanning records: %v", err)
		}
	})
	if allocs > 500 {
		t.Errorf("scanned historical records: %.0f allocations", allocs)
	}
}

func TestTraceRejectsNullExtensions(t *testing.T) {
	b, _, _ := openProbeBus(t)
	_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
	data, err := b.store.root.ReadFile(eventsFileName)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"clock_shift_ns":null`, `"rework_base":null`, `"rework_base":""`, `"settle_base":"c0"`} {
		bad := bytes.Replace(data, []byte("{"), []byte("{"+field+","), 1)
		if err := ValidateTrace(bytes.NewReader(bad)); err == nil {
			t.Errorf("accepted %s", field)
		}
	}
}
