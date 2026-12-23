package bus

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/razvan-grq/kvasir/internal/model"
)

type traceState struct {
	failed      map[model.HandoffID]bool
	nextSeq     model.Seq
	lastTsNs    int64
	prevHumanRs bool
	mode        model.Mode
	parents     map[model.HandoffID]model.StimulusID
	epochs      map[model.HandoffID]model.ClaimEpoch
	handoffs    map[model.HandoffID]model.EventStatus
	stimuli     map[model.StimulusID]model.EventStatus
	slices      map[model.StimulusID]model.HandoffID
	owners      map[model.StimulusID]model.Actor
	holders     map[model.HandoffID]model.Actor    // of the latest claim
	questions   map[model.HandoffID]model.Question // the open one
}

// ValidateTrace replays an events.jsonl stream and enforces KV-25 conformance:
//   - contiguous seq (1, 2, ...)
//   - non-decreasing ts_ns (except immediately after a human reset event)
//   - non-regressing claim_epoch per handoff
//   - valid verb names and mode enums
//   - required §7 JSON key presence per verb
//   - legal §4.1/§4.2 from_status -> to_status transitions
func ValidateTrace(r io.Reader) error {
	_, err := replayTrace(r)
	return err
}

// replayTrace validates r and returns the state its last event leaves behind.
// mode stays empty when the trace has no events.
func replayTrace(r io.Reader) (*traceState, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read trace: %w", err)
	}
	ts := &traceState{
		failed:    make(map[model.HandoffID]bool),
		nextSeq:   1,
		parents:   make(map[model.HandoffID]model.StimulusID),
		epochs:    make(map[model.HandoffID]model.ClaimEpoch),
		handoffs:  make(map[model.HandoffID]model.EventStatus),
		stimuli:   make(map[model.StimulusID]model.EventStatus),
		slices:    make(map[model.StimulusID]model.HandoffID),
		owners:    make(map[model.StimulusID]model.Actor),
		holders:   make(map[model.HandoffID]model.Actor),
		questions: make(map[model.HandoffID]model.Question),
	}
	for line := range strings.Lines(string(data)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if err := ts.checkLine([]byte(trimmed)); err != nil {
			return nil, err
		}
	}
	return ts, nil
}

// lastSeq is the seq of the last replayed event, or 0 for an empty trace. Since seq
// is contiguous from 1, it is also the number of events.
func (ts *traceState) lastSeq() model.Seq {
	return ts.nextSeq - 1
}

func (ts *traceState) checkLine(raw []byte) error {
	var ev model.Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return fmt.Errorf("seq %d: decode event JSON: %w", ts.nextSeq, err)
	}
	if err := checkRequiredKeys(raw, ev.Verb); err != nil {
		return fmt.Errorf("seq %d: %w", ev.Seq, err)
	}
	if err := ts.checkEvent(ev); err != nil {
		return err
	}
	if err := ts.checkProtocolFields(ev); err != nil {
		return err
	}
	if err := ts.checkAndAdvanceTransition(ev); err != nil {
		return err
	}
	if ts.mode != ev.Mode {
		return fmt.Errorf("seq %d: mode %s mismatches replayed mode %s", ev.Seq, ev.Mode, ts.mode)
	}
	return nil
}

var baseEventKeys = []string{
	"seq", "ts_ns", "verb", "stm", "handoff_id", "kind", "capability",
	"actor", "from_status", "to_status", "round", "claim_epoch",
	"reoffer_count", "mode", "stm_wip", "family_wip",
}

var deliveryEventKeys = []string{
	"read_scope", "write_scope", "touched_read", "touched_write",
	"evidence", "verdict", "setup_ms", "wall_ms", "tokens_in", "tokens_out",
	"slice_files", "slice_loc", "first_pass", "branch_age_s",
	"holdout_passed", "holdout_failed_count", "integration_passed",
	"findings", "open_high_findings",
}

