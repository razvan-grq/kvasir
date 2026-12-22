package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

func TestT1RecoveryR5Transcript(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	const other = "=== RUN   TestOther\n--- PASS: TestOther (0.00s)\n"
	for _, tc := range []struct {
		name, mode, before, after string
	}{
		{"second_test", "implement-deliver", other, ""},
		{"unknown_line", "implement-deliver", "unexpected output\n", ""},
		{"trailing_package", "implement-deliver", "", "\n    ok  \texample.com/other\t0.001s"},
		{"trailing_text", "implement-broken", "", "\nunexpected output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir := setupT1InterruptedReview(t, bin, stub, tc.mode)
			assertT1InterruptedReport(t, ir, tc.mode == "implement-broken")
			// Keep the real control block, tuple, findings and draft agreement.
			results := readT1Draft(t, ir.reportPath).Results
			rewriteT1ReportResults(t, &ir, tc.before+results+tc.after)
			assertR2Refusal(t, ir, nil)
		})
	}
}

func TestT1RecoveryR5Decisions(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	for _, tc := range []struct {
		mode string
		want model.Verdict
	}{
		{"implement-broken", model.VerdictReject},
		{"implement-deliver", model.VerdictApprove},
	} {
		t.Run(string(tc.want), func(t *testing.T) {
			goenv := filepath.Join(t.TempDir(), "goenv")
			writeT1File(t, goenv, "GOFLAGS=-skip=^TestT1Control$\n")
			fx, draft := setupT1InterruptOnlyReview(t, bin, stub, tc.mode)
			out, err := wakeR5Reviewer(t, fx, draft, "GOENV="+goenv, "GOWORK="+goenv+".missing", "GOARCH=invalid")
			if err == nil || !strings.Contains(out, "INCOMPLETE_TURN") {
				t.Fatalf("expected a clean interrupted reviewer exit, got %v", err)
			}
			ir := readR5Publication(t, fx, draft, out)
			ir.verifyAtt = assertT1VerifyInterruptedState(t, fx, ir.marker, ir.revWT)
			assertT1FreshWatcherNoReplay(t, fx, draft, ir.marker, ir.reportPath, ir.reportRaw, ir.verifyAtt)
			reject := tc.want == model.VerdictReject
			assertT1InterruptedReport(t, ir, reject)
			assertR2HeldReview(t, ir)
			assertR2SettleConflict(t, ir.fx, "ready or claimed")
			assertR2Refusal(t, ir, map[string]string{"KVASIR_EPOCH": "2"})
			if !reject {
				checkR5ResultPackage(t, ir)
			}
			_, err = runT1VerifyContinue(t, ir, ir.revWT, map[string]string{
				"GOENV": goenv, "GOWORK": goenv + ".missing", "GOARCH": "invalid",
			})
			if err != nil {
				t.Fatalf("isolated continuation failed: %v", err)
			}
			assertT1RecoveredReview(t, ir, tc.want, reject)
			requireR1ReviewerAction(t, ir, tc.want)
			requireR1UnchangedAttempt(t, ir)
			if reject {
				assertR2SettleConflict(t, ir.fx, "review gate unsatisfied")
				return
			}
			t1MustRunOK(t, ir.fx, "settle", "--id", t1ImplID, "--actor", "claude")
			t1Git(t, ir.fx, ir.fx.repo, "checkout", "--detach", "HEAD")
			t1MustRunOK(t, ir.fx, "land", "--stm", t1StmID, "--actor", "claude")
			assertT1ControlRefsAndState(t, ir.fx, ir.implDraft.Commit, ir.marker.Commit)
		})
	}
}

// Inject Go settings at the reviewer boundary, after the implementation has
// been delivered. Neither the first run nor the rerun may inherit them.
func wakeR5Reviewer(t *testing.T, fx t1Fixture, draft string, settings ...string) (string, error) {
	t.Helper()
	env := append(t1RecoveryStubEnv(fx, "verify-interrupt", draft),
		"KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=codex",
		"KVASIR_STM="+t1StmID, "KVASIR_HANDOFF_ID="+t1RevID,
		"KVASIR_HANDOFF_KIND=verify", "KVASIR_ROUND=1",
	)
	return runCmdWithIsolatedEnv(t, time.Minute, append(env, settings...), fx.bin,
		"--repo", fx.repo, "wake-worker", "--provider", "codex", "--bin", fx.stub)
}

func readR5Publication(t *testing.T, fx t1Fixture, draft, out string) t1InterruptedReview {
	t.Helper()
	marker := requireT1ReadyMarker(t, fx, out)
	report := filepath.Join(fx.repo, ".kvasir", "context", t1StmID, "reports", t1RevID+"-r1-e1-"+marker.Commit+".json")
	raw, err := os.ReadFile(report)
	if err != nil {
		t.Fatal("missing publication for interrupted reviewer")
	}
	wt := filepath.Join(fx.repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+t1RevID+"__e1")
	impl := indexT1Handoffs(inspectT1BusReadOnly(t, fx.repo).Handoffs)[t1ImplID]
	return t1InterruptedReview{
		fx: fx, marker: marker, revWT: wt, revDraft: draft,
		reportPath: report, reportRaw: raw, implDraft: t1DraftReport{Commit: string(deref(impl.DeliveredCommit))},
	}
}

