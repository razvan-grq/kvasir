package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

type t1InterruptedReview struct {
	fx         t1Fixture
	implDraft  t1DraftReport
	marker     t1ReadyMarker
	revWT      string
	revDraft   string
	reportPath string
	reportRaw  []byte
	verifyAtt  execution.Attempt
}

type t1RecoveryNotifier struct {
	mu     sync.Mutex
	fx     t1Fixture
	draft  string
	events []watch.WakeEvent
	errs   []error
}

func (n *t1RecoveryNotifier) Wake(context.Context, model.FamilyID, []string, string) error {
	return nil
}

func (n *t1RecoveryNotifier) Notify(context.Context, []string, string) error {
	return nil
}

func (n *t1RecoveryNotifier) NotifyAlert(context.Context, watch.WakeEvent, []string) error {
	return nil
}

func (n *t1RecoveryNotifier) WakeEvent(ctx context.Context, ev watch.WakeEvent, cmd []string) error {
	n.mu.Lock()
	n.events = append(n.events, ev)
	n.mu.Unlock()
	if ev.HandoffID != t1RevID || ev.Type != watch.WakeReady {
		return nil
	}
	var stdout, stderr bytes.Buffer
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	c.Dir = n.fx.repo
	c.Env = append(t1RecoveryStubEnv(n.fx, "verify-interrupt", n.draft), ev.EnvVars()...)
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	if err != nil {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	n.mu.Lock()
	n.errs = append(n.errs, err)
	n.mu.Unlock()
	return err
}

func (n *t1RecoveryNotifier) countReady(hid model.HandoffID) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	count := 0
	for _, ev := range n.events {
		if ev.Type == watch.WakeReady && ev.HandoffID == hid {
			count++
		}
	}
	return count
}

// TestT1RecoveryWatchHelper runs openBus and both same-watcher ticks inside a
// clean subprocess using the fixture's isolated environment so caller Git
// routing and missing user config homes cannot leak into openBus or watch.
func TestT1RecoveryWatchHelper(t *testing.T) {
	if os.Getenv("KVASIR_T1_WATCH_HELPER") != "1" {
		t.Skip("helper subprocess for isolated watch ticks")
	}
	home := os.Getenv("KVASIR_T1_HELPER_HOME")
	fx := t1Fixture{
		bin:     os.Getenv("KVASIR_T1_HELPER_BIN"),
		stub:    os.Getenv("KVASIR_T1_HELPER_STUB"),
		repo:    os.Getenv("KVASIR_T1_HELPER_REPO"),
		ready:   os.Getenv("KVASIR_T1_HELPER_READY"),
		baseEnv: t1IsolatedEnv(t, home),
	}
	draftPath := os.Getenv("KVASIR_T1_HELPER_DRAFT")
	runT1WatchHelperTicks(t, fx, draftPath)
}

func setupT1InterruptOnlyReview(t *testing.T, bin, stub, implementation string) (t1Fixture, string) {
	t.Helper()
	fx, _ := setupT1RecoveryFixture(t, bin, stub)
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
	t1MustRunOK(t, fx, "--json", "delegate", "--stm", t1StmID, "--id", t1RevID, "--dedupe", "t1-review",
		"--kind", "verify", "--cap", "core", "--parent", t1ImplID, "--exclude", "gemini,claude",
		"--write", "foo_test.go", "--actor", "claude")
	writeT1Brief(t, fx, t1RevID, "verify", "review t1 recovery")
	return fx, filepath.Join(t.TempDir(), "draft-review-interrupt.json")
}