func checkRequiredKeys(raw []byte, verb model.Verb) error {
	var m map[string]jsontext.Value
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if err := checkExtensionKeys(m, verb); err != nil {
		return err
	}
	if err := requireKeys(m, baseEventKeys, verb); err != nil {
		return err
	}
	switch verb {
	case model.VerbClaim:
		return requireKeys(m, []string{"claim_rank"}, verb)
	case model.VerbAsk, model.VerbAnswer:
		return requireKeys(m, []string{"question"}, verb)
	case model.VerbResume:
		return requireKeys(m, []string{"halt_confirmed", "reason"}, verb)
	case model.VerbDeliver, model.VerbLand:
		return requireKeys(m, deliveryEventKeys, verb)
	case model.VerbOpen, model.VerbDelegate, model.VerbRenew, model.VerbRelease,
		model.VerbFail, model.VerbExpire, model.VerbRework, model.VerbEscalate,
		model.VerbHalt, model.VerbReset:
		return nil
	default:
		return nil
	}
}

func requireKeys(m map[string]jsontext.Value, keys []string, verb model.Verb) error {
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return fmt.Errorf("verb %q missing required §7 key %q", verb, k)
		}
	}
	return nil
}

func (ts *traceState) checkEvent(ev model.Event) error {
	if ev.Seq != ts.nextSeq {
		return fmt.Errorf("seq gap: got %d, want %d", ev.Seq, ts.nextSeq)
	}
	if ev.Seq > 1 && ev.TsNs < ts.lastTsNs && !ts.prevHumanRs {
		return fmt.Errorf("seq %d: ts_ns regressed (%d < %d) without prior human reset", ev.Seq, ev.TsNs, ts.lastTsNs)
	}
	if !ev.Verb.Valid() {
		return fmt.Errorf("seq %d: unknown verb %q", ev.Seq, ev.Verb)
	}
	if !ev.Mode.Valid() {
		return fmt.Errorf("seq %d: invalid mode %q", ev.Seq, ev.Mode)
	}
	if err := ts.checkEpoch(ev); err != nil {
		return err
	}
	if ts.mode == "" {
		ts.mode = modeBefore(ev)
	}
	ts.nextSeq++
	ts.lastTsNs = ev.TsNs
	ts.prevHumanRs = ev.Verb == model.VerbReset && ev.Actor == model.ActorHuman
	return nil
}

// modeBefore returns bus.mode as it stood before ev. halt and resume carry the mode they
// leave in from_status and the mode they enter in ev.Mode, so a trace that starts with
// either must be seeded from from_status.
func modeBefore(ev model.Event) model.Mode {
	if (ev.Verb == model.VerbHalt || ev.Verb == model.VerbResume) && ev.FromStatus != nil {
		return model.Mode(*ev.FromStatus)
	}
	return ev.Mode
}

func (ts *traceState) checkEpoch(ev model.Event) error {
	if ev.HandoffID == nil {
		if isHandoffVerb(ev.Verb) {
			return fmt.Errorf("seq %d: missing handoff_id", ev.Seq)
		}
		return nil
	}
	id := *ev.HandoffID
	if ev.ClaimEpoch == nil {
		return fmt.Errorf("seq %d: missing claim_epoch", ev.Seq)
	}
	if ev.Verb != model.VerbDelegate && (ev.Stm == nil || ts.parents[id] != *ev.Stm) {
		return fmt.Errorf("seq %d: wrong stimulus for %s", ev.Seq, id)
	}
	want := ts.epochs[id]
	if ev.Verb == model.VerbClaim {
		want++
	}
	if *ev.ClaimEpoch != want {
		return fmt.Errorf("seq %d: claim_epoch for %s is %d, want %d", ev.Seq, id, *ev.ClaimEpoch, want)
	}
	ts.epochs[id] = want
	return nil
}

func (ts *traceState) checkAndAdvanceTransition(ev model.Event) error {
	if ev.FromStatus == nil || ev.ToStatus == nil {
		return ts.recordInitialStatus(ev)
	}
	if !isAllowedTransition(ev.Verb, *ev.FromStatus, *ev.ToStatus) {
		return fmt.Errorf("seq %d: illegal transition %s (%s -> %s)", ev.Seq, ev.Verb, *ev.FromStatus, *ev.ToStatus)
	}
	return ts.applyStatusUpdate(ev)
}

func (ts *traceState) recordInitialStatus(ev model.Event) error {
	if ev.Verb == model.VerbReset && ev.FromStatus == nil && ev.ToStatus == nil {
		return nil
	}
	if ev.FromStatus != nil || ev.ToStatus == nil {
		return fmt.Errorf("seq %d: missing transition status for %s", ev.Seq, ev.Verb)
	}
	if ev.Verb == model.VerbOpen {
		return ts.recordOpen(ev)
	}
	if ev.Verb == model.VerbDelegate {
		return ts.recordDelegate(ev)
	}
	return fmt.Errorf("seq %d: missing from_status for %s", ev.Seq, ev.Verb)
}

