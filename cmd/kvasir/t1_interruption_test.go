package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/session"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

const (
	t1StmID  = "STM-0301"
	t1ImplID = "H-0301"
	t1RevID  = "H-0302"
)

type t1ReadyMarker struct {
	PID      int    `json:"pid"`
	Commit   string `json:"commit"`
	Worktree string `json:"worktree"`
}

type t1DraftReport struct {
	Stm       string `json:"stm"`
	HandoffID string `json:"handoff_id"`
	Round     int    `json:"round"`
	Epoch     int    `json:"epoch"`
	Commit    string `json:"commit"`
}

type t1Fixture struct {
	bin     string
	stub    string
	repo    string
	baseSHA string
	draft   string
	ready   string
}

// TestT1InterruptionBeforeDelivery reproduces the T1-A01 interruption boundary with the real
// built kvasir CLI, a disposable git repo, and a scripted Go provider stub.
func TestT1InterruptionBeforeDelivery(t *testing.T) {
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")

	t.Run("watch_timeout_sigkill", func(t *testing.T) {
		fx := setupT1Fixture(t, bin, stub)
		env := t1StubEnv(fx, "interrupt-timeout")
		watchOut, watchErr := runCmdWithEnv(t, 30*time.Second, env, fx.bin,
			"--repo", fx.repo, "watch", "--once",
			"--wake-timeout", "5s", "--max-retries", "1", "--retry-backoff", "10ms")
		if watchErr != nil {
			t.Fatalf("watch --once exited with error: %v\n%s", watchErr, watchOut)
		}
		marker := requireT1ReadyMarker(t, fx, watchOut)
		assertT1ProcessCleanup(t, marker.PID)
		assertT1CommonInterruptionState(t, fx, marker)

		view := requireT1Blocker(t, fx, "wake_timeout", "WAKE_TIMEOUT")
		if !strings.Contains(view.Progress.Handoffs[0].InspectDiff, "git -C") {
			t.Errorf("expected diff inspection hint, got %+v", view.Progress.Handoffs[0])
		}
		assertT1WatchTimeoutGapsAndClear(t, fx, marker)
	})

	t.Run("clean_exit_without_delivery", func(t *testing.T) {
		fx := setupT1Fixture(t, bin, stub)
		env := append(t1StubEnv(fx, "interrupt-exit"),
			"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=gemini",
			"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1ImplID,
			"KVASIR_HANDOFF_KIND=implement", "KVASIR_ROUND=1",
		)
		out, err := runCmdWithEnv(t, 30*time.Second, env, fx.bin,
			"--repo", fx.repo, "wake-worker", "--provider", "gemini", "--bin", fx.stub)
		if err == nil || !strings.Contains(out, "INCOMPLETE_TURN") {
			t.Fatalf("expected INCOMPLETE_TURN exit on clean stop before delivery, err=%v\n%s", err, out)
		}
		marker := requireT1ReadyMarker(t, fx, out)
		assertT1ProcessCleanup(t, marker.PID)
		assertT1CommonInterruptionState(t, fx, marker)

		view := requireT1Blocker(t, fx, "incomplete_turn", "INCOMPLETE_TURN")
		if view.Progress.Handoffs[0].Diagnostic == "" {
			t.Fatalf("expected diagnostic path on clean exit, got %+v", view.Progress.Handoffs[0])
		}
		assertT1CleanExitSessionAndDiag(t, fx)
	})
}

