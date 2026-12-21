package session

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func TestExtractExecutionUsageProvidersCompleteAndExplicitZero(t *testing.T) {
	t.Run("codex turn.completed complete", testExtractCodexComplete)
	t.Run("claude result complete with separate cache fields and zero cost", testExtractClaudeComplete)
	t.Run("agy multiline requires id and never retains it", testExtractAgyMultilineComplete)
	t.Run("agy without id is ignored", testExtractAgyWithoutIDIgnored)
}

func testExtractCodexComplete(t *testing.T) {
	raw := []byte(
		"{\"type\":\"thread.started\",\"thread_id\":\"tid\"}\n" +
			"{\"type\":\"turn.completed\",\"model\":\"secret-m\",\"usage\":{\"input_tokens\":0,\"output_tokens\":12,\"cached_input_tokens\":0,\"reasoning_output_tokens\":9007199254740993,\"total_tokens\":999}}\n",
	)
	u := extractExecutionUsage("codex", raw, false)
	assertUsageMeta(t, u, execution.UsageProviderCodex, execution.CoverageComplete, execution.AttributionTurn)
	assertInt64Ptr(t, "input", u.InputTokens, 0)
	assertInt64Ptr(t, "output", u.OutputTokens, 12)
	assertInt64Ptr(t, "cached", u.CachedInputTokens, 0)
	assertInt64Ptr(t, "reasoning", u.ReasoningTokens, 9007199254740993)
	if u.TotalTokens != nil || u.ReportedCostUSD != nil || u.CacheCreationInputTokens != nil {
		t.Fatalf("codex must not populate unsupported fields: %+v", u)
	}
}

func testExtractClaudeComplete(t *testing.T) {
	raw := []byte(
		"{\"type\":\"assistant\",\"usage\":{\"input_tokens\":999,\"output_tokens\":999}}\n" +
			"{\"usage\":{\"input_tokens\":10,\"output_tokens\":0,\"cache_read_input_tokens\":5,\"cache_creation_input_tokens\":7},\"total_cost_usd\":0,\"model\":\"secret\",\"type\":\"result\"}\n",
	)
	u := extractExecutionUsage("claude", raw, false)
	assertUsageMeta(t, u, execution.UsageProviderClaude, execution.CoverageComplete, execution.AttributionTurn)
	assertInt64Ptr(t, "input", u.InputTokens, 10)
	assertInt64Ptr(t, "output", u.OutputTokens, 0)
	assertInt64Ptr(t, "cache_read", u.CachedInputTokens, 5)
	assertInt64Ptr(t, "cache_create", u.CacheCreationInputTokens, 7)
	assertFloat64Ptr(t, "cost", u.ReportedCostUSD, 0)
	if u.ReasoningTokens != nil || u.TotalTokens != nil {
		t.Fatalf("claude must not populate unsupported fields: %+v", u)
	}
}

func testExtractAgyMultilineComplete(t *testing.T) {
	raw := []byte("banner line\n\x1b[32m{\n  \"conversation_id\": \"secret-conv-id\",\n  \"usage\": {\n    \"input_tokens\": 10,\n    \"output_tokens\": 20,\n    \"cache_read_tokens\": 3,\n    \"thinking_tokens\": 4,\n    \"total_tokens\": 37\n  },\n  \"cost_usd\": 99.9\n}\n")
	u := extractExecutionUsage("gemini", raw, false)
	assertUsageMeta(t, u, execution.UsageProviderGemini, execution.CoverageComplete, execution.AttributionTurn)
	assertInt64Ptr(t, "input", u.InputTokens, 10)
	assertInt64Ptr(t, "output", u.OutputTokens, 20)
	assertInt64Ptr(t, "cache_read", u.CachedInputTokens, 3)
	assertInt64Ptr(t, "thinking", u.ReasoningTokens, 4)
	assertInt64Ptr(t, "total", u.TotalTokens, 37)
	if u.ReportedCostUSD != nil || u.CacheCreationInputTokens != nil {
		t.Fatalf("agy must not populate unsupported fields: %+v", u)
	}
}

func testExtractAgyWithoutIDIgnored(t *testing.T) {
	raw := []byte(`{"usage":{"input_tokens":10,"output_tokens":20,"total_tokens":30}}`)
	if u := extractExecutionUsage("gemini", raw, false); u != nil {
		t.Fatalf("expected nil usage without conversation_id/session_id, got %+v", u)
	}
}

