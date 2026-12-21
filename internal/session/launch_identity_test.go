package session

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/execution"
)

func TestLaunchIdentityTracksActualInvocationInputs(t *testing.T) {
	ad, _, _ := newWorkerFixture(t, "claude")
	dir := t.TempDir()
	const instructions = "synthetic\r\n"
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(instructions), 0o600); err != nil {
		t.Fatal(err)
	}
	const prompt = "test prompt"
	run := &attemptRun{
		entry: Entry{
			InvocationID: "550e8400-a29b-41d4-a716-446655440000",
			Family:       "review-team", Role: RoleImplement, Stm: "STM-1",
			Launch: LaunchOptions{Model: "sonnet", Effort: "high"},
		},
		dir: dir, attempt: 1, startAt: time.Now(),
	}
	if err := ad.persistExecutionStart(run, prompt); err != nil {
		t.Fatal(err)
	}
	a := mustReadAttempt(t, ad.primaryRepo, run.entry.InvocationID, 1)
	if a.Start.Family != "review-team" || a.Start.RequestedModel != "sonnet" || a.Complete() || a.ObservedIdentity != nil {
		t.Fatalf("unexpected start: %+v", a)
	}
	promptHash := fmt.Sprintf("%x", sha256.Sum256([]byte(prompt)))
	agentsHash := fmt.Sprintf("%x", sha256.Sum256([]byte(instructions)))
	want := &execution.LaunchIdentity{
		Harness: execution.HarnessClaude, Executor: "local", SessionMode: execution.SessionModeFresh,
		PromptSHA256: &promptHash, AgentsMDSHA256: &agentsHash,
	}
	if !reflect.DeepEqual(a.LaunchIdentity, want) {
		t.Fatalf("launch = %+v, want %+v", a.LaunchIdentity, want)
	}
	res := ExecResult{Started: true, Stdout: []byte(`{"type":"result","modelUsage":{"claude-sonnet-5-6":{}},"usage":{"input_tokens":11,"output_tokens":0}}`)}
	ad.persistExecutionOutcome(run.entry, 1, time.Now(), res, false, execution.ResultCompletedTransition)
	got := mustReadAttempt(t, ad.primaryRepo, run.entry.InvocationID, 1)
	assertServedWithUsage(t, got)
}

func assertServedWithUsage(t *testing.T, got execution.Attempt) {
	t.Helper()
	model := "claude-sonnet-5-6"
	want := &execution.ObservedIdentity{ServedModel: &model}
	if !reflect.DeepEqual(got.ObservedIdentity, want) {
		t.Fatalf("observed identity = %+v, want %+v", got.ObservedIdentity, want)
	}
	if got.Usage == nil || got.Usage.OutputTokens == nil || *got.Usage.OutputTokens != 0 {
		t.Fatalf("usage lost: %+v", got.Usage)
	}
}

func TestLaunchIdentityWithholdsUnsafeRequests(t *testing.T) {
	entry := Entry{Launch: LaunchOptions{
		Model:  "id_550e8400-a29b-41d4-a716-446655440000_suffix",
		Effort: "sk-testsecret123456",
	}}
	s := buildExecutionStart(entry, nil, nil, 1, time.Now())
	if s.RequestedModel != "" || s.Effort != "" {
		t.Error("unsafe launch settings reached the start record")
	}
}

func assertReportedClaudeModel(t *testing.T, got r2uRun, sessionID string) {
	t.Helper()
	if v, ok := r2uFirstNumber(t, got.outcome, "schema_version"); !ok || v != "3" {
		t.Fatalf("expected a v3 outcome, got %s", got.outcome)
	}
	obs := got.attempt.ObservedIdentity
	if obs == nil || obs.ServedModel == nil || *obs.ServedModel != "claude-opus-5-6" ||
		obs.ServedModelRevision != nil || obs.InferenceProvider != nil {
		t.Fatal("expected only the explicitly reported served model")
	}
	raw := []string{sessionID, "session_id", "modelUsage", "inputTokens", "outputTokens"}
	assertNoForbiddenSubstrings(t, "outcome", got.outcome, raw)
	assertNoForbiddenSubstrings(t, "start", got.start, raw)
	assertNoForbiddenSubstrings(t, "start", got.start, []string{
		"claude-opus-5-6", "served_model", "model_revision", "inference_provider",
	})
}
