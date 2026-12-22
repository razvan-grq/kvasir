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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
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

// TestT1RecoveryRejectsAndPreservesDecision reproduces an interrupted rejecting
// reviewer through the real offline CLI and watcher, confirms no replay on a
// second tick or fresh watcher, then continues the same reviewer directly in the
// held worktree without a second claim and verifies rejection blocks settlement.
//
// Attribution limitation: launching `verify-continue` directly outside
// `kvasir wake-worker` does not create a new session registry invocation,
// attempt diagnostic, or internal/execution Start/Outcome record. The original
// execution ledger record therefore stays `incomplete_claimed` (exit_code=0)
// even after the bus handoff reaches `settled` via the direct `kvasir deliver`.
func TestT1RecoveryRejectsAndPreservesDecision(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")

	assertT1InterruptedReport(t, ir, true)
	assertT1MatchReportRefusedWhileClaimed(t, ir)

	out, err := runT1VerifyContinue(t, ir, ir.revWT, nil)
	if err != nil {
		t.Fatalf("verify-continue (reject) failed: %v\n%s", err, out)
	}
	assertT1RecoveredReview(t, ir, model.VerdictReject, true)
	assertT1RejectionBlocksSettle(t, ir)
	assertJSONOK(t, t1MustRunOK(t, ir.fx, "--json", "doctor"))
}

// TestT1RecoveryApprovesAndLands reproduces an interrupted approving reviewer,
// confirms no replay on a second tick or fresh watcher, continues the same
// reviewer directly in the held worktree, and proves ordinary settle and land
// succeed end to end.
func TestT1RecoveryApprovesAndLands(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")

	assertT1InterruptedReport(t, ir, false)
	assertT1MatchReportRefusedWhileClaimed(t, ir)

	out, err := runT1VerifyContinue(t, ir, ir.revWT, nil)
	if err != nil {
		t.Fatalf("verify-continue (approve) failed: %v\n%s", err, out)
	}
	assertT1RecoveredReview(t, ir, model.VerdictApprove, false)

	settleOut := t1MustRunOK(t, ir.fx, "--json", "settle", "--id", t1ImplID, "--actor", "claude")
	if !strings.Contains(settleOut, `"status":"settled"`) {
		t.Fatalf("expected settled implement handoff, got %s", settleOut)
	}
	t1Git(t, ir.fx, ir.fx.repo, "checkout", "--detach", "HEAD")
	t1MustRunOK(t, ir.fx, "--json", "land", "--stm", t1StmID, "--actor", "claude")
	assertJSONOK(t, t1MustRunOK(t, ir.fx, "--json", "doctor"))
	assertT1ControlRefsAndState(t, ir.fx, ir.implDraft.Commit, ir.marker.Commit)
}

// TestT1RecoveryCallerIsolation verifies that setting up an interrupted review
// (including openBus and both same-watcher ticks) is isolated from caller Git
// routing variables and missing user configuration home directories.
func TestT1RecoveryCallerIsolation(t *testing.T) {
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")

	t.Run("git_routing", func(t *testing.T) {
		path, want := armT1CallerEnvSentinels(t)
		ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")
		assertT1InterruptedReport(t, ir, true)
		assertT1SentinelIntact(t, path, want)
	})
	t.Run("no_user_config_home", func(t *testing.T) {
		for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "APPDATA"} {
			t.Setenv(key, "")
		}
		ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")
		assertT1InterruptedReport(t, ir, true)
	})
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

// TestT1RecoveryRefusesStaleAndMismatchedContinue proves that stale or
// mismatched continuation attempts fail without delivering or modifying the
// held claim or published report.
func TestT1RecoveryRefusesStaleAndMismatchedContinue(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")

	emptyCtx := filepath.Join(t.TempDir(), t1StmID)
	mismatchDraft := writeMismatchDraftFile(t, ir)

	cases := []struct {
		name      string
		dir       string
		overrides map[string]string
	}{
		{name: "stale_epoch", dir: ir.revWT, overrides: map[string]string{"KVASIR_EPOCH": "2"}},
		{name: "wrong_round", dir: ir.revWT, overrides: map[string]string{"KVASIR_ROUND": "2"}},
		{name: "wrong_family", dir: ir.revWT, overrides: map[string]string{"KVASIR_FAMILY": "gemini"}},
		{name: "wrong_kind", dir: ir.revWT, overrides: map[string]string{"KVASIR_HANDOFF_KIND": "implement"}},
		{name: "wrong_commit", dir: ir.revWT, overrides: map[string]string{"KVASIR_T1_EXPECT_COMMIT": ir.fx.baseSHA}},
		{name: "wrong_worktree", dir: ir.fx.repo},
		{name: "substitute_context_empty", dir: ir.revWT, overrides: map[string]string{"KVASIR_CONTEXT_DIR": emptyCtx}},
		{name: "draft_mismatch", dir: ir.revWT, overrides: map[string]string{"KVASIR_T1_DRAFT_FILE": mismatchDraft}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runT1VerifyContinue(t, ir, tc.dir, tc.overrides)
			if err == nil {
				t.Fatalf("expected %s to fail without delivering, output:\n%s", tc.name, out)
			}
			assertT1StillClaimedNoDelivery(t, ir)
		})
	}
	t.Run("missing_publication", func(t *testing.T) {
		assertT1MissingAndSubstituteRefused(t, ir, false)
	})
	t.Run("substitute_context_with_matching_draft", func(t *testing.T) {
		assertT1MissingAndSubstituteRefused(t, ir, true)
	})
	t.Run("report_outcome_mismatch", func(t *testing.T) {
		assertT1ReportOutcomeMismatchRefused(t, ir, mismatchDraft)
	})
}

