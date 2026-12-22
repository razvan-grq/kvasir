package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/platform"
	"github.com/razvan-grq/kvasir/internal/session"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

const (
	t1StmID     = "STM-0301"
	t1ImplID    = "H-0301"
	t1RevID     = "H-0302"
	t1DraftName = ".t1-draft-report.json"
)

type t1ReadyMarker struct {
	PID      int    `json:"pid"`
	Commit   string `json:"commit"`
	Worktree string `json:"worktree"`
	Draft    string `json:"draft"`
}

type t1DraftReport struct {
	Stm       string   `json:"stm"`
	HandoffID string   `json:"handoff_id"`
	Round     int      `json:"round"`
	Epoch     int      `json:"epoch"`
	Commit    string   `json:"commit"`
	TestsRun  []string `json:"tests_run"`
	Results   string   `json:"results"`
}

type t1Fixture struct {
	bin       string
	stub      string
	repo      string
	baseSHA   string
	baseEnv   []string
	ready     string
	abortFile string
}

// TestT1InterruptionBeforeDelivery reproduces the T1-A01 interruption boundary with the real
// built kvasir CLI, an isolated disposable git repo, and a scripted Go provider stub.
func TestT1InterruptionBeforeDelivery(t *testing.T) {
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")

	t.Run("watch_timeout_sigkill", func(t *testing.T) {
		fx := setupT1Fixture(t, bin, stub)
		marker := runT1WatchUntilTimeout(t, fx)
		assertT1UnixPIDDead(t, marker.PID)
		before := assertT1CommonInterruptionState(t, fx, marker)

		view := requireT1Blocker(t, fx, "wake_timeout", "WAKE_TIMEOUT")
		if !strings.Contains(view.Progress.Handoffs[0].InspectDiff, "git -C") {
			t.Errorf("expected diff inspection hint, got %+v", view.Progress.Handoffs[0])
		}
		assertT1WatchTimeoutGapsAndClear(t, fx, marker, before[t1DraftKey])
	})

	t.Run("clean_exit_without_delivery", func(t *testing.T) {
		sentinelPath, sentinelBytes := armT1CallerEnvSentinels(t)
		fx := setupT1Fixture(t, bin, stub)
		env := append(t1StubEnv(fx, "interrupt-exit"),
			"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=gemini",
			"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1ImplID,
			"KVASIR_HANDOFF_KIND=implement", "KVASIR_ROUND=1",
		)
		out, err := runCmdWithIsolatedEnv(t, 30*time.Second, env, fx.bin,
			"--repo", fx.repo, "wake-worker", "--provider", "gemini", "--bin", fx.stub)
		if err == nil || !strings.Contains(out, "INCOMPLETE_TURN") {
			t.Fatalf("expected INCOMPLETE_TURN exit on clean stop before delivery, err=%v\n%s", err, out)
		}
		assertT1SentinelIntact(t, sentinelPath, sentinelBytes)

		marker := requireT1ReadyMarker(t, fx, out)
		assertT1UnixPIDDead(t, marker.PID)
		assertT1CommonInterruptionState(t, fx, marker)

		view := requireT1Blocker(t, fx, "incomplete_turn", "INCOMPLETE_TURN")
		if view.Progress.Handoffs[0].Diagnostic == "" {
			t.Fatalf("expected diagnostic path on clean exit, got %+v", view.Progress.Handoffs[0])
		}
		assertT1CleanExitSessionAndDiag(t, fx)
	})
}