// TestT1SuccessfulControlWithIndependentReview verifies that explicit evidence,
// independent cross-family review, settle, and safe landing succeed with the same CLI and stub.
func TestT1SuccessfulControlWithIndependentReview(t *testing.T) {
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	fx := setupT1Fixture(t, bin, stub)

	implEnv := append(t1StubEnv(fx, "implement-deliver"),
		"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=gemini",
		"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1ImplID,
		"KVASIR_HANDOFF_KIND=implement", "KVASIR_ROUND=1",
	)
	if out, err := runCmdWithEnv(t, 30*time.Second, implEnv, fx.bin,
		"--repo", fx.repo, "wake-worker", "--provider", "gemini", "--bin", fx.stub); err != nil {
		t.Fatalf("implement wake-worker failed: %v\n%s", err, out)
	}
	implDraft := readT1Draft(t, fx.draft)

	base := []string{"--repo", fx.repo, "--json"}
	mustRunOK(t, base, "delegate", "--stm", t1StmID, "--id", t1RevID, "--dedupe", "t1-review",
		"--kind", "verify", "--cap", "core", "--parent", t1ImplID, "--exclude", "gemini",
		"--write", "foo_test.go", "--actor", "claude")
	writeT1Brief(t, fx.bin, fx.repo, t1RevID, "verify", "review t1")

	revDraftPath := filepath.Join(t.TempDir(), "draft-review.json")
	revEnv := []string{
		"KVASIR_T1_STUB_MODE=verify-approve",
		"KVASIR_T1_BIN=" + fx.bin,
		"KVASIR_T1_DRAFT_FILE=" + revDraftPath,
		"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=claude",
		"KVASIR_STM=" + t1StmID, "KVASIR_HANDOFF_ID=" + t1RevID,
		"KVASIR_HANDOFF_KIND=verify", "KVASIR_ROUND=1",
	}
	if out, err := runCmdWithEnv(t, 30*time.Second, revEnv, fx.bin,
		"--repo", fx.repo, "wake-worker", "--provider", "claude", "--bin", fx.stub); err != nil {
		t.Fatalf("review wake-worker failed: %v\n%s", err, out)
	}
	revDraft := readT1Draft(t, revDraftPath)

	settleOut := mustRunOK(t, base, "settle", "--id", t1ImplID, "--actor", "claude")
	if !strings.Contains(settleOut, `"status":"settled"`) {
		t.Fatalf("expected settled handoff, got %s", settleOut)
	}
	runGitOut(t, fx.repo, "checkout", "--detach", "HEAD")
	mustRunOK(t, base, "land", "--stm", t1StmID, "--actor", "claude")
	assertJSONOK(t, mustRunOK(t, base, "doctor"))

	assertT1ControlRefsAndStatus(t, fx, implDraft.Commit, revDraft.Commit)
}

func assertT1ControlRefsAndStatus(t *testing.T, fx t1Fixture, implSHA, revSHA string) {
	t.Helper()
	assertT1ControlRefs(t, fx, implSHA, revSHA)
	assertT1ControlStatus(t, fx)
}

func assertT1ControlRefs(t *testing.T, fx t1Fixture, implSHA, revSHA string) {
	t.Helper()
	mainSHA := strings.TrimSpace(runGitOut(t, fx.repo, "rev-parse", "refs/heads/main"))
	if mainSHA == fx.baseSHA {
		t.Fatalf("expected main to advance from %s after land", fx.baseSHA)
	}
	integSHA := strings.TrimSpace(runGitOut(t, fx.repo, "rev-parse", "refs/heads/kvasir/"+t1StmID+"/integration"))
	if mainSHA != integSHA {
		t.Fatalf("expected main (%s) == integration (%s)", mainSHA, integSHA)
	}
	if got := runGitOut(t, fx.repo, "show", "refs/heads/main:foo.go"); !strings.Contains(got, "t1 completed implementation") {
		t.Fatalf("expected landed foo.go content on main, got %q", got)
	}
	for _, sha := range []string{implSHA, revSHA} {
		if err := exec.Command("git", "-C", fx.repo, "merge-base", "--is-ancestor", sha, "refs/heads/main").Run(); err != nil {
			t.Fatalf("commit %s is not an ancestor of main %s: %v", sha, mainSHA, err)
		}
	}
}

func assertT1ControlStatus(t *testing.T, fx t1Fixture) {
	t.Helper()
	view := mustStatusViewJSON(t, fx.repo)
	if len(view.Progress.Blockers) != 0 {
		t.Fatalf("expected no blockers after landing, got %+v", view.Progress.Blockers)
	}
	if view.Progress.Stimuli[0].Status != model.StimulusSettled {
		t.Fatalf("expected stimulus settled after landing, got %+v", view.Progress.Stimuli[0])
	}
	for _, hp := range view.Progress.Handoffs {
		if hp.Status != model.HandoffSettled || !hp.ReportPublished {
			t.Errorf("expected settled handoff with published report, got %+v", hp)
		}
	}
}

