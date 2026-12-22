package execution_test

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
)

const (
	sampleSHA1     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	sampleSHA2     = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	sampleSHA3     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sampleZeroSHA  = "0000000000000000000000000000000000000000000000000000000000000000"
	identitySecret = "SECRET_IDENTITY_SENTINEL_4a7e9c"
)

func sampleLaunchIdentity() execution.LaunchIdentity {
	return execution.LaunchIdentity{
		Harness:        execution.HarnessAgy,
		Executor:       "wake-worker",
		SessionMode:    execution.SessionModeFresh,
		PromptSHA256:   new(sampleSHA1),
		AgentsMDSHA256: new(sampleSHA2),
		GuideMDSHA256:  new(sampleSHA3),
	}
}

func sampleObservedIdentity() execution.ObservedIdentity {
	return execution.ObservedIdentity{
		ServedModel:         new("gemini-2.5-pro-preview"),
		ServedModelRevision: new("2025-11-01"),
		InferenceProvider:   new("google-vertex"),
	}
}

func sampleClaudeUsage() execution.Usage {
	return execution.Usage{
		Provider:                 execution.UsageProviderClaude,
		Coverage:                 execution.CoverageComplete,
		Attribution:              execution.AttributionTurn,
		InputTokens:              new(int64(10)),
		OutputTokens:             new(int64(20)),
		CachedInputTokens:        new(int64(0)),
		CacheCreationInputTokens: new(int64(5)),
		ReportedCostUSD:          new(float64(0)),
		ObservedEvents:           1,
		RejectedEvents:           0,
	}
}

func assertStrPtrEqual(t *testing.T, label string, got, want *string) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("%s nilness mismatch: got=%v want=%v", label, got, want)
	}
	if got != nil && *got != *want {
		t.Fatalf("%s = %q, want %q", label, *got, *want)
	}
}

func assertLaunchIdentityEqual(t *testing.T, got, want execution.LaunchIdentity) {
	t.Helper()
	if got.Harness != want.Harness || got.Executor != want.Executor || got.SessionMode != want.SessionMode {
		t.Fatalf("launch identity mismatch: got=%+v want=%+v", got, want)
	}
	assertStrPtrEqual(t, "prompt_sha256", got.PromptSHA256, want.PromptSHA256)
	assertStrPtrEqual(t, "agents_md_sha256", got.AgentsMDSHA256, want.AgentsMDSHA256)
	assertStrPtrEqual(t, "guide_md_sha256", got.GuideMDSHA256, want.GuideMDSHA256)
}

func assertObservedIdentityEqual(t *testing.T, got, want execution.ObservedIdentity) {
	t.Helper()
	assertStrPtrEqual(t, "served_model", got.ServedModel, want.ServedModel)
	assertStrPtrEqual(t, "served_model_revision", got.ServedModelRevision, want.ServedModelRevision)
	assertStrPtrEqual(t, "inference_provider", got.InferenceProvider, want.InferenceProvider)
}

func TestIdentityStructFieldsDoNotDuplicateStartOrLeakSessionID(t *testing.T) {
	wantLaunch := []string{
		"Harness",
		"Executor",
		"SessionMode",
		"PromptSHA256",
		"AgentsMDSHA256",
		"GuideMDSHA256",
	}
	rtLaunch := reflect.TypeFor[execution.LaunchIdentity]()
	if rtLaunch.NumField() != len(wantLaunch) {
		t.Fatalf("LaunchIdentity has %d fields, want %d", rtLaunch.NumField(), len(wantLaunch))
	}
	for i, name := range wantLaunch {
		if rtLaunch.Field(i).Name != name {
			t.Errorf("LaunchIdentity.Field(%d) = %q, want %q", i, rtLaunch.Field(i).Name, name)
		}
	}

	wantObs := []string{
		"ServedModel",
		"ServedModelRevision",
		"InferenceProvider",
	}
	rtObs := reflect.TypeFor[execution.ObservedIdentity]()
	if rtObs.NumField() != len(wantObs) {
		t.Fatalf("ObservedIdentity has %d fields, want %d", rtObs.NumField(), len(wantObs))
	}
	for i, name := range wantObs {
		if rtObs.Field(i).Name != name {
			t.Errorf("ObservedIdentity.Field(%d) = %q, want %q", i, rtObs.Field(i).Name, name)
		}
	}
}

func TestWriteStartWithIdentitySchemaAndRoundTrip(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := sampleWorkerStart()
	id := sampleLaunchIdentity()
	if err := execution.WriteStartWithIdentity(repo, s, id); err != nil {
		t.Fatalf("WriteStartWithIdentity: %v", err)
	}
	path := startPath(repo, s.InvocationID, s.Attempt)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	assertStartV2JSONShape(t, raw)
	assertNoTempFiles(t, repo)
	assertPrivateModes(t, repo, path)

	// Interrupted attempt (no outcome) must still expose LaunchIdentity.
	got, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
	if err != nil {
		t.Fatalf("ReadAttempt: %v", err)
	}
	if got.Start != s || got.Complete() || got.Outcome != nil || got.Usage != nil || got.ObservedIdentity != nil {
		t.Fatalf("unexpected interrupted v2 attempt: %+v", got)
	}
	if got.LaunchIdentity == nil {
		t.Fatal("expected non-nil LaunchIdentity")
	}
	assertLaunchIdentityEqual(t, *got.LaunchIdentity, id)
}

func assertStartV2JSONShape(t *testing.T, raw []byte) {
	t.Helper()
	var top map[string]jsontext.Value
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal start v2: %v", err)
	}
	if string(top["schema_version"]) != "2" {
		t.Fatalf("schema_version = %s, want 2", top["schema_version"])
	}
	wantTop := slices.Concat(expectedJSONKeys, []string{"launch_identity"})
	slices.Sort(wantTop)
	if got := sortedKeys(top); !slices.Equal(got, wantTop) {
		t.Fatalf("start v2 keys = %v, want %v", got, wantTop)
	}
	var li map[string]jsontext.Value
	if err := json.Unmarshal(top["launch_identity"], &li); err != nil {
		t.Fatalf("unmarshal launch_identity: %v", err)
	}
	wantLI := []string{"agents_md_sha256", "executor", "guide_md_sha256", "harness", "prompt_sha256", "session_mode"}
	if got := sortedKeys(li); !slices.Equal(got, wantLI) {
		t.Fatalf("launch_identity keys = %v, want %v", got, wantLI)
	}
}

