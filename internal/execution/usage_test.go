package execution_test

import (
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
)

var expectedUsageJSONKeys = []string{
	"attribution",
	"cache_creation_input_tokens",
	"cached_input_tokens",
	"coverage",
	"input_tokens",
	"observed_events",
	"output_tokens",
	"provider",
	"rejected_events",
	"reported_cost_usd",
	"reasoning_tokens",
	"total_tokens",
}

func TestWriteOutcomeWithUsageSchemaAndExplicitZeroVsUnknown(t *testing.T) {
	slices.Sort(expectedUsageJSONKeys)
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)
	o := sampleOutcome()
	u := execution.Usage{
		Provider:          execution.UsageProviderCodex,
		Coverage:          execution.CoverageComplete,
		Attribution:       execution.AttributionTurn,
		InputTokens:       new(int64(0)),
		OutputTokens:      new(int64(12)),
		CachedInputTokens: new(int64(0)),
		ReasoningTokens:   new(int64(math.MaxInt64)),
		ObservedEvents:    1,
		RejectedEvents:    0,
	}
	if err := execution.WriteOutcomeWithUsage(repo, o, u); err != nil {
		t.Fatalf("WriteOutcomeWithUsage: %v", err)
	}
	raw, err := os.ReadFile(outcomePath(repo, s.InvocationID, s.Attempt))
	if err != nil {
		t.Fatal(err)
	}
	assertV2OutcomeKeys(t, raw)
	assertV2RoundTripCodex(t, repo, s.InvocationID, s.Attempt)
	assertNoTempFiles(t, repo)
	assertPrivateModes(t, repo, outcomePath(repo, s.InvocationID, s.Attempt))
}

func sortedKeys(m map[string]jsontext.Value) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func assertV2OutcomeKeys(t *testing.T, raw []byte) {
	t.Helper()
	var top map[string]jsontext.Value
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal v2 outcome: %v", err)
	}
	if string(top["schema_version"]) != "2" {
		t.Fatalf("schema_version = %s, want 2", top["schema_version"])
	}
	wantTop := slices.Concat(expectedOutcomeJSONKeys, []string{"usage"})
	slices.Sort(wantTop)
	if got := sortedKeys(top); !slices.Equal(got, wantTop) {
		t.Fatalf("v2 keys = %v, want %v", got, wantTop)
	}
	assertV2UsageObject(t, top["usage"])
}

func assertV2UsageObject(t *testing.T, raw jsontext.Value) {
	t.Helper()
	var uobj map[string]jsontext.Value
	if err := json.Unmarshal(raw, &uobj); err != nil {
		t.Fatalf("unmarshal usage object: %v", err)
	}
	if got := sortedKeys(uobj); !slices.Equal(got, expectedUsageJSONKeys) {
		t.Fatalf("usage keys = %v, want %v", got, expectedUsageJSONKeys)
	}
	if string(uobj["input_tokens"]) != "0" || string(uobj["total_tokens"]) != "null" || string(uobj["reported_cost_usd"]) != "null" {
		t.Fatalf("expected explicit 0 and null unknowns, got input=%s total=%s cost=%s",
			uobj["input_tokens"], uobj["total_tokens"], uobj["reported_cost_usd"])
	}
}

func assertV2RoundTripCodex(t *testing.T, repo, id string, attempt int) {
	t.Helper()
	got, err := execution.ReadAttempt(repo, id, attempt)
	if err != nil {
		t.Fatalf("ReadAttempt: %v", err)
	}
	u := got.Usage
	if u == nil {
		t.Fatalf("expected non-nil usage")
	}
	assertTestInt64Ptr(t, "input_tokens", u.InputTokens, 0)
	assertTestInt64Ptr(t, "output_tokens", u.OutputTokens, 12)
	assertTestInt64Ptr(t, "reasoning_tokens", u.ReasoningTokens, math.MaxInt64)
	if u.TotalTokens != nil || u.ReportedCostUSD != nil || u.CacheCreationInputTokens != nil {
		t.Fatalf("expected nil unsupported fields for codex, got %+v", u)
	}
}

func assertTestInt64Ptr(t *testing.T, label string, got *int64, want int64) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %d", label, got, want)
	}
}