func TestExtractExecutionUsageResumedMultipleAndConflicting(t *testing.T) {
	t.Run("resumed single event marks cumulative", testExtractResumedCumulative)
	t.Run("repeated identical events are not summed", testExtractRepeatedIdentical)
	t.Run("contradictory counters become unknown without summing", testExtractContradictoryPartial)
	t.Run("all conflicting counters yield unknown coverage", testExtractAllConflicting)
}

func testExtractResumedCumulative(t *testing.T) {
	raw := []byte(`{"type":"turn.completed","usage":{"input_tokens":100,"output_tokens":50,"cached_input_tokens":20,"reasoning_output_tokens":5}}`)
	u := extractExecutionUsage("codex", raw, true)
	assertUsageMeta(t, u, execution.UsageProviderCodex, execution.CoverageComplete, execution.AttributionCumulative)
}

func testExtractRepeatedIdentical(t *testing.T) {
	line := "{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":100,\"output_tokens\":50}}\n"
	u := extractExecutionUsage("codex", []byte(line+line), false)
	assertUsageMeta(t, u, execution.UsageProviderCodex, execution.CoveragePartial, execution.AttributionAmbiguous)
	if u.ObservedEvents != 2 {
		t.Fatalf("observed_events = %d, want 2", u.ObservedEvents)
	}
	assertInt64Ptr(t, "input", u.InputTokens, 100)
	assertInt64Ptr(t, "output", u.OutputTokens, 50)
}

func testExtractContradictoryPartial(t *testing.T) {
	raw := []byte(
		"{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":100,\"output_tokens\":50}}\n" +
			"{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":200,\"output_tokens\":50}}\n",
	)
	u := extractExecutionUsage("codex", raw, false)
	assertUsageMeta(t, u, execution.UsageProviderCodex, execution.CoveragePartial, execution.AttributionAmbiguous)
	if u.ObservedEvents != 2 || u.InputTokens != nil {
		t.Fatalf("unexpected contradictory usage: %+v", u)
	}
	assertInt64Ptr(t, "output", u.OutputTokens, 50)
}

func testExtractAllConflicting(t *testing.T) {
	raw := []byte(
		"{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":10}}\n" +
			"{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":20}}\n",
	)
	u := extractExecutionUsage("codex", raw, false)
	assertUsageMeta(t, u, execution.UsageProviderCodex, execution.CoverageUnknown, execution.AttributionAmbiguous)
	if u.ObservedEvents != 2 || u.HasAnyCounter() {
		t.Fatalf("expected unknown coverage with no counters, got %+v", u)
	}
}

func TestExtractExecutionUsageRejectsMalformedExtremesAndNestedSpoofing(t *testing.T) {
	cases := map[string]struct {
		provider string
		raw      string
	}{
		"nested tool output":    {"claude", `{"type":"result","tool_output":{"type":"result","usage":{"input_tokens":999}},"result":"{\"usage\":{\"input_tokens\":888}}"}`},
		"truncated multiline":   {"claude", "{\"outer\": [\n  {\"type\":\"result\",\"usage\":{\"input_tokens\":999}}\n"},
		"duplicate top key":     {"codex", `{"type":"turn.completed","type":"turn.completed","usage":{"input_tokens":5}}`},
		"duplicate usage key":   {"codex", `{"type":"turn.completed","usage":{"input_tokens":5,"input_tokens":6}}`},
		"duplicate skipped key": {"codex", `{"type":"turn.completed","extra":{"a":1,"a":2},"usage":{"input_tokens":5}}`},
		"fractional token":      {"codex", `{"type":"turn.completed","usage":{"input_tokens":5.0}}`},
		"negative token":        {"codex", `{"type":"turn.completed","usage":{"input_tokens":-1}}`},
		"exponent token":        {"codex", `{"type":"turn.completed","usage":{"input_tokens":1e3}}`},
		"int64 overflow":        {"codex", `{"type":"turn.completed","usage":{"input_tokens":9223372036854775808}}`},
		"negative zero cost":    {"claude", `{"type":"result","total_cost_usd":-0.0}`},
		"overflow cost":         {"claude", `{"type":"result","total_cost_usd":1e309}`},
		"underflow cost":        {"claude", `{"type":"result","total_cost_usd":1e-500}`},
		"wrong event type":      {"claude", `{"type":"system","usage":{"input_tokens":10},"total_cost_usd":1.5}`},
		"trailing line garbage": {"codex", `{"type":"turn.completed","usage":{"input_tokens":5}} trailing`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if u := extractExecutionUsage(tc.provider, []byte(tc.raw), false); u != nil {
				t.Fatalf("expected nil usage for %s, got %+v", name, u)
			}
		})
	}
	t.Run("partial valid with invalid field keeps valid only", testExtractPartialValid)
	t.Run("scan cap truncates before trailing envelope", testExtractScanCapBeforeEnvelope)
	t.Run("scan cap after observed event downgrades coverage", testExtractScanCapAfterEnvelope)
}