// TestT1RecoveryRefusesUnregisteredCheckoutAndInconclusiveEvidence adds durable
// regression coverage for V4042-01, V4042-02, and V4042-03.
func TestT1RecoveryRefusesUnregisteredCheckoutAndInconclusiveEvidence(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	t.Run("unregistered_checkout", func(t *testing.T) {
		assertT1UnregisteredCheckoutRefused(t, bin, stub)
	})
	t.Run("detached_head_checkout", func(t *testing.T) {
		ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
		t1Git(t, ir.fx, ir.revWT, "checkout", "-q", "--detach", "HEAD")
		assertT1VerifyContinueRefused(t, ir, nil)
	})
	assertT1ReportRefusals(t, bin, stub, []t1ReportCase{
		{"failed_report_build_failure", "implement-deliver", t1Results("FAIL\texample.com/t1 [build failed]\nFAIL")},
		{"report_missing_control_test", "implement-deliver", t1Results("ok  \texample.com/t1\t0.005s")},
	})
	t.Run("excluded_test_assume_unchanged", func(t *testing.T) {
		assertT1ExcludedTestRefused(t, bin, stub)
	})
	t.Run("filtered_and_broken_goflags", func(t *testing.T) {
		ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
		for _, tc := range []struct{ name, flags string }{
			{"filtered_none", "-run=^$"},
			{"skipped_control", "-skip=TestT1Control"},
			{"broken_mod", "-mod=invalid"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				assertT1VerifyContinueRefused(t, ir, map[string]string{"GOFLAGS": tc.flags})
			})
		}
	})
}

// TestT1RecoveryPackageAndGoEnvIsolation adds durable regression coverage for
// V4043-01 and V4043-02: package binding in both report and JSON rerun parsers,
// plus Go environment isolation across both verify-interrupt and verify-continue.
func TestT1RecoveryPackageAndGoEnvIsolation(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	t.Run("report_packages", func(t *testing.T) {
		t.Parallel()
		assertT1RecoveryReportPackageRefusals(t, bin, stub)
	})
	t.Run("json_rerun_packages", func(t *testing.T) {
		t.Parallel()
		assertT1RecoveryJSONPackageRefusals(t, bin, stub)
	})
	t.Run("go_env_isolation_continue", func(t *testing.T) {
		t.Parallel()
		assertT1RecoveryGoEnvIsolationContinue(t, bin, stub)
	})
	t.Run("go_env_isolation_interrupt", func(t *testing.T) {
		t.Parallel()
		assertT1RecoveryGoEnvIsolationInterrupt(t, bin, stub)
	})
	t.Run("report_blocks", func(t *testing.T) {
		t.Parallel()
		assertT1RecoveryReportBlockRefusals(t, bin, stub)
	})
	t.Run("ignored_inputs", func(t *testing.T) {
		t.Parallel()
		assertT1RecoveryIgnoredInputRefusals(t, bin, stub)
	})
	t.Run("git_replacements", func(t *testing.T) {
		t.Parallel()
		assertT1RecoveryGitReplacementRefusals(t, bin, stub)
	})
}

type t1ReportCase struct {
	name, impl string
	edit       func(genuine string) string
}

func t1Results(results string) func(string) string {
	return func(string) string { return results }
}

// t1ReplaceInResults changes one part of the genuine transcript so that every
// other line stays valid and only the edited part can cause a refusal.
func t1ReplaceInResults(oldText, newText string) func(string) string {
	return func(genuine string) string { return strings.Replace(genuine, oldText, newText, 1) }
}

// assertT1ReportRefusals shares one held review per implementation because a
// refusal leaves the claim intact. Delivering the genuine report afterwards
// proves that each refusal came from the edited results.
func assertT1ReportRefusals(t *testing.T, bin, stub string, cases []t1ReportCase) {
	t.Helper()
	for impl, want := range map[string]model.Verdict{
		"implement-deliver": model.VerdictApprove,
		"implement-broken":  model.VerdictReject,
	} {
		if slices.ContainsFunc(cases, func(tc t1ReportCase) bool { return tc.impl == impl }) {
			assertT1ReportRefusalsFor(t, setupT1InterruptedReview(t, bin, stub, impl), impl, want, cases)
		}
	}
}

func assertT1ReportRefusalsFor(t *testing.T, ir t1InterruptedReview, impl string, want model.Verdict, cases []t1ReportCase) {
	t.Helper()
	genuine := readT1Draft(t, ir.reportPath).Results
	for _, tc := range cases {
		if tc.impl != impl {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			edited := tc.edit(genuine)
			if edited == genuine {
				t.Fatal("expected the case to change the report")
			}
			bad := ir
			rewriteT1ReportResults(t, &bad, edited)
			out := assertT1VerifyContinueRefused(t, bad, nil)
			if !strings.Contains(out, "invalid published report evidence") {
				t.Fatalf("expected a published report refusal, output:\n%s", out)
			}
		})
	}
	t.Run("genuine_"+string(want), func(t *testing.T) {
		rewriteT1ReportResults(t, &ir, genuine)
		if out, err := runT1VerifyContinue(t, ir, ir.revWT, nil); err != nil {
			t.Fatalf("genuine report was refused: %v\n%s", err, out)
		}
		assertT1RecoveredReview(t, ir, want, want == model.VerdictReject)
	})
}

