package session

// Independent V-3022 review of H-3002 round 2 (4ce809b2acb8902dcae28340c9a0d96b3f7ed525)
// against source.json revision 1. Inputs are synthetic. Helpers reuse
// r2uProviders, r2uWrappers, r2uAssertExact, r2uRunWorker, r2uSameTurn,
// r2uFirstNumber and r2uWant from review_usage_r2_test.go,
// assertNoForbiddenSubstrings from execution_test.go, and identityClaudeTop,
// identityEnvelope, identityModel and assertIdentityUnknown from identity_test.go.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func assertIdentityModel(t *testing.T, provider, stdout, wantModel string) {
	t.Helper()
	got := extractServedIdentity(provider, []byte(stdout))
	want := servedIdentity{ServedModel: wantModel}
	if got != want {
		t.Fatalf("provider %q: got %+v, want %+v", provider, got, want)
	}
}

// TestR2MIDSourceExamplesAndAllowlist verifies the source.json examples and
// repository-referenced Claude IDs, and documents the behavior of the
// remaining allowlisted entries (which lack repository fixture evidence).
func TestR2MIDSourceExamplesAndAllowlist(t *testing.T) {
	// Directly evidenced in source.json, kvasir.toml, README.md,
	// docs/examples, launch_rules_test.go or tiers_test.go.
	repoEvidenced := []string{
		"claude-opus-5-6",
		"claude-sonnet-5-6",
		"claude-opus-5-5",
		"claude-haiku-5-5",
	}
	for _, id := range repoEvidenced {
		t.Run("repo/"+id, func(t *testing.T) {
			assertIdentityModel(t, "claude", identityModel(id), id)
		})
	}

	// Present in claudeModelIDs without repository fixture evidence; recorded
	// as an uncertainty for owner confirmation rather than a proven defect.
	unverifiedInRepo := []string{
		"claude-fable-5-2",
		"claude-sonnet-4-5-20250929",
		"claude-opus-4-1-20250805",
		"claude-opus-4-20250514",
		"claude-3-7-sonnet-20250219",
		"claude-3-5-sonnet-20241022",
		"claude-3-haiku-20240307",
		"claude-3-opus-20240229",
	}
	for _, id := range unverifiedInRepo {
		t.Run("allowlisted-without-repo-evidence/"+id, func(t *testing.T) {
			assertIdentityModel(t, "claude", identityModel(id), id)
		})
	}
}

// TestR2MIDRejectsInventedArbitraryAndUnsafeKeys checks that the round-1
// F-3021-1 fabricated keys, plausible unconfirmed IDs, aliases, suffixes,
// foreign vendor names and unsafe strings all remain unknown.
func TestR2MIDRejectsInventedArbitraryAndUnsafeKeys(t *testing.T) {
	rejected := []string{
		// Round-1 F-3021-1 fabricated names and impossible versions/dates.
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
		// Plausible unconfirmed, older-dropped or future IDs.
		"claude-fable-5",
		"claude-fable-5-1",
		"claude-opus-4-6",
		"claude-sonnet-4-6",
		"claude-haiku-4-5",
		"claude-opus-5-7",
		"claude-haiku-5-6",
		"claude-opus-6-0",
		"claude-opus-5-6-20261201",
		"claude-sonnet-5-6-20261201",
		"claude-sonnet-4-5-20250928",
		"claude-opus-4-1-20250514",
		// Partial forms, aliases and suffixes.
		"opus",
		"sonnet",
		"haiku",
		"fable",
		"default",
		"latest",
		"claude-sonnet-4-5",
		"claude-opus-4",
		"claude-3-5-sonnet",
		"claude-opus-5-6[1m]",
		"claude-opus-5-6[200k]",
		"claude-opus-5-6-high",
		"claude-opus-5-6-thinking",
		"claude-opus-5-6:latest",
		"claude-opus-4@20250514",
		"anthropic.claude-opus-5-6-v1:0",
		"us.anthropic.claude-opus-5-6-v1:0",
		"anthropic/claude-opus-5-6",
		// Case, whitespace, control, path, injection and foreign vendors.
		"",
		"CLAUDE-OPUS-5-6",
		"Claude-Opus-5-6",
		" claude-opus-5-6",
		"claude-opus-5-6 ",
		`claude-opus-5-6\n`,
		`claude-opus-5-6\u0000`,
		"../claude-opus-5-6",
		"claude-opus-5-6;id",
		"gpt-5",
		"codex-mini",
		"gemini-4-neon",
		"o3-mini",
		"<synthetic>",
	}
	for _, id := range rejected {
		t.Run(id, func(t *testing.T) {
			assertIdentityUnknown(t, "claude", identityModel(id))
		})
	}
}