func testExtractPartialValid(t *testing.T) {
	raw := []byte(`{"type":"turn.completed","usage":{"input_tokens":0,"output_tokens":-5,"cached_input_tokens":1.5,"reasoning_output_tokens":9223372036854775807}}`)
	u := extractExecutionUsage("codex", raw, false)
	assertUsageMeta(t, u, execution.UsageProviderCodex, execution.CoveragePartial, execution.AttributionTurn)
	assertInt64Ptr(t, "input", u.InputTokens, 0)
	assertInt64Ptr(t, "reasoning", u.ReasoningTokens, math.MaxInt64)
	if u.OutputTokens != nil || u.CachedInputTokens != nil {
		t.Fatalf("invalid fields must stay nil, got %+v", u)
	}
}

func testExtractScanCapBeforeEnvelope(t *testing.T) {
	prefix := bytes.Repeat([]byte("banner\n"), (maxUsageScanBytes/7)+16)
	trailing := []byte(`{"type":"turn.completed","usage":{"input_tokens":99}}`)
	if u := extractExecutionUsage("codex", append(prefix, trailing...), false); u != nil {
		t.Fatalf("expected nil usage beyond scan cap, got %+v", u)
	}
}

func testExtractScanCapAfterEnvelope(t *testing.T) {
	first := []byte("{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":2,\"cached_input_tokens\":0,\"reasoning_output_tokens\":0}}\n")
	pad := bytes.Repeat([]byte("x"), maxUsageScanBytes)
	u := extractExecutionUsage("codex", append(first, pad...), false)
	assertUsageMeta(t, u, execution.UsageProviderCodex, execution.CoveragePartial, execution.AttributionAmbiguous)
}

func TestUsagePersistenceOnRebuildFailureAndRotation(t *testing.T) {
	ad, sb, reg := newWorkerFixture(t, "claude")
	seedPriorSession(t, ad, reg, RoleImplement, "STM-1", "H-A", "expired-sid-u")
	claimed := sb.snap
	claimed.Handoffs = []model.Handoff{
		{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffClaimed, ClaimedBy: famPtr("claude")},
	}
	sb.snaps = []bus.Snapshot{sb.snap, claimed, claimed}

	exit7 := exitCodeErr(t, 7)
	ad.runner = &hookRunner{onRun: func(call int, _ []string, _ string, _ []string) ExecResult {
		if call == 1 {
			return ExecResult{
				Started: true,
				Stdout:  []byte(`{"type":"result","usage":{"input_tokens":11,"output_tokens":0},"total_cost_usd":0.02}`),
				Stderr:  []byte("Error: No conversation found with session ID: expired-sid-u\n"),
				Err:     exit7,
			}
		}
		return ExecResult{
			Started: true,
			Stdout:  []byte(`{"type":"result","session_id":"fresh-u","usage":{"input_tokens":20,"output_tokens":3,"cache_read_input_tokens":0,"cache_creation_input_tokens":0},"total_cost_usd":0}`),
			Stderr:  []byte(`{"type":"result","usage":{"input_tokens":999999}}`),
		}
	}}

	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("expected ErrIncompleteTurn, got %v", err)
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 {
		t.Fatalf("expected 1 invocation id, got %v", ids)
	}
	rotateDiagnostics(t, reg)
	assertRebuildUsagePair(t, ad.primaryRepo, ids[0])
}

func assertRebuildUsagePair(t *testing.T, repo, id string) {
	t.Helper()
	a1 := mustReadAttempt(t, repo, id, 1)
	assertUsageMeta(t, a1.Usage, execution.UsageProviderClaude, execution.CoveragePartial, execution.AttributionCumulative)
	assertInt64Ptr(t, "a1.input", a1.Usage.InputTokens, 11)
	assertInt64Ptr(t, "a1.output", a1.Usage.OutputTokens, 0)
	a2 := mustReadAttempt(t, repo, id, 2)
	assertUsageMeta(t, a2.Usage, execution.UsageProviderClaude, execution.CoverageComplete, execution.AttributionTurn)
	assertInt64Ptr(t, "a2.input", a2.Usage.InputTokens, 20)
	assertInt64Ptr(t, "a2.output", a2.Usage.OutputTokens, 3)
	assertFloat64Ptr(t, "a2.cost", a2.Usage.ReportedCostUSD, 0)
	if _, err := os.Stat(filepath.Join(repo, ".kvasir", "executions", id+"-a1.outcome.json")); err != nil {
		t.Fatalf("expected attempt 1 outcome preserved after diagnostics rotation: %v", err)
	}
}