func setupT1Fixture(t *testing.T, bin, stub string) t1Fixture {
	t.Helper()
	repo := initFixtureGitRepo(t)
	runLF003CLI(t, bin, repo, "init", "--branch", "main", "--write-config")
	writeT1Config(t, repo, bin, stub)
	baseSHA := strings.TrimSpace(runGitOut(t, repo, "rev-parse", "refs/heads/main"))

	runLF003CLI(t, bin, repo, "open", "--stm", t1StmID, "--actor", "claude")
	writeT1SourceAndBrief(t, bin, repo)
	runLF003CLI(t, bin, repo, "delegate", "--stm", t1StmID, "--id", t1ImplID, "--dedupe", "t1-impl",
		"--kind", "implement", "--cap", "core", "--write", "foo.go", "--actor", "claude")
	return t1Fixture{
		bin:     bin,
		stub:    stub,
		repo:    repo,
		baseSHA: baseSHA,
		draft:   filepath.Join(t.TempDir(), "draft-impl.json"),
		ready:   filepath.Join(t.TempDir(), "ready.json"),
	}
}

func writeT1Config(t *testing.T, repo, kvasirBin, stubBin string) {
	t.Helper()
	cfg := worktree.DefaultStarterConfigTOML("main")
	// Force review on tiny slices and avoid POSIX-only `true` on native Windows.
	cfg = strings.Replace(cfg, `integration_cmd = ["go", "test", "./..."]`, `integration_cmd = ["git", "rev-parse", "--verify", "HEAD"]`, 1)
	cfg = strings.Replace(cfg, `verify_min_evidence = { fidelity = "read", permanence = "none" }`, `verify_min_evidence = { fidelity = "reproduced", permanence = "automated" }`, 1)
	cfg = strings.Replace(cfg, "threshold = 40", "threshold = 0", 1)
	cfg = strings.Replace(cfg, "wake_grace_s = 15", "wake_grace_s = 1", 1)
	claudeWake := fmt.Sprintf(`wake_cmd = [%q, "--repo", %q, "wake-worker", "--provider", "claude", "--bin", %q]`, kvasirBin, repo, stubBin)
	geminiWake := fmt.Sprintf(`wake_cmd = [%q, "--repo", %q, "wake-worker", "--provider", "gemini", "--bin", %q]`, kvasirBin, repo, stubBin)
	cfg = strings.Replace(cfg, `wake_cmd = ["claude-wake"]`, claudeWake, 1)
	cfg = strings.Replace(cfg, `wake_cmd = ["gemini-wake"]`, geminiWake, 1)
	if err := os.WriteFile(filepath.Join(repo, "kvasir.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, repo, "kvasir.toml", "configure t1 fixture")
}

func writeT1SourceAndBrief(t *testing.T, bin, repo string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "source.json")
	data := fmt.Sprintf(`{"stm":%q,"provenance":"local://t1-fixture","owner_objective":"t1 interruption","acceptance_cases":["case1"]}`, t1StmID)
	if err := os.WriteFile(src, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	runLF003CLI(t, bin, repo, "context", "publish-source", "--file", src)
	writeT1Brief(t, bin, repo, t1ImplID, "implement", "implement t1")
}

func writeT1Brief(t *testing.T, bin, repo, hid, kind, assignment string) {
	t.Helper()
	br := filepath.Join(t.TempDir(), hid+"-brief.json")
	data := fmt.Sprintf(`{"stm":%q,"handoff_id":%q,"round":1,"objective_revision":1,"kind":%q,"assignment":%q}`,
		t1StmID, hid, kind, assignment)
	if err := os.WriteFile(br, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	runLF003CLI(t, bin, repo, "context", "publish-brief", "--file", br)
}

func t1StubEnv(fx t1Fixture, mode string) []string {
	return []string{
		"KVASIR_T1_STUB_MODE=" + mode,
		"KVASIR_T1_BIN=" + fx.bin,
		"KVASIR_T1_DRAFT_FILE=" + fx.draft,
		"KVASIR_T1_READY_FILE=" + fx.ready,
	}
}

func requireT1ReadyMarker(t *testing.T, fx t1Fixture, out string) t1ReadyMarker {
	t.Helper()
	data, err := os.ReadFile(fx.ready)
	if err != nil {
		t.Fatalf("stub did not reach interruption point (missing %s): %v\noutput:\n%s", fx.ready, err, out)
	}
	var m t1ReadyMarker
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("invalid ready marker %q: %v", data, err)
	}
	if m.PID <= 0 || m.Commit == "" || m.Worktree == "" {
		t.Fatalf("incomplete ready marker: %+v", m)
	}
	return m
}

func assertT1ProcessCleanup(t *testing.T, pid int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Logf("windows: descendant termination after watch cancel is not guaranteed (GR-56); skipping Unix kill assertion for pid=%d", pid)
		return
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !isPIDAlive(pid) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("interrupted stub pid=%d remained alive after exit", pid)
}

func assertT1CommonInterruptionState(t *testing.T, fx t1Fixture, marker t1ReadyMarker) {
	t.Helper()
	assertT1GitAndDraftSurvive(t, fx, marker)
	assertT1ClaimAndReadOnly(t, fx)
}

func assertT1GitAndDraftSurvive(t *testing.T, fx t1Fixture, marker t1ReadyMarker) {
	t.Helper()
	assertT1WorktreeCommit(t, fx, marker)
	assertT1DraftAndNoPublishedReport(t, fx, marker)
	assertT1TargetUnchanged(t, fx)
}

func assertT1WorktreeCommit(t *testing.T, fx t1Fixture, marker t1ReadyMarker) {
	t.Helper()
	wt := filepath.Join(fx.repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+t1ImplID+"__e1")
	if wtHead := strings.TrimSpace(runGitOut(t, wt, "rev-parse", "HEAD")); wtHead != marker.Commit {
		t.Fatalf("worktree HEAD=%s, want stub commit %s", wtHead, marker.Commit)
	}
	if dirty := strings.TrimSpace(runGitOut(t, wt, "status", "--porcelain")); dirty != "" {
		t.Fatalf("expected clean worktree after commit, got:\n%s", dirty)
	}
	branchRef := "refs/heads/kvasir/" + t1StmID + "/" + t1ImplID + "/e1"
	if brHead := strings.TrimSpace(runGitOut(t, fx.repo, "rev-parse", branchRef)); brHead != marker.Commit {
		t.Fatalf("branch %s=%s, want %s", branchRef, brHead, marker.Commit)
	}
}

func assertT1DraftAndNoPublishedReport(t *testing.T, fx t1Fixture, marker t1ReadyMarker) {
	t.Helper()
	draft := readT1Draft(t, fx.draft)
	want := t1DraftReport{Stm: t1StmID, HandoffID: t1ImplID, Round: 1, Epoch: 1, Commit: marker.Commit}
	if draft != want {
		t.Fatalf("unexpected draft report: %+v (want %+v)", draft, want)
	}
	reportsDir := filepath.Join(fx.repo, ".kvasir", "context", t1StmID, "reports")
	entries, err := os.ReadDir(reportsDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read reports dir %s: %v", reportsDir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("report must not be published before delivery, found %v", entries)
	}
}

func assertT1TargetUnchanged(t *testing.T, fx t1Fixture) {
	t.Helper()
	if mainSHA := strings.TrimSpace(runGitOut(t, fx.repo, "rev-parse", "refs/heads/main")); mainSHA != fx.baseSHA {
		t.Fatalf("target branch main moved from %s to %s", fx.baseSHA, mainSHA)
	}
	if mainFoo := runGitOut(t, fx.repo, "show", "refs/heads/main:foo.go"); mainFoo != "package p\n" {
		t.Fatalf("expected target foo.go unchanged, got %q", mainFoo)
	}
	integRef := "refs/heads/kvasir/" + t1StmID + "/integration"
	if integSHA := strings.TrimSpace(runGitOut(t, fx.repo, "rev-parse", integRef)); integSHA != fx.baseSHA {
		t.Fatalf("integration branch %s moved from %s to %s without delivery/settle", integRef, fx.baseSHA, integSHA)
	}
}

func assertT1ClaimAndReadOnly(t *testing.T, fx t1Fixture) {
	t.Helper()
	snap := readRawBusSnapshot(t, fx.repo)
	if len(snap.Handoffs) != 1 {
		t.Fatalf("expected 1 handoff, got %d", len(snap.Handoffs))
	}
	h := snap.Handoffs[0]
	if h.Status != model.HandoffClaimed || h.ClaimedBy == nil || *h.ClaimedBy != "gemini" || h.Round != 1 || h.ClaimEpoch != 1 || h.DeliveredCommit != nil {
		t.Fatalf("unexpected handoff state after interruption: %+v", h)
	}
	if h.LeaseExpiresAtNs == nil || *h.LeaseExpiresAtNs <= time.Now().UnixNano() {
		t.Fatalf("expected unexpired lease on interrupted claim, got %v", h.LeaseExpiresAtNs)
	}
	assertT1InspectionIsReadOnly(t, fx.repo)
}

func assertT1InspectionIsReadOnly(t *testing.T, repo string) {
	t.Helper()
	before := captureT1State(t, repo)
	for _, args := range [][]string{{"status"}, {"--json", "status"}, {"session", "list"}, {"--json", "session", "list"}} {
		mustRunOK(t, append([]string{"--repo", repo}, args...))
	}
	after := captureT1State(t, repo)
	if !maps.Equal(before, after) {
		t.Fatalf("read-only inspection mutated repository state")
	}
}

func captureT1State(t *testing.T, repo string) map[string]string {
	t.Helper()
	state := captureBusAndSessionFiles(t, repo)
	kvasirDir := filepath.Join(repo, ".kvasir")
	entries, err := os.ReadDir(kvasirDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "launch-") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(kvasirDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		state[e.Name()] = string(data)
	}
	state["git:show-ref"] = runGitOut(t, repo, "show-ref")
	return state
}

func requireT1Blocker(t *testing.T, fx t1Fixture, wantKind, wantCode string) statusView {
	t.Helper()
	view := mustStatusViewJSON(t, fx.repo)
	if len(view.Progress.Blockers) != 1 {
		t.Fatalf("expected 1 blocker (%s/%s), got %+v", wantKind, wantCode, view.Progress.Blockers)
	}
	bl := view.Progress.Blockers[0]
	if bl.Kind != wantKind || bl.Code != wantCode {
		t.Fatalf("blocker=%+v, want kind=%s code=%s", bl, wantKind, wantCode)
	}
	assertT1ClaimedProgress(t, view.Progress.Handoffs[0])
	return view
}

func assertT1ClaimedProgress(t *testing.T, hp handoffProgress) {
	t.Helper()
	if hp.Status != model.HandoffClaimed || hp.Round != 1 || hp.Epoch != 1 || hp.Holder != "gemini" {
		t.Fatalf("unexpected handoff progress identity: %+v", hp)
	}
	if hp.ReportPublished || !hp.WorktreeExists || hp.DeliveredCommit != "" {
		t.Fatalf("unexpected handoff progress artifacts: %+v", hp)
	}
}

func assertT1WatchTimeoutGapsAndClear(t *testing.T, fx t1Fixture, marker t1ReadyMarker) {
	t.Helper()
	e := assertT1TimeoutDiagnosticAndSession(t, fx)
	assertT1SessionClearPreservesWork(t, fx, marker, e.LogicalName)
}

func assertT1TimeoutDiagnosticAndSession(t *testing.T, fx t1Fixture) session.Entry {
	t.Helper()
	if diags := listDiagFiles(t, fx.repo); len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics after SIGKILL wake timeout on current baseline, got %v", diags)
	}
	entries := listSessionEntries(t, fx.repo)
	if len(entries) != 1 {
		t.Fatalf("expected 1 session entry retained after SIGKILL wake timeout, got %+v", entries)
	}
	e := entries[0]
	if e.ActivePID <= 0 || e.ChildPID <= 0 || e.ProviderSessionID != "" {
		t.Fatalf("expected stale active/child PIDs and empty provider_id after SIGKILL, got %+v", e)
	}
	assertT1RecordedPIDsDead(t, e)
	return e
}

func assertT1RecordedPIDsDead(t *testing.T, e session.Entry) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	if isPIDAlive(e.ActivePID) || isPIDAlive(e.ChildPID) {
		t.Fatalf("expected recorded PIDs to be dead after SIGKILL (active=%d child=%d)", e.ActivePID, e.ChildPID)
	}
}

