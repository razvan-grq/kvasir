package main

import (
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
)

const (
	usageTestUUID1  = "550e8400-a29b-41d4-a716-446655440001"
	usageTestUUID2  = "6ba7b810-9dad-41d1-80b4-00c04fd430c2"
	usageTestUUID3  = "7c9e6679-7425-40de-944b-e07fc1f90ae3"
	usageTestUUID4  = "8d0f7780-8536-41ef-a55c-f180d20a1bf4"
	usageTestUUID5  = "9e108891-9647-42f0-b66d-0291e31b2c05"
	usageTestUUID6  = "af2199a2-a758-4301-877e-13a2f42c3d16"
	usageTestSecret = "USAGE_SECRET_SENTINEL_7c3d"
)

func i64(v int64) *int64 { return &v }

func f64(v float64) *float64 { return &v }

func iPtr(v int) *int { return &v }

func decodeUsageJSON(t *testing.T, raw string) usageView {
	t.Helper()
	var env struct {
		Status string    `json:"status"`
		Data   usageView `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("decode usage JSON: %v\n%s", err, raw)
	}
	if env.Status != "ok" {
		t.Fatalf("status = %q, want ok\n%s", env.Status, raw)
	}
	return env.Data
}

func snapshotDirTree(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			snap[rel] = "dir"
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		snap[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

func TestUsageRegisteredInRootHelpAndEmptyView(t *testing.T) {
	t.Parallel()
	code, help, _ := runCLI(t, "help")
	if code != bus.ExitOK || !strings.Contains(help, "usage") {
		t.Fatalf("root help exit=%d missing usage:\n%s", code, help)
	}
	repo := setupGitRepo(t)
	mustRunOK(t, []string{"--repo", repo}, "init", "--branch", "main")
	kvasirDir := filepath.Join(repo, ".kvasir")
	before := snapshotDirTree(t, kvasirDir)

	assertEmptyUsageViews(t, repo)
	if !maps.Equal(before, snapshotDirTree(t, kvasirDir)) {
		t.Fatal("kvasir usage mutated repository files")
	}
	if _, err := os.Stat(filepath.Join(kvasirDir, "executions")); !os.IsNotExist(err) {
		t.Fatal("kvasir usage created .kvasir/executions")
	}
}

func assertEmptyUsageViews(t *testing.T, repo string) {
	t.Helper()
	code, human, diag := runCLI(t, "--repo", repo, "usage")
	if code != bus.ExitOK || diag != "" || !strings.Contains(human, "0 attempts") {
		t.Fatalf("human empty exit=%d diag=%q out=%q", code, diag, human)
	}
	code, rawJSON, diag := runCLI(t, "--repo", repo, "--json", "usage")
	if code != bus.ExitOK || diag != "" {
		t.Fatalf("json empty exit=%d diag=%q out=%q", code, diag, rawJSON)
	}
	view := decodeUsageJSON(t, rawJSON)
	if view.Totals.Attempts != 0 || len(view.Groups) != 0 || len(view.Limitations) == 0 {
		t.Fatalf("unexpected empty view: %+v", view)
	}
}

func TestUsageHelp(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	for _, flag := range []string{"-h", "--help"} {
		code, out, diag := runCLI(t, "--repo", repo, "usage", flag)
		if code != bus.ExitUsage || out != "" || !strings.Contains(diag, "USAGE\n") || !strings.Contains(diag, "EXAMPLES\n") {
			t.Errorf("usage %s exit=%d out=%q diag=%q", flag, code, out, diag)
		}
		requireJSONHelp(t, "usage", flag)
	}
}

func TestUsageInvalidArgsAndStmIDs(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	badArgs := [][]string{
		{"extra"},
		{"--bogus"},
		{"--compare", "--identity"},
		{"--stm", ""},
		{"--stm", "../etc"},
		{"--stm", ".hidden"},
		{"--stm", "STM-1\x1b[31m" + usageTestSecret},
		{"--stm", strings.Repeat("A", 129)},
	}
	for _, args := range badArgs {
		code, out, diag := runCLI(t, append([]string{"--repo", repo, "usage"}, args...)...)
		if code != bus.ExitUsage || out != "" {
			t.Errorf("usage %v exit=%d out=%q diag=%q", args, code, out, diag)
		}
		if strings.Contains(diag, usageTestSecret) || strings.Contains(diag, "\x1b") {
			t.Errorf("usage %v leaked raw input: %q", args, diag)
		}
	}
}

func TestUsageAbsentKvasirAndMissingRepo(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	code, out, diag := runCLI(t, "--repo", repo, "usage")
	if code != bus.ExitConfig || out != "" || !strings.Contains(diag, "NOT_INITIALIZED") {
		t.Fatalf("uninitialized exit=%d out=%q diag=%q", code, out, diag)
	}
	if _, err := os.Stat(filepath.Join(repo, ".kvasir")); !os.IsNotExist(err) {
		t.Fatal("usage created .kvasir")
	}
	missing := filepath.Join(t.TempDir(), "no-such-repo-"+usageTestSecret)
	code, out, diag = runCLI(t, "--repo", missing, "usage")
	if code != bus.ExitInternal || out != "" || strings.Contains(diag, usageTestSecret) {
		t.Fatalf("missing repo exit=%d out=%q diag=%q", code, out, diag)
	}
}

func seedRichUsageScenario(t *testing.T, repo string) {
	t.Helper()
	seedRebuildAndZero(t, repo)
	seedPartialCumulativeAndAmbiguous(t, repo)
	// Seed a fake diagnostic file that must NEVER be read or displayed.
	diagDir := filepath.Join(repo, ".kvasir", "sessions", "diagnostics")
	if err := os.MkdirAll(diagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(diagDir, "diag.json"), []byte(`{"secret":"`+usageTestSecret+`","tokens":999999}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedRebuildAndZero(t *testing.T, repo string) {
	t.Helper()
	// Attempt 1 (v1, session lost, exit unknown).
	s1 := execution.Start{
		InvocationID: usageTestUUID1, Attempt: 1, StartedAtNS: 100,
		Family: "gemini", Role: "implement", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1,
		RequestedModel: "MODEL_SECRET_GUESS_1", Effort: "high",
	}
	if err := execution.WriteStart(repo, s1); err != nil {
		t.Fatal(err)
	}
	o1 := execution.Outcome{InvocationID: usageTestUUID1, Attempt: 1, FinishedAtNS: 110, Started: true, ExitCode: nil, SessionLost: true, Result: execution.ResultSessionLostRebuilding}
	if err := execution.WriteOutcome(repo, o1); err != nil {
		t.Fatal(err)
	}
	// Attempt 2 (rebuild, v2 complete turn with explicit zeros and reported USD = 0).
	s2 := s1
	s2.Attempt, s2.StartedAtNS, s2.Family = 2, 200, "claude"
	if err := execution.WriteStart(repo, s2); err != nil {
		t.Fatal(err)
	}
	u2 := execution.Usage{
		Provider: execution.UsageProviderClaude, Coverage: execution.CoverageComplete, Attribution: execution.AttributionTurn,
		InputTokens: i64(0), OutputTokens: i64(25), CachedInputTokens: i64(0), CacheCreationInputTokens: i64(0),
		ReportedCostUSD: f64(0), ObservedEvents: 1,
	}
	o2 := execution.Outcome{InvocationID: usageTestUUID1, Attempt: 2, FinishedAtNS: 210, Started: true, ExitCode: iPtr(0), Result: execution.ResultCompletedTransition}
	if err := execution.WriteOutcomeWithUsage(repo, o2, u2); err != nil {
		t.Fatal(err)
	}
	// Interrupted attempt (no outcome).
	if err := execution.WriteStart(repo, execution.Start{InvocationID: usageTestUUID2, Attempt: 1, StartedAtNS: 300, Family: "codex", Role: "owner", Stm: "STM-1"}); err != nil {
		t.Fatal(err)
	}
	// Launch never started (started=false, exit=none).
	if err := execution.WriteStart(repo, execution.Start{InvocationID: usageTestUUID3, Attempt: 1, StartedAtNS: 400, Family: "codex", Role: "owner", Stm: "STM-2"}); err != nil {
		t.Fatal(err)
	}
	o3 := execution.Outcome{InvocationID: usageTestUUID3, Attempt: 1, FinishedAtNS: 405, Started: false, ExitCode: nil, Result: execution.ResultRunnerError}
	if err := execution.WriteOutcome(repo, o3); err != nil {
		t.Fatal(err)
	}
}

func seedPartialCumulativeAndAmbiguous(t *testing.T, repo string) {
	t.Helper()
	// Partial cumulative with non-zero reported cost.
	s4 := execution.Start{InvocationID: usageTestUUID4, Attempt: 1, StartedAtNS: 500, Family: "claude", Role: "verify", Stm: "STM-2", HandoffID: "V-1", Round: 1, Epoch: 1}
	if err := execution.WriteStart(repo, s4); err != nil {
		t.Fatal(err)
	}
	u4 := execution.Usage{
		Provider: execution.UsageProviderClaude, Coverage: execution.CoveragePartial, Attribution: execution.AttributionCumulative,
		InputTokens: i64(500), OutputTokens: i64(50), ReportedCostUSD: f64(0.0425), ObservedEvents: 1, RejectedEvents: 1,
	}
	if err := execution.WriteOutcomeWithUsage(repo, execution.Outcome{InvocationID: usageTestUUID4, Attempt: 1, FinishedAtNS: 510, Started: true, ExitCode: iPtr(0), Result: execution.ResultCompletedTransition}, u4); err != nil {
		t.Fatal(err)
	}
	// Ambiguous multi-event (no reported USD).
	s5 := execution.Start{InvocationID: usageTestUUID5, Attempt: 1, StartedAtNS: 600, Family: "gemini", Role: "implement", Stm: "STM-2", HandoffID: "H-2", Round: 1, Epoch: 1}
	if err := execution.WriteStart(repo, s5); err != nil {
		t.Fatal(err)
	}
	u5 := execution.Usage{
		Provider: execution.UsageProviderGemini, Coverage: execution.CoveragePartial, Attribution: execution.AttributionAmbiguous,
		InputTokens: i64(100), ObservedEvents: 2,
	}
	if err := execution.WriteOutcomeWithUsage(repo, execution.Outcome{InvocationID: usageTestUUID5, Attempt: 1, FinishedAtNS: 610, Started: true, ExitCode: iPtr(1), Result: execution.ResultProviderError}, u5); err != nil {
		t.Fatal(err)
	}
	// v2 unknown usage (observed_events=0).
	s6 := execution.Start{InvocationID: usageTestUUID6, Attempt: 1, StartedAtNS: 700, Family: "codex", Role: "tiebreak", Stm: "STM-2", HandoffID: "T-1", Round: 1, Epoch: 1}
	if err := execution.WriteStart(repo, s6); err != nil {
		t.Fatal(err)
	}
	u6 := execution.Usage{Provider: execution.UsageProviderCodex, Coverage: execution.CoverageUnknown, Attribution: execution.AttributionUnknown, ObservedEvents: 0}
	if err := execution.WriteOutcomeWithUsage(repo, execution.Outcome{InvocationID: usageTestUUID6, Attempt: 1, FinishedAtNS: 710, Started: true, ExitCode: iPtr(0), Result: execution.ResultCompletedTransition}, u6); err != nil {
		t.Fatal(err)
	}
}

func TestUsageHumanJSONParityFilteringAndNoGuesses(t *testing.T) {
	repo := setupGitRepo(t)
	mustRunOK(t, []string{"--repo", repo}, "init", "--branch", "main")
	seedRichUsageScenario(t, repo)

	t.Setenv("KVASIR_REPO", repo)
	code, human, diag := runCLI(t, "usage")
	if code != bus.ExitOK || diag != "" {
		t.Fatalf("human exit=%d diag=%q out=%s", code, diag, human)
	}
	code, rawJSON, diag := runCLI(t, "--json", "usage")
	if code != bus.ExitOK || diag != "" {
		t.Fatalf("json exit=%d diag=%q out=%s", code, diag, rawJSON)
	}
	assertNoForbiddenUsageText(t, human, rawJSON)
	assertRichTotalsAndScopes(t, human, decodeUsageJSON(t, rawJSON), rawJSON)
	assertStmFiltering(t, repo)
}

func assertNoForbiddenUsageText(t *testing.T, human, rawJSON string) {
	t.Helper()
	for _, banned := range []string{"MODEL_SECRET_GUESS_1", "requested_model", usageTestSecret, "999999"} {
		if strings.Contains(human, banned) || strings.Contains(rawJSON, banned) {
			t.Fatalf("output exposed forbidden value %q", banned)
		}
	}
}

func assertRichTotalsAndScopes(t *testing.T, human string, view usageView, rawJSON string) {
	t.Helper()
	want := usageTotals{
		Attempts: 7, OutcomesRecorded: 6, UnknownCompletion: 1,
		LaunchesStarted: 5, LaunchesNotStarted: 1, LaunchUnknown: 1,
		WithUsage: 3, WithoutUsage: 4,
	}
	if view.Totals != want {
		t.Fatalf("totals = %+v, want %+v", view.Totals, want)
	}
	if len(view.Groups) != 2 || view.Groups[0].Stm != "STM-1" || view.Groups[1].Stm != "STM-2" {
		t.Fatalf("unexpected groups: %+v", view.Groups)
	}
	for _, token := range []string{
		"no token/USD grand totals", "absent (v1 outcome", "unknown (completion unknown)",
		"scope=per_turn", "scope=cumulative_session", "scope=ambiguous",
		"input_tokens=0", "reported_cost_usd=0", "reported_cost_usd=0.0425",
		"exit=none", "exit=unknown", "session_lost=true",
	} {
		if !strings.Contains(human, token) {
			t.Errorf("human output missing %q:\n%s", token, human)
		}
	}
	// JSON must preserve explicit zero reported_cost_usd and omit it when nil.
	if !strings.Contains(rawJSON, `"reported_cost_usd":0`) || !strings.Contains(rawJSON, `"reported_cost_usd":0.0425`) {
		t.Fatalf("JSON missing explicit reported_cost_usd values: %s", rawJSON)
	}
	// Attempt 5 (gemini) has no reported_cost_usd field at all.
	if strings.Count(rawJSON, `"reported_cost_usd"`) != 2 {
		t.Fatalf("expected exactly 2 reported_cost_usd entries, got JSON: %s", rawJSON)
	}
}

func assertStmFiltering(t *testing.T, repo string) {
	t.Helper()
	code, raw, diag := runCLI(t, "--repo", repo, "--json", "usage", "--stm", "STM-1")
	if code != bus.ExitOK || diag != "" {
		t.Fatalf("filtered exit=%d diag=%q", code, diag)
	}
	view := decodeUsageJSON(t, raw)
	if view.FilterStm != "STM-1" || view.Totals.Attempts != 3 || len(view.Groups) != 1 {
		t.Fatalf("filtered view = %+v", view)
	}
	code, human, _ := runCLI(t, "--repo", repo, "usage", "--stm", "STM-9999")
	if code != bus.ExitOK || !strings.Contains(human, "0 attempts matching --stm STM-9999") {
		t.Fatalf("empty filtered exit=%d human=%q", code, human)
	}
}

func TestUsageCorruptRecordNoPartialTotals(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	mustRunOK(t, []string{"--repo", repo}, "init", "--branch", "main")
	if err := execution.WriteStart(repo, execution.Start{InvocationID: usageTestUUID1, Attempt: 1, StartedAtNS: 1, Family: "codex", Role: "owner", Stm: "STM-1"}); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(repo, ".kvasir", "executions", usageTestUUID2+"-a1.start.json")
	if err := os.WriteFile(badPath, []byte(`{"bad":"`+usageTestSecret+`"`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, diag := runCLI(t, "--repo", repo, "usage")
	if code != bus.ExitConflict || out != "" || strings.Contains(diag, usageTestSecret) {
		t.Fatalf("corrupt exit=%d out=%q diag=%q", code, out, diag)
	}
}

func TestUsageUnsafeStartMetadataRefused(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	mustRunOK(t, []string{"--repo", repo}, "init", "--branch", "main")
	s := execution.Start{
		InvocationID: usageTestUUID1, Attempt: 1, StartedAtNS: 1,
		Family: "claude\x1b[31m" + usageTestSecret, Role: "implement", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1,
	}
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatal(err)
	}
	code, out, diag := runCLI(t, "--repo", repo, "--json", "usage")
	if code != bus.ExitConflict || diag != "" || strings.Contains(out, usageTestSecret) || strings.Contains(out, "\x1b") {
		t.Fatalf("unsafe metadata exit=%d out=%q diag=%q", code, out, diag)
	}
	if !strings.Contains(out, `"INVALID_LEDGER"`) {
		t.Fatalf("expected INVALID_LEDGER error envelope, got %s", out)
	}
}