func TestMalformedUsageNeverChangesTurnResultOrDropsOutcome(t *testing.T) {
	ad, sb, _ := newWorkerFixture(t, "gemini")
	delivered := sb.snap
	delivered.Handoffs = []model.Handoff{
		{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffDelivered},
	}
	sb.snaps = []bus.Snapshot{sb.snap, delivered}
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		return ExecResult{
			Started: true,
			Stdout:  []byte(`{"session_id":"sid-ok","usage":{"input_tokens":-1,"total_tokens":"bad"}}`),
		}
	}}
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); err != nil {
		t.Fatalf("malformed usage must not fail turn: %v", err)
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	a := mustReadAttempt(t, ad.primaryRepo, ids[0], 1)
	if !a.Complete() || a.Outcome.Result != execution.ResultCompletedTransition || a.Usage != nil {
		t.Fatalf("expected completed v1 outcome with nil usage, got %+v", a)
	}
}

func rotateDiagnostics(t *testing.T, reg *Registry) {
	t.Helper()
	for i := range maxDiagnosticFiles + 10 {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012x", i+1000)
		d := AttemptDiagnostic{SchemaVersion: diagSchemaVersion, InvocationID: id, Attempt: 1, BusOutcome: "ok"}
		if _, err := reg.writeDiagnostic(d); err != nil {
			t.Fatalf("writeDiagnostic %d: %v", i, err)
		}
	}
}

func assertUsageMeta(t *testing.T, u *execution.Usage, prov string, cov execution.UsageCoverage, attr execution.UsageAttribution) {
	t.Helper()
	if u == nil || u.Provider != prov || u.Coverage != cov || u.Attribution != attr {
		t.Fatalf("usage meta = %+v, want provider=%s coverage=%s attribution=%s", u, prov, cov, attr)
	}
}

func assertInt64Ptr(t *testing.T, label string, got *int64, want int64) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %d", label, got, want)
	}
}

func assertFloat64Ptr(t *testing.T, label string, got *float64, want float64) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func TestExtractExecutionUsageRejectsNestedAndMalformedContainers(t *testing.T) {
	codexEvt := `{"type":"turn.completed","usage":{"input_tokens":120,"cached_input_tokens":0,"output_tokens":30,"reasoning_output_tokens":0}}`
	claudeEvt := `{"type":"result","total_cost_usd":0,"usage":{"input_tokens":10,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":5}}`
	agyEvt := `{"session_id":"agy-sid-reg","usage":{"input_tokens":3,"output_tokens":4,"cache_read_tokens":0,"thinking_tokens":0,"total_tokens":7}}`
	cases := map[string]struct {
		provider string
		raw      string
	}{
		"single-element multiline array":   {"codex", "[\n" + codexEvt + "\n]\n"},
		"multi-element multiline array":    {"codex", "[\n" + codexEvt + ",\n" + codexEvt + "\n]\n"},
		"agy multiline array":              {"gemini", "[\n" + agyEvt + "\n]\n"},
		"truncated multiline array":        {"codex", "[\n" + codexEvt + "\n"},
		"malformed multiline array":        {"codex", "[ oops\n" + codexEvt + "\n]\n"},
		"nested array in valid wrapper":    {"codex", "{\"type\":\"item.completed\",\"items\":[\n" + codexEvt + "\n]}\n"},
		"malformed wrapper codex":          {"codex", "{\"type\":\"item.completed\", oops \"items\":[\n" + codexEvt + "\n]}\n"},
		"malformed wrapper claude":         {"claude", "{\"type\":\"result\", oops \"child\":\n" + claudeEvt + "\n}\n"},
		"malformed wrapper agy":            {"gemini", "{\"session_id\":\"w\" oops \"child\":\n" + agyEvt + "\n}\n"},
		"malformed wrapper brace in str":   {"codex", "{\"msg\":\"fake }\", oops \"items\":[\n" + codexEvt + "\n]}\n"},
		"prefixed unclosed container":      {"codex", "data: {\n" + codexEvt + "\n}\n"},
		"comma-continued sibling line":     {"codex", codexEvt + ",\n" + codexEvt + "\n"},
		"orphan closing brace before line": {"codex", "}\n" + codexEvt + "\n"},
		"deeply nested wrapper beyond cap": {"codex", bytesRepeatBrace(maxNestingDepth+2) + "\n" + codexEvt + "\n"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if u := extractExecutionUsage(tc.provider, []byte(tc.raw), false); u != nil {
				t.Fatalf("expected nil usage for %s, got %+v", name, u)
			}
		})
	}
}