func assertT1SessionClearPreservesWork(t *testing.T, fx t1Fixture, marker t1ReadyMarker, logicalName string) {
	t.Helper()
	// Safe operator cleanup available today without impersonating the worker.
	mustRunOK(t, []string{"--repo", fx.repo, "--json"}, "session", "clear", "--name", logicalName)
	assertT1ClearedEntry(t, listSessionEntries(t, fx.repo), logicalName)
	// Worktree commit, draft, and claimed handoff remain intact after clearing the dead session.
	wt := filepath.Join(fx.repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+t1ImplID+"__e1")
	if wtHead := strings.TrimSpace(runGitOut(t, wt, "rev-parse", "HEAD")); wtHead != marker.Commit {
		t.Fatalf("session clear disturbed worktree HEAD=%s, want %s", wtHead, marker.Commit)
	}
	if view := requireT1Blocker(t, fx, "wake_timeout", "WAKE_TIMEOUT"); view.Progress.Handoffs[0].Epoch != 1 {
		t.Fatalf("expected claim epoch 1 preserved after session clear, got %+v", view.Progress.Handoffs[0])
	}
}

func assertT1ClearedEntry(t *testing.T, after []session.Entry, logicalName string) {
	t.Helper()
	if len(after) != 1 {
		t.Fatalf("expected 1 session entry retained after session clear, got %+v", after)
	}
	e := after[0]
	if e.ActivePID != 0 || e.ChildPID != 0 || e.InvocationID != "" || e.ActiveStartedNs != 0 {
		t.Fatalf("expected active invocation cleared after session clear, got %+v", e)
	}
	if e.LogicalName != logicalName || e.Epoch != 1 || e.ProviderSessionID != "" {
		t.Fatalf("unexpected session metadata after clear: %+v", e)
	}
}