// TestT1SuccessfulControlWithIndependentReview verifies that explicit evidence,
// independent cross-family review with a real passing test, settle, and safe landing
// succeed end to end using the built kvasir binary and isolated environment.
func TestT1SuccessfulControlWithIndependentReview(t *testing.T) {
	t.Parallel()
	fx, implDraft, revDraft := runT1Review(t, "implement-deliver")
	if len(revDraft.TestsRun) == 0 || revDraft.TestsRun[0] != "go test -count=1 ./..." || !strings.Contains(revDraft.Results, "ok") {
		t.Fatalf("expected recorded passing go test in review report, got %+v", revDraft)
	}

	settleOut := t1MustRunOK(t, fx, "--json", "settle", "--id", t1ImplID, "--actor", "claude")
	if !strings.Contains(settleOut, `"status":"settled"`) {
		t.Fatalf("expected settled handoff, got %s", settleOut)
	}
	matchReport := []string{"context", "match-report", "--stm", t1StmID, "--id", t1RevID, "--round", "1", "--epoch", "1", "--commit", string(revDraft.Commit)}
	t1MustRunOK(t, fx, matchReport...)
	t1Git(t, fx, fx.repo, "checkout", "--detach", "HEAD")
	t1MustRunOK(t, fx, "--json", "land", "--stm", t1StmID, "--actor", "claude")
	assertJSONOK(t, t1MustRunOK(t, fx, "--json", "doctor"))

	assertT1ControlRefsAndState(t, fx, implDraft.Commit, revDraft.Commit)

	report := fmt.Sprintf("%s-r1-e1-%s.json", t1RevID, revDraft.Commit)
	if err := os.Remove(filepath.Join(fx.repo, ".kvasir", "context", t1StmID, "reports", report)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), fx.bin, append([]string{"--repo", fx.repo}, matchReport...)...)
	cmd.Env = fx.baseEnv
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "no matching report") {
		t.Fatalf("match-report without its report: err=%v\n%s", err, out)
	}
}

func TestT1ReviewRejectsBrokenImplementation(t *testing.T) {
	t.Parallel()
	fx, _, draft := runT1Review(t, "implement-broken")
	if !strings.Contains(draft.Results, "--- FAIL: TestT1Control") {
		t.Fatalf("expected the review assertion to fail, got %q", draft.Results)
	}
	assertT1TargetUnchanged(t, fx)
	for _, h := range inspectT1BusReadOnly(t, fx.repo).Handoffs {
		if h.ID != t1RevID {
			continue
		}
		if h.Status != model.HandoffSettled || h.Verdict == nil || *h.Verdict != model.VerdictReject {
			t.Fatalf("expected a settled rejection, got %+v", h)
		}
		if len(h.Findings) != 1 || h.Findings[0].ID != "T1_CONTROL_TEST_FAILED" {
			t.Fatalf("missing review failure finding: %+v", h.Findings)
		}
		assertT1DeliveredEvidence(t, "rejected review", h, draft.Commit)
		assertJSONOK(t, t1MustRunOK(t, fx, "--json", "doctor"))
		return
	}
	t.Fatal("missing verification handoff")
}

func runT1Review(t *testing.T, implementation string) (t1Fixture, t1DraftReport, t1DraftReport) {
	t.Helper()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	fx := setupT1Fixture(t, bin, stub)

	implDraftPath := filepath.Join(t.TempDir(), "draft-impl.json")
	implEnv := append(t1ControlStubEnv(fx, implementation, implDraftPath),
		"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=gemini",
		"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1ImplID,
		"KVASIR_HANDOFF_KIND=implement", "KVASIR_ROUND=1",
	)
	if out, err := runCmdWithIsolatedEnv(t, 60*time.Second, implEnv, fx.bin,
		"--repo", fx.repo, "wake-worker", "--provider", "gemini", "--bin", fx.stub); err != nil {
		t.Fatalf("implement wake-worker failed: %v\n%s", err, out)
	}
	implDraft := readT1Draft(t, implDraftPath)

	// Delegate independent verification to codex (excluding both owner claude and implementer gemini).
	t1MustRunOK(t, fx, "--json", "delegate", "--stm", t1StmID, "--id", t1RevID, "--dedupe", "t1-review",
		"--kind", "verify", "--cap", "core", "--parent", t1ImplID, "--exclude", "gemini,claude",
		"--write", "foo_test.go", "--actor", "claude")
	writeT1Brief(t, fx, t1RevID, "verify", "review t1")

	revDraftPath := filepath.Join(t.TempDir(), "draft-review.json")
	revEnv := append(t1ControlStubEnv(fx, "verify", revDraftPath),
		"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=codex",
		"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1RevID,
		"KVASIR_HANDOFF_KIND=verify", "KVASIR_ROUND=1",
	)
	if out, err := runCmdWithIsolatedEnv(t, 60*time.Second, revEnv, fx.bin,
		"--repo", fx.repo, "wake-worker", "--provider", "codex", "--bin", fx.stub); err != nil {
		t.Fatalf("review wake-worker failed: %v\n%s", err, out)
	}
	revDraft := readT1Draft(t, revDraftPath)
	return fx, implDraft, revDraft
}

