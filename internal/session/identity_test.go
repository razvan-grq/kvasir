package session

// Inputs are synthetic.

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

const identityClaudeTop = `{"type":"result","subtype":"success","modelUsage":{"claude-opus-5-6":{"inputTokens":3}}}`

func identityEnvelope(modelUsage string) string {
	return `{"type":"result","modelUsage":` + modelUsage + `}`
}

func identityModel(id string) string {
	return identityEnvelope(`{"` + id + `":{}}`)
}

func assertIdentityUnknown(t *testing.T, provider, stdout string) {
	t.Helper()
	if got := extractServedIdentity(provider, []byte(stdout)); got != (servedIdentity{}) {
		t.Fatalf("provider %q: got %+v, want unknown", provider, got)
	}
}

func TestExtractServedIdentityClaude(t *testing.T) {
	for _, id := range []string{
		"claude-fable-5-2",
		"claude-opus-5-6",
		"claude-opus-5-5",
		"claude-sonnet-5-6",
		"claude-haiku-5-5",
		"claude-sonnet-4-5-20250929",
		"claude-opus-4-1-20250805",
		"claude-opus-4-20250514",
		"claude-3-7-sonnet-20250219",
		"claude-3-5-sonnet-20241022",
		"claude-3-haiku-20240307",
		"claude-3-opus-20240229",
	} {
		t.Run(id, func(t *testing.T) {
			got := extractServedIdentity("claude", []byte(identityModel(id)))
			if want := (servedIdentity{ServedModel: id}); got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestExtractServedIdentityClaudeAcceptedShapes(t *testing.T) {
	cases := map[string]string{
		"surrounding whitespace": "\r\n " + identityClaudeTop + "\r\n",
		"multiline":              "{\n  \"type\": \"result\",\n  \"modelUsage\": {\n    \"claude-opus-5-6\": {}\n  }\n}\n",
		"escaped key":            identityModel(`claude\u002dopus-5-6`),
		"matching model member":  `{"model":"claude-opus-5-6",` + identityClaudeTop[1:],
		"error result":           `{"is_error":true,` + identityClaudeTop[1:],
		"other fields ignored": `{"result":"claude-haiku-5-5 {[","session_id":"claude-haiku-5-5",` +
			`"usage":{"model":"claude-haiku-5-5"},` + identityClaudeTop[1:],
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			got := extractServedIdentity("Claude", []byte(raw))
			if want := (servedIdentity{ServedModel: "claude-opus-5-6"}); got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestExtractServedIdentityRejectsUnsafeModelIDs(t *testing.T) {
	for _, id := range []string{
		"",
		"opus",
		"claude",
		"claude-opus",
		"claude-opus-latest",
		"Claude-Opus-5-6",
		" claude-opus-5-6",
		"claude-opus-5-6 ",
		`claude-opus-5-6\n`,
		`claude-opus-5-6\u0000`,
		"claude-opus-5-6[1m]",
		"claude-opus-4@20250514",
		"us.anthropic.claude-opus-5-6",
		"anthropic/claude-opus-5-6",
		"claude-opus-5-6-v1:0",
		"claude-../../etc-1",
		"claude-" + strings.Repeat("a", 17) + "-5",
		"claude-opus-123",
		"gpt-5",
		"gemini-4-neon",
		"<synthetic>",
	} {
		t.Run(id, func(t *testing.T) {
			assertIdentityUnknown(t, "claude", identityModel(id))
		})
	}
}

// A well-formed ID proves nothing: only complete listed IDs count.
func TestExtractServedIdentityRejectsUnlistedModelIDs(t *testing.T) {
	for _, id := range []string{
		// Invented names.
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
		// Invented versions of real families.
		"claude-opus-0-0",
		"claude-opus-99-99",
		"claude-opus-5-7",
		"claude-haiku-9",
		"claude-3-9-sonnet-20241022",
		// Invented, impossible or misplaced date suffixes.
		"claude-opus-5-6-00000000",
		"claude-opus-5-6-99999999",
		"claude-opus-5-6-20251345",
		"claude-opus-5-6-20250230",
		"claude-opus-5-6-20251101",
		"claude-sonnet-4-5-20250928",
		"claude-opus-4-1-20250514",
		// Partial forms of listed IDs.
		"claude-sonnet-4-5",
		"claude-opus-4",
		"claude-3-5-sonnet",
	} {
		t.Run(id, func(t *testing.T) {
			assertIdentityUnknown(t, "claude", identityModel(id))
		})
	}
}

func TestExtractServedIdentityRejectsBadEnvelopes(t *testing.T) {
	const top = identityClaudeTop
	deep := strings.Repeat("[", maxNestingDepth) + strings.Repeat("]", maxNestingDepth)
	cases := map[string]string{
		"empty":                    "",
		"null":                     "null",
		"free text":                "served by claude-opus-5-6",
		"array":                    "[" + top + "]",
		"string":                   `"claude-opus-5-6"`,
		"no type":                  `{"modelUsage":{"claude-opus-5-6":{}}}`,
		"other type":               `{"type":"assistant","modelUsage":{"claude-opus-5-6":{}}}`,
		"type case":                `{"Type":"result","modelUsage":{"claude-opus-5-6":{}}}`,
		"non-string type":          `{"type":1,"modelUsage":{"claude-opus-5-6":{}}}`,
		"no modelUsage":            `{"type":"result","model":"claude-opus-5-6"}`,
		"modelUsage case":          `{"type":"result","ModelUsage":{"claude-opus-5-6":{}}}`,
		"nested modelUsage":        `{"type":"result","usage":{"modelUsage":{"claude-opus-5-6":{}}}}`,
		"null modelUsage":          identityEnvelope(`null`),
		"array modelUsage":         identityEnvelope(`[{"claude-opus-5-6":{}}]`),
		"string modelUsage":        identityEnvelope(`"claude-opus-5-6"`),
		"empty modelUsage":         identityEnvelope(`{}`),
		"two models":               identityEnvelope(`{"claude-opus-5-6":{},"claude-haiku-5-5":{}}`),
		"model and unsafe key":     identityEnvelope(`{"claude-opus-5-6":{},"other":{}}`),
		"null entry":               identityEnvelope(`{"claude-opus-5-6":null}`),
		"number entry":             identityEnvelope(`{"claude-opus-5-6":1}`),
		"string entry":             identityEnvelope(`{"claude-opus-5-6":"{}"}`),
		"array entry":              identityEnvelope(`{"claude-opus-5-6":[{}]}`),
		"conflicting model":        `{"model":"claude-haiku-5-5",` + top[1:],
		"non-string model":         `{"model":{},` + top[1:],
		"duplicate type":           `{"type":"result",` + top[1:],
		"duplicate modelUsage":     `{"modelUsage":{"claude-haiku-5-5":{}},` + top[1:],
		"escaped duplicate":        `{"\u0074ype":"result",` + top[1:],
		"duplicate model key":      identityEnvelope(`{"claude-opus-5-6":{},"claude-opus-5-6":{}}`),
		"duplicate in entry":       identityEnvelope(`{"claude-opus-5-6":{"a":1,"a":2}}`),
		"duplicate ignored member": `{"x":{"a":1,"a":2},` + top[1:],
		"truncated":                top[:len(top)-1],
		"extra closer":             top + "}",
		"trailing comma":           top[:len(top)-1] + ",}",
		"trailing text":            top + " done",
		"leading text":             "banner\n" + top,
		"ansi prefix":              "\x1b[32m" + top,
		"byte order mark":          "\ufeff" + top,
		"two results":              top + "\n" + top,
		"conflicting results":      top + "\n" + identityModel("claude-haiku-5-5"),
		"event then result":        `{"type":"system"}` + "\n" + top,
		"result then event":        top + "\n" + `{"type":"system"}`,
		"invalid utf-8 value":      `{"result":"` + "\xff" + `",` + top[1:],
		"invalid utf-8 key":        identityModel("claude-opus-5-6\xff"),
		"lone surrogate":           `{"result":"\ud800",` + top[1:],
		"too deep":                 `{"x":` + deep + `,` + top[1:],
		"oversized":                top + strings.Repeat(" ", maxUsageScanBytes-len(top)+1),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			assertIdentityUnknown(t, "claude", raw)
		})
	}
}

func TestExtractServedIdentitySizeAndDepthLimits(t *testing.T) {
	deep := strings.Repeat("[", maxNestingDepth-1) + strings.Repeat("]", maxNestingDepth-1)
	cases := map[string]string{
		"at size limit":  identityClaudeTop + strings.Repeat(" ", maxUsageScanBytes-len(identityClaudeTop)),
		"at depth limit": `{"x":` + deep + `,` + identityClaudeTop[1:],
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if got := extractServedIdentity("claude", []byte(raw)); got.ServedModel != "claude-opus-5-6" {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// A Claude-shaped envelope proves nothing when another adapter produced it, and
// no other provider's own output is a verified source.
func TestExtractServedIdentityUnsupportedSources(t *testing.T) {
	for _, provider := range []string{"codex", "gemini", "agy", "", "anthropic", "claude-opus-5-6", "/usr/bin/claude"} {
		t.Run(provider, func(t *testing.T) {
			assertIdentityUnknown(t, provider, identityClaudeTop)
		})
	}
	for name, top := range providerEnvelopes {
		t.Run(name+" output", func(t *testing.T) {
			raw := `{"model":"claude-opus-5-6",` + top[1:]
			assertIdentityUnknown(t, name, raw)
			if name != "claude" {
				assertIdentityUnknown(t, "claude", raw)
			}
		})
	}
}

// A result envelope quoted or wrapped inside other output never counts, and the
// wrapper does not let a following envelope through as part of a mixed stream.
func TestExtractServedIdentityChildRecordsNeverCount(t *testing.T) {
	for _, w := range childWrappers() {
		t.Run(w.name, func(t *testing.T) {
			wrapped := w.build(t, identityClaudeTop)
			assertIdentityUnknown(t, "claude", wrapped)
			assertIdentityUnknown(t, "claude", wrapped+"\n"+identityClaudeTop)
			assertIdentityUnknown(t, "claude", identityClaudeTop+"\n"+wrapped)
		})
	}
}

// providerEnvelopes holds one top-level result per provider.
var providerEnvelopes = map[string]string{
	"codex":  `{"type":"turn.completed","usage":{"input_tokens":11,"cached_input_tokens":0,"output_tokens":13,"reasoning_output_tokens":0}}`,
	"claude": `{"type":"result","subtype":"success","is_error":false,"session_id":"sid-raw","model":"model-name","total_cost_usd":0,"usage":{"input_tokens":21,"cache_creation_input_tokens":0,"cache_read_input_tokens":22,"output_tokens":23},"modelUsage":{"model-name":{"inputTokens":7099}}}`,
	"gemini": `{"conversation_id":"conv-raw","usage":{"input_tokens":31,"output_tokens":32,"cache_read_tokens":0,"thinking_tokens":33,"total_tokens":96}}`,
}

type childWrapper struct {
	name  string
	build func(t *testing.T, child string) string
}

func quoteJSON(t *testing.T, s string) string {
	t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func childWrappers() []childWrapper {
	deepOpen, deepClose := strings.Repeat("[", 80), strings.Repeat("]", 80)
	return []childWrapper{
		{"multiline array", func(_ *testing.T, c string) string { return "[\n" + c + ",\n  " + c + "\n]" }},
		{"single-line array", func(_ *testing.T, c string) string { return "[" + c + "," + c + "]" }},
		{"indented multiline array", func(_ *testing.T, c string) string { return "  [\n    " + c + "\n  ]" }},
		{"deep multiline array", func(_ *testing.T, c string) string { return deepOpen + "\n" + c + "\n" + deepClose }},
		{"multiline wrapping object", func(_ *testing.T, c string) string {
			return `{"type":"wrapper","events":[` + "\n" + c + ",\n" + c + "\n]}"
		}},
		{"wrapping object member value", func(_ *testing.T, c string) string { return `{"child":` + "\n" + c + "\n}" }},
		{"turn.completed envelope wrapping child", func(_ *testing.T, c string) string {
			return `{"type":"turn.completed","session_id":"w","children":[` + "\n" + c + "\n]}"
		}},
		{"result envelope wrapping child", func(_ *testing.T, c string) string {
			return `{"type":"result","conversation_id":"w","children":[` + "\n" + c + "\n]}"
		}},
		{"turn.completed envelope nesting child", func(_ *testing.T, c string) string {
			return `{"type":"turn.completed","session_id":"w","item":` + c + `}`
		}},
		{"result envelope nesting child", func(_ *testing.T, c string) string {
			return `{"type":"result","conversation_id":"w","item":` + c + `}`
		}},
		{"embedded string", func(t *testing.T, c string) string {
			return `{"type":"item.completed","item":{"type":"command_execution","aggregated_output":` + quoteJSON(t, c+"\n"+c) + `}}`
		}},
		{"prefixed log line", func(_ *testing.T, c string) string { return "tool output: " + c }},
		{"truncated wrapping object", func(_ *testing.T, c string) string {
			return `{"type":"wrapper","events":[` + "\n" + c + ",\n" + c + "\n"
		}},
		{"truncated multiline array", func(_ *testing.T, c string) string { return "[\n" + c + ",\n" + c + ",\n" }},
		{"malformed wrapping object", func(_ *testing.T, c string) string {
			return `{"events":[` + "\n" + c + ",\n" + "not json at all\n" + c + "\n]}"
		}},
		{"malformed multiline array", func(_ *testing.T, c string) string { return "[\n" + c + ",\n" + "oops,\n" + c + "\n]" }},
		{"unterminated string wrapper", func(_ *testing.T, c string) string {
			return `{"note":"unterminated` + "\n" + c + "\n" + `"}`
		}},
		{"text-prefixed wrapper", func(_ *testing.T, c string) string {
			return "payload = {\n" + `"events": [` + "\n" + c + "\n]}"
		}},
		{"array closed then child on same line", func(_ *testing.T, c string) string { return "[\n" + c + "\n] " + c }},
		{"two objects on one line", func(_ *testing.T, c string) string { return `{"type":"x"}` + c }},
	}
}
