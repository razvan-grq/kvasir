package main

import (
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
)

func TestUsageIdentityOptIn(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	args := []string{"--repo", repo}
	mustRunOK(t, args, "init", "--branch", "main")
	start := execution.Start{InvocationID: usageTestUUID1, Attempt: 1, StartedAtNS: 1, Family: "review-team", Role: "verify", Stm: "STM-1", RequestedModel: "sonnet", Effort: "high"}
	launch := execution.LaunchIdentity{Harness: execution.HarnessClaude, Executor: "local", SessionMode: execution.SessionModeFresh}
	if err := execution.WriteStartWithIdentity(repo, start, launch); err != nil {
		t.Fatal(err)
	}
	outcome := execution.Outcome{InvocationID: start.InvocationID, Attempt: 1, FinishedAtNS: 2, Started: true, ExitCode: iPtr(0), Result: execution.ResultCompletedTransition}
	model := "claude-sonnet-5-6"
	if err := execution.WriteOutcomeWithIdentity(repo, outcome, nil, execution.ObservedIdentity{ServedModel: &model}); err != nil {
		t.Fatal(err)
	}
	for _, a := range [][]string{args, {"--repo", repo, "--json"}} {
		out := mustRunOK(t, a, "usage")
		if strings.Contains(out, "sonnet") || strings.Contains(out, "absent_v1") || strings.Contains(out, "v1 outcome") {
			t.Fatalf("default view: %s", out)
		}
	}
	human := mustRunOK(t, args, "usage", "--identity", "--stm", "STM-1")
	for _, s := range []string{"actor=review-team", "requested_model=sonnet", "served_model=" + model, "harness=claude", "inference_provider=unknown"} {
		if !strings.Contains(human, s) {
			t.Fatalf("missing %q in %s", s, human)
		}
	}
	assertUsageIdentityJSON(t, repo, model)
}

func assertUsageIdentityJSON(t *testing.T, repo, model string) {
	t.Helper()
	raw := mustRunOK(t, []string{"--repo", repo, "--json"}, "usage", "--identity", "--stm", "STM-1")
	a := decodeUsageJSON(t, raw).Groups[0].Attempts[0]
	if a.Identity == nil || a.Identity.Launch == nil || a.Identity.Observed == nil || a.Usage != nil || a.UsageStatus != usageStatusAbsent {
		t.Fatalf("identity and usage: %s", raw)
	}
	if identityText(a.Identity.RequestedModel) != "sonnet" || identityText(a.Identity.Observed.ServedModel) != model || a.Identity.Observed.InferenceProvider != nil {
		t.Fatalf("confused identities: %s", raw)
	}
}

func TestUsageIdentityLegacyStart(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	args := []string{"--repo", repo}
	mustRunOK(t, args, "init", "--branch", "main")
	start := execution.Start{InvocationID: usageTestUUID2, Attempt: 1, StartedAtNS: 1, Family: "gemini", Role: "implement", Stm: "STM-2", RequestedModel: "/private/" + usageTestSecret, Effort: "high\x1b"}
	if err := execution.WriteStart(repo, start); err != nil {
		t.Fatal(err)
	}
	for _, a := range [][]string{args, {"--repo", repo, "--json"}} {
		out := mustRunOK(t, a, "usage", "--identity")
		if strings.Contains(out, usageTestSecret) || strings.Contains(out, "high") || strings.Contains(out, "agy") {
			t.Fatalf("unsafe or inferred identity: %s", out)
		}
	}
}

func TestIdentityWithholdsSensitiveLaunchLabels(t *testing.T) {
	for _, label := range []string{"session-" + usageTestUUID1, "id_" + usageTestUUID1 + "_suffix", "sk-testsecret123456", "ghp_0123456789abcdefghijk", "bad\nlabel"} {
		if displayLaunchValue(label) != nil {
			t.Error("expected a withheld launch label")
		}
	}
}
