package bus

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"strings"

	"github.com/razvan-grq/kvasir/internal/model"
)

type traceState struct {
	nextSeq     model.Seq
	lastTsNs    int64
	prevHumanRs bool
	epochs      map[model.HandoffID]model.ClaimEpoch
}

// ValidateTrace replays an events.jsonl stream and enforces KV-25 conformance:
//   - contiguous seq (1, 2, ...)
//   - non-decreasing ts_ns (except immediately after a human reset event)
//   - non-regressing claim_epoch per handoff
//   - valid verb names and mode enums
func ValidateTrace(r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read trace: %w", err)
	}
	ts := traceState{
		nextSeq: 1,
		epochs:  make(map[model.HandoffID]model.ClaimEpoch),
	}
	for line := range strings.Lines(string(data)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var ev model.Event
		if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
			return fmt.Errorf("seq %d: decode event JSON: %w", ts.nextSeq, err)
		}
		if err := ts.checkEvent(ev); err != nil {
			return err
		}
	}
	return nil
}

func (ts *traceState) checkEvent(ev model.Event) error {
	if ev.Seq != ts.nextSeq {
		return fmt.Errorf("KV-25: non-contiguous seq: got %d, want %d", ev.Seq, ts.nextSeq)
	}
	if !isKnownVerb(ev.Verb) {
		return fmt.Errorf("KV-25: seq %d unknown verb %q", ev.Seq, ev.Verb)
	}
	if !ev.Mode.Valid() {
		return fmt.Errorf("KV-25: seq %d invalid mode %q", ev.Seq, ev.Mode)
	}
	if ev.Seq > 1 && ev.TsNs < ts.lastTsNs && !ts.prevHumanRs {
		return fmt.Errorf("KV-25: seq %d timestamp regressed (%d < %d) without preceding human reset", ev.Seq, ev.TsNs, ts.lastTsNs)
	}
	if err := ts.checkEpoch(ev); err != nil {
		return err
	}
	ts.nextSeq++
	ts.lastTsNs = ev.TsNs
	ts.prevHumanRs = ev.Verb == "reset" && ev.Actor == model.ActorHuman
	return nil
}

func (ts *traceState) checkEpoch(ev model.Event) error {
	if ev.HandoffID == nil || ev.ClaimEpoch == nil {
		return nil
	}
	prev, ok := ts.epochs[*ev.HandoffID]
	if ok && *ev.ClaimEpoch < prev {
		return fmt.Errorf("KV-25: seq %d handoff %s claim_epoch regressed (%d < %d)", ev.Seq, *ev.HandoffID, *ev.ClaimEpoch, prev)
	}
	if ev.Verb == "claim" && ok && *ev.ClaimEpoch <= prev {
		return fmt.Errorf("KV-25: seq %d handoff %s claim did not increment claim_epoch (%d <= %d)", ev.Seq, *ev.HandoffID, *ev.ClaimEpoch, prev)
	}
	ts.epochs[*ev.HandoffID] = *ev.ClaimEpoch
	return nil
}

func isKnownVerb(v string) bool {
	switch v {
	case "open", "delegate", "claim", "renew", "deliver", "release", "fail",
		"expire", "rework", "settle", "land", "escalate", "halt", "resume", "reset":
		return true
	default:
		return false
	}
}