func TestWriteStartWithIdentityAllVariantsAndZeroVsUnknown(t *testing.T) {
	repo := newRepoWithKvasir(t)
	harnesses := []execution.Harness{execution.HarnessClaude, execution.HarnessCodex, execution.HarnessAgy, execution.HarnessUnknown}
	modes := []execution.SessionMode{execution.SessionModeFresh, execution.SessionModeResumed, execution.SessionModeRebuilt, execution.SessionModeUnknown}
	for i := range harnesses {
		s := sampleWorkerStart()
		s.InvocationID = fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+1)
		s.Family = "gemini" // distinct from harness to ensure no conflation
		id := execution.LaunchIdentity{
			Harness:     harnesses[i],
			Executor:    execution.IdentityUnknown,
			SessionMode: modes[i],
		}
		if i == 0 {
			id.PromptSHA256 = new(sampleZeroSHA)
		}
		if i == 1 {
			s.HandoffID, s.Round, s.Epoch = "", 0, 0
			s.Role = "owner"
		}
		if err := execution.WriteStartWithIdentity(repo, s, id); err != nil {
			t.Fatalf("variant %d WriteStartWithIdentity: %v", i, err)
		}
		got, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
		if err != nil || got.LaunchIdentity == nil {
			t.Fatalf("variant %d ReadAttempt: %+v err=%v", i, got, err)
		}
		assertLaunchIdentityEqual(t, *got.LaunchIdentity, id)
	}
}

func TestWriteOutcomeWithIdentityWithAndWithoutUsage(t *testing.T) {
	t.Run("without usage serializes null", testOutcomeV3WithoutUsage)
	t.Run("with usage preserves both", testOutcomeV3WithUsage)
	t.Run("all nil observed identity stays distinct from v1 and v2", testOutcomeV3AllNilObserved)
	t.Run("explicit canonical unknown values accepted", testOutcomeV3ExplicitUnknown)
}

func testOutcomeV3WithoutUsage(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)
	obs := sampleObservedIdentity()
	if err := execution.WriteOutcomeWithIdentity(repo, sampleOutcome(), nil, obs); err != nil {
		t.Fatalf("WriteOutcomeWithIdentity: %v", err)
	}
	path := outcomePath(repo, s.InvocationID, s.Attempt)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	assertOutcomeV3JSONShape(t, raw, false)
	assertPrivateModes(t, repo, path)
	assertNoTempFiles(t, repo)

	got, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
	if err != nil || !got.Complete() || got.Usage != nil || got.LaunchIdentity != nil {
		t.Fatalf("unexpected v1+v3(no-usage) attempt: %+v err=%v", got, err)
	}
	if got.ObservedIdentity == nil {
		t.Fatal("expected non-nil ObservedIdentity")
	}
	assertObservedIdentityEqual(t, *got.ObservedIdentity, obs)
}

func testOutcomeV3WithUsage(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := sampleWorkerStart()
	li := sampleLaunchIdentity()
	if err := execution.WriteStartWithIdentity(repo, s, li); err != nil {
		t.Fatal(err)
	}
	u := sampleClaudeUsage()
	obs := execution.ObservedIdentity{
		ServedModel:         new("anthropic/claude-opus-4-6[1m]"),
		ServedModelRevision: new("sha256:" + sampleSHA1),
		InferenceProvider:   new("bedrock"),
	}
	if err := execution.WriteOutcomeWithIdentity(repo, sampleOutcome(), &u, obs); err != nil {
		t.Fatalf("WriteOutcomeWithIdentity: %v", err)
	}
	raw, err := os.ReadFile(outcomePath(repo, s.InvocationID, s.Attempt))
	if err != nil {
		t.Fatal(err)
	}
	assertOutcomeV3JSONShape(t, raw, true)

	assertV2V3RoundTrip(t, repo, s.InvocationID, s.Attempt, li, obs)
}

func assertV2V3RoundTrip(t *testing.T, repo, id string, attempt int, li execution.LaunchIdentity, obs execution.ObservedIdentity) {
	t.Helper()
	got, err := execution.ReadAttempt(repo, id, attempt)
	if err != nil {
		t.Fatalf("ReadAttempt: %v", err)
	}
	if !got.Complete() || got.Usage == nil || got.LaunchIdentity == nil || got.ObservedIdentity == nil {
		t.Fatalf("unexpected v2+v3(with-usage) attempt: %+v", got)
	}
	assertLaunchIdentityEqual(t, *got.LaunchIdentity, li)
	assertObservedIdentityEqual(t, *got.ObservedIdentity, obs)
	if got.Usage.ReportedCostUSD == nil || *got.Usage.ReportedCostUSD != 0 {
		t.Fatalf("expected explicit zero cost, got %v", got.Usage.ReportedCostUSD)
	}
}

func testOutcomeV3AllNilObserved(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)
	if err := execution.WriteOutcomeWithIdentity(repo, sampleOutcome(), nil, execution.ObservedIdentity{}); err != nil {
		t.Fatalf("WriteOutcomeWithIdentity all-nil: %v", err)
	}
	got, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
	if err != nil || got.ObservedIdentity == nil {
		t.Fatalf("expected non-nil empty ObservedIdentity, got %+v err=%v", got, err)
	}
	assertObservedIdentityEqual(t, *got.ObservedIdentity, execution.ObservedIdentity{})
}

func testOutcomeV3ExplicitUnknown(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)
	obs := execution.ObservedIdentity{
		ServedModel:         new(execution.IdentityUnknown),
		ServedModelRevision: new(execution.IdentityUnknown),
		InferenceProvider:   new(execution.IdentityUnknown),
	}
	if err := execution.WriteOutcomeWithIdentity(repo, sampleOutcome(), nil, obs); err != nil {
		t.Fatalf("WriteOutcomeWithIdentity unknown: %v", err)
	}
	got, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
	if err != nil || got.ObservedIdentity == nil {
		t.Fatalf("ReadAttempt: %+v err=%v", got, err)
	}
	assertObservedIdentityEqual(t, *got.ObservedIdentity, obs)
}