func runT1WatchUntilTimeout(t *testing.T, fx t1Fixture) t1ReadyMarker {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, fx.bin,
		"--repo", fx.repo, "watch", "--once",
		"--wake-timeout", "5s", "--max-retries", "1", "--retry-backoff", "10ms")
	cmd.Env = t1StubEnv(fx, "interrupt-timeout")
	cmd.WaitDelay = 2 * time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start watch --once: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- cmd.Wait()
	}()
	// Join the output copier even if decoding the marker fails.
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Logf("watch stopped during test cleanup: %v", err)
		}
	}()

	// Synchronize on the interruption point while watch is live to distinguish
	// failure to reach commit+draft from failure to interrupt.
	marker := waitForT1ReadyWhileWatchRuns(t, fx, done, &out)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watch --once exited with error after reaching draft: %v\n%s", err, out.String())
		}
		return marker
	case <-time.After(15 * time.Second):
		cancel()
		waitErr := <-done
		t.Fatalf("watch --once failed to interrupt stub after draft readiness (cancel err=%v)\n%s", waitErr, out.String())
		return t1ReadyMarker{}
	}
}

func waitForT1ReadyWhileWatchRuns(t *testing.T, fx t1Fixture, done <-chan error, out *bytes.Buffer) t1ReadyMarker {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(15 * time.Second)
	for {
		if data, err := os.ReadFile(fx.ready); err == nil {
			return decodeT1ReadyMarker(t, data)
		}
		select {
		case err := <-done:
			t.Fatalf("watch exited before stub reached commit+draft interruption point (err=%v)\n%s", err, out.String())
		case <-deadline:
			t.Fatal("timed out waiting for stub to reach commit+draft interruption point")
		case <-ticker.C:
		}
	}
}

func armT1CallerEnvSentinels(t *testing.T) (string, []byte) {
	t.Helper()
	sentinelPath := filepath.Join(t.TempDir(), "caller-wake-result.json")
	sentinelBytes := []byte("{\"rule\":\"SENTINEL\",\"exit\":99}\n")
	if err := os.WriteFile(sentinelPath, sentinelBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KVASIR_WAKE_RESULT_FILE", sentinelPath)
	t.Setenv("KVASIR_REPO", filepath.Join(t.TempDir(), "caller-repo"))
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "caller.git"))
	t.Setenv("GIT_WORK_TREE", t.TempDir())
	return sentinelPath, sentinelBytes
}

func assertT1SentinelIntact(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read caller sentinel %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("fixture overwrote caller-owned KVASIR_WAKE_RESULT_FILE: got %q, want %q", got, want)
	}
}

func assertT1ControlRefsAndState(t *testing.T, fx t1Fixture, implSHA, revSHA string) {
	t.Helper()
	assertT1ControlRefs(t, fx, implSHA, revSHA)
	assertT1ControlBusAndStatus(t, fx, implSHA, revSHA)
}

func assertT1ControlRefs(t *testing.T, fx t1Fixture, implSHA, revSHA string) {
	t.Helper()
	mainSHA := strings.TrimSpace(t1Git(t, fx, fx.repo, "rev-parse", "refs/heads/main"))
	if mainSHA == fx.baseSHA {
		t.Fatalf("expected main to advance from %s after land", fx.baseSHA)
	}
	integSHA := strings.TrimSpace(t1Git(t, fx, fx.repo, "rev-parse", "refs/heads/kvasir/"+t1StmID+"/integration"))
	if mainSHA != integSHA {
		t.Fatalf("expected main (%s) == integration (%s)", mainSHA, integSHA)
	}
	if got := t1Git(t, fx, fx.repo, "show", "refs/heads/main:foo.go"); !strings.Contains(got, "return true") {
		t.Fatalf("expected landed foo.go content on main, got %q", got)
	}
	if got := t1Git(t, fx, fx.repo, "show", "refs/heads/main:foo_test.go"); !strings.Contains(got, "TestT1Control") {
		t.Fatalf("expected landed foo_test.go content on main, got %q", got)
	}
	for _, sha := range []string{implSHA, revSHA} {
		t1Git(t, fx, fx.repo, "merge-base", "--is-ancestor", sha, "refs/heads/main")
	}
}

