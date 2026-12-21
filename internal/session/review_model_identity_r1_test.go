package session

// Independent V-3021 round 1 review of H-3002 served-model identity extraction.
// Inputs are synthetic and derived from source.json revision 1 criteria.
// Cross-provider envelopes, wrappers and adapter checks reuse r2uProviders,
// r2uWrappers, r2uClaudeTop, r2uAssertExact, r2uRunWorker, r2uKeys,
// r2uFirstNumber and assertNoForbiddenSubstrings from review_usage_r2_test.go
// and execution_test.go.

import (
	"slices"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
)

const r1mClaudeTop = `{"type":"result","subtype":"success","is_error":false,"session_id":"sid-r1m-raw","model":"claude-opus-5-6","total_cost_usd":0,"usage":{"input_tokens":21,"cache_creation_input_tokens":0,"cache_read_input_tokens":22,"output_tokens":23},"modelUsage":{"claude-opus-5-6":{"inputTokens":21,"outputTokens":23}}}`

func r1mEnvelope(modelUsage string) string {
	return `{"type":"result","modelUsage":` + modelUsage + `}`
}

func r1mSingle(id, entry string) string {
	return r1mEnvelope(`{"` + id + `":` + entry + `}`)
}

func r1mAssertUnknown(t *testing.T, label, provider, stdout string) {
	t.Helper()
	if got := extractServedIdentity(provider, []byte(stdout)); got != (servedIdentity{}) {
		t.Errorf("%s (provider=%q): got %+v, want all-empty unknown", label, provider, got)
	}
}

func r1mAssertModel(t *testing.T, label, provider, stdout, wantModel string) {
	t.Helper()
	got := extractServedIdentity(provider, []byte(stdout))
	want := servedIdentity{ServedModel: wantModel}
	if got != want {
		t.Errorf("%s (provider=%q): got %+v, want %+v", label, provider, got, want)
	}
}

// TestR1MIDCanonicalClaudeAndUnknownFields checks positive canonical Claude IDs
// and confirms ModelRevision and InferenceProvider always stay unknown even when
// provider output includes unrelated revision/service claims.
func TestR1MIDCanonicalClaudeAndUnknownFields(t *testing.T) {
	ids := []string{
		"claude-opus-5-6",
		"claude-sonnet-5-6",
		"claude-haiku-5-5",
		"claude-opus-4-20250514",
		"claude-opus-4-1-20250805",
		"claude-sonnet-4-5-20250929",
		"claude-3-opus-20240229",
		"claude-3-5-sonnet-20241022",
		"claude-3-7-sonnet-20250219",
		"claude-3-haiku-20240307",
	}
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			raw := r1mSingle(id, `{"inputTokens":1,"model_revision":"rev-1","inference_provider":"anthropic"}`)
			r1mAssertModel(t, id, "claude", raw, id)
		})
	}
}

