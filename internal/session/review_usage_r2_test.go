package session

// Independent V-2032 review of H-2004 round 2 provider usage observations.
// Inputs are synthetic and designed from the public acceptance cases and the
// "2B-envelope" clarification: only top-level provider envelopes count, child
// records inside arrays, wrapping objects (valid, malformed or truncated) and
// strings never do, and an unrepresentable positive cost never becomes an
// observed zero in parsing or on disk. Ledger fixtures reuse r3Repo, r3ID,
// r3Start, r3Outcome, r3OutcomePath and r3SeedLedger from
// review_execution_r3_test.go; adapter fixtures reuse newWorkerFixture,
// hookRunner, listExecutionIDs and mustReadAttempt from execution_test.go.

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

// Top-level envelopes with distinct small values and explicit zeros.
const (
	r2uCodexTop  = `{"type":"turn.completed","usage":{"input_tokens":11,"cached_input_tokens":0,"output_tokens":13,"reasoning_output_tokens":0}}`
	r2uClaudeTop = `{"type":"result","subtype":"success","is_error":false,"session_id":"sid-r2u-raw","model":"model-r2u-name","total_cost_usd":0,"usage":{"input_tokens":21,"cache_creation_input_tokens":0,"cache_read_input_tokens":22,"output_tokens":23},"modelUsage":{"model-r2u-name":{"inputTokens":7099}}}`
	r2uAgyTop    = `{"conversation_id":"conv-r2u-raw","usage":{"input_tokens":31,"output_tokens":32,"cache_read_tokens":0,"thinking_tokens":33,"total_tokens":96}}`
)

// Event-shaped child records; every counter is in 7001..7006 or 70.06 so any
// leak into the top-level observation is detectable.
const (
	r2uCodexChild  = `{"type":"turn.completed","usage":{"input_tokens":7001,"cached_input_tokens":7002,"output_tokens":7003,"reasoning_output_tokens":7004}}`
	r2uClaudeChild = `{"type":"result","total_cost_usd":70.06,"usage":{"input_tokens":7001,"cache_creation_input_tokens":7002,"cache_read_input_tokens":7003,"output_tokens":7004}}`
	r2uAgyChild    = `{"session_id":"child-r2u","usage":{"input_tokens":7001,"output_tokens":7002,"cache_read_tokens":7003,"thinking_tokens":7004,"total_tokens":7005}}`
)

type r2uProvider struct {
	name, top, child string
	want             r2uWant
}

func r2uI(v int64) *int64     { return &v }
func r2uF(v float64) *float64 { return &v }

// r2uWant lists the exact expected observation; nil pointers must be nil.
type r2uWant struct {
	cov                                  execution.UsageCoverage
	attr                                 execution.UsageAttribution
	in, out, cached, create, reason, tot *int64
	cost                                 *float64
}

func r2uProviders() []r2uProvider {
	return []r2uProvider{
		{name: "codex", top: r2uCodexTop, child: r2uCodexChild, want: r2uWant{
			cov: execution.CoverageComplete, attr: execution.AttributionTurn,
			in: r2uI(11), out: r2uI(13), cached: r2uI(0), reason: r2uI(0),
		}},
		{name: "claude", top: r2uClaudeTop, child: r2uClaudeChild, want: r2uWant{
			cov: execution.CoverageComplete, attr: execution.AttributionTurn,
			in: r2uI(21), out: r2uI(23), cached: r2uI(22), create: r2uI(0), cost: r2uF(0),
		}},
		{name: "gemini", top: r2uAgyTop, child: r2uAgyChild, want: r2uWant{
			cov: execution.CoverageComplete, attr: execution.AttributionTurn,
			in: r2uI(31), out: r2uI(32), cached: r2uI(0), reason: r2uI(33), tot: r2uI(96),
		}},
	}
}