func assertT1ControlBusAndStatus(t *testing.T, fx t1Fixture, implSHA, revSHA string) {
	t.Helper()
	snap := inspectT1BusReadOnly(t, fx.repo)
	if len(snap.Handoffs) != 2 {
		t.Fatalf("expected exactly 2 handoffs, got %d (%+v)", len(snap.Handoffs), snap.Handoffs)
	}
	byID := make(map[model.HandoffID]model.Handoff, 2)
	for _, h := range snap.Handoffs {
		byID[h.ID] = h
	}
	assertT1SettledImpl(t, byID[t1ImplID], implSHA)
	assertT1SettledReview(t, byID[t1RevID], revSHA, byID[t1ImplID].ClaimedBy)
	assertT1ControlStatusView(t, fx)
}

func assertT1SettledImpl(t *testing.T, h model.Handoff, wantSHA string) {
	t.Helper()
	if h.ID != t1ImplID || h.Kind != model.KindImplement || h.Status != model.HandoffSettled {
		t.Fatalf("unexpected implement handoff: %+v", h)
	}
	if h.ClaimedBy == nil || *h.ClaimedBy != "gemini" || !h.RequiresVerify {
		t.Fatalf("expected gemini implementer with RequiresVerify=true, got %+v", h)
	}
	assertT1DeliveredEvidence(t, "implement", h, wantSHA)
}

func assertT1SettledReview(t *testing.T, h model.Handoff, wantSHA string, implHolder *model.FamilyID) {
	t.Helper()
	if h.ID != t1RevID || h.Kind != model.KindVerify || h.Status != model.HandoffSettled {
		t.Fatalf("unexpected verify handoff: %+v", h)
	}
	if h.ClaimedBy == nil || *h.ClaimedBy != "codex" || (implHolder != nil && *h.ClaimedBy == *implHolder) {
		t.Fatalf("expected distinct codex verifier, got %+v", h)
	}
	if h.Verdict == nil || *h.Verdict != model.VerdictApprove {
		t.Fatalf("expected approve verdict, got %+v", h)
	}
	assertT1DeliveredEvidence(t, "verify", h, wantSHA)
}

func assertT1DeliveredEvidence(t *testing.T, label string, h model.Handoff, wantSHA string) {
	t.Helper()
	wantEv := model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}
	if h.DeliveredCommit == nil || string(*h.DeliveredCommit) != wantSHA || h.Evidence != wantEv {
		t.Fatalf("unexpected %s commit/evidence: %+v", label, h)
	}
}

func assertT1ControlStatusView(t *testing.T, fx t1Fixture) {
	t.Helper()
	view := t1StatusViewJSON(t, fx)
	if len(view.Progress.Blockers) != 0 {
		t.Fatalf("expected no blockers after landing, got %+v", view.Progress.Blockers)
	}
	if len(view.Progress.Stimuli) != 1 || view.Progress.Stimuli[0].Status != model.StimulusSettled {
		t.Fatalf("expected 1 settled stimulus after landing, got %+v", view.Progress.Stimuli)
	}
	if len(view.Progress.Handoffs) != 2 {
		t.Fatalf("expected 2 handoffs in status view, got %+v", view.Progress.Handoffs)
	}
	for _, hp := range view.Progress.Handoffs {
		if hp.Status != model.HandoffSettled || !hp.ReportPublished {
			t.Errorf("expected settled handoff with published report, got %+v", hp)
		}
	}
}

func setupT1Fixture(t *testing.T, bin, stub string) t1Fixture {
	t.Helper()
	home := t.TempDir()
	baseEnv := t1IsolatedEnv(t, home)
	repo := filepath.Join(t.TempDir(), "repo")
	abortFile := filepath.Join(t.TempDir(), "keep-blocking")
	if err := os.WriteFile(abortFile, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(abortFile) })

	fx := t1Fixture{
		bin:       bin,
		stub:      stub,
		repo:      repo,
		baseEnv:   baseEnv,
		ready:     filepath.Join(t.TempDir(), "ready.json"),
		abortFile: abortFile,
	}
	initT1GitRepo(t, fx)
	t1MustRunOK(t, fx, "init", "--branch", "main", "--write-config")
	writeT1Config(t, fx)
	fx.baseSHA = strings.TrimSpace(t1Git(t, fx, fx.repo, "rev-parse", "refs/heads/main"))

	t1MustRunOK(t, fx, "open", "--stm", t1StmID, "--actor", "claude")
	writeT1SourceAndBrief(t, fx)
	// Exclude claude and codex so gemini is the sole eligible implementer regardless of wake grace.
	t1MustRunOK(t, fx, "delegate", "--stm", t1StmID, "--id", t1ImplID, "--dedupe", "t1-impl",
		"--kind", "implement", "--cap", "core", "--exclude", "claude,codex",
		"--write", "foo.go", "--actor", "claude")
	return fx
}