func TestR1MIDAcceptedClaudeShapes(t *testing.T) {
	cases := map[string]string{
		"realistic result":             r1mClaudeTop,
		"empty entry object":           r1mSingle("claude-sonnet-5-6", `{}`),
		"whitespace padding":           " \t\r\n" + r1mClaudeTop + "\r\n\t ",
		"multiline envelope":           "{\n  \"type\": \"result\",\n  \"modelUsage\": {\n    \"claude-sonnet-5-6\": {}\n  }\n}\n",
		"escaped model key":            r1mSingle(`claude\u002dsonnet-5-6`, `{}`),
		"escaped matching model":       `{"type":"result","model":"\u0063laude-sonnet-5-6","modelUsage":{"claude-sonnet-5-6":{}}}`,
		"is_error result":              `{"type":"result","is_error":true,"modelUsage":{"claude-sonnet-5-6":{}}}`,
		"revision fields kept empty":   `{"type":"result","model_revision":"2026-01-01","inference_provider":"anthropic","service":"bedrock","modelUsage":{"claude-sonnet-5-6":{}}}`,
		"decoy text and nested fields": `{"type":"result","result":"claude-opus-5-6 {{[","session_id":"claude-opus-5-6","usage":{"model":"claude-opus-5-6"},"metadata":{"inference_provider":"vertex"},"modelUsage":{"claude-sonnet-5-6":{}}}`,
		"deep braces in string":        `{"type":"result","result":"` + strings.Repeat("{", maxNestingDepth+20) + `","modelUsage":{"claude-sonnet-5-6":{}}}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			want := "claude-sonnet-5-6"
			if name == "realistic result" || name == "whitespace padding" {
				want = "claude-opus-5-6"
			}
			r1mAssertModel(t, name, "claude", raw, want)
		})
	}
	r1mAssertModel(t, "capitalized provider", "Claude", r1mClaudeTop, "claude-opus-5-6")
}

// TestR1MIDRejectsFabricatedAndArbitraryModelKeys tests arbitrary keys, aliases,
// vendor-prefixed IDs, injection strings and plausible-but-fabricated Claude
// model names.
func TestR1MIDRejectsFabricatedAndArbitraryModelKeys(t *testing.T) {
	fabricated := []string{
		"claude-secret-1",
		"claude-prompt-5-6",
		"claude-canary-4-5-20250929",
		"claude-notamodel-1-2",
		"claude-fake-4-20250514",
		"claude-admin-9-9",
		"claude-unknown-1",
		"claude-a-0",
		"claude-3-secret-20250101",
		"claude-3-7-payload-20250219",
		"claude-opus-0-0",
		"claude-opus-99-99",
		"claude-opus-5-6-00000000",
		"claude-opus-5-6-99999999",
		"claude-opus-5-6-20251345",
		"claude-opus-5-6-20250230",
	}
	for _, id := range fabricated {
		t.Run("fabricated/"+id, func(t *testing.T) {
			r1mAssertUnknown(t, "fabricated key", "claude", r1mSingle(id, `{}`))
		})
	}
	unsafe := []string{
		"",
		"opus",
		"sonnet",
		"haiku",
		"default",
		"latest",
		"claude-opus",
		"claude-opus-latest",
		"claude-opus-5-6-high",
		"claude-opus-5-6-thinking",
		"claude-opus-5-6[1m]",
		"claude-opus-5-6-v1:0",
		"claude-sonnet-4@20250514",
		"us.anthropic.claude-opus-5-6",
		"global.anthropic.claude-opus-5-6",
		"anthropic/claude-opus-5-6",
		"anthropic.claude-opus-5-6",
		"Claude-Opus-5-6",
		"CLAUDE-OPUS-5-6",
		" claude-opus-5-6",
		"claude-opus-5-6 ",
		`claude-opus-5-6\n`,
		`claude-opus-5-6\u0000`,
		"claude-opus-5-6/x",
		"claude-opus-5-6?x=1",
		"../claude-opus-5-6",
		"gpt-6.3-astra",
		"gemini-4-neon",
		"gemini-helium-high",
		"codex-mini",
		"<synthetic>",
	}
	for _, id := range unsafe {
		t.Run("unsafe/"+id, func(t *testing.T) {
			r1mAssertUnknown(t, "unsafe key", "claude", r1mSingle(id, `{}`))
		})
	}
}

// TestR1MIDRejectsAmbiguousAndConflicting verifies multi-model ambiguity,
// conflicting model claims, non-object entries, duplicate keys and case variants.
func TestR1MIDRejectsAmbiguousAndConflicting(t *testing.T) {
	cases := map[string]string{
		"empty modelUsage":             r1mEnvelope(`{}`),
		"two canonical models":         r1mEnvelope(`{"claude-opus-5-6":{},"claude-sonnet-5-6":{}}`),
		"canonical plus synthetic":     r1mEnvelope(`{"claude-opus-5-6":{},"<synthetic>":{}}`),
		"canonical plus null sibling":  r1mEnvelope(`{"claude-opus-5-6":{},"claude-sonnet-5-6":null}`),
		"conflicting model":            `{"type":"result","model":"claude-sonnet-5-6","modelUsage":{"claude-opus-5-6":{}}}`,
		"alias conflicting model":      `{"type":"result","model":"opus","modelUsage":{"claude-opus-5-6":{}}}`,
		"empty string model":           `{"type":"result","model":"","modelUsage":{"claude-opus-5-6":{}}}`,
		"uppercase conflicting model":  `{"type":"result","model":"CLAUDE-OPUS-5-6","modelUsage":{"claude-opus-5-6":{}}}`,
		"trailing space model":         `{"type":"result","model":"claude-opus-5-6 ","modelUsage":{"claude-opus-5-6":{}}}`,
		"model number":                 `{"type":"result","model":1,"modelUsage":{"claude-opus-5-6":{}}}`,
		"model bool":                   `{"type":"result","model":true,"modelUsage":{"claude-opus-5-6":{}}}`,
		"model array":                  `{"type":"result","model":["claude-opus-5-6"],"modelUsage":{"claude-opus-5-6":{}}}`,
		"model object":                 `{"type":"result","model":{},"modelUsage":{"claude-opus-5-6":{}}}`,
		"model without modelUsage":     `{"type":"result","model":"claude-opus-5-6"}`,
		"null entry":                   r1mSingle("claude-opus-5-6", `null`),
		"bool entry":                   r1mSingle("claude-opus-5-6", `true`),
		"number entry":                 r1mSingle("claude-opus-5-6", `0`),
		"string entry":                 r1mSingle("claude-opus-5-6", `"{}"`),
		"array entry":                  r1mSingle("claude-opus-5-6", `[{}]`),
		"duplicate modelUsage same":    `{"type":"result","modelUsage":{"claude-opus-5-6":{}},"modelUsage":{"claude-opus-5-6":{}}}`,
		"duplicate modelUsage diff":    `{"type":"result","modelUsage":{"claude-opus-5-6":{}},"modelUsage":{"claude-sonnet-5-6":{}}}`,
		"duplicate model same":         `{"type":"result","model":"claude-opus-5-6","model":"claude-opus-5-6","modelUsage":{"claude-opus-5-6":{}}}`,
		"duplicate model diff":         `{"type":"result","model":"claude-opus-5-6","model":"claude-sonnet-5-6","modelUsage":{"claude-opus-5-6":{}}}`,
		"duplicate type":               `{"type":"result","type":"result","modelUsage":{"claude-opus-5-6":{}}}`,
		"escaped duplicate type":       `{"type":"result","\u0074ype":"result","modelUsage":{"claude-opus-5-6":{}}}`,
		"escaped duplicate modelUsage": `{"type":"result","modelUsage":{"claude-opus-5-6":{}},"\u006dodelUsage":{"claude-opus-5-6":{}}}`,
		"escaped duplicate model key":  r1mEnvelope(`{"claude-opus-5-6":{},"claude\u002dopus-5-6":{}}`),
		"duplicate in entry":           r1mSingle("claude-opus-5-6", `{"inputTokens":1,"inputTokens":2}`),
		"escaped duplicate in entry":   r1mSingle("claude-opus-5-6", `{"inputTokens":1,"\u0069nputTokens":2}`),
		"duplicate in ignored usage":   `{"type":"result","usage":{"input_tokens":1,"input_tokens":2},"modelUsage":{"claude-opus-5-6":{}}}`,
		"case type":                    `{"Type":"result","modelUsage":{"claude-opus-5-6":{}}}`,
		"case modelUsage":              `{"type":"result","ModelUsage":{"claude-opus-5-6":{}}}`,
		"nested in usage":              `{"type":"result","usage":{"modelUsage":{"claude-opus-5-6":{}}}}`,
		"nested in result":             `{"type":"result","result":{"modelUsage":{"claude-opus-5-6":{}}}}`,
		"nested in data":               `{"type":"result","data":{"modelUsage":{"claude-opus-5-6":{}}}}`,
		"two identical results":        r1mClaudeTop + "\n" + r1mClaudeTop,
		"two conflicting results":      r1mClaudeTop + "\n" + r1mSingle("claude-sonnet-5-6", `{}`),
		"system then result":           `{"type":"system"}` + "\n" + r1mClaudeTop,
		"result then assistant":        r1mClaudeTop + "\n" + `{"type":"assistant"}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			r1mAssertUnknown(t, name, "claude", raw)
		})
	}
}