func (ts *traceState) recordOpen(ev model.Event) error {
	if ev.Stm == nil || *ev.ToStatus != model.EventStatus(model.StimulusActive) {
		return fmt.Errorf("seq %d: open must set stimulus to_status=active", ev.Seq)
	}
	if _, dup := ts.stimuli[*ev.Stm]; dup {
		return fmt.Errorf("seq %d: duplicate open for stimulus %s", ev.Seq, *ev.Stm)
	}
	ts.stimuli[*ev.Stm] = *ev.ToStatus
	ts.owners[*ev.Stm] = ev.Actor
	return nil
}

func (ts *traceState) recordDelegate(ev model.Event) error {
	if ev.HandoffID == nil || *ev.ToStatus != model.EventStatus(model.HandoffReady) {
		return fmt.Errorf("seq %d: delegate must set handoff to_status=ready", ev.Seq)
	}
	if _, dup := ts.handoffs[*ev.HandoffID]; dup {
		return fmt.Errorf("seq %d: duplicate delegate for handoff %s", ev.Seq, *ev.HandoffID)
	}
	if ev.Stm == nil || ts.stimuli[*ev.Stm] != model.EventStatus(model.StimulusActive) {
		return fmt.Errorf("seq %d: delegate requires active stimulus", ev.Seq)
	}
	if ev.Kind != nil && *ev.Kind == model.KindImplement {
		if first, dup := ts.slices[*ev.Stm]; dup {
			return fmt.Errorf("seq %d: second implement handoff %s in %s after %s", ev.Seq, *ev.HandoffID, *ev.Stm, first)
		}
		ts.slices[*ev.Stm] = *ev.HandoffID
	}
	ts.parents[*ev.HandoffID] = *ev.Stm
	ts.handoffs[*ev.HandoffID] = *ev.ToStatus
	return nil
}

func (ts *traceState) applyStatusUpdate(ev model.Event) error {
	if ev.Verb == model.VerbHalt || ev.Verb == model.VerbResume {
		return ts.applyModeUpdate(ev)
	}
	if ev.Verb == model.VerbEscalate && ev.Stm != nil {
		return ts.applyStimulusStatus(ev)
	}
	if isHandoffVerb(ev.Verb) && ev.HandoffID != nil {
		return ts.applyHandoffStatus(ev)
	}
	return fmt.Errorf("seq %d: missing transition target", ev.Seq)
}

func (ts *traceState) applyStimulusStatus(ev model.Event) error {
	prev, ok := ts.stimuli[*ev.Stm]
	if !ok {
		return fmt.Errorf("seq %d: unknown stimulus %s for %s", ev.Seq, *ev.Stm, ev.Verb)
	}
	if prev != *ev.FromStatus {
		return fmt.Errorf("seq %d: stimulus %s from_status=%s mismatches tracked %s", ev.Seq, *ev.Stm, *ev.FromStatus, prev)
	}
	ts.stimuli[*ev.Stm] = *ev.ToStatus
	if *ev.ToStatus == model.EventStatus(model.StimulusEscalated) {
		for id, status := range ts.handoffs {
			if ts.parents[id] == *ev.Stm && model.HandoffStatus(status).IsActive() {
				ts.handoffs[id] = model.EventStatus(model.HandoffEscalated)
			}
		}
	}
	return nil
}

func (ts *traceState) applyHandoffStatus(ev model.Event) error {
	prev, ok := ts.handoffs[*ev.HandoffID]
	if !ok {
		return fmt.Errorf("seq %d: unknown handoff %s for %s", ev.Seq, *ev.HandoffID, ev.Verb)
	}
	if prev != *ev.FromStatus {
		return fmt.Errorf("seq %d: handoff %s from_status=%s mismatches tracked %s", ev.Seq, *ev.HandoffID, *ev.FromStatus, prev)
	}
	ts.handoffs[*ev.HandoffID] = *ev.ToStatus
	if ev.Verb == model.VerbLand {
		return ts.applyLanding(ev)
	}
	return nil
}