func initT1GitRepo(t *testing.T, fx t1Fixture) {
	t.Helper()
	if err := os.MkdirAll(fx.repo, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", "--template="},
		{"config", "user.name", "Test"},
		{"config", "user.email", "t@example.invalid"},
		{"config", "commit.gpgsign", "false"},
	} {
		t1Git(t, fx, fx.repo, args...)
	}
	writeT1File(t, filepath.Join(fx.repo, "go.mod"), "module example.com/t1\n\ngo 1.20\n")
	writeT1File(t, filepath.Join(fx.repo, "foo.go"), "package p\n\n// T1Ready starts false.\nfunc T1Ready() bool { return false }\n")
	t1Git(t, fx, fx.repo, "add", "go.mod", "foo.go")
	t1Git(t, fx, fx.repo, "commit", "-q", "-m", "init")
}

func writeT1Config(t *testing.T, fx t1Fixture) {
	t.Helper()
	cfg := worktree.DefaultStarterConfigTOML("main")
	cfg = strings.Replace(cfg, `integration_cmd = ["go", "test", "./..."]`, `integration_cmd = ["go", "test", "-count=1", "./..."]`, 1)
	cfg = strings.Replace(cfg, `verify_min_evidence = { fidelity = "read", permanence = "none" }`, `verify_min_evidence = { fidelity = "reproduced", permanence = "automated" }`, 1)
	cfg = strings.Replace(cfg, "threshold = 40", "threshold = 0", 1)
	cfg = strings.Replace(cfg, "wake_grace_s = 15", "wake_grace_s = 1", 1)
	cfg = strings.Replace(cfg, `wake_cmd = ["claude-wake"]`, t1WakeCmdLine(fx, "claude"), 1)
	cfg = strings.Replace(cfg, `wake_cmd = ["gemini-wake"]`, t1WakeCmdLine(fx, "gemini"), 1)
	cfg = strings.Replace(cfg, `core = ["gemini", "claude"]`, `core = ["gemini", "codex", "claude"]`, 1)
	cfg = strings.Replace(cfg, `verify = ["claude", "gemini"]`, `verify = ["codex", "claude", "gemini"]`, 1)
	cfg += "\n[families.codex]\nmax_wip = 1\n" + t1WakeCmdLine(fx, "codex") + "\n"
	writeT1File(t, filepath.Join(fx.repo, "kvasir.toml"), cfg)
	t1Git(t, fx, fx.repo, "add", "kvasir.toml")
	t1Git(t, fx, fx.repo, "commit", "-q", "-m", "configure t1 fixture")
}

func t1WakeCmdLine(fx t1Fixture, provider string) string {
	return fmt.Sprintf(`wake_cmd = [%q, "--repo", %q, "wake-worker", "--provider", %q, "--bin", %q]`,
		fx.bin, fx.repo, provider, fx.stub)
}

func writeT1SourceAndBrief(t *testing.T, fx t1Fixture) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "source.json")
	data := fmt.Sprintf(`{"stm":%q,"provenance":"local://t1-fixture","owner_objective":"t1 interruption","acceptance_cases":["case1"]}`, t1StmID)
	writeT1File(t, src, data)
	t1MustRunOK(t, fx, "context", "publish-source", "--file", src)
	writeT1Brief(t, fx, t1ImplID, "implement", "implement t1")
}

func writeT1Brief(t *testing.T, fx t1Fixture, hid, kind, assignment string) {
	t.Helper()
	br := filepath.Join(t.TempDir(), hid+"-brief.json")
	data := fmt.Sprintf(`{"stm":%q,"handoff_id":%q,"round":1,"objective_revision":1,"kind":%q,"assignment":%q}`,
		t1StmID, hid, kind, assignment)
	writeT1File(t, br, data)
	t1MustRunOK(t, fx, "context", "publish-brief", "--file", br)
}