// TestR2MIDMultiModelConflictsAndDuplicates exercises multi-model ambiguity,
// non-object entries, conflicting model members and duplicate keys (including
// Unicode-escaped duplicates and duplicates inside jsontext.Value).
func TestR2MIDMultiModelConflictsAndDuplicates(t *testing.T) {
	const top = identityClaudeTop
	rejected := map[string]string{
		"two listed models":             identityEnvelope(`{"claude-opus-5-6":{},"claude-sonnet-5-6":{}}`),
		"listed and unlisted":           identityEnvelope(`{"claude-opus-5-6":{},"claude-secret-1":{}}`),
		"listed and arbitrary":          identityEnvelope(`{"claude-opus-5-6":{},"other":{}}`),
		"listed and synthetic":          identityEnvelope(`{"claude-opus-5-6":{},"<synthetic>":{}}`),
		"listed and empty key":          identityEnvelope(`{"claude-opus-5-6":{},"":{}}`),
		"listed and null second entry":  identityEnvelope(`{"claude-opus-5-6":{},"other":null}`),
		"listed and int second entry":   identityEnvelope(`{"claude-opus-5-6":{},"other":0}`),
		"listed and str second entry":   identityEnvelope(`{"claude-opus-5-6":{},"other":"x"}`),
		"single null entry":             identityEnvelope(`{"claude-opus-5-6":null}`),
		"single int entry":              identityEnvelope(`{"claude-opus-5-6":1}`),
		"single bool entry":             identityEnvelope(`{"claude-opus-5-6":true}`),
		"single string entry":           identityEnvelope(`{"claude-opus-5-6":"{}"}`),
		"single array entry":            identityEnvelope(`{"claude-opus-5-6":[{}]}`),
		"empty modelUsage":              identityEnvelope(`{}`),
		"conflict model other id":       `{"model":"claude-sonnet-5-6",` + top[1:],
		"conflict model alias":          `{"model":"opus",` + top[1:],
		"conflict model empty":          `{"model":"",` + top[1:],
		"conflict model trailing space": `{"model":"claude-opus-5-6 ",` + top[1:],
		"conflict model case":           `{"model":"CLAUDE-OPUS-5-6",` + top[1:],
		"conflict model platform":       `{"model":"claude-opus-5-6-v1:0",` + top[1:],
		"non-string model int":          `{"model":1,` + top[1:],
		"non-string model bool":         `{"model":true,` + top[1:],
		"non-string model object":       `{"model":{},` + top[1:],
		"non-string model array":        `{"model":[],` + top[1:],
		"duplicate model":               `{"model":"claude-opus-5-6","model":"claude-opus-5-6",` + top[1:],
		"escaped duplicate type":        `{"\u0074ype":"result",` + top[1:],
		"escaped duplicate model":       `{"model":"claude-opus-5-6","\u006dodel":"claude-opus-5-6",` + top[1:],
		"escaped duplicate modelUsage":  `{"model\u0055sage":{"claude-opus-5-6":{}},` + top[1:],
		"escaped duplicate model key":   identityEnvelope(`{"claude-opus-5-6":{},"claude\u002dopus-5-6":{}}`),
		"duplicate nested in entry":     identityEnvelope(`{"claude-opus-5-6":{"a":{"\u0062":1,"b":2}}}`),
		"duplicate in ignored member":   `{"extra":{"\u0061":1,"a":2},` + top[1:],
	}
	for name, raw := range rejected {
		t.Run("reject/"+name, func(t *testing.T) {
			assertIdentityUnknown(t, "claude", raw)
		})
	}

	accepted := map[string]string{
		"matching model":         `{"model":"claude-opus-5-6",` + top[1:],
		"escaped matching model": `{"model":"\u0063laude-opus-5-6",` + top[1:],
		"escaped type result":    `{"type":"res\u0075lt","modelUsage":{"claude-opus-5-6":{}}}`,
		"model null treated abs": `{"model":null,` + top[1:],
		"case-variant unknown":   `{"Type":"assistant","Model":"claude-haiku-5-5","modelusage":{"claude-haiku-5-5":{}},` + top[1:],
	}
	for name, raw := range accepted {
		t.Run("accept/"+name, func(t *testing.T) {
			assertIdentityModel(t, "claude", raw, "claude-opus-5-6")
		})
	}
}

// TestR2MIDEnvelopeStrictnessAndBounds covers free text, mixed/trailing data,
// malformed syntax, UTF-8/surrogate handling, nesting depth, size cap and
// wide modelUsage maps.
func TestR2MIDEnvelopeStrictnessAndBounds(t *testing.T) {
	t.Run("malformed mixed and encoding", testR2MIDMalformedAndEncoding)
	t.Run("bounds and escapes", testR2MIDBoundsAndEscapes)
	t.Run("wrapped records", testR2MIDWrappedRecords)
}

