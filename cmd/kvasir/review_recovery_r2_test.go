package main

import (
	"encoding/json/v2"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestT1RecoveryR2Decision(t *testing.T) {
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	for _, tc := range []struct {
		implementation string
		verdict        model.Verdict
	}{
		{"implement-broken", model.VerdictReject},
		{"implement-deliver", model.VerdictApprove},
	} {
		t.Run(string(tc.verdict), func(t *testing.T) {
			path, want := armT1CallerEnvSentinels(t)
			t.Setenv("GOFLAGS", "-run=^$")
			ir := setupT1InterruptedReview(t, bin, stub, tc.implementation)
			assertT1InterruptedReport(t, ir, tc.verdict == model.VerdictReject)
			assertR2HeldReview(t, ir)
			assertR2SettleConflict(t, ir.fx, "ready or claimed")

			// A fresh watcher, wrong assignment and broken test command must all
			// leave the same reviewer free to continue with the original evidence.
			before := captureT1State(t, ir.fx, ir.revDraft)
			t1MustRunOK(t, ir.fx, "watch", "--once")
			assertR2Refusal(t, ir, map[string]string{"KVASIR_HANDOFF_ID": t1ImplID})
			assertR2Refusal(t, ir, map[string]string{"GOFLAGS": "-mod=invalid"})
			if !maps.Equal(before, captureT1State(t, ir.fx, ir.revDraft)) {
				t.Fatal("watch or refused continuation changed the interrupted state")
			}

			assertR2Delivery(t, ir, tc.verdict)
			assertT1SentinelIntact(t, path, want)
			if tc.verdict == model.VerdictReject {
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

func assertR2HeldReview(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	actual, err := os.Stat(ir.marker.Worktree)
	if err != nil {
		t.Fatal("interrupted reviewer directory is missing")
	}
	expected, err := os.Stat(ir.revWT)
	if err != nil || !os.SameFile(actual, expected) {
		t.Fatal("interrupted reviewer ran outside the claimed worktree")
	}
	parent := strings.TrimSpace(t1Git(t, ir.fx, ir.revWT, "rev-parse", "HEAD^"))
	if parent != ir.implDraft.Commit || ir.verifyAtt.Start.Stm != t1StmID {
		t.Fatal("interrupted review does not match the delivered parent and stimulus")
	}
	if got := strings.TrimSpace(t1Git(t, ir.fx, ir.revWT, "diff", "--name-status", parent, "HEAD")); got != "A\tfoo_test.go" {
		t.Fatal("review must add only the regression test")
	}
}

func assertR2SettleConflict(t *testing.T, fx t1Fixture, reason string) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, 30*time.Second, fx.baseEnv, fx.bin,
		"--repo", fx.repo, "--json", "settle", "--id", t1ImplID, "--actor", "claude")
	exit, ok := errors.AsType[*exec.ExitError](err)
	var resp jsonErrorEnvelope
	if !ok || exit.ExitCode() != bus.ExitConflict || json.Unmarshal([]byte(out), &resp) != nil ||
		resp.Error.Code != "KV-18" || !strings.Contains(resp.Error.Message, reason) {
		t.Fatalf("expected KV-18 settlement refusal for %q", reason)
	}
	impl := indexT1Handoffs(inspectT1BusReadOnly(t, fx.repo).Handoffs)[t1ImplID]
	if impl.Status != model.HandoffDelivered || !impl.RequiresVerify || impl.FailedSettleHead != nil {
		t.Fatal("review gate did not preserve the delivered parent")
	}
	assertT1TargetUnchanged(t, fx)
}

func assertR2Delivery(t *testing.T, ir t1InterruptedReview, verdict model.Verdict) {
	t.Helper()
	diagnostics := len(listDiagFiles(t, ir.fx.repo))
	if _, err := runT1VerifyContinue(t, ir, ir.revWT, nil); err != nil {
		t.Fatalf("valid continuation failed with %v", err)
	}
	assertT1RecoveredReview(t, ir, verdict, verdict == model.VerdictReject)
	rev := indexT1Handoffs(inspectT1BusReadOnly(t, ir.fx.repo).Handoffs)[t1RevID]
	if rev.ClaimedBy == nil || *rev.ClaimedBy != "codex" || rev.Round != 1 || rev.ClaimEpoch != 1 {
		t.Fatal("reviewer identity changed on delivery")
	}
	if !reflect.DeepEqual(ir.verifyAtt, requireT1IncompleteVerifyAttempt(t, ir.fx.repo)) ||
		len(listDiagFiles(t, ir.fx.repo)) != diagnostics {
		t.Fatal("direct continuation changed adapter attribution")
	}
	assertJSONOK(t, t1MustRunOK(t, ir.fx, "--json", "doctor"))
}

func assertR2Refusal(t *testing.T, ir t1InterruptedReview, overrides map[string]string) {
	t.Helper()
	_, err := runT1VerifyContinue(t, ir, ir.revWT, overrides)
	if n := countT1Events(t, ir.fx.repo, t1RevID, model.VerbDeliver); n != 0 {
		rev := indexT1Handoffs(inspectT1BusReadOnly(t, ir.fx.repo).Handoffs)[t1RevID]
		t.Fatalf("expected no reviewer delivery, got %d with verdict %q", n, deref(rev.Verdict))
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Fatal("expected an explicit stub refusal")
	}
	assertT1StillClaimedNoDelivery(t, ir)
}

func TestT1RecoveryR2Refusals(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	t.Run("unregistered_checkout", func(t *testing.T) {
		ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")
		// Keep the real linked checkout, then reproduce its path, branch and
		// commit in a separate local repository without a remote.
		t1Git(t, ir.fx, ir.fx.repo, "worktree", "move", ir.revWT, ir.revWT+"-held")
		t1Git(t, ir.fx, ir.fx.repo, "init", "-q", "--template=", ir.revWT)
		objects := os.DirFS(filepath.Join(ir.fx.repo, ".git", "objects"))
		if err := os.CopyFS(filepath.Join(ir.revWT, ".git", "objects"), objects); err != nil {
			t.Fatal("could not copy synthetic Git objects")
		}
		branch := "kvasir/" + t1StmID + "/" + t1RevID + "/e1"
		t1Git(t, ir.fx, ir.revWT, "checkout", "-q", "-b", branch, ir.marker.Commit)
		if got := strings.TrimSpace(t1Git(t, ir.fx, ir.revWT, "rev-parse", "HEAD")); got != ir.marker.Commit {
			t.Fatal("replacement checkout did not reproduce the interrupted HEAD")
		}
		assertR2Refusal(t, ir, nil)
	})
	t.Run("failed_report", func(t *testing.T) {
		ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
		var rep brief.Report
		if err := json.Unmarshal(ir.reportRaw, &rep); err != nil {
			t.Fatal(err)
		}
		// A build failure has no individual assertion or "--- FAIL:" line.
		rep.Results = "FAIL\texample.com/t1 [build failed]\nFAIL"
		raw, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		ir.reportRaw = raw
		writeT1File(t, ir.reportPath, string(raw))
		writeT1File(t, ir.revDraft, string(raw))
		assertR2Refusal(t, ir, nil)
	})
	t.Run("excluded_test", func(t *testing.T) {
		ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
		// A clean porcelain status and a matching test name do not establish
		// that Go compiled or ran the committed regression.
		src := t1Git(t, ir.fx, ir.revWT, "show", "HEAD:foo_test.go")
		t1Git(t, ir.fx, ir.revWT, "update-index", "--assume-unchanged", "foo_test.go")
		writeT1File(t, filepath.Join(ir.revWT, "foo_test.go"), "//go:build ignore\n\n"+src)
		if t1Git(t, ir.fx, ir.revWT, "status", "--porcelain") != "" {
			t.Fatal("expected a clean porcelain status despite the excluded test")
		}
		out, err := runCmdWithIsolatedEnv(t, 60*time.Second, ir.fx.baseEnv, "go",
			"test", "-C", ir.revWT, "-count=1", "./...")
		if err != nil || !strings.Contains(out, "[no test files]") {
			t.Fatal("expected a successful Go command with no tests")
		}
		assertR2Refusal(t, ir, nil)
	})
}