func assertOutcomeV3JSONShape(t *testing.T, raw []byte, wantUsage bool) {
	t.Helper()
	var top map[string]jsontext.Value
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal outcome v3: %v", err)
	}
	if string(top["schema_version"]) != "3" {
		t.Fatalf("schema_version = %s, want 3", top["schema_version"])
	}
	wantTop := slices.Concat(expectedOutcomeJSONKeys, []string{"observed_identity", "usage"})
	slices.Sort(wantTop)
	if got := sortedKeys(top); !slices.Equal(got, wantTop) {
		t.Fatalf("outcome v3 keys = %v, want %v", got, wantTop)
	}
	if wantUsage {
		if top["usage"].Kind() != '{' {
			t.Fatalf("usage kind = %v, want object", top["usage"].Kind())
		}
	} else if string(top["usage"]) != "null" {
		t.Fatalf("usage = %s, want null", top["usage"])
	}
	var obs map[string]jsontext.Value
	if err := json.Unmarshal(top["observed_identity"], &obs); err != nil {
		t.Fatalf("unmarshal observed_identity: %v", err)
	}
	wantObs := []string{"inference_provider", "served_model", "served_model_revision"}
	if got := sortedKeys(obs); !slices.Equal(got, wantObs) {
		t.Fatalf("observed_identity keys = %v, want %v", got, wantObs)
	}
}

func TestIdentityValidIdentifierFormats(t *testing.T) {
	cases := []struct {
		name string
		obs  execution.ObservedIdentity
	}{
		{"vendor slash", execution.ObservedIdentity{ServedModel: new("anthropic/claude-opus-4-6")}},
		{"tag colon", execution.ObservedIdentity{ServedModel: new("qwen2.5:7b")}},
		{"vertex at", execution.ObservedIdentity{ServedModel: new("claude-sonnet-4@20250514")}},
		{"context bracket", execution.ObservedIdentity{ServedModel: new("claude-opus-4[1m]")}},
		{"bedrock compound", execution.ObservedIdentity{ServedModel: new("anthropic.claude-sonnet-4-20250514-v1:0")}},
		{"semver rev", execution.ObservedIdentity{ServedModelRevision: new("v1.2.3-rc_1")}},
		{"digest rev", execution.ObservedIdentity{ServedModelRevision: new("sha256:" + sampleSHA1)}},
		{"provider hyphen", execution.ObservedIdentity{InferenceProvider: new("azure-openai")}},
		{"max len model", execution.ObservedIdentity{ServedModel: new(strings.Repeat("a", 128))}},
		{"max len rev", execution.ObservedIdentity{ServedModelRevision: new(strings.Repeat("b", 128))}},
		{"max len provider", execution.ObservedIdentity{InferenceProvider: new(strings.Repeat("c", 64))}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			s := sampleWorkerStart()
			s.InvocationID = fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+1)
			if err := execution.WriteStart(repo, s); err != nil {
				t.Fatal(err)
			}
			o := sampleOutcome()
			o.InvocationID = s.InvocationID
			if err := execution.WriteOutcomeWithIdentity(repo, o, nil, tc.obs); err != nil {
				t.Fatalf("expected valid identifier %s, got err: %v", tc.name, err)
			}
		})
	}
}

func TestIdentityImmutabilityAcrossVersions(t *testing.T) {
	t.Run("start v1 and v2 immutable", testStartV2Immutability)
	t.Run("start v1 blocks v2", testStartV1BlocksV2)
	t.Run("outcome v1 v2 v3 immutable", testOutcomeV3Immutability)
	t.Run("v1 and v2 block v3", testOutcomeV1V2BlockV3)
}

func testStartV2Immutability(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := sampleWorkerStart()
	if err := execution.WriteStartWithIdentity(repo, s, sampleLaunchIdentity()); err != nil {
		t.Fatal(err)
	}
	path := startPath(repo, s.InvocationID, s.Attempt)
	want, _ := os.ReadFile(path)
	if err := execution.WriteStartWithIdentity(repo, s, sampleLaunchIdentity()); !errors.Is(err, execution.ErrStartExists) {
		t.Fatalf("dup v2 err = %v", err)
	}
	if err := execution.WriteStart(repo, s); !errors.Is(err, execution.ErrStartExists) {
		t.Fatalf("v1 after v2 err = %v", err)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, want) {
		t.Fatal("start v2 overwritten")
	}
}

func testStartV1BlocksV2(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)
	if err := execution.WriteStartWithIdentity(repo, s, sampleLaunchIdentity()); !errors.Is(err, execution.ErrStartExists) {
		t.Fatalf("v2 after v1 err = %v", err)
	}
}

func testOutcomeV3Immutability(t *testing.T) {
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)
	o := sampleOutcome()
	u := sampleClaudeUsage()
	if err := execution.WriteOutcomeWithIdentity(repo, o, &u, sampleObservedIdentity()); err != nil {
		t.Fatal(err)
	}
	path := outcomePath(repo, o.InvocationID, o.Attempt)
	want, _ := os.ReadFile(path)
	for name, err := range map[string]error{
		"dup v3":     execution.WriteOutcomeWithIdentity(repo, o, nil, execution.ObservedIdentity{}),
		"v2 over v3": execution.WriteOutcomeWithUsage(repo, o, u),
		"v1 over v3": execution.WriteOutcome(repo, o),
	} {
		if !errors.Is(err, execution.ErrOutcomeExists) {
			t.Fatalf("%s err = %v, want ErrOutcomeExists", name, err)
		}
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, want) {
		t.Fatal("outcome v3 overwritten")
	}
}

func testOutcomeV1V2BlockV3(t *testing.T) {
	for _, useV2 := range []bool{false, true} {
		repo := newRepoWithKvasir(t)
		writeSampleStart(t, repo)
		o := sampleOutcome()
		if useV2 {
			if err := execution.WriteOutcomeWithUsage(repo, o, sampleClaudeUsage()); err != nil {
				t.Fatal(err)
			}
		} else if err := execution.WriteOutcome(repo, o); err != nil {
			t.Fatal(err)
		}
		if err := execution.WriteOutcomeWithIdentity(repo, o, nil, sampleObservedIdentity()); !errors.Is(err, execution.ErrOutcomeExists) {
			t.Fatalf("useV2=%v err = %v, want ErrOutcomeExists", useV2, err)
		}
	}
}

func TestIdentityConcurrentWritersSingleWinner(t *testing.T) {
	repo := newRepoWithKvasir(t)
	const writers = 16
	gate := make(chan struct{})
	startErrs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			s := sampleWorkerStart()
			<-gate
			if i%2 == 0 {
				startErrs[i] = execution.WriteStartWithIdentity(repo, s, sampleLaunchIdentity())
			} else {
				startErrs[i] = execution.WriteStart(repo, s)
			}
		})
	}
	close(gate)
	wg.Wait()
	assertSingleWinner(t, startErrs, execution.ErrStartExists)

	outGate := make(chan struct{})
	outErrs := make([]error, writers)
	for i := range writers {
		wg.Go(func() {
			o := sampleOutcome()
			u := sampleClaudeUsage()
			<-outGate
			switch i % 3 {
			case 0:
				outErrs[i] = execution.WriteOutcomeWithIdentity(repo, o, &u, sampleObservedIdentity())
			case 1:
				outErrs[i] = execution.WriteOutcomeWithIdentity(repo, o, nil, sampleObservedIdentity())
			default:
				outErrs[i] = execution.WriteOutcome(repo, o)
			}
		})
	}
	close(outGate)
	wg.Wait()
	assertSingleWinner(t, outErrs, execution.ErrOutcomeExists)
	assertNoTempFiles(t, repo)
}