func setupT1InterruptedReview(t *testing.T, bin, stub, implementation string) t1InterruptedReview {
	t.Helper()
	fx, home := setupT1RecoveryFixture(t, bin, stub)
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

	t1MustRunOK(t, fx, "--json", "delegate", "--stm", t1StmID, "--id", t1RevID, "--dedupe", "t1-review",
		"--kind", "verify", "--cap", "core", "--parent", t1ImplID, "--exclude", "gemini,claude",
		"--write", "foo_test.go", "--actor", "claude")
	writeT1Brief(t, fx, t1RevID, "verify", "review t1 recovery")

	revDraftPath := filepath.Join(t.TempDir(), "draft-review-interrupt.json")
	runT1InterruptWatchTicks(t, fx, home, revDraftPath)

	marker := requireT1ReadyMarker(t, fx, "verify-interrupt watch")
	revWT := filepath.Join(fx.repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+t1RevID+"__e1")
	reportPath := filepath.Join(fx.repo, ".kvasir", "context", t1StmID, "reports", fmt.Sprintf("%s-r1-e1-%s.json", t1RevID, marker.Commit))
	reportRaw, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("expected published report at %s before delivery: %v", reportPath, err)
	}
	verifyAtt := assertT1VerifyInterruptedState(t, fx, marker, revWT)
	assertT1FreshWatcherNoReplay(t, fx, revDraftPath, marker, reportPath, reportRaw, verifyAtt)
	return t1InterruptedReview{
		fx: fx, implDraft: implDraft, marker: marker, revWT: revWT,
		revDraft: revDraftPath, reportPath: reportPath, reportRaw: reportRaw, verifyAtt: verifyAtt,
	}
}

func setupT1RecoveryFixture(t *testing.T, bin, stub string) (t1Fixture, string) {
	t.Helper()
	home := t.TempDir()
	fx := t1Fixture{
		bin:     bin,
		stub:    stub,
		repo:    filepath.Join(t.TempDir(), "repo"),
		baseEnv: t1IsolatedEnv(t, home),
		ready:   filepath.Join(t.TempDir(), "ready.json"),
	}
	initT1GitRepo(t, fx)
	t1MustRunOK(t, fx, "init", "--branch", "main", "--write-config")
	writeT1RecoveryConfig(t, fx)
	fx.baseSHA = strings.TrimSpace(t1Git(t, fx, fx.repo, "rev-parse", "refs/heads/main"))

	t1MustRunOK(t, fx, "open", "--stm", t1StmID, "--actor", "claude")
	writeT1SourceAndBrief(t, fx)
	t1MustRunOK(t, fx, "delegate", "--stm", t1StmID, "--id", t1ImplID, "--dedupe", "t1-impl",
		"--kind", "implement", "--cap", "core", "--exclude", "claude,codex",
		"--write", "foo.go", "--actor", "claude")
	return fx, home
}

func writeT1RecoveryConfig(t *testing.T, fx t1Fixture) {
	t.Helper()
	cfg := worktree.DefaultStarterConfigTOML("main")
	cfg = strings.Replace(cfg, `integration_cmd = ["go", "test", "./..."]`, `integration_cmd = ["go", "test", "-count=1", "./..."]`, 1)
	cfg = strings.Replace(cfg, `verify_min_evidence = { fidelity = "read", permanence = "none" }`, `verify_min_evidence = { fidelity = "reproduced", permanence = "automated" }`, 1)
	cfg = strings.Replace(cfg, "max_unverified_files = 8", "max_unverified_files = 0", 1)
	cfg = strings.Replace(cfg, "wake_grace_s = 15", "wake_grace_s = 1", 1)
	// Owner actions are driven explicitly by the test; keep claude's wake_cmd read-only so
	// running the real CLI watcher never invokes a provider stub for the delivered parent.
	cfg = strings.Replace(cfg, `wake_cmd = ["claude-wake"]`, fmt.Sprintf(`wake_cmd = [%q, "--repo", %q, "status"]`, fx.bin, fx.repo), 1)
	cfg = strings.Replace(cfg, `wake_cmd = ["gemini-wake"]`, t1WakeCmdLine(fx, "gemini"), 1)
	cfg = strings.Replace(cfg, `core = ["gemini", "claude"]`, `core = ["gemini", "codex", "claude"]`, 1)
	cfg = strings.Replace(cfg, `verify = ["claude", "gemini"]`, `verify = ["codex", "claude", "gemini"]`, 1)
	cfg += "\n[families.codex]\nvendor = \"openai\"\nmax_wip = 1\n" + t1WakeCmdLine(fx, "codex") + "\n"
	writeT1File(t, filepath.Join(fx.repo, "kvasir.toml"), cfg)
	t1Git(t, fx, fx.repo, "add", "kvasir.toml")
	t1Git(t, fx, fx.repo, "commit", "-q", "-m", "configure t1 recovery fixture")
}