func assertT1CleanExitSessionAndDiag(t *testing.T, fx t1Fixture) {
	t.Helper()
	diags := listDiagFiles(t, fx.repo)
	if len(diags) != 1 {
		t.Fatalf("expected 1 diagnostic after clean exit before delivery, got %v", diags)
	}
	entries := listSessionEntries(t, fx.repo)
	if len(entries) != 1 {
		t.Fatalf("expected 1 session entry, got %+v", entries)
	}
	if entries[0].ActivePID != 0 || entries[0].ChildPID != 0 || entries[0].ProviderSessionID != "t1-exit-conv" {
		t.Fatalf("expected released PIDs and recorded provider_id on clean exit, got %+v", entries[0])
	}
}

func listDiagFiles(t *testing.T, repo string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(repo, ".kvasir", "sessions", "diagnostics"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func listSessionEntries(t *testing.T, repo string) []session.Entry {
	t.Helper()
	out := mustRunOK(t, []string{"--repo", repo, "--json"}, "session", "list")
	var env struct {
		Data []session.Entry `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("unmarshal session list: %v\n%s", err, out)
	}
	return env.Data
}

func readT1Draft(t *testing.T, path string) t1DraftReport {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read draft %s: %v", path, err)
	}
	var d t1DraftReport
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatalf("unmarshal draft %q: %v", data, err)
	}
	return d
}

func buildGoBinary(t *testing.T, name, pkg string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	out := filepath.Join(t.TempDir(), name)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, pkg)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, b)
	}
	return out
}

func runCmdWithEnv(t *testing.T, timeout time.Duration, extraEnv []string, bin string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