func bytesRepeatBrace(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = '{'
	}
	return string(b)
}

func TestExtractExecutionUsageTopLevelPositiveControls(t *testing.T) {
	codexEvt := `{"type":"turn.completed","usage":{"input_tokens":120,"cached_input_tokens":0,"output_tokens":30,"reasoning_output_tokens":0}}`
	childEvt := `{"type":"turn.completed","usage":{"input_tokens":999,"cached_input_tokens":0,"output_tokens":1,"reasoning_output_tokens":0}}`
	cases := map[string]string{
		"after multiline array":         "[\n" + childEvt + "\n]\n" + codexEvt + "\n",
		"after multiline valid wrapper": "{\"type\":\"item.completed\",\"item\":\n" + childEvt + "\n}\n" + codexEvt + "\n",
		"after bracketed log banner":    "[INFO] starting session\n" + codexEvt + "\n",
		"pretty top-level object":       "{\n  \"type\": \"turn.completed\",\n  \"usage\": {\n    \"input_tokens\": 120,\n    \"output_tokens\": 30,\n    \"cached_input_tokens\": 0,\n    \"reasoning_output_tokens\": 0\n  }\n}\n",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			u := extractExecutionUsage("codex", []byte(raw), false)
			assertUsageMeta(t, u, execution.UsageProviderCodex, execution.CoverageComplete, execution.AttributionTurn)
			assertInt64Ptr(t, "input", u.InputTokens, 120)
			assertInt64Ptr(t, "output", u.OutputTokens, 30)
		})
	}
	t.Run("duplicate key line then valid event downgrades", func(t *testing.T) {
		raw := "{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":1,\"input_tokens\":2}}\n" + codexEvt + "\n"
		u := extractExecutionUsage("codex", []byte(raw), false)
		assertUsageMeta(t, u, execution.UsageProviderCodex, execution.CoveragePartial, execution.AttributionAmbiguous)
		assertInt64Ptr(t, "input", u.InputTokens, 120)
	})
}

func TestAdapterRejectsNestedContainersAndRetainsV1Outcome(t *testing.T) {
	agyEvt := `{"session_id":"agy-sid-reg","model":"opaque-m","usage":{"input_tokens":3,"output_tokens":4,"cache_read_tokens":0,"thinking_tokens":0,"total_tokens":7}}`
	cases := map[string]string{
		"multiline array":   "[\n" + agyEvt + "\n]\n",
		"malformed wrapper": "{\"session_id\":\"w\" oops \"child\":\n" + agyEvt + "\n}\n",
		"truncated wrapper": "{\"session_id\":\"w\",\"child\":\n" + agyEvt + "\n",
	}
	for name, stdout := range cases {
		t.Run(name, func(t *testing.T) {
			assertAdapterKeepsV1Outcome(t, []byte(stdout))
		})
	}
}

func assertAdapterKeepsV1Outcome(t *testing.T, stdout []byte) {
	t.Helper()
	ad, sb, _ := newWorkerFixture(t, "gemini")
	delivered := sb.snap
	delivered.Handoffs = []model.Handoff{
		{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffDelivered},
	}
	sb.snaps = []bus.Snapshot{sb.snap, delivered}
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		return ExecResult{Started: true, Stdout: stdout}
	}}
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); err != nil {
		t.Fatalf("HandleWake: %v", err)
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 {
		t.Fatalf("expected 1 invocation id, got %v", ids)
	}
	raw, err := os.ReadFile(filepath.Join(ad.primaryRepo, ".kvasir", "executions", ids[0]+"-a1.outcome.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"usage"`)) || !bytes.Contains(raw, []byte(`"schema_version":1`)) {
		t.Fatalf("expected v1 outcome without usage, got %s", raw)
	}
	a := mustReadAttempt(t, ad.primaryRepo, ids[0], 1)
	if !a.Complete() || a.Usage != nil {
		t.Fatalf("expected complete v1 attempt with nil usage, got %+v", a)
	}
}