func testR2MIDMalformedAndEncoding(t *testing.T) {
	const top = identityClaudeTop
	cases := map[string]string{
		"free text":                 "model=claude-opus-5-6",
		"ansi prefix":               "\x1b[0m" + top,
		"leading bom":               "\xef\xbb\xbf" + top,
		"trailing bom":              top + "\xef\xbb\xbf",
		"trailing nul":              top + "\x00",
		"vertical tab prefix":       "\v" + top,
		"form feed suffix":          top + "\f",
		"nbsp prefix":               "\u00a0" + top,
		"trailing empty object":     top + "\n{}",
		"leading empty object":      "{}\n" + top,
		"trailing array":            top + " []",
		"two identical results":     top + "\n" + top,
		"trailing comma":            `{"type":"result","modelUsage":{"claude-opus-5-6":{},}}`,
		"single quotes":             `{'type':'result','modelUsage':{'claude-opus-5-6':{}}}`,
		"unquoted key":              `{type:"result",modelUsage:{"claude-opus-5-6":{}}}`,
		"line comment":              "// c\n" + top,
		"block comment":             "/* c */" + top,
		"leading zero number":       `{"n":01,` + top[1:],
		"nan literal":               `{"n":NaN,` + top[1:],
		"infinity literal":          `{"n":Infinity,` + top[1:],
		"invalid utf8 in value":     `{"result":"` + "\xff" + `",` + top[1:],
		"overlong utf8 in value":    `{"result":"` + "\xc0\xaf" + `",` + top[1:],
		"truncated utf8 in value":   `{"result":"` + "\xe2\x82" + `",` + top[1:],
		"encoded surrogate utf8":    `{"result":"` + "\xed\xa0\x80" + `",` + top[1:],
		"invalid utf8 in ws":        "\xff" + top,
		"invalid utf8 in entry key": identityEnvelope(`{"claude-opus-5-6":{"` + "\xff" + `":1}}`),
		"lone high surrogate":       `{"result":"\ud800",` + top[1:],
		"lone low surrogate":        `{"result":"\udfff",` + top[1:],
		"reversed surrogate pair":   `{"result":"\udc00\ud800",` + top[1:],
		"surrogate in entry":        identityEnvelope(`{"claude-opus-5-6":{"a":"\ud800"}}`),
		"literal nul in string":     `{"result":"a` + "\x00" + `b",` + top[1:],
		"literal newline in string": `{"result":"a` + "\n" + `b",` + top[1:],
		"literal tab in string":     `{"result":"a` + "\t" + `b",` + top[1:],
		"mismatched delimiter":      `{"type":"result","modelUsage":{"claude-opus-5-6":{}}]`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			assertIdentityUnknown(t, "claude", raw)
		})
	}
}