func runT1InterruptWatchTicks(t *testing.T, fx t1Fixture, home, draftPath string) {
	t.Helper()
	helperEnv := append([]string{}, fx.baseEnv...)
	helperEnv = append(helperEnv,
		"KVASIR_T1_WATCH_HELPER=1",
		"KVASIR_T1_HELPER_HOME="+home,
		"KVASIR_T1_HELPER_REPO="+fx.repo,
		"KVASIR_T1_HELPER_BIN="+fx.bin,
		"KVASIR_T1_HELPER_STUB="+fx.stub,
		"KVASIR_T1_HELPER_READY="+fx.ready,
		"KVASIR_T1_HELPER_DRAFT="+draftPath,
	)
	out, err := runCmdWithIsolatedEnv(t, 90*time.Second, helperEnv, os.Args[0],
		"-test.run=^TestT1RecoveryWatchHelper$")
	if err != nil {
		t.Fatalf("isolated watch helper failed: %v\n%s", err, out)
	}
}

func runT1WatchHelperTicks(t *testing.T, fx t1Fixture, draftPath string) {
	t.Helper()
	b, _, err := openBus(globalOpts{repo: fx.repo, stderr: io.Discard})
	if err != nil {
		t.Fatalf("openBus: %v", err)
	}
	defer func() { _ = b.Close() }()

	rec := &t1RecoveryNotifier{fx: fx, draft: draftPath}
	var logBuf bytes.Buffer
	w := watch.New(b, rec, time.Second,
		watch.WithWakeTimeout(60*time.Second),
		watch.WithMaxRetries(1),
		watch.WithRetryBackoff(10*time.Millisecond),
		watch.WithLogger(&logBuf),
	)
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatalf("watch tick 1: %v", err)
	}
	if got := rec.countReady(t1RevID); got != 1 {
		t.Fatalf("expected 1 ready wake for %s on tick 1, got %d (log=%s)", t1RevID, got, logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "incomplete turn") {
		t.Fatalf("expected watch log to record incomplete turn, got %q", logBuf.String())
	}
	// Second tick on the same watcher instance must not replay the held reviewer.
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatalf("watch tick 2: %v", err)
	}
	if got := rec.countReady(t1RevID); got != 1 {
		t.Fatalf("second watch tick replayed %s: got %d ready wakes (log=%s)", t1RevID, got, logBuf.String())
	}
}

func assertT1VerifyInterruptedState(t *testing.T, fx t1Fixture, marker t1ReadyMarker, revWT string) execution.Attempt {
	t.Helper()
	if wtHead := strings.TrimSpace(t1Git(t, fx, revWT, "rev-parse", "HEAD")); wtHead != marker.Commit {
		t.Fatalf("review worktree HEAD=%s, want %s", wtHead, marker.Commit)
	}
	if dirty := strings.TrimSpace(t1Git(t, fx, revWT, "status", "--porcelain")); dirty != "" {
		t.Fatalf("expected clean held review worktree, got:\n%s", dirty)
	}
	assertT1VerifyHandoffHeld(t, fx)
	assertT1TargetUnchanged(t, fx)

	view := t1StatusViewJSON(t, fx)
	assertT1VerifyIncompleteBlocker(t, view)
	return requireT1IncompleteVerifyAttempt(t, fx.repo)
}