func assertT1RecoveryReportPackageRefusals(t *testing.T, bin, stub string) {
	t.Helper()
	passBody := "=== RUN   TestT1Control\n--- PASS: TestT1Control (0.00s)\nPASS\n"
	assertT1ReportRefusals(t, bin, stub, []t1ReportCase{
		{"other_package_approve", "implement-deliver", t1Results(passBody + "ok  \texample.com/other\t0.005s")},
		{"other_package_reject", "implement-broken", t1ReplaceInResults("FAIL\texample.com/t1\t", "FAIL\texample.com/other\t")},
		{"subpackage_prefix", "implement-deliver", t1Results(passBody + "ok  \texample.com/t1/sub\t0.005s")},
		{"subpackage_prefix_reject", "implement-broken", t1ReplaceInResults("FAIL\texample.com/t1\t", "FAIL\texample.com/t1/sub\t")},
		{"mixed_packages_approve", "implement-deliver", t1Results(passBody + "ok  \texample.com/t1\t0.005s\nok  \texample.com/other\t0.005s")},
		{"mixed_packages_reject", "implement-broken", t1ReplaceInResults("FAIL\texample.com/t1\t", "FAIL\texample.com/other\t0.005s\nFAIL\texample.com/t1\t")},
		{"missing_package", "implement-deliver", t1Results(passBody)},
		{"duplicate_package", "implement-deliver", t1Results(passBody + "ok  \texample.com/t1\t0.005s\nok  \texample.com/t1\t0.005s")},
	})
}

func assertT1RecoveryJSONPackageRefusals(t *testing.T, bin, stub string) {
	t.Helper()
	fakeGo := buildT1FakeGoBinary(t)
	cases := []struct {
		name   string
		events string
	}{
		{"other_package", t1FakeJSONEvents("example.com/other")},
		{"missing_package", strings.Join([]string{
			`{"Action":"start"}`,
			`{"Action":"run","Test":"TestT1Control"}`,
			`{"Action":"pass","Test":"TestT1Control"}`,
			`{"Action":"pass"}`,
		}, "\n") + "\n"},
		{"mixed_packages", t1FakeJSONEvents("example.com/t1") + `{"Action":"start","Package":"example.com/other"}` + "\n"},
		{"duplicate_package_pass", t1FakeJSONEvents("example.com/t1") + `{"Action":"pass","Package":"example.com/t1"}` + "\n"},
	}
	ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
	continueWith := func(t *testing.T, events string) (string, error) {
		path := installT1FakeGoCase(t, fakeGo, events) + string(os.PathListSeparator) + os.Getenv("PATH")
		return runT1VerifyContinue(t, ir, ir.revWT, map[string]string{"PATH": path})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := continueWith(t, tc.events)
			if err == nil || !strings.Contains(out, "inconclusive rerun evidence") {
				t.Fatalf("expected inconclusive rerun refusal for %s, err=%v\n%s", tc.name, err, out)
			}
			assertT1StillClaimedNoDelivery(t, ir)
		})
	}
	t.Run("matching_package_delivers", func(t *testing.T) {
		if out, err := continueWith(t, t1FakeJSONEvents("example.com/t1")); err != nil {
			t.Fatalf("matching rerun events were refused: %v\n%s", err, out)
		}
		assertT1RecoveredReview(t, ir, model.VerdictApprove, false)
	})
}

func assertT1RecoveryGoEnvIsolationContinue(t *testing.T, bin, stub string) {
	t.Helper()
	overlay, marker := writeT1ReplacementOverlay(t)
	goenv := filepath.Join(t.TempDir(), "evil.goenv")
	writeT1File(t, goenv, "GOFLAGS=-overlay="+filepath.ToSlash(overlay)+"\n")
	gowork := filepath.Join(t.TempDir(), "go.work")
	writeT1File(t, gowork, "go 1.20\nuse .\n")

	t.Run("goflags_overlay_refused", func(t *testing.T) {
		ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
		assertT1VerifyContinueRefused(t, ir, map[string]string{
			"GOFLAGS":               "-overlay=" + filepath.ToSlash(overlay),
			"T1_REPLACEMENT_MARKER": marker,
		})
		assertT1MarkerAbsent(t, marker)
	})
	for _, tc := range []struct {
		impl    string
		verdict model.Verdict
		envKey  string
		envVal  string
	}{
		{"implement-deliver", model.VerdictApprove, "GOENV", goenv},
		{"implement-broken", model.VerdictReject, "GOENV", goenv},
		{"implement-deliver", model.VerdictApprove, "GOWORK", gowork},
		{"implement-broken", model.VerdictReject, "GOWORK", gowork},
	} {
		t.Run(strings.ToLower(tc.envKey)+"_ignored_"+string(tc.verdict), func(t *testing.T) {
			ir := setupT1InterruptedReview(t, bin, stub, tc.impl)
			if _, err := runT1VerifyContinue(t, ir, ir.revWT, map[string]string{
				tc.envKey:               tc.envVal,
				"T1_REPLACEMENT_MARKER": marker,
			}); err != nil {
				t.Fatalf("expected %s override to be ignored, got %v", tc.envKey, err)
			}
			assertT1RecoveredReview(t, ir, tc.verdict, tc.verdict == model.VerdictReject)
			assertT1MarkerAbsent(t, marker)
		})
	}
}