func writeT1File(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// t1GoCache returns the caller's build cache, or "" if it has none. An empty
// cache per fixture recompiles the standard library for every review, which
// took cmd/kvasir past the default test timeout. Entries are keyed by content.
var t1GoCache = sync.OnceValue(func() string {
	out, err := exec.Command("go", "env", "GOCACHE").Output()
	if dir := strings.TrimSpace(string(out)); err == nil && filepath.IsAbs(dir) {
		return dir
	}
	return ""
})

// t1IsolatedEnv builds an allowlist environment following cmd/kvasir/demo.go so
// caller wake paths, Git routing variables, and provider credentials cannot leak.
func t1IsolatedEnv(t *testing.T, home string) []string {
	t.Helper()
	goCache := t1GoCache()
	if goCache == "" {
		goCache = filepath.Join(home, "gocache")
	}
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"USERPROFILE=" + home,
		"APPDATA=" + home,
		"LOCALAPPDATA=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
		"TMPDIR=" + home,
		"TEMP=" + home,
		"TMP=" + home,
		"GOPATH=" + filepath.Join(home, "gopath"),
		"GOMODCACHE=" + filepath.Join(home, "gomodcache"),
		"GOCACHE=" + goCache,
		"GOTOOLCHAIN=local",
		"GOWORK=off",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CEILING_DIRECTORIES=" + home,
	}
	for _, k := range []string{"SystemRoot", "COMSPEC", "PATHEXT", "WINDIR"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func t1StubEnv(fx t1Fixture, mode string) []string {
	env := append([]string{}, fx.baseEnv...)
	return append(env,
		"KVASIR_T1_STUB_MODE="+mode,
		"KVASIR_T1_BIN="+fx.bin,
		"KVASIR_T1_DRAFT_NAME="+t1DraftName,
		"KVASIR_T1_READY_FILE="+fx.ready,
		"KVASIR_T1_ABORT_FILE="+fx.abortFile,
	)
}

func t1ControlStubEnv(fx t1Fixture, mode, draftPath string) []string {
	env := append([]string{}, fx.baseEnv...)
	return append(env,
		"KVASIR_T1_STUB_MODE="+mode,
		"KVASIR_T1_BIN="+fx.bin,
		"KVASIR_T1_DRAFT_FILE="+draftPath,
	)
}

func requireT1ReadyMarker(t *testing.T, fx t1Fixture, out string) t1ReadyMarker {
	t.Helper()
	data, err := os.ReadFile(fx.ready)
	if err != nil {
		t.Fatalf("stub did not reach interruption point (missing %s): %v\noutput:\n%s", fx.ready, err, out)
	}
	return decodeT1ReadyMarker(t, data)
}

func decodeT1ReadyMarker(t *testing.T, data []byte) t1ReadyMarker {
	t.Helper()
	var m t1ReadyMarker
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("invalid ready marker %q: %v", data, err)
	}
	if m.PID <= 0 || m.Commit == "" || m.Worktree == "" || m.Draft == "" {
		t.Fatalf("incomplete ready marker: %+v", m)
	}
	return m
}

func assertT1UnixPIDDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !platform.PIDAlive(pid) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("interrupted stub pid=%d remained alive after exit", pid)
}

const t1DraftKey = "worktree:" + t1DraftName

func assertT1CommonInterruptionState(t *testing.T, fx t1Fixture, marker t1ReadyMarker) map[string]string {
	t.Helper()
	wt := t1ClaimWorktree(fx.repo)
	draftPath := filepath.Join(wt, t1DraftName)
	// Capture untouched state BEFORE any bus inspection or CLI read command runs.
	before := captureT1State(t, fx, draftPath)
	assertT1WorktreeCommit(t, fx, wt, marker)
	assertT1DraftAndNoPublishedReport(t, fx, draftPath, marker)
	assertT1TargetUnchanged(t, fx)
	assertT1ClaimReadOnly(t, fx)
	assertT1InspectionIsReadOnly(t, fx, draftPath, before)
	return before
}

func t1ClaimWorktree(repo string) string {
	return filepath.Join(repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+t1ImplID+"__e1")
}