func assertT1VerifyHandoffHeld(t *testing.T, fx t1Fixture) {
	t.Helper()
	snap := inspectT1BusReadOnly(t, fx.repo)
	byID := indexT1Handoffs(snap.Handoffs)
	impl, ok := byID[t1ImplID]
	if !ok || impl.Status != model.HandoffDelivered {
		t.Fatalf("expected parent %s to stay delivered (no premature land), got %+v", t1ImplID, impl)
	}
	rev, ok := byID[t1RevID]
	if !ok || rev.Status != model.HandoffClaimed || rev.ClaimedBy == nil || *rev.ClaimedBy != "codex" {
		t.Fatalf("expected %s held by codex, got %+v", t1RevID, rev)
	}
	assertT1UnfinishedVerify(t, rev)
}

func assertT1UnfinishedVerify(t *testing.T, rev model.Handoff) {
	t.Helper()
	if rev.Round != 1 || rev.ClaimEpoch != 1 || rev.DeliveredCommit != nil || rev.Verdict != nil || len(rev.Findings) != 0 {
		t.Fatalf("expected r1/e1 without delivery/verdict/findings, got %+v", rev)
	}
	if rev.LeaseExpiresAtNs == nil || *rev.LeaseExpiresAtNs <= time.Now().UnixNano() {
		t.Fatalf("expected unexpired lease on held review, got %v", rev.LeaseExpiresAtNs)
	}
}

func assertT1VerifyIncompleteBlocker(t *testing.T, view statusView) {
	t.Helper()
	found := false
	for _, bl := range view.Progress.Blockers {
		if bl.HandoffID == t1RevID && bl.Kind == "incomplete_turn" && bl.Code == "INCOMPLETE_TURN" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected INCOMPLETE_TURN blocker for %s, got %+v", t1RevID, view.Progress.Blockers)
	}
	assertT1VerifyHandoffProgress(t, view.Progress.Handoffs)
}

func assertT1VerifyHandoffProgress(t *testing.T, handoffs []handoffProgress) {
	t.Helper()
	for _, hp := range handoffs {
		if hp.ID != t1RevID {
			continue
		}
		if hp.Status != model.HandoffClaimed || hp.Round != 1 || hp.Epoch != 1 || hp.Holder != "codex" {
			t.Fatalf("unexpected review handoff progress: %+v", hp)
		}
		if hp.Diagnostic == "" || hp.DiagnosticOutcome != execution.ResultIncompleteClaimed {
			t.Fatalf("expected incomplete_claimed diagnostic on %s, got %+v", t1RevID, hp)
		}
	}
}

func requireT1IncompleteVerifyAttempt(t *testing.T, repo string) execution.Attempt {
	t.Helper()
	attempts, err := execution.ListAttempts(repo)
	if err != nil {
		t.Fatalf("execution.ListAttempts: %v", err)
	}
	var verify []execution.Attempt
	for _, att := range attempts {
		if att.Start.HandoffID == t1RevID {
			verify = append(verify, att)
		}
	}
	if len(verify) != 1 {
		t.Fatalf("expected 1 verify execution attempt, got %d (%+v)", len(verify), verify)
	}
	assertT1VerifyAttemptFields(t, verify[0])
	return verify[0]
}

func assertT1VerifyAttemptFields(t *testing.T, att execution.Attempt) {
	t.Helper()
	if att.Start.Family != "codex" || att.Start.Role != "verify" || att.Start.Round != 1 || att.Start.Epoch != 1 {
		t.Fatalf("unexpected verify execution start: %+v", att.Start)
	}
	if att.Outcome == nil || !att.Outcome.Started || att.Outcome.ExitCode == nil || *att.Outcome.ExitCode != 0 || att.Outcome.Result != execution.ResultIncompleteClaimed {
		t.Fatalf("expected exit_code=0 incomplete_claimed outcome, got %+v", att.Outcome)
	}
}