// TestR1MIDStrictParsingAndBounds verifies strict JSON syntax, UTF-8 validity,
// control characters, trailing tokens, size caps and nesting depth limits.
func TestR1MIDStrictParsingAndBounds(t *testing.T) {
	top := r1mSingle("claude-opus-5-6", `{}`)
	cases := map[string]string{
		"empty":                  "",
		"whitespace only":        " \t\r\n ",
		"null":                   "null",
		"bool":                   "true",
		"number":                 "123",
		"string":                 `"claude-opus-5-6"`,
		"array":                  "[" + top + "]",
		"free text":              "Served by claude-opus-5-6",
		"missing type":           `{"modelUsage":{"claude-opus-5-6":{}}}`,
		"wrong type":             `{"type":"assistant","modelUsage":{"claude-opus-5-6":{}}}`,
		"trailing space type":    `{"type":"result ","modelUsage":{"claude-opus-5-6":{}}}`,
		"non-string type":        `{"type":["result"],"modelUsage":{"claude-opus-5-6":{}}}`,
		"leading banner":         "loading...\n" + top,
		"trailing text":          top + " ok",
		"trailing object":        top + " {}",
		"trailing null":          top + " null",
		"ansi prefix":            "\x1b[32m" + top,
		"ansi suffix":            top + "\x1b[0m",
		"utf8 bom bytes":         "\xef\xbb\xbf" + top,
		"utf8 bom rune":          "\ufeff" + top,
		"truncated":              top[:len(top)-1],
		"extra brace":            top + "}",
		"trailing comma":         top[:len(top)-1] + ",}",
		"single quotes":          `{'type':'result','modelUsage':{'claude-opus-5-6':{}}}`,
		"unquoted key":           `{type:"result",modelUsage:{"claude-opus-5-6":{}}}`,
		"line comment":           top + "// comment",
		"block comment":          "/*c*/" + top,
		"invalid utf8 key":       r1mSingle("claude-opus-5-6\xff", `{}`),
		"invalid utf8 value":     `{"type":"result","result":"` + "\xff" + `","modelUsage":{"claude-opus-5-6":{}}}`,
		"invalid utf8 trailing":  top + "\xff",
		"overlong utf8":          `{"type":"result","result":"` + "\xc0\xaf" + `","modelUsage":{"claude-opus-5-6":{}}}`,
		"lone high surrogate":    `{"type":"result","result":"\ud800","modelUsage":{"claude-opus-5-6":{}}}`,
		"lone low surrogate":     `{"type":"result","result":"\udc00","modelUsage":{"claude-opus-5-6":{}}}`,
		"raw nul in string":      `{"type":"result","result":"a` + "\x00" + `b","modelUsage":{"claude-opus-5-6":{}}}`,
		"raw newline in string":  `{"type":"result","result":"a` + "\n" + `b","modelUsage":{"claude-opus-5-6":{}}}`,
		"depth over limit top":   `{"x":` + strings.Repeat("[", maxNestingDepth) + strings.Repeat("]", maxNestingDepth) + `,` + top[1:],
		"depth over limit entry": r1mSingle("claude-opus-5-6", `{"x":`+strings.Repeat("[", maxNestingDepth-2)+strings.Repeat("]", maxNestingDepth-2)+`}`),
		"oversized by one":       top + strings.Repeat(" ", maxUsageScanBytes-len(top)+1),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			r1mAssertUnknown(t, name, "claude", raw)
		})
	}
	t.Run("at size limit", func(t *testing.T) {
		raw := top + strings.Repeat(" ", maxUsageScanBytes-len(top))
		r1mAssertModel(t, "at size limit", "claude", raw, "claude-opus-5-6")
	})
	t.Run("at depth limit", func(t *testing.T) {
		deep := strings.Repeat("[", maxNestingDepth-1) + strings.Repeat("]", maxNestingDepth-1)
		raw := `{"x":` + deep + `,` + top[1:]
		r1mAssertModel(t, "at depth limit", "claude", raw, "claude-opus-5-6")
	})
}