func checkR5ResultPackage(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	// Only the individual pass event loses its package. The run and the
	// package-level pass are still for example.com/t1.
	const result = `"Action":"pass","Package":"example.com/t1","Test":"TestT1Control"`
	events := t1FakeJSONEvents("example.com/t1")
	if strings.Count(events, result) != 1 {
		t.Fatal("expected exactly one control pass event")
	}
	fake := buildT1FakeGoBinary(t)
	for _, pkg := range []string{"example.com/other", ""} {
		changed := strings.Replace(result, "example.com/t1", pkg, 1)
		dir := installT1FakeGoCase(t, fake, strings.Replace(events, result, changed, 1))
		path := dir + string(os.PathListSeparator) + os.Getenv("PATH")
		out, err := runT1VerifyContinue(t, ir, ir.revWT, map[string]string{"PATH": path})
		if err == nil || !strings.Contains(out, "inconclusive rerun evidence") {
			t.Fatalf("expected inconclusive rerun for result package %q, got %v", pkg, err)
		}
		assertT1StillClaimedNoDelivery(t, ir)
	}
}

func TestT1RecoveryR5InitialExport(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	fx, draft := setupT1InterruptOnlyReview(t, bin, stub, "implement-broken")
	// As in interrupt_substitute, stop after the fixture's wake-worker
	// creates the checkout but before the reviewer commits its test.
	if _, err := wakeR5Reviewer(t, fx, draft, "KVASIR_T1_BIN="); err == nil {
		t.Fatal("expected reviewer setup to stop before the test commit")
	}
	assertT1VerifyHandoffHeld(t, fx)
	wt := filepath.Join(fx.repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+t1RevID+"__e1")
	ir := t1InterruptedReview{fx: fx, revWT: wt, revDraft: draft}
	replaceR5Blob(t, ir, "foo.go", "return false", "return true")
	// Reuse the direct launcher with the initial review mode and held tuple.
	out, err := runT1VerifyContinue(t, ir, wt, map[string]string{
		"KVASIR_T1_STUB_MODE": "verify-interrupt", "KVASIR_T1_READY_FILE": fx.ready,
	})
	assertT1VerifyHandoffHeld(t, fx)
	if err != nil {
		// A reviewer may refuse before publishing any test result.
		if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
			t.Fatalf("expected a reviewer refusal, got %v", err)
		}
		reports, err := os.ReadDir(filepath.Join(fx.repo, ".kvasir", "context", t1StmID, "reports"))
		if err != nil || len(reports) != 1 || !strings.HasPrefix(reports[0].Name(), t1ImplID+"-") {
			t.Fatal("expected only the implementation report after refusal")
		}
		return
	}
	ir = readR5Publication(t, fx, draft, out)
	parent := strings.TrimSpace(t1Git(t, fx, wt, "rev-parse", "HEAD^"))
	committed := t1Git(t, fx, wt, "--no-replace-objects", "show", ir.marker.Commit+":foo.go")
	if parent != ir.implDraft.Commit || !strings.Contains(committed, "return false") {
		t.Fatal("expected the review commit to retain the broken implementation")
	}
	assertT1InterruptedReport(t, ir, true)
}

func TestT1RecoveryR5CommittedControl(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")
	assertT1InterruptedReport(t, ir, true)
	replaceR5Blob(t, ir, "foo_test.go", "!T1Ready()", "T1Ready()")
	// A passing report for this tuple contradicts the actual commit.
	raw, err := os.ReadFile(writeMismatchDraftFile(t, ir))
	if err != nil {
		t.Fatal("could not read substitute report")
	}
	ir.reportRaw = raw
	writeT1File(t, ir.revDraft, string(raw))
	writeT1File(t, ir.reportPath, string(raw))
	assertR2Refusal(t, ir, nil)
}

// Make the disposable checkout and ordinary git show agree on different
// bytes without changing the commit or its original blob.
func replaceR5Blob(t *testing.T, ir t1InterruptedReview, name, old, updated string) {
	t.Helper()
	git := func(args ...string) string { return t1Git(t, ir.fx, ir.revWT, args...) }
	spec := strings.TrimSpace(git("rev-parse", "HEAD")) + ":" + name
	original := git("show", spec)
	substitute := strings.Replace(original, old, updated, 1)
	if substitute == original {
		t.Fatal("expected the original fixture assertion or implementation")
	}
	blob := strings.TrimSpace(git("rev-parse", spec))
	git("update-index", "--assume-unchanged", name)
	writeT1File(t, filepath.Join(ir.revWT, name), substitute)
	replacement := strings.TrimSpace(git("hash-object", "-w", name))
	git("replace", blob, replacement)
	if git("status", "--porcelain") != "" || git("show", spec) != substitute ||
		git("--no-replace-objects", "show", spec) != original {
		t.Fatal("could not establish distinct local and committed contents")
	}
}