func assertT1WorktreeCommit(t *testing.T, fx t1Fixture, wt string, marker t1ReadyMarker) {
	t.Helper()
	if wtHead := strings.TrimSpace(t1Git(t, fx, wt, "rev-parse", "HEAD")); wtHead != marker.Commit {
		t.Fatalf("worktree HEAD=%s, want stub commit %s", wtHead, marker.Commit)
	}
	// Only the unpublished draft report may appear untracked inside the claim worktree.
	if dirty := strings.TrimSpace(t1Git(t, fx, wt, "status", "--porcelain")); dirty != "?? "+t1DraftName {
		t.Fatalf("expected only untracked draft %q in worktree, got:\n%s", t1DraftName, dirty)
	}
	branchRef := "refs/heads/kvasir/" + t1StmID + "/" + t1ImplID + "/e1"
	if brHead := strings.TrimSpace(t1Git(t, fx, fx.repo, "rev-parse", branchRef)); brHead != marker.Commit {
		t.Fatalf("branch %s=%s, want %s", branchRef, brHead, marker.Commit)
	}
}

func assertT1DraftAndNoPublishedReport(t *testing.T, fx t1Fixture, draftPath string, marker t1ReadyMarker) {
	t.Helper()
	draft := readT1Draft(t, draftPath)
	if draft.Stm != t1StmID || draft.HandoffID != t1ImplID || draft.Round != 1 || draft.Epoch != 1 || draft.Commit != marker.Commit {
		t.Fatalf("unexpected draft report in worktree: %+v (want commit %s)", draft, marker.Commit)
	}
	assertT1NoPublishedReports(t, fx.repo)
}

func assertT1NoPublishedReports(t *testing.T, repo string) {
	t.Helper()
	reportsDir := filepath.Join(repo, ".kvasir", "context", t1StmID, "reports")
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
	if mainSHA := strings.TrimSpace(t1Git(t, fx, fx.repo, "rev-parse", "refs/heads/main")); mainSHA != fx.baseSHA {
		t.Fatalf("target branch main moved from %s to %s", fx.baseSHA, mainSHA)
	}
	if mainFoo := t1Git(t, fx, fx.repo, "show", "refs/heads/main:foo.go"); !strings.Contains(mainFoo, "return false") {
		t.Fatalf("expected target foo.go unchanged, got %q", mainFoo)
	}
	integRef := "refs/heads/kvasir/" + t1StmID + "/integration"
	if integSHA := strings.TrimSpace(t1Git(t, fx, fx.repo, "rev-parse", integRef)); integSHA != fx.baseSHA {
		t.Fatalf("integration branch %s moved from %s to %s without delivery/settle", integRef, fx.baseSHA, integSHA)
	}
}

func assertT1ClaimReadOnly(t *testing.T, fx t1Fixture) {
	t.Helper()
	snap := inspectT1BusReadOnly(t, fx.repo)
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
}

func inspectT1BusReadOnly(t *testing.T, repo string) bus.Snapshot {
	t.Helper()
	snap, _, err := bus.Inspect(t.Context(), filepath.Join(repo, ".kvasir"))
	if err != nil {
		t.Fatalf("bus.Inspect: %v", err)
	}
	return snap
}

func assertT1InspectionIsReadOnly(t *testing.T, fx t1Fixture, draftPath string, before map[string]string) {
	t.Helper()
	for _, args := range [][]string{{"status"}, {"--json", "status"}, {"session", "list"}, {"--json", "session", "list"}} {
		t1MustRunOK(t, fx, args...)
	}
	after := captureT1State(t, fx, draftPath)
	if !maps.Equal(before, after) {
		t.Fatalf("read-only inspection mutated repository, context, or draft state")
	}
}

func captureT1State(t *testing.T, fx t1Fixture, draftPath string) map[string]string {
	t.Helper()
	state := captureBusAndSessionFiles(t, fx.repo)
	captureT1LaunchFiles(t, fx.repo, state)
	captureT1ContextTree(t, fx.repo, state)
	draftData, err := os.ReadFile(draftPath)
	if err != nil {
		t.Fatalf("read worktree draft %s: %v", draftPath, err)
	}
	state[t1DraftKey] = string(draftData)
	state["git:show-ref"] = t1Git(t, fx, fx.repo, "show-ref")
	return state
}

func captureT1LaunchFiles(t *testing.T, repo string, dst map[string]string) {
	t.Helper()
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
		dst[e.Name()] = string(data)
	}
}