func assertT1RecoveryGoEnvIsolationInterrupt(t *testing.T, bin, stub string) {
	t.Helper()
	overlay, marker := writeT1ReplacementOverlay(t)
	goenv := filepath.Join(t.TempDir(), "evil.goenv")
	writeT1File(t, goenv, "GOFLAGS=-overlay="+filepath.ToSlash(overlay)+"\n")

	t.Run("goflags_overlay_refused", func(t *testing.T) {
		fx, draft := setupT1InterruptOnlyReview(t, bin, stub, "implement-deliver")
		env := append(t1RecoveryStubEnv(fx, "verify-interrupt", draft),
			"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=codex",
			"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1RevID,
			"KVASIR_HANDOFF_KIND=verify", "KVASIR_ROUND=1",
			"GOFLAGS=-overlay="+filepath.ToSlash(overlay),
			"T1_REPLACEMENT_MARKER="+marker,
		)
		out, err := runCmdWithIsolatedEnv(t, 60*time.Second, env, fx.bin,
			"--repo", fx.repo, "wake-worker", "--provider", "codex", "--bin", fx.stub)
		if err == nil || !strings.Contains(out, "refusing to run go test with inherited GOFLAGS") {
			t.Fatalf("expected verify-interrupt to refuse GOFLAGS, err=%v\n%s", err, out)
		}
		assertT1MarkerAbsent(t, marker)
	})
	t.Run("goenv_overlay_ignored", func(t *testing.T) {
		fx, draft := setupT1InterruptOnlyReview(t, bin, stub, "implement-deliver")
		env := append(t1RecoveryStubEnv(fx, "verify-interrupt", draft),
			"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=codex",
			"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1RevID,
			"KVASIR_HANDOFF_KIND=verify", "KVASIR_ROUND=1",
			"GOENV="+goenv,
			"T1_REPLACEMENT_MARKER="+marker,
		)
		out, err := runCmdWithIsolatedEnv(t, 60*time.Second, env, fx.bin,
			"--repo", fx.repo, "wake-worker", "--provider", "codex", "--bin", fx.stub)
		if err == nil || !strings.Contains(out, "INCOMPLETE_TURN") {
			t.Fatalf("expected INCOMPLETE_TURN after ignoring GOENV, err=%v\n%s", err, out)
		}
		assertT1MarkerAbsent(t, marker)
		revMarker := requireT1ReadyMarker(t, fx, out)
		reportPath := filepath.Join(fx.repo, ".kvasir", "context", t1StmID, "reports", fmt.Sprintf("%s-r1-e1-%s.json", t1RevID, revMarker.Commit))
		if _, err := os.Stat(reportPath); err != nil {
			t.Fatalf("expected genuine published report after ignoring GOENV: %v", err)
		}
	})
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

func rewriteT1ReportResults(t *testing.T, ir *t1InterruptedReview, results string) {
	t.Helper()
	var rep brief.Report
	if err := json.Unmarshal(ir.reportRaw, &rep); err != nil {
		t.Fatal(err)
	}
	rep.Results = results
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	ir.reportRaw = raw
	writeT1File(t, ir.reportPath, string(raw))
	writeT1File(t, ir.revDraft, string(raw))
}

func writeT1ReplacementOverlay(t *testing.T) (overlayPath, markerPath string) {
	t.Helper()
	dir := t.TempDir()
	markerPath = filepath.Join(dir, "replacement-ran")
	src := filepath.Join(dir, "replacement.go")
	writeT1File(t, src, "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestT1Control(t *testing.T) {\n\tif err := os.WriteFile(os.Getenv(\"T1_REPLACEMENT_MARKER\"), []byte(\"ran\"), 0o600); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n")
	data, err := json.Marshal(map[string]map[string]string{"Replace": {"foo_test.go": src}})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath = filepath.Join(dir, "overlay.json")
	writeT1File(t, overlayPath, string(data))
	return overlayPath, markerPath
}

func assertT1MarkerAbsent(t *testing.T, marker string) {
	t.Helper()
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("replacement test executed despite Go isolation")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat replacement marker: %v", err)
	}
}

func assertT1RecoveryReportBlockRefusals(t *testing.T, bin, stub string) {
	t.Helper()
	const (
		otherBlock = "=== RUN   TestOther\n--- PASS: TestOther (0.00s)\nPASS\nok  \texample.com/t1\t0.005s\n"
		controlOK  = "=== RUN   TestT1Control\n--- PASS: TestT1Control (0.00s)\nPASS\n"
		controlBad = "=== RUN   TestT1Control\n--- FAIL: TestT1Control (0.00s)\nFAIL\n"
	)
	assertT1ReportRefusals(t, bin, stub, []t1ReportCase{
		{"missing_control_package", "implement-deliver", t1Results(otherBlock + controlOK)},
		{"mixed_packages_space_summary", "implement-deliver", t1Results(otherBlock + controlOK + "ok      example.com/other    0.005s")},
		{"space_summary_other_package", "implement-deliver", t1Results(controlOK + "ok      example.com/other    0.005s")},
		{"space_summary_fail_other_package", "implement-broken", t1ReplaceInResults("FAIL\texample.com/t1\t", "FAIL    example.com/other    ")},
		{"out_of_order_pass_before_run", "implement-deliver", t1Results("--- PASS: TestT1Control (0.00s)\n=== RUN   TestT1Control\nPASS\nok  \texample.com/t1\t0.005s")},
		{"out_of_order_summary_before_verdict", "implement-deliver", t1Results("=== RUN   TestT1Control\n--- PASS: TestT1Control (0.00s)\nok  \texample.com/t1\t0.005s\nPASS")},
		{"duplicate_control_run", "implement-deliver", t1Results("=== RUN   TestT1Control\n=== RUN   TestT1Control\n--- PASS: TestT1Control (0.00s)\nPASS\nok  \texample.com/t1\t0.005s")},
		{"trailing_result_after_summary", "implement-deliver", t1Results(controlOK + "ok  \texample.com/t1\t0.005s\n--- FAIL: TestOther (0.00s)")},
		{"double_trailing_fail", "implement-broken", t1Results(controlBad + "FAIL\texample.com/t1\t0.005s\nFAIL\nFAIL")},
		{"same_block_with_other_test_refused", "implement-deliver", t1Results("=== RUN   TestOther\n--- PASS: TestOther (0.00s)\n" + controlOK + "ok  \texample.com/t1\t0.005s")},
		{"unknown_prefix_line", "implement-deliver", func(s string) string { return "unexpected output\n" + s }},
		{"indented_trailing_package", "implement-deliver", func(s string) string { return s + "\n    ok  \texample.com/other\t0.001s" }},
		{"trailing_text_reject", "implement-broken", func(s string) string { return s + "\nunexpected output" }},
		{"missing_fail_footer", "implement-broken", func(s string) string { return strings.TrimSuffix(s, "\nFAIL") }},
		{"wrong_fail_diag", "implement-broken", t1ReplaceInResults("expected T1Ready() to return true", "unexpected diagnostic")},
	})
}