func assertT1FreshWatcherNoReplay(
	t *testing.T,
	fx t1Fixture,
	draftPath string,
	marker t1ReadyMarker,
	reportPath string,
	wantReport []byte,
	wantAtt execution.Attempt,
) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, 30*time.Second, t1RecoveryStubEnv(fx, "verify-interrupt", draftPath),
		fx.bin, "--repo", fx.repo, "watch", "--once")
	if err != nil {
		t.Fatalf("fresh watch --once failed: %v\n%s", err, out)
	}
	assertT1VerifyHandoffHeld(t, fx)
	if got := countT1Events(t, fx.repo, t1RevID, model.VerbClaim); got != 1 {
		t.Fatalf("fresh watcher re-claimed %s: claim count=%d", t1RevID, got)
	}
	if got := countT1Events(t, fx.repo, t1RevID, model.VerbDeliver); got != 0 {
		t.Fatalf("fresh watcher delivered %s: deliver count=%d", t1RevID, got)
	}
	gotAtt := requireT1IncompleteVerifyAttempt(t, fx.repo)
	if gotAtt.Start.InvocationID != wantAtt.Start.InvocationID || gotAtt.Start.Attempt != wantAtt.Start.Attempt {
		t.Fatalf("fresh watcher created a new verify attempt: got %+v want %+v", gotAtt.Start, wantAtt.Start)
	}
	revWT := filepath.Join(fx.repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+t1RevID+"__e1")
	if wtHead := strings.TrimSpace(t1Git(t, fx, revWT, "rev-parse", "HEAD")); wtHead != marker.Commit {
		t.Fatalf("fresh watcher changed review HEAD from %s to %s", marker.Commit, wtHead)
	}
	gotReport, err := os.ReadFile(reportPath)
	if err != nil || !bytes.Equal(gotReport, wantReport) {
		t.Fatalf("fresh watcher changed published report: err=%v", err)
	}
}

func assertT1MatchReportRefusedWhileClaimed(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, 30*time.Second, ir.fx.baseEnv, ir.fx.bin,
		"--repo", ir.fx.repo, "context", "match-report",
		"--stm", t1StmID, "--id", t1RevID, "--round", "1", "--epoch", "1", "--commit", ir.marker.Commit)
	if err == nil || !strings.Contains(out, "REPORT_UNACCEPTED") {
		t.Fatalf("expected match-report refusal before delivery, err=%v\n%s", err, out)
	}
}

func t1RecoveryContinueEnv(ir t1InterruptedReview, overrides map[string]string) []string {
	kv := map[string]string{
		"KVASIR_T1_STUB_MODE":  "verify-continue",
		"KVASIR_T1_BIN":        ir.fx.bin,
		"KVASIR_T1_DRAFT_FILE": ir.revDraft,
		"KVASIR_REPO":          ir.fx.repo,
		"KVASIR_CONTEXT_DIR":   filepath.Join(ir.fx.repo, ".kvasir", "context", t1StmID),
		"KVASIR_STM":           t1StmID,
		"KVASIR_HANDOFF_ID":    t1RevID,
		"KVASIR_HANDOFF_KIND":  "verify",
		"KVASIR_FAMILY":        "codex",
		"KVASIR_ROUND":         "1",
		"KVASIR_EPOCH":         "1",
	}
	for k, v := range overrides {
		kv[k] = v
	}
	env := append([]string{}, ir.fx.baseEnv...)
	for k, v := range kv {
		env = append(env, k+"="+v)
	}
	return env
}

func t1RecoveryStubEnv(fx t1Fixture, mode, draftPath string) []string {
	env := append([]string{}, fx.baseEnv...)
	return append(env,
		"KVASIR_T1_STUB_MODE="+mode,
		"KVASIR_T1_BIN="+fx.bin,
		"KVASIR_T1_DRAFT_FILE="+draftPath,
		"KVASIR_T1_READY_FILE="+fx.ready,
	)
}