func captureT1ContextTree(t *testing.T, repo string, dst map[string]string) {
	t.Helper()
	ctxRoot := filepath.Join(repo, ".kvasir", "context")
	err := filepath.WalkDir(ctxRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || strings.HasSuffix(d.Name(), ".lock") {
			return walkErr
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(ctxRoot, p)
		if err != nil {
			return err
		}
		dst["context:"+filepath.ToSlash(rel)] = string(data)
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("walk context tree %s: %v", ctxRoot, err)
	}
}

func requireT1Blocker(t *testing.T, fx t1Fixture, wantKind, wantCode string) statusView {
	t.Helper()
	view := t1StatusViewJSON(t, fx)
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

func assertT1WatchTimeoutGapsAndClear(t *testing.T, fx t1Fixture, marker t1ReadyMarker, wantDraft string) {
	t.Helper()
	e := assertT1TimeoutBaselinePins(t, fx)
	assertT1SessionClearPreservesWork(t, fx, marker, e.LogicalName, wantDraft)
}

// assertT1TimeoutBaselinePins pins the observed baseline 2a40408 / T1-A01 observability gaps
// (notes/STEP-4-TRIALS.md:724): watch --wake-timeout sends SIGKILL to the wake-worker process
// group, so no attempt diagnostic is written and dead active/child PIDs remain in registry.json
// until session clear. Update these pins intentionally if Step 2/4 adds SIGKILL cleanup.
func assertT1TimeoutBaselinePins(t *testing.T, fx t1Fixture) session.Entry {
	t.Helper()
	if diags := listDiagFiles(t, fx.repo); len(diags) != 0 {
		t.Fatalf("baseline 2a40408 pin (T1-A01 SIGKILL gap): expected 0 diagnostics after SIGKILL wake timeout, got %v", diags)
	}
	entries := listSessionEntries(t, fx)
	if len(entries) != 1 {
		t.Fatalf("expected 1 session entry retained after SIGKILL wake timeout, got %+v", entries)
	}
	e := entries[0]
	if e.ActivePID <= 0 || e.ChildPID <= 0 || e.ProviderSessionID != "" {
		t.Fatalf("baseline 2a40408 pin (T1-A01 SIGKILL gap): expected stale active/child PIDs and empty provider_id, got %+v", e)
	}
	if platform.PIDAlive(e.ActivePID) || platform.PIDAlive(e.ChildPID) {
		t.Fatalf("expected recorded PIDs to be dead after SIGKILL (active=%d child=%d)", e.ActivePID, e.ChildPID)
	}
	return e
}

func assertT1SessionClearPreservesWork(t *testing.T, fx t1Fixture, marker t1ReadyMarker, logicalName, wantDraft string) {
	t.Helper()
	// Safe operator cleanup available today without impersonating the worker.
	t1MustRunOK(t, fx, "--json", "session", "clear", "--name", logicalName)
	assertT1ClearedEntry(t, listSessionEntries(t, fx), logicalName)

	wt := t1ClaimWorktree(fx.repo)
	if wtHead := strings.TrimSpace(t1Git(t, fx, wt, "rev-parse", "HEAD")); wtHead != marker.Commit {
		t.Fatalf("session clear disturbed worktree HEAD=%s, want %s", wtHead, marker.Commit)
	}
	gotDraft, err := os.ReadFile(filepath.Join(wt, t1DraftName))
	if err != nil || string(gotDraft) != wantDraft {
		t.Fatalf("session clear disturbed worktree draft report: err=%v got=%q want=%q", err, gotDraft, wantDraft)
	}
	assertT1NoPublishedReports(t, fx.repo)
	assertT1TargetUnchanged(t, fx)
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
	entries := listSessionEntries(t, fx)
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

func listSessionEntries(t *testing.T, fx t1Fixture) []session.Entry {
	t.Helper()
	out := t1MustRunOK(t, fx, "--json", "session", "list")
	var env struct {
		Data []session.Entry `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("unmarshal session list: %v\n%s", err, out)
	}
	return env.Data
}

func t1StatusViewJSON(t *testing.T, fx t1Fixture) statusView {
	t.Helper()
	out := t1MustRunOK(t, fx, "--json", "status")
	var env struct {
		Data statusView `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("unmarshal status view: %v\n%s", err, out)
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

func t1MustRunOK(t *testing.T, fx t1Fixture, args ...string) string {
	t.Helper()
	full := append([]string{"--repo", fx.repo}, args...)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, fx.bin, full...)
	cmd.Env = fx.baseEnv
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("kvasir %v failed: %v\nstdout=%s\nstderr=%s", full, err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func t1Git(t *testing.T, fx t1Fixture, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = fx.baseEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return string(out)
}

func runCmdWithIsolatedEnv(t *testing.T, timeout time.Duration, env []string, bin string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}