func TestWriteOutcomeV1AndV2Immutability(t *testing.T) {
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)
	o := sampleOutcome()
	u := execution.Usage{
		Provider:       execution.UsageProviderGemini,
		Coverage:       execution.CoveragePartial,
		Attribution:    execution.AttributionTurn,
		TotalTokens:    new(int64(42)),
		ObservedEvents: 1,
	}
	if err := execution.WriteOutcomeWithUsage(repo, o, u); err != nil {
		t.Fatalf("first WriteOutcomeWithUsage: %v", err)
	}
	if err := execution.WriteOutcomeWithUsage(repo, o, u); !errors.Is(err, execution.ErrOutcomeExists) {
		t.Fatalf("duplicate v2 err = %v, want ErrOutcomeExists", err)
	}
	if err := execution.WriteOutcome(repo, o); !errors.Is(err, execution.ErrOutcomeExists) {
		t.Fatalf("v1 after v2 err = %v, want ErrOutcomeExists", err)
	}
	got, err := execution.ReadAttempt(repo, o.InvocationID, o.Attempt)
	if err != nil || got.Usage == nil || got.Usage.TotalTokens == nil || *got.Usage.TotalTokens != 42 {
		t.Fatalf("expected immutable v2 usage preserved, got %+v err=%v", got, err)
	}
}

func TestWriteOutcomeWithUsageRejectsInvalidValuesAndConsistency(t *testing.T) {
	negZero := math.Copysign(0, -1)
	cases := map[string]execution.Usage{
		"unknown provider":         {Provider: "other", Coverage: execution.CoverageUnknown, Attribution: execution.AttributionUnknown},
		"unknown coverage":         {Provider: execution.UsageProviderCodex, Coverage: "bad", Attribution: execution.AttributionUnknown},
		"unknown attribution":      {Provider: execution.UsageProviderCodex, Coverage: execution.CoverageUnknown, Attribution: "bad"},
		"negative token":           {Provider: execution.UsageProviderCodex, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, InputTokens: new(int64(-1)), ObservedEvents: 1},
		"negative cost":            {Provider: execution.UsageProviderClaude, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, ReportedCostUSD: new(float64(-0.1)), ObservedEvents: 1},
		"negative zero cost":       {Provider: execution.UsageProviderClaude, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, ReportedCostUSD: new(float64(negZero)), ObservedEvents: 1},
		"nan cost":                 {Provider: execution.UsageProviderClaude, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, ReportedCostUSD: new(float64(math.NaN())), ObservedEvents: 1},
		"inf cost":                 {Provider: execution.UsageProviderClaude, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, ReportedCostUSD: new(float64(math.Inf(1))), ObservedEvents: 1},
		"codex with total_tokens":  {Provider: execution.UsageProviderCodex, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, TotalTokens: new(int64(1)), ObservedEvents: 1},
		"codex with cost":          {Provider: execution.UsageProviderCodex, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, ReportedCostUSD: new(float64(1)), ObservedEvents: 1},
		"claude with thinking":     {Provider: execution.UsageProviderClaude, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, ReasoningTokens: new(int64(1)), ObservedEvents: 1},
		"gemini with cost":         {Provider: execution.UsageProviderGemini, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, ReportedCostUSD: new(float64(0)), ObservedEvents: 1},
		"gemini with cache create": {Provider: execution.UsageProviderGemini, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, CacheCreationInputTokens: new(int64(0)), ObservedEvents: 1},
		"unknown with counter":     {Provider: execution.UsageProviderCodex, Coverage: execution.CoverageUnknown, Attribution: execution.AttributionTurn, InputTokens: new(int64(0)), ObservedEvents: 1},
		"partial without counter":  {Provider: execution.UsageProviderCodex, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, ObservedEvents: 1},
		"complete missing fields":  {Provider: execution.UsageProviderCodex, Coverage: execution.CoverageComplete, Attribution: execution.AttributionTurn, InputTokens: new(int64(1)), ObservedEvents: 1},
		"complete with rejected":   {Provider: execution.UsageProviderCodex, Coverage: execution.CoverageComplete, Attribution: execution.AttributionTurn, InputTokens: new(int64(1)), OutputTokens: new(int64(1)), CachedInputTokens: new(int64(0)), ReasoningTokens: new(int64(0)), ObservedEvents: 1, RejectedEvents: 1},
		"multi event unambiguous":  {Provider: execution.UsageProviderCodex, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, InputTokens: new(int64(1)), ObservedEvents: 2},
		"zero events with partial": {Provider: execution.UsageProviderCodex, Coverage: execution.CoveragePartial, Attribution: execution.AttributionTurn, InputTokens: new(int64(1)), ObservedEvents: 0},
		"negative observed events": {Provider: execution.UsageProviderCodex, Coverage: execution.CoverageUnknown, Attribution: execution.AttributionUnknown, ObservedEvents: -1},
		"negative rejected events": {Provider: execution.UsageProviderCodex, Coverage: execution.CoverageUnknown, Attribution: execution.AttributionUnknown, RejectedEvents: -1},
		"one event unknown attrib": {Provider: execution.UsageProviderCodex, Coverage: execution.CoveragePartial, Attribution: execution.AttributionUnknown, InputTokens: new(int64(1)), ObservedEvents: 1},
	}
	for name, u := range cases {
		t.Run(name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			writeSampleStart(t, repo)
			if err := execution.WriteOutcomeWithUsage(repo, sampleOutcome(), u); err == nil {
				t.Fatalf("expected error for %s", name)
			}
			if _, statErr := os.Lstat(outcomePath(repo, sampleUUID1, 1)); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("invalid write left outcome file behind: %v", statErr)
			}
		})
	}
}