// TestR1MIDUnsupportedSourcesAndCrossProvider checks that unsupported providers,
// executable paths, model names and wrapped records never yield a served model.
func TestR1MIDUnsupportedSourcesAndCrossProvider(t *testing.T) {
	unsupported := []string{
		"codex", "gemini", "agy", "", "anthropic", "openai", "google",
		"claude-code", "claude-opus-5-6", "/usr/bin/claude", "claude ", " claude",
	}
	for _, p := range unsupported {
		t.Run("provider/"+p, func(t *testing.T) {
			r1mAssertUnknown(t, "unsupported provider", p, r1mClaudeTop)
		})
	}
	for _, p := range r2uProviders() {
		if p.name == "claude" {
			continue
		}
		t.Run("envelope/"+p.name, func(t *testing.T) {
			raw := `{"model":"claude-opus-5-6","modelUsage":{"claude-opus-5-6":{}},` + p.top[1:]
			r1mAssertUnknown(t, "other provider own", p.name, raw)
			r1mAssertUnknown(t, "other provider as claude", "claude", raw)
		})
	}
	for _, w := range r2uWrappers() {
		t.Run("wrapped/"+w.name, func(t *testing.T) {
			wrapped := w.build(t, r1mClaudeTop)
			r1mAssertUnknown(t, "wrapped alone", "claude", wrapped)
			r1mAssertUnknown(t, "wrapped before", "claude", wrapped+"\n"+r1mClaudeTop)
			r1mAssertUnknown(t, "wrapped after", "claude", r1mClaudeTop+"\n"+wrapped)
		})
	}
}