func testR2MIDBoundsAndEscapes(t *testing.T) {
	// Root '{' counts as 1; 63 nested '[' reach maxNestingDepth (64).
	atDepth := strings.Repeat("[", maxNestingDepth-1) + strings.Repeat("]", maxNestingDepth-1)
	overDepth := strings.Repeat("[", maxNestingDepth) + strings.Repeat("]", maxNestingDepth)
	// Inside modelUsage -> entry (depth 3); 61 '[' reach 64, 62 '[' reach 65.
	entryAtDepth := strings.Repeat("[", maxNestingDepth-3) + strings.Repeat("]", maxNestingDepth-3)
	entryOverDepth := strings.Repeat("[", maxNestingDepth-2) + strings.Repeat("]", maxNestingDepth-2)

	assertIdentityModel(t, "claude", `{"x":`+atDepth+`,`+identityClaudeTop[1:], "claude-opus-5-6")
	assertIdentityUnknown(t, "claude", `{"x":`+overDepth+`,`+identityClaudeTop[1:])
	assertIdentityModel(t, "claude", identityEnvelope(`{"claude-opus-5-6":{"d":`+entryAtDepth+`}}`), "claude-opus-5-6")
	assertIdentityUnknown(t, "claude", identityEnvelope(`{"claude-opus-5-6":{"d":`+entryOverDepth+`}}`))

	assertIdentityModel(t, "claude", identityClaudeTop+strings.Repeat(" ", maxUsageScanBytes-len(identityClaudeTop)), "claude-opus-5-6")
	assertIdentityUnknown(t, "claude", identityClaudeTop+strings.Repeat(" ", maxUsageScanBytes-len(identityClaudeTop)+1))

	// Valid surrogate pair and escaped delimiters inside a string value.
	assertIdentityModel(t, "claude", `{"result":"\ud83d\ude00 quote \" ] } {{[ \\\"",`+identityClaudeTop[1:], "claude-opus-5-6")

	// Wide modelUsage object with 5000 entries must be rejected cleanly.
	var b strings.Builder
	b.WriteString(`{"type":"result","modelUsage":{`)
	for i := range 5000 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"m%d":{}`, i)
	}
	b.WriteString(`}}`)
	assertIdentityUnknown(t, "claude", b.String())
}

func testR2MIDWrappedRecords(t *testing.T) {
	for _, w := range r2uWrappers() {
		t.Run(w.name, func(t *testing.T) {
			wrapped := w.build(t, identityClaudeTop)
			assertIdentityUnknown(t, "claude", wrapped)
			assertIdentityUnknown(t, "claude", wrapped+"\n"+identityClaudeTop)
			assertIdentityUnknown(t, "claude", identityClaudeTop+"\n"+wrapped)
		})
	}
}

// TestR2MIDCrossProviderAndNoGuessedFields checks provider isolation, empty
// revision/service fields even when hints appear in JSON, and zero raw leaks.
func TestR2MIDCrossProviderAndNoGuessedFields(t *testing.T) {
	unsupported := []string{
		"codex", "gemini", "agy", "", "anthropic", "claude-code",
		"claude-opus-5-6", "/usr/bin/claude", "claude ", " claude",
		"claude\n", "codex,claude", "ollama", "openai",
	}
	for _, provider := range unsupported {
		t.Run("provider/"+provider, func(t *testing.T) {
			assertIdentityUnknown(t, provider, identityClaudeTop)
		})
	}
	for _, provider := range []string{"Claude", "CLAUDE"} {
		t.Run("provider-case/"+provider, func(t *testing.T) {
			assertIdentityModel(t, provider, identityClaudeTop, "claude-opus-5-6")
		})
	}
	for _, p := range r2uProviders() {
		t.Run("envelope/"+p.name, func(t *testing.T) {
			raw := `{"model":"claude-opus-5-6",` + p.top[1:]
			assertIdentityUnknown(t, p.name, raw)
			if p.name != "claude" {
				assertIdentityUnknown(t, "claude", raw)
			}
		})
	}

	// Revision, service and canary payloads must never populate output fields.
	const hinted = `{"type":"result","model":"claude-opus-5-6","model_revision":"rev-canary","revision":"2026-12-01",` +
		`"inference_provider":"anthropic","provider":"vertex","service":"bedrock","backend":"api",` +
		`"result":"secret-prompt-canary","session_id":"sid-canary","conversation_id":"conv-canary",` +
		`"prompt":"user-prompt-canary","modelUsage":{"claude-opus-5-6":{"inputTokens":3,"note":"note-canary"}}}`
	got := extractServedIdentity("claude", []byte(hinted))
	if got.ServedModel != "claude-opus-5-6" || got.ModelRevision != "" || got.InferenceProvider != "" {
		t.Fatalf("unexpected identity fields: got %+v", got)
	}

	// Unlisted canary key must not be reflected back in ServedModel.
	canaryOut := identityEnvelope(`{"claude-canary-secret-1":{"note":"raw-canary"}}`)
	assertIdentityUnknown(t, "claude", canaryOut)
}

// TestR2MIDPreservesUsageAndSessionBehavior confirms extractExecutionUsage and
// the worker adapter remain unchanged and do not persist identity fields yet.
func TestR2MIDPreservesUsageAndSessionBehavior(t *testing.T) {
	claudeOut := strings.ReplaceAll(r2uClaudeTop, "model-r2u-name", "claude-opus-5-6")
	r2uAssertExact(t, "claude usage", extractExecutionUsage("claude", []byte(claudeOut), false), r2uProviders()[1].want)
	assertIdentityModel(t, "claude", claudeOut, "claude-opus-5-6")

	control := r2uRunWorker(t, "claude", "", "")
	got := r2uRunWorker(t, "claude", claudeOut+"\n", "")
	r2uSameTurn(t, "claude", got, control)
	r2uAssertExact(t, "claude adapter usage", got.attempt.Usage, r2uProviders()[1].want)
	if v, ok := r2uFirstNumber(t, got.outcome, "schema_version"); !ok || v != "2" {
		t.Fatalf("expected schema_version 2: %s", got.outcome)
	}
	forbidden := []string{"claude-opus-5-6", "served_model", "model_revision", "inference_provider", "sid-r2u-raw", "7099"}
	assertNoForbiddenSubstrings(t, "outcome", got.outcome, forbidden)
	assertNoForbiddenSubstrings(t, "start", got.start, forbidden)

	for _, p := range r2uProviders() {
		if p.name == "claude" {
			continue
		}
		t.Run("worker/"+p.name, func(t *testing.T) {
			fam := model.FamilyID(p.name)
			c := r2uRunWorker(t, fam, "", "")
			r := r2uRunWorker(t, fam, p.top+"\n", "")
			r2uSameTurn(t, p.name, r, c)
			r2uAssertExact(t, p.name, r.attempt.Usage, p.want)
		})
	}
}