func TestWriteStartWithIdentityRejectsInvalidAndWritesNothing(t *testing.T) {
	cases := map[string]execution.LaunchIdentity{
		"zero value":           {},
		"empty harness":        {Executor: "wake-worker", SessionMode: execution.SessionModeFresh},
		"family as harness":    {Harness: "gemini", Executor: "wake-worker", SessionMode: execution.SessionModeFresh},
		"uppercase harness":    {Harness: "CLAUDE", Executor: "wake-worker", SessionMode: execution.SessionModeFresh},
		"empty executor":       {Harness: execution.HarnessClaude, SessionMode: execution.SessionModeFresh},
		"cap unknown executor": {Harness: execution.HarnessClaude, Executor: "Unknown", SessionMode: execution.SessionModeFresh},
		"path executor":        {Harness: execution.HarnessClaude, Executor: "/usr/bin/claude", SessionMode: execution.SessionModeFresh},
		"dotdot executor":      {Harness: execution.HarnessClaude, Executor: "a..b", SessionMode: execution.SessionModeFresh},
		"space executor":       {Harness: execution.HarnessClaude, Executor: "wake worker", SessionMode: execution.SessionModeFresh},
		"uuid executor":        {Harness: execution.HarnessClaude, Executor: sampleUUID1, SessionMode: execution.SessionModeFresh},
		"oversized executor":   {Harness: execution.HarnessClaude, Executor: strings.Repeat("e", 65), SessionMode: execution.SessionModeFresh},
		"secret executor":      {Harness: execution.HarnessClaude, Executor: identitySecret + "!", SessionMode: execution.SessionModeFresh},
		"empty session mode":   {Harness: execution.HarnessClaude, Executor: "local"},
		"uppercase mode":       {Harness: execution.HarnessClaude, Executor: "local", SessionMode: "FRESH"},
		"empty prompt sha":     {Harness: execution.HarnessClaude, Executor: "local", SessionMode: execution.SessionModeFresh, PromptSHA256: new("")},
		"short prompt sha":     {Harness: execution.HarnessClaude, Executor: "local", SessionMode: execution.SessionModeFresh, PromptSHA256: new(sampleSHA1[:63])},
		"long prompt sha":      {Harness: execution.HarnessClaude, Executor: "local", SessionMode: execution.SessionModeFresh, PromptSHA256: new(sampleSHA1 + "a")},
		"upper agents sha":     {Harness: execution.HarnessClaude, Executor: "local", SessionMode: execution.SessionModeFresh, AgentsMDSHA256: new(strings.ToUpper(sampleSHA2))},
		"prefixed guide sha":   {Harness: execution.HarnessClaude, Executor: "local", SessionMode: execution.SessionModeFresh, GuideMDSHA256: new("sha256:" + sampleSHA3)},
		"nonhex prompt sha":    {Harness: execution.HarnessClaude, Executor: "local", SessionMode: execution.SessionModeFresh, PromptSHA256: new("g" + sampleSHA1[1:])},
	}
	for name, id := range cases {
		t.Run(name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			err := execution.WriteStartWithIdentity(repo, sampleWorkerStart(), id)
			if err == nil {
				t.Fatalf("expected error for %s", name)
			}
			if strings.Contains(err.Error(), identitySecret) {
				t.Fatalf("error leaked secret: %q", err.Error())
			}
			if _, statErr := os.Lstat(filepath.Join(repo, ".kvasir", "executions")); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("invalid write created executions dir: %v", statErr)
			}
		})
	}
}

func TestWriteOutcomeWithIdentityRejectsInvalidAndWritesNothing(t *testing.T) {
	cases := map[string]execution.ObservedIdentity{
		"empty model":         {ServedModel: new("")},
		"empty rev":           {ServedModelRevision: new("")},
		"empty provider":      {InferenceProvider: new("")},
		"cap unknown model":   {ServedModel: new("UNKNOWN")},
		"cap unknown rev":     {ServedModelRevision: new("Unknown")},
		"cap unknown prov":    {InferenceProvider: new("UNKNOWN")},
		"abs path model":      {ServedModel: new("/etc/passwd")},
		"rel path model":      {ServedModel: new("./model")},
		"dotdot model":        {ServedModel: new("a/../b")},
		"dot slash model":     {ServedModel: new("a/./b")},
		"url model":           {ServedModel: new("https://evil.com/m")},
		"single slash url":    {ServedModel: new("https:/evil.com")},
		"win path model":      {ServedModel: new(`C:\models\x`)},
		"trailing slash":      {ServedModel: new("anthropic/")},
		"trailing colon":      {ServedModel: new("qwen2.5:")},
		"trailing at":         {ServedModel: new("model@")},
		"double colon rev":    {ServedModelRevision: new("a::b")},
		"space prompt model":  {ServedModel: new("hello world")},
		"newline model":       {ServedModel: new("model\n")},
		"ansi secret model":   {ServedModel: new(identitySecret + "\x1b[31m")},
		"uuid model":          {ServedModel: new(sampleUUID1)},
		"uuid rev":            {ServedModelRevision: new(sampleUUID2)},
		"uuid provider":       {InferenceProvider: new(sampleUUID1)},
		"slash in rev":        {ServedModelRevision: new("a/b")},
		"at in rev":           {ServedModelRevision: new("a@b")},
		"bracket in rev":      {ServedModelRevision: new("a[b]")},
		"colon in provider":   {InferenceProvider: new("a:b")},
		"slash in provider":   {InferenceProvider: new("a/b")},
		"model too long":      {ServedModel: new(strings.Repeat("a", 129))},
		"rev too long":        {ServedModelRevision: new(strings.Repeat("b", 129))},
		"provider too long":   {InferenceProvider: new(strings.Repeat("c", 65))},
		"leading dash model":  {ServedModel: new("-model")},
		"leading under model": {ServedModel: new("_model")},
	}
	for name, obs := range cases {
		t.Run(name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			writeSampleStart(t, repo)
			err := execution.WriteOutcomeWithIdentity(repo, sampleOutcome(), nil, obs)
			if err == nil {
				t.Fatalf("expected error for %s", name)
			}
			if strings.Contains(err.Error(), identitySecret) {
				t.Fatalf("error leaked secret: %q", err.Error())
			}
			if _, statErr := os.Lstat(outcomePath(repo, sampleUUID1, 1)); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("invalid write left outcome behind: %v", statErr)
			}
		})
	}

	t.Run("invalid usage leaves no outcome", func(t *testing.T) {
		repo := newRepoWithKvasir(t)
		writeSampleStart(t, repo)
		bad := execution.Usage{Provider: "bad", Coverage: execution.CoverageUnknown, Attribution: execution.AttributionUnknown}
		if err := execution.WriteOutcomeWithIdentity(repo, sampleOutcome(), &bad, sampleObservedIdentity()); err == nil {
			t.Fatal("expected error for invalid usage")
		}
		if _, statErr := os.Lstat(outcomePath(repo, sampleUUID1, 1)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("invalid usage left outcome behind: %v", statErr)
		}
	})

	t.Run("missing start rejected", func(t *testing.T) {
		repo := newRepoWithKvasir(t)
		err := execution.WriteOutcomeWithIdentity(repo, sampleOutcome(), nil, sampleObservedIdentity())
		if !errors.Is(err, execution.ErrStartNotFound) {
			t.Fatalf("err = %v, want ErrStartNotFound", err)
		}
	})
}