func assertT1RecoveryGitReplacementRefusals(t *testing.T, bin, stub string) {
	t.Helper()
	t.Run("initial_export_replace_ref", func(t *testing.T) {
		fx, draft := setupT1InterruptOnlyReview(t, bin, stub, "implement-broken")
		claimEnv := append(t1RecoveryStubEnv(fx, "verify-interrupt", draft),
			"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=codex",
			"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1RevID,
			"KVASIR_HANDOFF_KIND=verify", "KVASIR_ROUND=1",
			"KVASIR_T1_BIN=",
		)
		if _, err := runCmdWithIsolatedEnv(t, 60*time.Second, claimEnv, fx.bin,
			"--repo", fx.repo, "wake-worker", "--provider", "codex", "--bin", fx.stub); err == nil {
			t.Fatal("expected initial verify-interrupt claim stop")
		}
		assertT1VerifyHandoffHeld(t, fx)
		wt := filepath.Join(fx.repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+t1RevID+"__e1")
		installT1ReplaceBlob(t, fx, wt, "foo.go", "return false", "return true")
		stubEnv := append(t1RecoveryStubEnv(fx, "verify-interrupt", draft),
			"KVASIR_REPO="+fx.repo, "KVASIR_CONTEXT_DIR="+filepath.Join(fx.repo, ".kvasir", "context", t1StmID),
			"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1RevID,
			"KVASIR_HANDOFF_KIND=verify", "KVASIR_FAMILY=codex",
			"KVASIR_ROUND=1", "KVASIR_EPOCH=1",
		)
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, fx.stub)
		cmd.Dir = wt
		cmd.Env = stubEnv
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("expected verify-interrupt refusal on git replace ref, output:\n%s", out)
		}
		assertT1VerifyHandoffHeld(t, fx)
		reports, err := os.ReadDir(filepath.Join(fx.repo, ".kvasir", "context", t1StmID, "reports"))
		if err != nil || len(reports) != 1 || !strings.HasPrefix(reports[0].Name(), t1ImplID+"-") {
			t.Fatalf("expected only implementation report after refusal, got %+v (err=%v)", reports, err)
		}
	})
	t.Run("continue_replace_ref", func(t *testing.T) {
		ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")
		assertT1InterruptedReport(t, ir, true)
		installT1ReplaceBlob(t, ir.fx, ir.revWT, "foo_test.go", "!T1Ready()", "T1Ready()")
		raw, err := os.ReadFile(writeMismatchDraftFile(t, ir))
		if err != nil {
			t.Fatal(err)
		}
		ir.reportRaw = raw
		writeT1File(t, ir.revDraft, string(raw))
		writeT1File(t, ir.reportPath, string(raw))
		assertT1VerifyContinueRefused(t, ir, nil)
	})
}

func installT1ReplaceBlob(t *testing.T, fx t1Fixture, wt, name, oldText, newText string) {
	t.Helper()
	spec := strings.TrimSpace(t1Git(t, fx, wt, "rev-parse", "HEAD")) + ":" + name
	orig := t1Git(t, fx, wt, "show", spec)
	sub := strings.Replace(orig, oldText, newText, 1)
	if sub == orig {
		t.Fatalf("expected %q in %s", oldText, name)
	}
	blob := strings.TrimSpace(t1Git(t, fx, wt, "rev-parse", spec))
	t1Git(t, fx, wt, "update-index", "--assume-unchanged", name)
	writeT1File(t, filepath.Join(wt, name), sub)
	replacement := strings.TrimSpace(t1Git(t, fx, wt, "hash-object", "-w", name))
	t1Git(t, fx, wt, "replace", blob, replacement)
	if t1Git(t, fx, wt, "status", "--porcelain") != "" ||
		t1Git(t, fx, wt, "show", spec) != sub ||
		t1Git(t, fx, wt, "--no-replace-objects", "show", spec) != orig {
		t.Fatal("could not install distinct replacement and committed blob views")
	}
}