func r2uPtrEq[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func r2uAssertExact(t *testing.T, label string, u *execution.Usage, w r2uWant) {
	t.Helper()
	if u == nil {
		t.Fatalf("%s: expected usage observation, got nil", label)
	}
	if u.Coverage != w.cov || u.Attribution != w.attr || !r2uCountersMatch(u, w) {
		t.Fatalf("%s: got %s, want %+v", label, r2uDump(u), w)
	}
}

func r2uCountersMatch(u *execution.Usage, w r2uWant) bool {
	return r2uPtrEq(u.InputTokens, w.in) && r2uPtrEq(u.OutputTokens, w.out) &&
		r2uPtrEq(u.CachedInputTokens, w.cached) && r2uPtrEq(u.CacheCreationInputTokens, w.create) &&
		r2uPtrEq(u.ReasoningTokens, w.reason) && r2uPtrEq(u.TotalTokens, w.tot) &&
		r2uPtrEq(u.ReportedCostUSD, w.cost)
}

func r2uDump(u *execution.Usage) string {
	if u == nil {
		return "<nil>"
	}
	data, err := json.Marshal(u)
	if err != nil {
		return err.Error()
	}
	return string(data)
}

// r2uAssertNoChild fails when any child counter or cost reached the
// observation, or when an observation built from no qualifying top-level
// envelope claims complete coverage.
func r2uAssertNoChild(t *testing.T, label string, u *execution.Usage) {
	t.Helper()
	if u == nil {
		return
	}
	for _, p := range []*int64{u.InputTokens, u.OutputTokens, u.CachedInputTokens, u.CacheCreationInputTokens, u.ReasoningTokens, u.TotalTokens} {
		if p != nil && *p >= 7001 && *p <= 7006 {
			t.Fatalf("%s: child counter %d promoted to top-level usage: %s", label, *p, r2uDump(u))
		}
	}
	if u.ReportedCostUSD != nil && *u.ReportedCostUSD == 70.06 {
		t.Fatalf("%s: child cost promoted to top-level usage: %s", label, r2uDump(u))
	}
}

func r2uQuote(t *testing.T, s string) string {
	t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

type r2uWrap struct {
	name string
	// valid wrappers leave the scanner able to observe a following top-level
	// envelope exactly.
	valid bool
	build func(t *testing.T, child string) string
}

func r2uWrappers() []r2uWrap {
	deepOpen, deepClose := strings.Repeat("[", 80), strings.Repeat("]", 80)
	return []r2uWrap{
		{"multiline array", true, func(_ *testing.T, c string) string { return "[\n" + c + ",\n  " + c + "\n]" }},
		{"single-line array", true, func(_ *testing.T, c string) string { return "[" + c + "," + c + "]" }},
		{"indented multiline array", true, func(_ *testing.T, c string) string { return "  [\n    " + c + "\n  ]" }},
		{"deep multiline array", true, func(_ *testing.T, c string) string { return deepOpen + "\n" + c + "\n" + deepClose }},
		{"multiline wrapping object", true, func(_ *testing.T, c string) string {
			return `{"type":"wrapper","events":[` + "\n" + c + ",\n" + c + "\n]}"
		}},
		{"wrapping object member value", true, func(_ *testing.T, c string) string { return `{"child":` + "\n" + c + "\n}" }},
		{"turn.completed envelope wrapping child", true, func(_ *testing.T, c string) string {
			return `{"type":"turn.completed","session_id":"w","children":[` + "\n" + c + "\n]}"
		}},
		{"result envelope wrapping child", true, func(_ *testing.T, c string) string {
			return `{"type":"result","conversation_id":"w","children":[` + "\n" + c + "\n]}"
		}},
		{"turn.completed envelope nesting child", true, func(_ *testing.T, c string) string {
			return `{"type":"turn.completed","session_id":"w","item":` + c + `}`
		}},
		{"result envelope nesting child", true, func(_ *testing.T, c string) string {
			return `{"type":"result","conversation_id":"w","item":` + c + `}`
		}},
		{"embedded string", true, func(t *testing.T, c string) string {
			return `{"type":"item.completed","item":{"type":"command_execution","aggregated_output":` + r2uQuote(t, c+"\n"+c) + `}}`
		}},
		{"prefixed log line", true, func(_ *testing.T, c string) string { return "tool output: " + c }},
		{"truncated wrapping object", false, func(_ *testing.T, c string) string {
			return `{"type":"wrapper","events":[` + "\n" + c + ",\n" + c + "\n"
		}},
		{"truncated multiline array", false, func(_ *testing.T, c string) string { return "[\n" + c + ",\n" + c + ",\n" }},
		{"malformed wrapping object", false, func(_ *testing.T, c string) string {
			return `{"events":[` + "\n" + c + ",\n" + "not json at all\n" + c + "\n]}"
		}},
		{"malformed multiline array", false, func(_ *testing.T, c string) string { return "[\n" + c + ",\n" + "oops,\n" + c + "\n]" }},
		{"unterminated string wrapper", false, func(_ *testing.T, c string) string {
			return `{"note":"unterminated` + "\n" + c + "\n" + `"}`
		}},
		{"text-prefixed wrapper", false, func(_ *testing.T, c string) string {
			return "payload = {\n" + `"events": [` + "\n" + c + "\n]}"
		}},
		{"array closed then child on same line", false, func(_ *testing.T, c string) string { return "[\n" + c + "\n] " + c }},
		{"two objects on one line", false, func(_ *testing.T, c string) string { return `{"type":"x"}` + c }},
	}
}

// TestR2UTopLevelEnvelopePositiveControls proves each provider's ordinary
// top-level JSONL envelope is observed exactly, including explicit zeros.
func TestR2UTopLevelEnvelopePositiveControls(t *testing.T) {
	for _, p := range r2uProviders() {
		t.Run(p.name, func(t *testing.T) {
			r2uAssertExact(t, "bare", extractExecutionUsage(p.name, []byte(p.top), false), p.want)
			noise := `{"type":"thread.started"}` + "\n" + "plain progress text\n\n" + p.top + "\r\n" + `{"type":"other","x":[1,{"y":2}]}` + "\n"
			r2uAssertExact(t, "jsonl with noise", extractExecutionUsage(p.name, []byte(noise), false), p.want)
			resumed := p.want
			resumed.attr = execution.AttributionCumulative
			r2uAssertExact(t, "resumed", extractExecutionUsage(p.name, []byte(p.top), true), resumed)
		})
	}
}

// TestR2UChildRecordsNeverCount covers the clarification: arrays (single and
// multiline), wrapping objects (valid, malformed and truncated), strings and
// prefixed lines never contribute child counters. Valid wrappers must also
// leave a following top-level envelope observable exactly.
func TestR2UChildRecordsNeverCount(t *testing.T) {
	for _, p := range r2uProviders() {
		for _, w := range r2uWrappers() {
			t.Run(p.name+"/"+w.name, func(t *testing.T) {
				wrapped := w.build(t, p.child)
				alone := extractExecutionUsage(p.name, []byte(wrapped), false)
				r2uAssertNoChild(t, "wrapper alone", alone)
				if alone != nil && alone.HasAnyCounter() {
					t.Fatalf("wrapper alone produced counters: %s", r2uDump(alone))
				}
				after := extractExecutionUsage(p.name, []byte(wrapped+"\n"+p.top+"\n"), false)
				r2uAssertNoChild(t, "wrapper then top-level", after)
				if w.valid {
					r2uAssertExact(t, "wrapper then top-level", after, p.want)
				}
				before := extractExecutionUsage(p.name, []byte(p.top+"\n"+wrapped), false)
				r2uAssertNoChild(t, "top-level then wrapper", before)
				if w.valid {
					r2uAssertExact(t, "top-level then wrapper", before, p.want)
				} else if before != nil && (before.Coverage == execution.CoverageComplete || before.Attribution == execution.AttributionTurn) {
					t.Fatalf("partial/malformed trailing output must not yield exact single-turn usage: %s", r2uDump(before))
				}
			})
		}
	}
}

// TestR2UEnvelopeIdentityIsProviderSpecific checks type=result for Claude,
// turn.completed for Codex, and a top-level non-empty string ID for agy.
func TestR2UEnvelopeIdentityIsProviderSpecific(t *testing.T) {
	cases := []struct{ provider, name, stdout string }{
		{"claude", "assistant type", strings.Replace(r2uClaudeTop, `"type":"result"`, `"type":"assistant"`, 1)},
		{"claude", "missing type", strings.Replace(r2uClaudeTop, `"type":"result",`, ``, 1)},
		{"claude", "non-string type", strings.Replace(r2uClaudeTop, `"type":"result"`, `"type":["result"]`, 1)},
		{"claude", "type only nested", `{"meta":{"type":"result"},"total_cost_usd":1,"usage":{"input_tokens":1,"cache_creation_input_tokens":1,"cache_read_input_tokens":1,"output_tokens":1}}`},
		{"codex", "turn.started", strings.Replace(r2uCodexTop, "turn.completed", "turn.started", 1)},
		{"codex", "usage only nested", `{"type":"turn.completed","item":{"usage":{"input_tokens":1,"cached_input_tokens":1,"output_tokens":1,"reasoning_output_tokens":1}}}`},
		{"gemini", "no id", `{"usage":{"input_tokens":1,"output_tokens":1,"cache_read_tokens":1,"thinking_tokens":1,"total_tokens":1}}`},
		{"gemini", "empty id", strings.Replace(r2uAgyTop, `"conv-r2u-raw"`, `""`, 1)},
		{"gemini", "numeric id", strings.Replace(r2uAgyTop, `"conv-r2u-raw"`, `12345`, 1)},
		{"gemini", "id only nested", `{"meta":{"session_id":"n"},"usage":{"input_tokens":1,"output_tokens":1,"cache_read_tokens":1,"thinking_tokens":1,"total_tokens":1}}`},
		{"codex", "claude envelope", r2uClaudeTop},
		{"claude", "codex envelope", r2uCodexTop},
		{"unknown-provider", "codex envelope", r2uCodexTop},
	}
	for _, c := range cases {
		t.Run(c.provider+"/"+c.name, func(t *testing.T) {
			if u := extractExecutionUsage(c.provider, []byte(c.stdout), false); u != nil && u.HasAnyCounter() {
				t.Fatalf("non-qualifying envelope produced counters: %s", r2uDump(u))
			}
		})
	}
	// Positive control: session_id is an accepted agy identity.
	sid := strings.Replace(r2uAgyTop, "conversation_id", "session_id", 1)
	r2uAssertExact(t, "agy session_id", extractExecutionUsage("gemini", []byte(sid), false), r2uProviders()[2].want)
}

func r2uClaudeWithCost(raw string) string {
	return strings.Replace(r2uClaudeTop, `"total_cost_usd":0`, `"total_cost_usd":`+raw, 1)
}

// TestR2UCostParsingNeverInventsZero: explicit zero spellings are observed as
// zero; underflow, overflow, negative and non-number costs never are.
func TestR2UCostParsingNeverInventsZero(t *testing.T) {
	long := "0." + strings.Repeat("0", 400) + "1"
	valid := map[string]float64{
		"0": 0, "0.0": 0, "0.000e5": 0, "0e-400": 0, "1.25": 1.25,
		"5e-324": math.SmallestNonzeroFloat64, "1.7976931348623157e308": math.MaxFloat64,
	}
	for raw, want := range valid {
		t.Run("valid "+raw, func(t *testing.T) {
			w := r2uProviders()[1].want
			w.cost = r2uF(want)
			r2uAssertExact(t, raw, extractExecutionUsage("claude", []byte(r2uClaudeWithCost(raw)), false), w)
		})
	}
	for _, raw := range []string{"1e-400", "2e-324", "123e-1000", long, "1e400", "-1", "-1e-400", `"0.5"`, "null", "true", "{}", "[0]"} {
		name := raw
		if len(name) > 20 {
			name = name[:20] + "..."
		}
		t.Run("invalid "+name, func(t *testing.T) {
			u := extractExecutionUsage("claude", []byte(r2uClaudeWithCost(raw)), false)
			if u == nil {
				return
			}
			if u.ReportedCostUSD != nil || u.Coverage == execution.CoverageComplete {
				t.Fatalf("unrepresentable or invalid cost %s observed: %s", name, r2uDump(u))
			}
		})
	}
}

// TestR2UTokenExtremesDuplicatesAndConflicts covers numeric extremes,
// duplicate keys, repeated and contradictory counters and partial output.
func TestR2UTokenExtremesDuplicatesAndConflicts(t *testing.T) {
	t.Run("numeric extremes", testR2UNumericExtremes)
	t.Run("absent counter stays unknown", func(t *testing.T) {
		u := extractExecutionUsage("codex", []byte(`{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":13}}`), false)
		r2uAssertExact(t, "absent", u, r2uWant{cov: execution.CoveragePartial, attr: execution.AttributionTurn, in: r2uI(11), out: r2uI(13)})
	})
	t.Run("duplicate keys", testR2UDuplicateKeys)
	t.Run("repeated and contradictory envelopes", testR2URepeatedAndContradictory)
	t.Run("interrupted and missing output", testR2UInterruptedAndMissing)
}

func r2uCodexInput(in string) string {
	return `{"type":"turn.completed","usage":{"input_tokens":` + in + `,"cached_input_tokens":0,"output_tokens":13,"reasoning_output_tokens":0}}`
}

// r2uAssertInputUnknown accepts no observation, or one whose input stays
// unknown and which never claims complete coverage.
func r2uAssertInputUnknown(t *testing.T, label string, u *execution.Usage) {
	t.Helper()
	if u != nil && (u.InputTokens != nil || u.Coverage == execution.CoverageComplete) {
		t.Fatalf("%s: input observed or complete: %s", label, r2uDump(u))
	}
}

// r2uAssertAmbiguous requires an ambiguous, never complete observation.
func r2uAssertAmbiguous(t *testing.T, label string, u *execution.Usage) {
	t.Helper()
	if u == nil || u.Attribution != execution.AttributionAmbiguous || u.Coverage == execution.CoverageComplete {
		t.Fatalf("%s: expected ambiguous non-complete usage: %s", label, r2uDump(u))
	}
}

func testR2UNumericExtremes(t *testing.T) {
	w := r2uProviders()[0].want
	w.in = r2uI(math.MaxInt64)
	r2uAssertExact(t, "max int64", extractExecutionUsage("codex", []byte(r2uCodexInput("9223372036854775807")), false), w)
	for _, raw := range []string{"9223372036854775808", "1.5", "1.0", "1e3", "-1", "-0", `"11"`, "null", "{}", "[11]"} {
		r2uAssertInputUnknown(t, "invalid input "+raw, extractExecutionUsage("codex", []byte(r2uCodexInput(raw)), false))
	}
}

func testR2UDuplicateKeys(t *testing.T) {
	inner := strings.Replace(r2uCodexTop, `"input_tokens":11`, `"input_tokens":5,"input_tokens":6`, 1)
	r2uAssertInputUnknown(t, "duplicate inner key", extractExecutionUsage("codex", []byte(inner), false))
	outer := strings.TrimSuffix(r2uCodexTop, "}") + `,"usage":{"input_tokens":99}}`
	if u := extractExecutionUsage("codex", []byte(outer), false); u != nil && u.HasAnyCounter() {
		t.Fatalf("duplicate usage member accepted: %s", r2uDump(u))
	}
}

func testR2URepeatedAndContradictory(t *testing.T) {
	u := extractExecutionUsage("gemini", []byte(r2uAgyTop+"\n"+r2uAgyTop+"\n"), false)
	r2uAssertAmbiguous(t, "repeated identical totals", u)
	if u.TotalTokens != nil && *u.TotalTokens != 96 {
		t.Fatalf("repeated totals summed or altered: %s", r2uDump(u))
	}
	u = extractExecutionUsage("codex", []byte(r2uCodexInput("11")+"\n"+r2uCodexInput("40")+"\n"), true)
	r2uAssertAmbiguous(t, "contradictory resumed counters", u)
	if u.InputTokens != nil {
		t.Fatalf("contradictory input must stay unknown: %s", r2uDump(u))
	}
}

func testR2UInterruptedAndMissing(t *testing.T) {
	u := extractExecutionUsage("codex", []byte(r2uCodexTop+"\n"+`{"type":"turn.completed","usage":{"input_tokens":5`), false)
	r2uAssertAmbiguous(t, "interrupted turn", u)
	if u.InputTokens != nil && *u.InputTokens != 11 {
		t.Fatalf("interrupted counter merged: %s", r2uDump(u))
	}
	for _, out := range []string{"", "\n", "not json"} {
		if u := extractExecutionUsage("codex", []byte(out), false); u != nil {
			t.Fatalf("missing output %q produced usage: %s", out, r2uDump(u))
		}
	}
}

// r2uV2Base publishes a valid claude v2 outcome and returns the start and
// outcome bytes for raw mutation.
func r2uV2Base(t *testing.T, cost float64) (string, []byte, []byte) {
	t.Helper()
	repo := r3Repo(t)
	id := r3ID(2032)
	if err := execution.WriteStart(repo, r3Start(id, 1)); err != nil {
		t.Fatal(err)
	}
	u := execution.Usage{
		Provider: execution.UsageProviderClaude, Coverage: execution.CoverageComplete, Attribution: execution.AttributionTurn,
		InputTokens: r2uI(1), OutputTokens: r2uI(2), CachedInputTokens: r2uI(0), CacheCreationInputTokens: r2uI(0),
		ReportedCostUSD: r2uF(cost), ObservedEvents: 1,
	}
	if err := execution.WriteOutcomeWithUsage(repo, r3Outcome(id, 1, r3Int(0), execution.ResultCompletedTransition), u); err != nil {
		t.Fatal(err)
	}
	start, err := os.ReadFile(r3StartPath(repo, id, 1))
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := os.ReadFile(r3OutcomePath(repo, id, 1))
	if err != nil {
		t.Fatal(err)
	}
	return id, start, outcome
}

// r2uSetUsage replaces one usage member's raw JSON text in a v2 record.
func r2uSetUsage(t *testing.T, outcome []byte, key, raw string) []byte {
	t.Helper()
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(outcome, &obj); err != nil {
		t.Fatal(err)
	}
	var usage map[string]jsontext.Value
	if err := json.Unmarshal(obj["usage"], &usage); err != nil {
		t.Fatal(err)
	}
	usage[key] = jsontext.Value(raw)
	data, err := json.Marshal(usage)
	if err != nil {
		t.Fatal(err)
	}
	obj["usage"] = data
	if data, err = json.Marshal(obj); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"`+key+`":`+raw)) {
		t.Fatalf("mutation %s=%s not preserved verbatim: %s", key, raw, data)
	}
	return data
}

// TestR2UDiskCostStrictness: unrepresentable positive costs are rejected on
// disk while explicit zero spellings and the smallest subnormal read exactly.
func TestR2UDiskCostStrictness(t *testing.T) {
	id, start, outcome := r2uV2Base(t, 1.5)
	valid := map[string]float64{"0": 0, "0.0": 0, "0e-400": 0, "5e-324": math.SmallestNonzeroFloat64, "1.5": 1.5}
	for raw, want := range valid {
		t.Run("accept "+raw, func(t *testing.T) {
			repo := r3SeedLedger(t, id, start, r2uSetUsage(t, outcome, "reported_cost_usd", raw))
			a, err := execution.ReadAttempt(repo, id, 1)
			if err != nil || a.Usage == nil || !r2uPtrEq(a.Usage.ReportedCostUSD, r2uF(want)) {
				t.Fatalf("cost %s must read as %v: err=%v usage=%s", raw, want, err, r2uDump(a.Usage))
			}
		})
	}
	long := "0." + strings.Repeat("0", 400) + "1"
	for _, raw := range []string{"1e-400", "2e-324", "123e-1000", long, "1e400", "-1", `"0"`, "true", "{}"} {
		t.Run("reject "+r2uShort(raw), func(t *testing.T) {
			repo := r3SeedLedger(t, id, start, r2uSetUsage(t, outcome, "reported_cost_usd", raw))
			if a, err := execution.ReadAttempt(repo, id, 1); err == nil {
				t.Fatalf("on-disk cost %s accepted as %s", r2uShort(raw), r2uDump(a.Usage))
			}
		})
	}
	t.Run("writer rejects nonfinite and negative", testR2UWriterRejectsCost)
}

func r2uShort(s string) string {
	if len(s) > 20 {
		return s[:20] + "..."
	}
	return s
}

func testR2UWriterRejectsCost(t *testing.T) {
	for _, c := range []float64{math.NaN(), math.Inf(1), -1, math.Copysign(0, -1)} {
		repo := r3Repo(t)
		wid := r3ID(2033)
		if err := execution.WriteStart(repo, r3Start(wid, 1)); err != nil {
			t.Fatal(err)
		}
		u := execution.Usage{
			Provider: execution.UsageProviderClaude, Coverage: execution.CoveragePartial,
			Attribution: execution.AttributionTurn, ReportedCostUSD: r2uF(c), ObservedEvents: 1,
		}
		if err := execution.WriteOutcomeWithUsage(repo, r3Outcome(wid, 1, r3Int(0), execution.ResultCompletedTransition), u); err == nil {
			t.Fatalf("writer accepted cost %v", c)
		}
		r3AssertAbsent(t, r3OutcomePath(repo, wid, 1))
	}
}

// r2uV1Outcome publishes an ordinary v1 outcome for id and returns its bytes.
func r2uV1Outcome(t *testing.T, id string) []byte {
	t.Helper()
	repo := r3Repo(t)
	if err := execution.WriteStart(repo, r3Start(id, 1)); err != nil {
		t.Fatal(err)
	}
	if err := execution.WriteOutcome(repo, r3Outcome(id, 1, r3Int(0), execution.ResultCompletedTransition)); err != nil {
		t.Fatal(err)
	}
	v1, err := os.ReadFile(r3OutcomePath(repo, id, 1))
	if err != nil {
		t.Fatal(err)
	}
	return v1
}

// TestR2UDiskRejectsMalformedAndMisversionedV2 checks strict v2 decoding.
func TestR2UDiskRejectsMalformedAndMisversionedV2(t *testing.T) {
	id, start, outcome := r2uV2Base(t, 0)
	a, err := execution.ReadAttempt(r3SeedLedger(t, id, start, outcome), id, 1)
	if err != nil || a.Usage == nil {
		t.Fatalf("control: explicit-zero v2 record must read: err=%v", err)
	}
	if !r2uPtrEq(a.Usage.ReportedCostUSD, r2uF(0)) || !r2uPtrEq(a.Usage.CachedInputTokens, r2uI(0)) {
		t.Fatalf("control: explicit zeros must be retained: %s", r2uDump(a.Usage))
	}
	for name, data := range r2uMalformedV2(t, r2uV1Outcome(t, id), outcome) {
		t.Run(name, func(t *testing.T) {
			if bytes.Equal(data, outcome) {
				t.Fatalf("mutation %s did not change the record", name)
			}
			if a, err := execution.ReadAttempt(r3SeedLedger(t, id, start, data), id, 1); err == nil {
				t.Fatalf("malformed v2 record accepted: outcome=%+v usage=%s", a.Outcome, r2uDump(a.Usage))
			}
		})
	}
	maxTok := r2uSetUsage(t, outcome, "input_tokens", "9223372036854775807")
	if a, err := execution.ReadAttempt(r3SeedLedger(t, id, start, maxTok), id, 1); err != nil || !r2uPtrEq(a.Usage.InputTokens, r2uI(math.MaxInt64)) {
		t.Fatalf("control: max int64 token must read exactly: err=%v", err)
	}
}

func r2uMalformedV2(t *testing.T, v1, outcome []byte) map[string][]byte {
	t.Helper()
	return map[string][]byte{
		"v2 labeled 1":            bytes.Replace(outcome, []byte(`"schema_version":2`), []byte(`"schema_version":1`), 1),
		"v1 labeled 2":            bytes.Replace(v1, []byte(`"schema_version":1`), []byte(`"schema_version":2`), 1),
		"v2 labeled 3":            bytes.Replace(outcome, []byte(`"schema_version":2`), []byte(`"schema_version":3`), 1),
		"v2 string version":       bytes.Replace(outcome, []byte(`"schema_version":2`), []byte(`"schema_version":"2"`), 1),
		"v2 fractional version":   bytes.Replace(outcome, []byte(`"schema_version":2`), []byte(`"schema_version":2.0`), 1),
		"duplicate top key":       bytes.Replace(outcome, []byte(`"schema_version":2`), []byte(`"schema_version":2,"schema_version":2`), 1),
		"duplicate usage key":     bytes.Replace(outcome, []byte(`"input_tokens":1`), []byte(`"input_tokens":1,"input_tokens":1`), 1),
		"null usage":              r2uSetTop(t, outcome, "usage", "null"),
		"usage extra member":      bytes.Replace(outcome, []byte(`"input_tokens":1`), []byte(`"input_tokens":1,"model":"m"`), 1),
		"usage provider agy":      r2uSetUsage(t, outcome, "provider", `"agy"`),
		"fractional token":        r2uSetUsage(t, outcome, "input_tokens", "1.0"),
		"exponent token":          r2uSetUsage(t, outcome, "input_tokens", "1e2"),
		"negative token":          r2uSetUsage(t, outcome, "input_tokens", "-1"),
		"overflow token":          r2uSetUsage(t, outcome, "input_tokens", "9223372036854775808"),
		"string token":            r2uSetUsage(t, outcome, "input_tokens", `"1"`),
		"complete missing field":  r2uSetUsage(t, outcome, "input_tokens", "null"),
		"unsupported claude tot":  r2uSetUsage(t, outcome, "total_tokens", "3"),
		"unknown with counters":   r2uSetUsage(t, outcome, "coverage", `"unknown"`),
		"trailing data":           append(slices.Clone(outcome), []byte(` {}`)...),
		"truncated":               outcome[:len(outcome)-2],
		"negative observed count": r2uSetUsage(t, outcome, "observed_events", "-1"),
	}
}

func r2uSetTop(t *testing.T, data []byte, key, raw string) []byte {
	t.Helper()
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatal(err)
	}
	obj[key] = jsontext.Value(raw)
	out, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type r2uRun struct {
	err     error
	attempt execution.Attempt
	start   []byte
	outcome []byte
}

func r2uRunWorker(t *testing.T, fam model.FamilyID, stdout, stderr string) r2uRun {
	t.Helper()
	ad, _, _ := newWorkerFixture(t, fam)
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		return ExecResult{Started: true, Stdout: []byte(stdout), Stderr: []byte(stderr)}
	}}
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: fam, Stm: "STM-1", HandoffID: "H-A"}
	err := ad.HandleWake(t.Context(), ev)
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 {
		t.Fatalf("expected one invocation, got %v", ids)
	}
	dir := filepath.Join(ad.primaryRepo, ".kvasir", "executions")
	r := r2uRun{err: err, attempt: mustReadAttempt(t, ad.primaryRepo, ids[0], 1)}
	var rerr error
	if r.start, rerr = os.ReadFile(filepath.Join(dir, ids[0]+"-a1.start.json")); rerr != nil {
		t.Fatal(rerr)
	}
	if r.outcome, rerr = os.ReadFile(filepath.Join(dir, ids[0]+"-a1.outcome.json")); rerr != nil {
		t.Fatal(rerr)
	}
	if !r.attempt.Complete() {
		t.Fatalf("outcome missing: %+v", r.attempt)
	}
	return r
}

func r2uSameTurn(t *testing.T, label string, got, control r2uRun) {
	t.Helper()
	g, c := got.attempt.Outcome, control.attempt.Outcome
	if g.Result != c.Result || g.Started != c.Started || g.SessionLost != c.SessionLost ||
		!r2uPtrEq(g.ExitCode, c.ExitCode) || (got.err == nil) != (control.err == nil) ||
		errors.Is(got.err, ErrIncompleteTurn) != errors.Is(control.err, ErrIncompleteTurn) {
		t.Fatalf("%s: usage changed turn result: got %+v err=%v, control %+v err=%v", label, g, got.err, c, control.err)
	}
}

func r2uKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// TestR2UAdapterPersistsOnlyTopLevelUsage drives the real adapter: child
// records in a multiline array and in stderr never reach disk, an underflowing
// cost stays unknown, raw IDs and model names are absent, the turn result
// matches a usage-free control, and malformed-only output keeps exact v1.
func TestR2UAdapterPersistsOnlyTopLevelUsage(t *testing.T) {
	control := r2uRunWorker(t, "claude", "", "")
	if control.attempt.Usage != nil || slices.Contains(r2uKeys(t, control.outcome), "usage") {
		t.Fatalf("control without stdout must be v1 without usage: %s", control.outcome)
	}
	t.Run("claude wrapped children and underflow cost", func(t *testing.T) { testR2UAdapterClaudeWrapped(t, control) })
	t.Run("agy id never stored", testR2UAdapterAgyID)
	for _, w := range r2uWrappers() {
		if !w.valid {
			t.Run("malformed only keeps v1/"+w.name, func(t *testing.T) { testR2UAdapterMalformedKeepsV1(t, control, w) })
		}
	}
}

func testR2UAdapterClaudeWrapped(t *testing.T, control r2uRun) {
	stdout := "[\n" + r2uClaudeChild + ",\n" + r2uClaudeChild + "\n]\n" + r2uClaudeWithCost("1e-400") + "\n"
	got := r2uRunWorker(t, "claude", stdout, r2uClaudeChild+"\n"+r2uClaudeTop)
	r2uSameTurn(t, "claude", got, control)
	r2uAssertExact(t, "claude", got.attempt.Usage, r2uWant{
		cov: execution.CoveragePartial, attr: execution.AttributionTurn,
		in: r2uI(21), out: r2uI(23), cached: r2uI(22), create: r2uI(0),
	})
	forbidden := []string{"7001", "7002", "7003", "7004", "7099", "70.06", "sid-r2u-raw", "model-r2u-name", "1e-400"}
	assertNoForbiddenSubstrings(t, "outcome", got.outcome, forbidden)
	assertNoForbiddenSubstrings(t, "start", got.start, forbidden)
	if v, ok := r2uFirstNumber(t, got.outcome, "schema_version"); !ok || v != "2" {
		t.Fatalf("usage outcome must be schema_version 2: %s", got.outcome)
	}
}

func testR2UAdapterAgyID(t *testing.T) {
	got := r2uRunWorker(t, "gemini", r2uAgyTop+"\n", "")
	r2uAssertExact(t, "agy", got.attempt.Usage, r2uProviders()[2].want)
	assertNoForbiddenSubstrings(t, "outcome", got.outcome, []string{"conv-r2u-raw", "conversation_id", "session_id"})
	assertNoForbiddenSubstrings(t, "start", got.start, []string{"conv-r2u-raw", "\"usage\""})
}

func testR2UAdapterMalformedKeepsV1(t *testing.T, control r2uRun, w r2uWrap) {
	got := r2uRunWorker(t, "claude", w.build(t, r2uClaudeChild), r2uClaudeTop)
	r2uSameTurn(t, w.name, got, control)
	if got.attempt.Usage != nil || !slices.Equal(r2uKeys(t, got.outcome), r2uKeys(t, control.outcome)) {
		t.Fatalf("malformed-only output must keep exact v1 outcome: %s", got.outcome)
	}
	if v, ok := r2uFirstNumber(t, got.outcome, "schema_version"); !ok || v != "1" {
		t.Fatalf("expected schema_version 1: %s", got.outcome)
	}
}

func r2uFirstNumber(t *testing.T, raw []byte, key string) (string, bool) {
	t.Helper()
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	v, ok := obj[key]
	if !ok || v.Kind() != '0' {
		return "", false
	}
	return string(v), true
}