func TestIdentitySizeBoundaries(t *testing.T) {
	const limit = 1 << 20
	baseStart := sampleWorkerStart()
	baseStart.Family = ""
	li := sampleLaunchIdentity()
	baseLen := marshaledStartV2Len(t, baseStart, li)
	for _, target := range []int{limit - 1, limit, limit + 1} {
		t.Run(fmt.Sprintf("start_v2/%d", target), func(t *testing.T) {
			assertStartV2SizeBoundary(t, baseStart, li, target-baseLen, target <= limit)
		})
	}
	t.Run("outcome_v3_oversized_on_disk", func(t *testing.T) {
		assertOutcomeV3OversizedOnDisk(t, limit)
	})
}

func marshaledStartV2Len(t *testing.T, s execution.Start, li execution.LaunchIdentity) int {
	t.Helper()
	raw, err := json.Marshal(struct {
		SchemaVersion int `json:"schema_version"`
		execution.Start
		LaunchIdentity execution.LaunchIdentity `json:"launch_identity"`
	}{SchemaVersion: 2, Start: s, LaunchIdentity: li})
	if err != nil {
		t.Fatal(err)
	}
	return len(raw)
}

func assertStartV2SizeBoundary(t *testing.T, s execution.Start, li execution.LaunchIdentity, pad int, wantOK bool) {
	t.Helper()
	repo := newRepoWithKvasir(t)
	s.Family = strings.Repeat("a", pad)
	wErr := execution.WriteStartWithIdentity(repo, s, li)
	if !wantOK {
		if wErr == nil {
			t.Fatal("expected oversized start v2 error")
		}
		if _, statErr := os.Lstat(filepath.Join(repo, ".kvasir", "executions")); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("oversized write created dir: %v", statErr)
		}
		return
	}
	if wErr != nil {
		t.Fatalf("WriteStartWithIdentity: %v", wErr)
	}
	if got, rErr := execution.ReadAttempt(repo, s.InvocationID, s.Attempt); rErr != nil || got.LaunchIdentity == nil {
		t.Fatalf("ReadAttempt: err=%v", rErr)
	}
}

func assertOutcomeV3OversizedOnDisk(t *testing.T, limit int) {
	t.Helper()
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)
	body := `{"schema_version":3,"invocation_id":"` + sampleUUID1 + `","attempt":1,"finished_at_ns":2000,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition","usage":null,"observed_identity":{"served_model":null,"served_model_revision":null,"inference_provider":null}}` + strings.Repeat(" ", limit+10)
	if err := os.WriteFile(outcomePath(repo, sampleUUID1, 1), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); err == nil {
		t.Fatal("expected error for oversized outcome v3 on disk")
	}
	if _, err := execution.ListAttempts(repo); !errors.Is(err, execution.ErrInvalidLedger) {
		t.Fatalf("ListAttempts err = %v, want ErrInvalidLedger", err)
	}
}