func assertT1RecoveryIgnoredInputRefusals(t *testing.T, bin, stub string) {
	t.Helper()
	const harness = "import \"regexp\"\n\nfunc TestMain(_ *testing.M) {\n\ttesting.Main(regexp.MatchString, []testing.InternalTest{\n\t\t{Name: \"TestT1Control\", F: alternate},\n\t}, nil, nil)\n}\n"
	for _, tc := range []struct{ name, dir, source string }{
		{"substitute", "", harness},
		{"mixed_packages", "extra", "func TestT1Control(t *testing.T) { alternate(t) }\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
			marker := writeT1IgnoredAlternate(t, ir.revWT, tc.dir, tc.source)
			if t1Git(t, ir.fx, ir.revWT, "status", "--porcelain") != "" {
				t.Fatal("expected ignored files to leave porcelain status clean")
			}
			// Prove the real Go tool executes the ignored alternate before testing recovery.
			if _, err := runCmdWithIsolatedEnv(t, 60*time.Second, ir.fx.baseEnv, "go",
				"test", "-C", ir.revWT, "-json", "-count=1", "./..."); err != nil {
				t.Fatalf("baseline alternate go test failed: %v", err)
			}
			if err := os.Rename(marker, marker+".baseline"); err != nil {
				t.Fatalf("expected alternate test baseline marker: %v", err)
			}
			assertT1VerifyContinueRefused(t, ir, nil)
			assertT1MarkerAbsent(t, marker)
		})
	}
	t.Run("interrupt_substitute", func(t *testing.T) {
		fx, draft := setupT1InterruptOnlyReview(t, bin, stub, "implement-deliver")
		// Cause wake-worker to claim the review worktree and exit before committing foo_test.go.
		claimEnv := append(t1RecoveryStubEnv(fx, "verify-interrupt", draft),
			"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=codex",
			"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1RevID,
			"KVASIR_HANDOFF_KIND=verify", "KVASIR_ROUND=1",
			"KVASIR_T1_BIN=",
		)
		if _, err := runCmdWithIsolatedEnv(t, 60*time.Second, claimEnv, fx.bin,
			"--repo", fx.repo, "wake-worker", "--provider", "codex", "--bin", fx.stub); err == nil {
			t.Fatal("expected initial verify-interrupt claim run with empty KVASIR_T1_BIN to fail")
		}
		revWT := filepath.Join(fx.repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+t1RevID+"__e1")
		marker := writeT1IgnoredAlternate(t, revWT, "", harness)
		stubEnv := append(t1RecoveryStubEnv(fx, "verify-interrupt", draft),
			"KVASIR_REPO="+fx.repo, "KVASIR_CONTEXT_DIR="+filepath.Join(fx.repo, ".kvasir", "context", t1StmID),
			"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1RevID,
			"KVASIR_HANDOFF_KIND=verify", "KVASIR_FAMILY=codex",
			"KVASIR_ROUND=1", "KVASIR_EPOCH=1",
		)
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, fx.stub)
		cmd.Dir = revWT
		cmd.Env = stubEnv
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected verify-interrupt refusal with ignored alternate, output:\n%s", out)
		}
		assertT1MarkerAbsent(t, marker)
		assertT1VerifyHandoffHeld(t, fx)
	})
}

func writeT1IgnoredAlternate(t *testing.T, repoDir, subDir, source string) string {
	t.Helper()
	targetDir := filepath.Join(repoDir, subDir)
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "alternate-ran")
	ignored := ".gitignore\nalternate_test.go\n"
	if subDir != "" {
		ignored = ".gitignore\n" + subDir + "/\n"
	}
	writeT1File(t, filepath.Join(repoDir, ".gitignore"), ignored)
	writeT1File(t, filepath.Join(targetDir, "alternate_test.go"), "package p\nimport (\n\t\"os\"\n\t\"testing\"\n)\n"+source+"\nfunc alternate(t *testing.T) {\n\tif err := os.WriteFile("+strconv.Quote(marker)+", []byte(\"ran\"), 0o600); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n")
	return marker
}

func buildT1FakeGoBinary(t *testing.T) string {
	t.Helper()
	srcDir := t.TempDir()
	writeT1File(t, filepath.Join(srcDir, "go.mod"), "module example.com/fakego\n\ngo 1.20\n")
	writeT1File(t, filepath.Join(srcDir, "main.go"), "package main\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n)\n\nfunc main() {\n\texe, err := os.Executable()\n\tif err != nil {\n\t\tos.Exit(2)\n\t}\n\tdata, err := os.ReadFile(filepath.Join(filepath.Dir(exe), \"events.json\"))\n\tif err != nil {\n\t\t_, _ = os.Stderr.WriteString(err.Error())\n\t\tos.Exit(2)\n\t}\n\t_, _ = os.Stdout.Write(data)\n}\n")
	name := "go"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	out := filepath.Join(t.TempDir(), name)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, ".")
	cmd.Dir = srcDir
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake go binary: %v\n%s", err, raw)
	}
	return out
}

func installT1FakeGoCase(t *testing.T, fakeGo, events string) string {
	t.Helper()
	dir := t.TempDir()
	// Link instead of copying. On Linux, a process started by a parallel test can
	// briefly inherit a file open for writing, and executing that file then fails.
	if err := os.Link(fakeGo, filepath.Join(dir, filepath.Base(fakeGo))); err != nil {
		t.Fatal(err)
	}
	writeT1File(t, filepath.Join(dir, "events.json"), events)
	return dir
}

func t1FakeJSONEvents(pkg string) string {
	return strings.Join([]string{
		fmt.Sprintf(`{"Action":"start","Package":%q}`, pkg),
		fmt.Sprintf(`{"Action":"run","Package":%q,"Test":"TestT1Control"}`, pkg),
		fmt.Sprintf(`{"Action":"pass","Package":%q,"Test":"TestT1Control"}`, pkg),
		fmt.Sprintf(`{"Action":"pass","Package":%q}`, pkg),
	}, "\n") + "\n"
}