// applyLanding settles the stimulus together with its implement handoff (KV-19).
func (ts *traceState) applyLanding(ev model.Event) error {
	if status := ts.stimuli[*ev.Stm]; status != model.EventStatus(model.StimulusActive) {
		return fmt.Errorf("seq %d: land requires active stimulus %s (got %s)", ev.Seq, *ev.Stm, status)
	}
	if ts.slices[*ev.Stm] != *ev.HandoffID {
		return fmt.Errorf("seq %d: land of %s, which is not the implement handoff of %s", ev.Seq, *ev.HandoffID, *ev.Stm)
	}
	if *ev.ToStatus == model.EventStatus(model.HandoffSettled) {
		ts.stimuli[*ev.Stm] = model.EventStatus(model.StimulusSettled)
	}
	return nil
}

func (ts *traceState) applyModeUpdate(ev model.Event) error {
	if ts.mode != "" && model.EventStatus(ts.mode) != *ev.FromStatus {
		return fmt.Errorf("seq %d: %s from_status=%s mismatches tracked mode %s", ev.Seq, ev.Verb, *ev.FromStatus, ts.mode)
	}
	ts.mode = model.Mode(*ev.ToStatus)
	return nil
}

func isHandoffVerb(v model.Verb) bool {
	switch v {
	case model.VerbClaim, model.VerbRenew, model.VerbDeliver, model.VerbRelease,
		model.VerbFail, model.VerbExpire, model.VerbAsk, model.VerbAnswer, model.VerbRework, model.VerbLand:
		return true
	case model.VerbOpen, model.VerbDelegate, model.VerbEscalate,
		model.VerbHalt, model.VerbResume, model.VerbReset:
		return false
	default:
		return false
	}
}

func isAllowedTransition(v model.Verb, from, to model.EventStatus) bool {
	key := transitionKey{v, string(from), string(to)}
	return allowedTransitions[key]
}

type transitionKey struct {
	verb model.Verb
	from string
	to   string
}

var allowedTransitions = map[transitionKey]bool{
	{model.VerbClaim, "ready", "claimed"}:       true,
	{model.VerbRenew, "claimed", "claimed"}:     true,
	{model.VerbDeliver, "claimed", "delivered"}: true,
	{model.VerbDeliver, "claimed", "settled"}:   true,
	{model.VerbRelease, "claimed", "ready"}:     true,
	{model.VerbRelease, "claimed", "dlq"}:       true,
	{model.VerbFail, "claimed", "ready"}:        true,
	{model.VerbFail, "claimed", "dlq"}:          true,
	{model.VerbExpire, "claimed", "ready"}:      true,
	{model.VerbExpire, "claimed", "dlq"}:        true,
	{model.VerbAsk, "claimed", "asked"}:         true,
	{model.VerbAnswer, "asked", "ready"}:        true,
	{model.VerbRework, "delivered", "ready"}:    true,
	{model.VerbLand, "delivered", "settled"}:    true,
	{model.VerbLand, "delivered", "delivered"}:  true,
	{model.VerbEscalate, "active", "escalated"}: true,
	{model.VerbHalt, "cruise", "incident"}:      true,
	{model.VerbHalt, "strict", "incident"}:      true,
	{model.VerbHalt, "incident", "incident"}:    true,
	{model.VerbResume, "incident", "cruise"}:    true,
	{model.VerbResume, "incident", "strict"}:    true,
}

func (ts *traceState) checkProtocolFields(ev model.Event) error {
	if ev.ClockShiftNs != nil {
		return ts.checkResetShift(ev)
	}
	if ev.Verb == model.VerbLand {
		return ts.checkLand(ev)
	}
	if ev.Verb == model.VerbClaim {
		ts.holders[*ev.HandoffID] = ev.Actor
	}
	if slices.Contains(holderVerbs, ev.Verb) && ev.Actor != ts.holders[*ev.HandoffID] {
		return fmt.Errorf("seq %d: %s of %s by %s, which does not hold it", ev.Seq, ev.Verb, *ev.HandoffID, ev.Actor)
	}
	if ev.Verb == model.VerbAsk || ev.Verb == model.VerbAnswer {
		if err := ts.checkQuestion(ev); err != nil {
			return err
		}
	}
	return ts.checkReworkBase(ev)
}