func TestReadAndListRejectMalformedAndCrossVersionIdentityRecords(t *testing.T) {
	validStartV1 := `{"schema_version":1,"invocation_id":"` + sampleUUID1 + `","attempt":1,"started_at_ns":1000,"family":"gemini","role":"implement","stm":"STM-1","handoff_id":"H-1","round":1,"epoch":1,"requested_model":"m","effort":"e"}`
	validStartV2 := `{"schema_version":2,"invocation_id":"` + sampleUUID1 + `","attempt":1,"started_at_ns":1000,"family":"gemini","role":"implement","stm":"STM-1","handoff_id":"H-1","round":1,"epoch":1,"requested_model":"m","effort":"e","launch_identity":{"harness":"agy","executor":"wake-worker","session_mode":"fresh","prompt_sha256":null,"agents_md_sha256":null,"guide_md_sha256":null}}`

	startCases := map[string]string{
		"v1 with launch_identity":   strings.TrimSuffix(validStartV1, "}") + `,"launch_identity":null}`,
		"v1 with observed_identity": strings.TrimSuffix(validStartV1, "}") + `,"observed_identity":null}`,
		"v2 missing launch_id":      strings.Replace(validStartV1, `"schema_version":1`, `"schema_version":2`, 1),
		"v2 null launch_id":         strings.Replace(validStartV2, `"launch_identity":{`, `"launch_identity":null,"x":{`, 1),
		"v2 with observed_identity": strings.TrimSuffix(validStartV2, "}") + `,"observed_identity":null}`,
		"v2 with usage":             strings.TrimSuffix(validStartV2, "}") + `,"usage":null}`,
		"v2 extra launch field":     strings.Replace(validStartV2, `"session_mode":"fresh"`, `"session_mode":"fresh","session_id":"`+identitySecret+`"`, 1),
		"v2 dup harness":            strings.Replace(validStartV2, `"harness":"agy"`, `"harness":"agy","harness":"claude"`, 1),
		"v2 unicode dup harness":    strings.Replace(validStartV2, `"harness":"agy"`, `"\u0068arness":"agy","harness":"claude"`, 1),
		"v2 noncanonical key":       strings.Replace(validStartV2, `"harness"`, `"Harness"`, 1),
		"v2 wrong harness type":     strings.Replace(validStartV2, `"harness":"agy"`, `"harness":1`, 1),
		"v2 null executor":          strings.Replace(validStartV2, `"executor":"wake-worker"`, `"executor":null`, 1),
		"v2 bad prompt type":        strings.Replace(validStartV2, `"prompt_sha256":null`, `"prompt_sha256":123`, 1),
		"v2 launch id not object":   strings.Replace(validStartV2, `"launch_identity":{`, `"launch_identity":[],"x":{`, 1),
		"v2 missing guide sha":      strings.Replace(validStartV2, `,"guide_md_sha256":null`, "", 1),
		"v2 renamed guide sha":      strings.Replace(validStartV2, `"guide_md_sha256"`, `"`+identitySecret+`"`, 1),
		"v2 bad prompt sha":         strings.Replace(validStartV2, `"prompt_sha256":null`, `"prompt_sha256":"`+identitySecret+`"`, 1),
		"v2 family as harness":      strings.Replace(validStartV2, `"harness":"agy"`, `"harness":"gemini"`, 1),
		"v2 frac schema ver":        strings.Replace(validStartV2, `"schema_version":2`, `"schema_version":2.0`, 1),
		"v2 unsupported ver":        strings.Replace(validStartV2, `"schema_version":2`, `"schema_version":3`, 1),
		"v2 trailing data":          validStartV2 + ` {}`,
		"v2 mismatched id":          strings.Replace(validStartV2, sampleUUID1, sampleUUID2, 1),
		"v2 mismatched attempt":     strings.Replace(validStartV2, `"attempt":1`, `"attempt":2`, 1),
	}
	for name, body := range startCases {
		t.Run("start/"+name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			execDir := filepath.Join(repo, ".kvasir", "executions")
			if err := os.Mkdir(execDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(startPath(repo, sampleUUID1, 1), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); err == nil {
				t.Fatalf("ReadAttempt accepted start/%s", name)
			}
			assertSafeLedgerErrContainsNoSecret(t, repo, "start/"+name)
		})
	}

	validOutV1 := `{"schema_version":1,"invocation_id":"` + sampleUUID1 + `","attempt":1,"finished_at_ns":2000,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition"}`
	validOutV2 := `{"schema_version":2,"invocation_id":"` + sampleUUID1 + `","attempt":1,"finished_at_ns":2000,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition","usage":{"provider":"claude","coverage":"partial","attribution":"turn","input_tokens":10,"output_tokens":null,"cached_input_tokens":null,"cache_creation_input_tokens":null,"reasoning_tokens":null,"total_tokens":null,"reported_cost_usd":0,"observed_events":1,"rejected_events":0}}`
	validOutV3 := `{"schema_version":3,"invocation_id":"` + sampleUUID1 + `","attempt":1,"finished_at_ns":2000,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition","usage":null,"observed_identity":{"served_model":"gemini-2.5-pro","served_model_revision":"2025-11-01","inference_provider":"google"}}`

	outCases := map[string]string{
		"v1 with observed_identity": strings.TrimSuffix(validOutV1, "}") + `,"observed_identity":null}`,
		"v2 with observed_identity": strings.TrimSuffix(validOutV2, "}") + `,"observed_identity":null}`,
		"v3 missing usage":          strings.Replace(validOutV3, `"usage":null,`, "", 1),
		"v3 wrong usage type":       strings.Replace(validOutV3, `"usage":null`, `"usage":"none"`, 1),
		"v3 missing observed":       strings.Replace(validOutV3, `,"observed_identity":{"served_model":"gemini-2.5-pro","served_model_revision":"2025-11-01","inference_provider":"google"}`, "", 1),
		"v3 null observed":          strings.Replace(validOutV3, `"observed_identity":{"served_model":"gemini-2.5-pro","served_model_revision":"2025-11-01","inference_provider":"google"}`, `"observed_identity":null`, 1),
		"v3 extra observed field":   strings.Replace(validOutV3, `"inference_provider":"google"`, `"inference_provider":"google","raw":"`+identitySecret+`"`, 1),
		"v3 dup observed key":       strings.Replace(validOutV3, `"served_model":"gemini-2.5-pro"`, `"served_model":"gemini-2.5-pro","served_model":"other"`, 1),
		"v3 unicode dup observed":   strings.Replace(validOutV3, `"served_model":"gemini-2.5-pro"`, `"\u0073erved_model":"gemini-2.5-pro","served_model":"other"`, 1),
		"v3 noncanonical key":       strings.Replace(validOutV3, `"served_model"`, `"servedModel"`, 1),
		"v3 wrong model type":       strings.Replace(validOutV3, `"served_model":"gemini-2.5-pro"`, `"served_model":true`, 1),
		"v3 renamed provider":       strings.Replace(validOutV3, `"inference_provider"`, `"`+identitySecret+`"`, 1),
		"v3 null started":           strings.Replace(validOutV3, `"started":true`, `"started":null`, 1),
		"v3 null session_lost":      strings.Replace(validOutV3, `"session_lost":false`, `"session_lost":null`, 1),
		"v3 bad exit_code type":     strings.Replace(validOutV3, `"exit_code":0`, `"exit_code":"0"`, 1),
		"v3 empty model":            strings.Replace(validOutV3, `"served_model":"gemini-2.5-pro"`, `"served_model":""`, 1),
		"v3 secret path model":      strings.Replace(validOutV3, `"served_model":"gemini-2.5-pro"`, `"served_model":"/tmp/`+identitySecret+`"`, 1),
		"v3 frac schema ver":        strings.Replace(validOutV3, `"schema_version":3`, `"schema_version":3.0`, 1),
		"v3 unsupported ver":        strings.Replace(validOutV3, `"schema_version":3`, `"schema_version":4`, 1),
		"v3 trailing data":          validOutV3 + ` 1`,
		"v3 mismatched id":          strings.Replace(validOutV3, sampleUUID1, sampleUUID2, 1),
		"v3 mismatched attempt":     strings.Replace(validOutV3, `"attempt":1`, `"attempt":5`, 1),
		"v3 bad usage inside":       strings.Replace(validOutV3, `"usage":null`, `"usage":{"provider":"`+identitySecret+`","coverage":"unknown","attribution":"unknown","input_tokens":null,"output_tokens":null,"cached_input_tokens":null,"cache_creation_input_tokens":null,"reasoning_tokens":null,"total_tokens":null,"reported_cost_usd":null,"observed_events":0,"rejected_events":0}`, 1),
	}
	for name, body := range outCases {
		t.Run("outcome/"+name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			writeSampleStart(t, repo)
			if err := os.WriteFile(outcomePath(repo, sampleUUID1, 1), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); err == nil {
				t.Fatalf("ReadAttempt accepted outcome/%s", name)
			}
			assertSafeLedgerErrContainsNoSecret(t, repo, "outcome/"+name)
		})
	}
}