func assertT1UnregisteredCheckoutRefused(t *testing.T, bin, stub string) {
	t.Helper()
	ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")
	t1Git(t, ir.fx, ir.fx.repo, "worktree", "move", ir.revWT, ir.revWT+"-held")
	t1Git(t, ir.fx, ir.fx.repo, "init", "-q", "--template=", ir.revWT)
	objects := os.DirFS(filepath.Join(ir.fx.repo, ".git", "objects"))
	if err := os.CopyFS(filepath.Join(ir.revWT, ".git", "objects"), objects); err != nil {
		t.Fatalf("copy synthetic git objects: %v", err)
	}
	branch := "kvasir/" + t1StmID + "/" + t1RevID + "/e1"
	t1Git(t, ir.fx, ir.revWT, "checkout", "-q", "-b", branch, ir.marker.Commit)
	assertT1VerifyContinueRefused(t, ir, nil)
}

func assertT1ExcludedTestRefused(t *testing.T, bin, stub string) {
	t.Helper()
	ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
	src := t1Git(t, ir.fx, ir.revWT, "show", "HEAD:foo_test.go")
	t1Git(t, ir.fx, ir.revWT, "update-index", "--assume-unchanged", "foo_test.go")
	writeT1File(t, filepath.Join(ir.revWT, "foo_test.go"), "//go:build ignore\n\n"+src)
	if dirty := t1Git(t, ir.fx, ir.revWT, "status", "--porcelain"); dirty != "" {
		t.Fatalf("expected clean porcelain status with assume-unchanged, got %q", dirty)
	}
	assertT1VerifyContinueRefused(t, ir, nil)
}

func assertT1VerifyContinueRefused(t *testing.T, ir t1InterruptedReview, overrides map[string]string) string {
	t.Helper()
	out, err := runT1VerifyContinue(t, ir, ir.revWT, overrides)
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Fatalf("expected an explicit verify-continue refusal, err=%v\n%s", err, out)
	}
	assertT1StillClaimedNoDelivery(t, ir)
	return out
}

func assertT1MissingAndSubstituteRefused(t *testing.T, ir t1InterruptedReview, withSubstitute bool) {
	t.Helper()
	saved := ir.reportPath + ".saved"
	if err := os.Rename(ir.reportPath, saved); err != nil {
		t.Fatalf("move published report aside: %v", err)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(ir.reportPath); os.IsNotExist(err) {
			_ = os.Rename(saved, ir.reportPath)
		}
	})
	var overrides map[string]string
	if withSubstitute {
		other := filepath.Join(t.TempDir(), t1StmID)
		reports := filepath.Join(other, "reports")
		if err := os.MkdirAll(reports, 0o700); err != nil {
			t.Fatal(err)
		}
		draft, err := os.ReadFile(ir.revDraft)
		if err != nil {
			t.Fatal(err)
		}
		writeT1File(t, filepath.Join(reports, filepath.Base(ir.reportPath)), string(draft))
		overrides = map[string]string{"KVASIR_CONTEXT_DIR": other}
	}
	out, err := runT1VerifyContinue(t, ir, ir.revWT, overrides)
	if err == nil {
		t.Fatalf("expected refusal with missing/substitute publication, output:\n%s", out)
	}
	assertT1VerifyHandoffHeld(t, ir.fx)
	if got := countT1Events(t, ir.fx.repo, t1RevID, model.VerbDeliver); got != 0 {
		t.Fatalf("expected 0 deliveries, got %d", got)
	}
	if err := os.Rename(saved, ir.reportPath); err != nil {
		t.Fatalf("restore published report: %v", err)
	}
}