// TestR1MIDPreservesUsageAndSessionBehavior confirms usage extraction and
// persisted worker attempt records remain unchanged and do not leak model keys.
func TestR1MIDPreservesUsageAndSessionBehavior(t *testing.T) {
	want := r2uWant{
		cov: execution.CoverageComplete, attr: execution.AttributionTurn,
		in: r2uI(21), out: r2uI(23), cached: r2uI(22), create: r2uI(0), cost: r2uF(0),
	}
	r2uAssertExact(t, "usage with canonical modelUsage", extractExecutionUsage("claude", []byte(r1mClaudeTop), false), want)
	r1mAssertModel(t, "identity from same envelope", "claude", r1mClaudeTop, "claude-opus-5-6")

	control := r2uRunWorker(t, "claude", "", "")
	got := r2uRunWorker(t, "claude", r1mClaudeTop+"\n", "")
	r2uAssertExact(t, "worker usage", got.attempt.Usage, want)
	if v, ok := r2uFirstNumber(t, got.outcome, "schema_version"); !ok || v != "2" {
		t.Fatalf("expected v2 outcome, got %s", got.outcome)
	}
	if slices.Contains(r2uKeys(t, control.outcome), "usage") {
		t.Fatalf("control without stdout must stay v1: %s", control.outcome)
	}
	forbidden := []string{"sid-r1m-raw", "claude-opus-5-6", "modelUsage", "served_model", "model_revision", "inference_provider"}
	assertNoForbiddenSubstrings(t, "outcome", got.outcome, forbidden)
	assertNoForbiddenSubstrings(t, "start", got.start, forbidden)
}