func assertSafeLedgerErrContainsNoSecret(t *testing.T, repo, label string) {
	t.Helper()
	_, readErr := execution.ReadAttempt(repo, sampleUUID1, 1)
	if readErr != nil && strings.Contains(readErr.Error(), identitySecret) {
		t.Fatalf("%s: ReadAttempt error leaked secret: %q", label, readErr.Error())
	}
	_, err := execution.ListAttempts(repo)
	if !errors.Is(err, execution.ErrInvalidLedger) {
		t.Fatalf("%s: ListAttempts err = %v, want ErrInvalidLedger", label, err)
	}
	if strings.Contains(err.Error(), identitySecret) {
		t.Fatalf("%s: ListAttempts error leaked secret: %q", label, err.Error())
	}
}

func TestListAttemptsMixedIdentityVersionsAndInterruptions(t *testing.T) {
	repo := newRepoWithKvasir(t)
	seedIdentityMix(t, repo)

	before := listSnapshot(t, repo)
	got, err := execution.ListAttempts(repo)
	if err != nil {
		t.Fatalf("ListAttempts: %v", err)
	}
	if !maps.Equal(before, listSnapshot(t, repo)) {
		t.Fatal("ListAttempts modified repository state")
	}
	assertIdentityMix(t, got)
}

func seedIdentityMix(t *testing.T, repo string) {
	t.Helper()
	mkStart := func(idx int) execution.Start {
		s := listStart(fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", idx+1), 1, int64((idx+1)*100))
		return s
	}
	mkOut := func(s execution.Start) execution.Outcome {
		return listOutcome(s.InvocationID, s.Attempt, s.StartedAtNS+50, new(0), execution.ResultCompletedTransition)
	}
	li := sampleLaunchIdentity()
	obs := sampleObservedIdentity()
	u := sampleClaudeUsage()

	// 0: interrupted start v1
	mustWrite(t, execution.WriteStart(repo, mkStart(0)))
	// 1: interrupted start v2
	mustWrite(t, execution.WriteStartWithIdentity(repo, mkStart(1), li))
	// 2: v1 + v1
	s2 := mkStart(2)
	mustWrite(t, execution.WriteStart(repo, s2))
	mustWrite(t, execution.WriteOutcome(repo, mkOut(s2)))
	// 3: v1 + v2
	s3 := mkStart(3)
	mustWrite(t, execution.WriteStart(repo, s3))
	mustWrite(t, execution.WriteOutcomeWithUsage(repo, mkOut(s3), u))
	// 4: v1 + v3 (no usage)
	s4 := mkStart(4)
	mustWrite(t, execution.WriteStart(repo, s4))
	mustWrite(t, execution.WriteOutcomeWithIdentity(repo, mkOut(s4), nil, obs))
	// 5: v2 + v1
	s5 := mkStart(5)
	mustWrite(t, execution.WriteStartWithIdentity(repo, s5, li))
	mustWrite(t, execution.WriteOutcome(repo, mkOut(s5)))
	// 6: v2 + v2
	s6 := mkStart(6)
	mustWrite(t, execution.WriteStartWithIdentity(repo, s6, li))
	mustWrite(t, execution.WriteOutcomeWithUsage(repo, mkOut(s6), u))
	// 7: v2 + v3 (no usage)
	s7 := mkStart(7)
	mustWrite(t, execution.WriteStartWithIdentity(repo, s7, li))
	mustWrite(t, execution.WriteOutcomeWithIdentity(repo, mkOut(s7), nil, obs))
	// 8: v2 + v3 (with usage)
	s8 := mkStart(8)
	mustWrite(t, execution.WriteStartWithIdentity(repo, s8, li))
	mustWrite(t, execution.WriteOutcomeWithIdentity(repo, mkOut(s8), &u, obs))
}

func mustWrite(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func assertIdentityMix(t *testing.T, got []execution.Attempt) {
	t.Helper()
	want := []struct {
		complete bool
		launch   bool
		usage    bool
		observed bool
	}{
		{false, false, false, false}, // 0
		{false, true, false, false},  // 1
		{true, false, false, false},  // 2
		{true, false, true, false},   // 3
		{true, false, false, true},   // 4
		{true, true, false, false},   // 5
		{true, true, true, false},    // 6
		{true, true, false, true},    // 7
		{true, true, true, true},     // 8
	}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i, w := range want {
		a := got[i]
		if a.Complete() != w.complete || (a.LaunchIdentity != nil) != w.launch ||
			(a.Usage != nil) != w.usage || (a.ObservedIdentity != nil) != w.observed {
			t.Fatalf("attempt[%d]: got complete=%v launch=%v usage=%v obs=%v, want %+v",
				i, a.Complete(), a.LaunchIdentity != nil, a.Usage != nil, a.ObservedIdentity != nil, w)
		}
	}
}

func TestIdentityRejectsUUIDAndCredentialFormsWriteAndOnDisk(t *testing.T) {
	disallowed := map[string]string{
		"v4_lower":        sampleUUID2,
		"v4_upper":        strings.ToUpper(sampleUUID2),
		"v4_mixed":        "6ba7b810-9DAD-41d1-80B4-00c04fd430c8",
		"v1":              "550e8400-e29b-11d4-a716-446655440000",
		"v7":              "0195a1b2-3c4d-7e8f-9a0b-c1d2e3f4a5b6",
		"nil_uuid":        "00000000-0000-0000-0000-000000000000",
		"hyphen_prefixed": "sess-" + sampleUUID2,
		"under_prefixed":  "sess_" + sampleUUID2,
		"sk_key":          "sk-ant-api03-abcdefgh1234",
		"under_sk_key":    "prefix_sk-12345678",
		"github_token":    "ghp_0123456789abcdefghij",
		"github_pat":      "github_pat_0123456789abcdefghij",
		"google_api_key":  "AIza0123456789abcdefghijklmnopqrst",
		"aws_access_key":  "AKIA0123456789ABCDEF",
	}
	for name, val := range disallowed {
		t.Run(name, func(t *testing.T) {
			assertDisallowedIdentityEverywhere(t, val)
		})
	}
	t.Run("model_only_prefixed_forms", testModelOnlyDisallowedForms)
	t.Run("legitimate_words_and_revisions_allowed", testLegitimateIdentityValuesAllowed)
	t.Run("invocation_key_stays_strict_lowercase_v4", testInvocationKeyStaysStrictV4)
}

func assertDisallowedIdentityEverywhere(t *testing.T, val string) {
	t.Helper()
	assertDisallowedExecutor(t, val)
	for _, field := range []string{"served_model", "served_model_revision", "inference_provider"} {
		assertDisallowedObservedField(t, field, val)
	}
}

func assertDisallowedExecutor(t *testing.T, val string) {
	t.Helper()
	repo := newRepoWithKvasir(t)
	s := sampleWorkerStart()
	li := sampleLaunchIdentity()
	li.Executor = val
	if err := execution.WriteStartWithIdentity(repo, s, li); err == nil || strings.Contains(err.Error(), val) {
		t.Fatalf("WriteStartWithIdentity accepted or leaked executor: err=%v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(repo, ".kvasir", "executions")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("rejected executor write created executions dir: %v", statErr)
	}
	execDir := filepath.Join(repo, ".kvasir", "executions")
	if err := os.Mkdir(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"schema_version":2,"invocation_id":"` + sampleUUID1 + `","attempt":1,"started_at_ns":1000,"family":"gemini","role":"implement","stm":"STM-1","handoff_id":"H-1","round":1,"epoch":1,"requested_model":"m","effort":"e","launch_identity":{"harness":"agy","executor":` + fmt.Sprintf("%q", val) + `,"session_mode":"fresh","prompt_sha256":null,"agents_md_sha256":null,"guide_md_sha256":null}}`
	if err := os.WriteFile(startPath(repo, sampleUUID1, 1), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); err == nil || strings.Contains(err.Error(), val) {
		t.Fatalf("ReadAttempt accepted or leaked on-disk executor: err=%v", err)
	}
	if _, err := execution.ListAttempts(repo); !errors.Is(err, execution.ErrInvalidLedger) || strings.Contains(err.Error(), val) {
		t.Fatalf("ListAttempts accepted or leaked on-disk executor: err=%v", err)
	}
}

func assertDisallowedObservedField(t *testing.T, field, val string) {
	t.Helper()
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)
	obs := observedWithField(field, val)
	if err := execution.WriteOutcomeWithIdentity(repo, sampleOutcome(), nil, obs); err == nil || strings.Contains(err.Error(), val) {
		t.Fatalf("WriteOutcomeWithIdentity accepted or leaked %s: err=%v", field, err)
	}
	if _, statErr := os.Lstat(outcomePath(repo, sampleUUID1, 1)); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("rejected %s write left outcome behind: %v", field, statErr)
	}
	body := onDiskOutcomeV3JSON(field, val)
	if err := os.WriteFile(outcomePath(repo, sampleUUID1, 1), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); err == nil || strings.Contains(err.Error(), val) {
		t.Fatalf("ReadAttempt accepted or leaked on-disk %s: err=%v", field, err)
	}
	if _, err := execution.ListAttempts(repo); !errors.Is(err, execution.ErrInvalidLedger) || strings.Contains(err.Error(), val) {
		t.Fatalf("ListAttempts accepted or leaked on-disk %s: err=%v", field, err)
	}
}

func observedWithField(field, val string) execution.ObservedIdentity {
	switch field {
	case "served_model":
		return execution.ObservedIdentity{ServedModel: new(val)}
	case "served_model_revision":
		return execution.ObservedIdentity{ServedModelRevision: new(val)}
	default:
		return execution.ObservedIdentity{InferenceProvider: new(val)}
	}
}

func onDiskOutcomeV3JSON(field, val string) string {
	vals := map[string]string{
		"served_model":          "null",
		"served_model_revision": "null",
		"inference_provider":    "null",
	}
	vals[field] = fmt.Sprintf("%q", val)
	return `{"schema_version":3,"invocation_id":"` + sampleUUID1 + `","attempt":1,"finished_at_ns":2000,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition","usage":null,"observed_identity":{"served_model":` + vals["served_model"] + `,"served_model_revision":` + vals["served_model_revision"] + `,"inference_provider":` + vals["inference_provider"] + `}}`
}

func testModelOnlyDisallowedForms(t *testing.T) {
	for name, val := range map[string]string{
		"slash_uuid":   "sessions/" + sampleUUID2,
		"urn_uuid":     "urn:uuid:" + sampleUUID2,
		"slash_sk_key": "anthropic/sk-12345678",
		"suffix_uuid":  sampleUUID2 + ":1",
	} {
		t.Run(name, func(t *testing.T) {
			assertDisallowedObservedField(t, "served_model", val)
		})
	}
}

func testLegitimateIdentityValuesAllowed(t *testing.T) {
	cases := []struct {
		executor string
		model    string
		rev      string
		provider string
	}{
		{"task-runner", "anthropic/claude-opus-4-6", "sha256:" + sampleSHA1, "anthropic"},
		{"disk-cache-01", "models/gemini-2.5-pro", "2025-11-01", "google-vertex"},
		{"wake-worker", "risk-model-v2", "v1.2.3-rc_1", "azure-openai"},
		{"unknown", "unknown", "unknown", "unknown"},
	}
	for i, tc := range cases {
		repo := newRepoWithKvasir(t)
		s := sampleWorkerStart()
		s.InvocationID = fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+500)
		li := sampleLaunchIdentity()
		li.Executor = tc.executor
		mustWrite(t, execution.WriteStartWithIdentity(repo, s, li))
		o := sampleOutcome()
		o.InvocationID = s.InvocationID
		obs := execution.ObservedIdentity{
			ServedModel:         new(tc.model),
			ServedModelRevision: new(tc.rev),
			InferenceProvider:   new(tc.provider),
		}
		mustWrite(t, execution.WriteOutcomeWithIdentity(repo, o, nil, obs))
		got, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
		if err != nil || got.LaunchIdentity == nil || got.ObservedIdentity == nil {
			t.Fatalf("case %d ReadAttempt failed: err=%v", i, err)
		}
		assertObservedIdentityEqual(t, *got.ObservedIdentity, obs)
	}
}

func testInvocationKeyStaysStrictV4(t *testing.T) {
	for name, badID := range map[string]string{
		"upper_v4": strings.ToUpper(sampleUUID1),
		"v1":       "550e8400-e29b-11d4-a716-446655440000",
		"v7":       "0195a1b2-3c4d-7e8f-9a0b-c1d2e3f4a5b6",
		"prefixed": "sess-" + sampleUUID1,
	} {
		t.Run(name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			s := sampleWorkerStart()
			s.InvocationID = badID
			if err := execution.WriteStartWithIdentity(repo, s, sampleLaunchIdentity()); err == nil {
				t.Fatalf("expected noncanonical invocation_id %q to be rejected", badID)
			}
		})
	}
}