func assertT1RecoveredFindings(t *testing.T, rev model.Handoff, wantFinding bool) {
	t.Helper()
	if wantFinding && (len(rev.Findings) != 1 || rev.Findings[0].ID != "T1_CONTROL_TEST_FAILED") {
		t.Fatalf("missing rejection finding after recovery: %+v", rev.Findings)
	}
	if !wantFinding && len(rev.Findings) != 0 {
		t.Fatalf("unexpected findings on approving recovery: %+v", rev.Findings)
	}
}

func assertT1SingleClaimAndDeliver(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	if got := countT1Events(t, ir.fx.repo, t1RevID, model.VerbClaim); got != 1 {
		t.Fatalf("expected exactly 1 claim for %s, got %d", t1RevID, got)
	}
	if got := countT1Events(t, ir.fx.repo, t1RevID, model.VerbDeliver); got != 1 {
		t.Fatalf("expected exactly 1 deliver for %s, got %d", t1RevID, got)
	}
}

func assertT1RejectionBlocksLand(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, 30*time.Second, ir.fx.baseEnv, ir.fx.bin,
		"--repo", ir.fx.repo, "land", "--stm", t1StmID, "--actor", "claude")
	if err == nil {
		t.Fatalf("expected land to be blocked by recovered rejection, output:\n%s", out)
	}
	snap := inspectT1BusReadOnly(t, ir.fx.repo)
	impl := indexT1Handoffs(snap.Handoffs)[t1ImplID]
	if impl.Status != model.HandoffDelivered {
		t.Fatalf("expected %s to remain delivered after a blocked land, got %+v", t1ImplID, impl)
	}
	assertT1TargetUnchanged(t, ir.fx)
}

func assertT1StillClaimedNoDelivery(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	assertT1VerifyHandoffHeld(t, ir.fx)
	if got := countT1Events(t, ir.fx.repo, t1RevID, model.VerbDeliver); got != 0 {
		t.Fatalf("stale/mismatched continue delivered %s: count=%d", t1RevID, got)
	}
	gotReport, err := os.ReadFile(ir.reportPath)
	if err != nil || !bytes.Equal(gotReport, ir.reportRaw) {
		t.Fatalf("stale/mismatched continue altered published report: err=%v", err)
	}
}

func indexT1Handoffs(handoffs []model.Handoff) map[model.HandoffID]model.Handoff {
	out := make(map[model.HandoffID]model.Handoff, len(handoffs))
	for _, h := range handoffs {
		out[h.ID] = h
	}
	return out
}

func countT1Events(t *testing.T, repo string, hid model.HandoffID, verb model.Verb) int {
	t.Helper()
	_, trace, err := bus.Inspect(t.Context(), filepath.Join(repo, ".kvasir"))
	if err != nil {
		t.Fatalf("bus.Inspect trace: %v", err)
	}
	count := 0
	for line := range strings.Lines(string(trace)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var ev model.Event
		if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
			t.Fatalf("unmarshal event %q: %v", trimmed, err)
		}
		if ev.Verb == verb && ev.HandoffID != nil && *ev.HandoffID == hid {
			count++
		}
	}
	return count
}

func requireT1LandGate(t *testing.T, fx t1Fixture, reason string) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, 30*time.Second, fx.baseEnv, fx.bin,
		"--repo", fx.repo, "--json", "land", "--stm", t1StmID, "--actor", "claude")
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != bus.ExitConflict {
		t.Fatalf("expected a land conflict, got %v", err)
	}
	assertJSONErrorCodeAndFix(t, out, "KV-18", "")
	if !strings.Contains(out, reason) {
		t.Fatalf("expected KV-18 land refusal for %q", reason)
	}
	assertT1TargetUnchanged(t, fx)
}