func TestReadAttemptV2RejectsMalformedAndMisversionedRecords(t *testing.T) {
	validV2 := `{"schema_version":2,"invocation_id":"` + sampleUUID1 + `","attempt":1,"finished_at_ns":2000,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition","usage":{"provider":"claude","coverage":"partial","attribution":"turn","input_tokens":10,"output_tokens":null,"cached_input_tokens":null,"cache_creation_input_tokens":null,"reasoning_tokens":null,"total_tokens":null,"reported_cost_usd":0,"observed_events":1,"rejected_events":0}}`
	validV1 := `{"schema_version":1,"invocation_id":"` + sampleUUID1 + `","attempt":1,"finished_at_ns":2000,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition"}`
	cases := map[string]string{
		"v1 with usage field":       strings.TrimSuffix(validV1, "}") + `,"usage":null}`,
		"v2 missing usage":          strings.Replace(validV1, `"schema_version":1`, `"schema_version":2`, 1),
		"v2 null usage":             strings.Replace(validV2, `"usage":{`, `"usage":null,"x":{`, 1),
		"v2 extra usage field":      strings.Replace(validV2, `"rejected_events":0`, `"rejected_events":0,"model":"secret"`, 1),
		"v2 duplicate usage key":    strings.Replace(validV2, `"input_tokens":10`, `"input_tokens":10,"input_tokens":10`, 1),
		"v2 fractional token":       strings.Replace(validV2, `"input_tokens":10`, `"input_tokens":10.0`, 1),
		"v2 exponent token":         strings.Replace(validV2, `"input_tokens":10`, `"input_tokens":1e2`, 1),
		"v2 negative token":         strings.Replace(validV2, `"input_tokens":10`, `"input_tokens":-1`, 1),
		"v2 int64 overflow token":   strings.Replace(validV2, `"input_tokens":10`, `"input_tokens":9223372036854775808`, 1),
		"v2 string token":           strings.Replace(validV2, `"input_tokens":10`, `"input_tokens":"10"`, 1),
		"v2 negative cost":          strings.Replace(validV2, `"reported_cost_usd":0`, `"reported_cost_usd":-0.01`, 1),
		"v2 negative zero cost":     strings.Replace(validV2, `"reported_cost_usd":0`, `"reported_cost_usd":-0.0`, 1),
		"v2 overflow cost":          strings.Replace(validV2, `"reported_cost_usd":0`, `"reported_cost_usd":1e309`, 1),
		"v2 underflow cost":         strings.Replace(validV2, `"reported_cost_usd":0`, `"reported_cost_usd":1e-500`, 1),
		"v2 string cost":            strings.Replace(validV2, `"reported_cost_usd":0`, `"reported_cost_usd":"0"`, 1),
		"v2 fractional schema ver":  strings.Replace(validV2, `"schema_version":2`, `"schema_version":2.0`, 1),
		"v2 unsupported schema ver": strings.Replace(validV2, `"schema_version":2`, `"schema_version":3`, 1),
		"v2 trailing garbage":       validV2 + ` {}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			writeSampleStart(t, repo)
			if err := os.WriteFile(outcomePath(repo, sampleUUID1, 1), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}

func TestReadAttemptV1RemainsBackwardCompatible(t *testing.T) {
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)
	raw := `{"schema_version":1,"invocation_id":"` + sampleUUID1 + `","attempt":1,"finished_at_ns":2000,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition"}`
	if err := os.WriteFile(filepath.Join(repo, ".kvasir", "executions", sampleUUID1+"-a1.outcome.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := execution.ReadAttempt(repo, sampleUUID1, 1)
	if err != nil {
		t.Fatalf("ReadAttempt v1: %v", err)
	}
	if !got.Complete() || got.Usage != nil {
		t.Fatalf("expected v1 complete outcome with nil Usage, got %+v", got)
	}
}