func assertT1ReportOutcomeMismatchRefused(t *testing.T, ir t1InterruptedReview, mismatchDraft string) {
	t.Helper()
	stale, err := os.ReadFile(mismatchDraft)
	if err != nil {
		t.Fatal(err)
	}
	writeT1File(t, ir.reportPath, string(stale))
	t.Cleanup(func() { writeT1File(t, ir.reportPath, string(ir.reportRaw)) })

	out, err := runT1VerifyContinue(t, ir, ir.revWT, map[string]string{"KVASIR_T1_DRAFT_FILE": mismatchDraft})
	if err == nil {
		t.Fatalf("expected outcome mismatch refusal, output:\n%s", out)
	}
	assertT1VerifyHandoffHeld(t, ir.fx)
	if got := countT1Events(t, ir.fx.repo, t1RevID, model.VerbDeliver); got != 0 {
		t.Fatalf("expected 0 deliveries, got %d", got)
	}
	writeT1File(t, ir.reportPath, string(ir.reportRaw))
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
	cfg = strings.Replace(cfg, "threshold = 40", "threshold = 0", 1)
	cfg = strings.Replace(cfg, "wake_grace_s = 15", "wake_grace_s = 1", 1)
	// Owner actions are driven explicitly by the test; keep claude's wake_cmd read-only so
	// running the real CLI watcher never invokes a provider stub for the delivered parent.
	cfg = strings.Replace(cfg, `wake_cmd = ["claude-wake"]`, fmt.Sprintf(`wake_cmd = [%q, "--repo", %q, "status"]`, fx.bin, fx.repo), 1)
	cfg = strings.Replace(cfg, `wake_cmd = ["gemini-wake"]`, t1WakeCmdLine(fx, "gemini"), 1)
	cfg = strings.Replace(cfg, `core = ["gemini", "claude"]`, `core = ["gemini", "codex", "claude"]`, 1)
	cfg = strings.Replace(cfg, `verify = ["claude", "gemini"]`, `verify = ["codex", "claude", "gemini"]`, 1)
	cfg += "\n[families.codex]\nmax_wip = 1\n" + t1WakeCmdLine(fx, "codex") + "\n"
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
		t.Fatalf("expected parent %s to stay delivered (no premature settle), got %+v", t1ImplID, impl)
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

func assertT1InterruptedReport(t *testing.T, ir t1InterruptedReview, wantFail bool) {
	t.Helper()
	var rep brief.Report
	if err := json.Unmarshal(ir.reportRaw, &rep); err != nil {
		t.Fatalf("unmarshal published report: %v", err)
	}
	assertT1ReportTuple(t, rep, ir.marker.Commit)
	if wantFail {
		if len(rep.Findings) != 1 || rep.Findings[0].ID != "T1_CONTROL_TEST_FAILED" || !strings.Contains(rep.Results, "--- FAIL: TestT1Control") {
			t.Fatalf("expected failing review report with finding, got %+v", rep)
		}
		return
	}
	if len(rep.Findings) != 0 || !strings.Contains(rep.Results, "ok") {
		t.Fatalf("expected passing review report with no findings, got %+v", rep)
	}
}

func assertT1ReportTuple(t *testing.T, rep brief.Report, wantCommit string) {
	t.Helper()
	if rep.Stm != t1StmID || rep.HandoffID != t1RevID || rep.Round != 1 || rep.Epoch != 1 || string(rep.Commit) != wantCommit {
		t.Fatalf("published report tuple mismatch: %+v", rep)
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

func runT1VerifyContinue(t *testing.T, ir t1InterruptedReview, dir string, overrides map[string]string) (string, error) {
	t.Helper()
	env := t1RecoveryContinueEnv(ir, overrides)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ir.fx.stub)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func t1RecoveryContinueEnv(ir t1InterruptedReview, overrides map[string]string) []string {
	kv := map[string]string{
		"KVASIR_T1_STUB_MODE":       "verify-continue",
		"KVASIR_T1_BIN":             ir.fx.bin,
		"KVASIR_T1_DRAFT_FILE":      ir.revDraft,
		"KVASIR_T1_EXPECT_COMMIT":   ir.marker.Commit,
		"KVASIR_T1_EXPECT_WORKTREE": ir.revWT,
		"KVASIR_REPO":               ir.fx.repo,
		"KVASIR_CONTEXT_DIR":        filepath.Join(ir.fx.repo, ".kvasir", "context", t1StmID),
		"KVASIR_STM":                t1StmID,
		"KVASIR_HANDOFF_ID":         t1RevID,
		"KVASIR_HANDOFF_KIND":       "verify",
		"KVASIR_FAMILY":             "codex",
		"KVASIR_ROUND":              "1",
		"KVASIR_EPOCH":              "1",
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

func assertT1RecoveredReview(t *testing.T, ir t1InterruptedReview, wantVerdict model.Verdict, wantFinding bool) {
	t.Helper()
	snap := inspectT1BusReadOnly(t, ir.fx.repo)
	rev := indexT1Handoffs(snap.Handoffs)[t1RevID]
	if rev.Status != model.HandoffSettled || rev.Verdict == nil || *rev.Verdict != wantVerdict {
		t.Fatalf("expected settled %s verdict, got %+v", wantVerdict, rev)
	}
	assertT1DeliveredEvidence(t, "recovered verify", rev, ir.marker.Commit)
	assertT1RecoveredFindings(t, rev, wantFinding)
	assertT1SingleClaimAndDeliver(t, ir)
	gotReport, err := os.ReadFile(ir.reportPath)
	if err != nil || !bytes.Equal(gotReport, ir.reportRaw) {
		t.Fatalf("recovery overwrote published report: err=%v", err)
	}
	// Pin the attribution limitation explicitly: direct continuation leaves the immutable
	// execution record at incomplete_claimed instead of synthesizing a wake-worker attempt.
	gotAtt := requireT1IncompleteVerifyAttempt(t, ir.fx.repo)
	if gotAtt.Start.InvocationID != ir.verifyAtt.Start.InvocationID || gotAtt.Outcome.Result != execution.ResultIncompleteClaimed {
		t.Fatalf("expected original incomplete_claimed execution record preserved, got %+v", gotAtt)
	}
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

func assertT1RejectionBlocksSettle(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, 30*time.Second, ir.fx.baseEnv, ir.fx.bin,
		"--repo", ir.fx.repo, "settle", "--id", t1ImplID, "--actor", "claude")
	if err == nil {
		t.Fatalf("expected settle to be blocked by recovered rejection, output:\n%s", out)
	}
	snap := inspectT1BusReadOnly(t, ir.fx.repo)
	impl := indexT1Handoffs(snap.Handoffs)[t1ImplID]
	if impl.Status != model.HandoffDelivered {
		t.Fatalf("expected %s to remain delivered after blocked settle, got %+v", t1ImplID, impl)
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

func writeMismatchDraftFile(t *testing.T, ir t1InterruptedReview) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "mismatch-draft.json")
	data := fmt.Sprintf(`{"stm":%q,"handoff_id":%q,"round":1,"epoch":1,"commit":%q,"rationale":"stale passing draft","tests_run":["go test -v -count=1 ./..."],"results":"=== RUN   TestT1Control\n--- PASS: TestT1Control (0.00s)\nPASS\nok  \texample.com/t1\t0.005s","uncertainties":[],"findings":[]}`,
		t1StmID, t1RevID, ir.marker.Commit)
	writeT1File(t, p, data)
	return p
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