// holderVerbs are open only to the family that made the claim (KV-13).
var holderVerbs = []model.Verb{model.VerbRenew, model.VerbDeliver, model.VerbRelease, model.VerbFail, model.VerbAsk}

// checkQuestion accepts a question only from the claim that ends with it, and an answer only
// to the question that is open (KV-26).
func (ts *traceState) checkQuestion(ev model.Event) error {
	if ev.Question == nil {
		return fmt.Errorf("seq %d: %s without a question", ev.Seq, ev.Verb)
	}
	id, q := *ev.HandoffID, *ev.Question
	if err := q.Validate(); err != nil {
		return fmt.Errorf("seq %d: %s on %s: %w", ev.Seq, ev.Verb, id, err)
	}
	asked := q
	asked.Answer, asked.AnsweredBy = "", ""
	if ev.Verb == model.VerbAsk {
		if q != asked || q.ClaimEpoch != *ev.ClaimEpoch || model.FamilyActor(q.Family) != ev.Actor {
			return fmt.Errorf("seq %d: question on %s contradicts its ask event", ev.Seq, id)
		}
		ts.questions[id] = q
		return nil
	}
	if q.AnsweredBy != ev.Actor || (ev.Actor != model.ActorHuman && ev.Actor != ts.owners[*ev.Stm]) {
		return fmt.Errorf("seq %d: answer on %s contradicts its event", ev.Seq, id)
	}
	if asked != ts.questions[id] {
		return fmt.Errorf("seq %d: answer on %s is not for the open question", ev.Seq, id)
	}
	delete(ts.questions, id)
	return nil
}

// checkLand accepts one land per round, and only an outcome that matches the new status (KV-19).
func (ts *traceState) checkLand(ev model.Event) error {
	if ts.failed[*ev.HandoffID] {
		return fmt.Errorf("seq %d: land of %s repeats a failed land without rework", ev.Seq, *ev.HandoffID)
	}
	settled := *ev.ToStatus == model.EventStatus(model.HandoffSettled)
	if ev.IntegrationPassed == nil || *ev.IntegrationPassed != settled {
		return fmt.Errorf("seq %d: land of %s to %s contradicts integration_passed", ev.Seq, *ev.HandoffID, *ev.ToStatus)
	}
	ts.failed[*ev.HandoffID] = !settled
	return ts.checkReworkBase(ev)
}

func (ts *traceState) checkReworkBase(ev model.Event) error {
	if ev.ReworkBase != "" && (ev.Verb != model.VerbRework || ev.HandoffID == nil || !ts.failed[*ev.HandoffID]) {
		return fmt.Errorf("seq %d: rework_base without a failed land", ev.Seq)
	}
	if ev.HandoffID != nil && ev.Verb == model.VerbRework {
		ts.failed[*ev.HandoffID] = false
	}
	return nil
}

func (ts *traceState) checkResetShift(ev model.Event) error {
	shift := *ev.ClockShiftNs
	if ev.Verb != model.VerbReset || ev.Actor != model.ActorHuman || ev.ReworkBase != "" || shift < 0 || shift > ev.TsNs {
		return fmt.Errorf("seq %d: invalid clock_shift_ns", ev.Seq)
	}
	ts.prevHumanRs = false
	ts.lastTsNs = ev.TsNs - shift
	return nil
}

func checkExtensionKeys(m map[string]jsontext.Value, verb model.Verb) error {
	if v, ok := m["clock_shift_ns"]; ok && v.Kind() != '0' {
		return errors.New("clock_shift_ns must be a number")
	}
	if v, ok := m["rework_base"]; ok && (v.Kind() != '"' || len(v) <= 2) {
		return errors.New("rework_base must be a non-empty string")
	}
	if v, ok := m["land_base"]; ok && (verb != model.VerbLand || v.Kind() != '"' || len(v) <= 2) {
		return errors.New("land_base must be a non-empty string on land")
	}
	return checkBinaryField(m, verb)
}

func checkBinaryField(m map[string]jsontext.Value, verb model.Verb) error {
	if v, ok := m["has_binary"]; ok {
		if verb != model.VerbDeliver && verb != model.VerbLand {
			return errors.New("has_binary outside deliver or land")
		}
		if v.Kind() != 't' && v.Kind() != 'f' {
			return errors.New("has_binary must be a boolean")
		}
	}
	return nil
}
