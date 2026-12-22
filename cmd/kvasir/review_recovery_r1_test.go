package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestT1RecoveryR1CallerIsolation(t *testing.T) {
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")

	t.Run("git_routing", func(t *testing.T) {
		path, want := armT1CallerEnvSentinels(t)
		ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")
		assertT1InterruptedReport(t, ir, true)
		assertT1SentinelIntact(t, path, want)
	})
	t.Run("no_user_config_home", func(t *testing.T) {
		// The fixture provides its own home on all three supported platforms.
		for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "APPDATA"} {
			t.Setenv(key, "")
		}
		ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")
		assertT1InterruptedReport(t, ir, true)
	})
}

func TestT1RecoveryR1UnpublishedSubstitute(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
	assertT1InterruptedReport(t, ir, false)

	// First check the missing publication in the disposable repository.
	if err := os.Rename(ir.reportPath, ir.reportPath+".saved"); err != nil {
		t.Fatal("could not move the fixture report aside")
	}
	requireR1Refusal(t, ir, nil)

	// Change only the context root. The draft has the right tuple and evidence
	// but copying it into another directory does not publish it to this repo.
	other := filepath.Join(t.TempDir(), t1StmID)
	reports := filepath.Join(other, "reports")
	if err := os.MkdirAll(reports, 0o700); err != nil {
		t.Fatal("could not create substitute context")
	}
	draft, err := os.ReadFile(ir.revDraft)
	if err != nil {
		t.Fatal("could not read interrupted reviewer draft")
	}
	writeT1File(t, filepath.Join(reports, filepath.Base(ir.reportPath)), string(draft))
	requireR1Refusal(t, ir, map[string]string{"KVASIR_CONTEXT_DIR": other})
}

func requireR1Refusal(t *testing.T, ir t1InterruptedReview, overrides map[string]string) {
	t.Helper()
	_, err := runT1VerifyContinue(t, ir, ir.revWT, overrides)
	if n := countT1Events(t, ir.fx.repo, t1RevID, model.VerbDeliver); n != 0 {
		rev := indexT1Handoffs(inspectT1BusReadOnly(t, ir.fx.repo).Handoffs)[t1RevID]
		t.Fatalf("invalid continuation recorded verdict %q (delivery count %d)", deref(rev.Verdict), n)
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Fatalf("expected a refusal from the reviewer process, got %v", err)
	}
	assertT1VerifyHandoffHeld(t, ir.fx)
}

func TestT1RecoveryR1ReviewerDecision(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	for _, tc := range []struct {
		mode    string
		verdict model.Verdict
	}{
		{"implement-broken", model.VerdictReject},
		{"implement-deliver", model.VerdictApprove},
	} {
		t.Run(string(tc.verdict), func(t *testing.T) {
			ir := setupT1InterruptedReview(t, bin, stub, tc.mode)
			reject := tc.verdict == model.VerdictReject
			assertT1InterruptedReport(t, ir, reject)
			held, err := os.Stat(ir.revWT)
			marked, markerErr := os.Stat(ir.marker.Worktree)
			if err != nil || markerErr != nil || !os.SameFile(held, marked) {
				t.Fatal("interrupted reviewer ran outside the held worktree")
			}
			requireR1SettleGate(t, ir.fx, "review is ready or claimed")

			// A regular file cannot hold Go's temporary build directory, even
			// as root. A tool failure proves neither decision on a fresh run.
			requireR1Refusal(t, ir, map[string]string{"GOTMPDIR": ir.revDraft})
			assertT1StillClaimedNoDelivery(t, ir)
			if _, err := runT1VerifyContinue(t, ir, ir.revWT, nil); err != nil {
				t.Fatalf("valid continuation failed: %v", err)
			}
			assertT1RecoveredReview(t, ir, tc.verdict, reject)
			requireR1UnchangedAttempt(t, ir)
			requireR1ReviewerAction(t, ir, tc.verdict)
			if reject {
				requireR1SettleGate(t, ir.fx, "review gate unsatisfied")
			}
		})
	}
}

func requireR1SettleGate(t *testing.T, fx t1Fixture, reason string) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, 30*time.Second, fx.baseEnv, fx.bin,
		"--repo", fx.repo, "--json", "settle", "--id", t1ImplID, "--actor", "claude")
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != bus.ExitConflict {
		t.Fatalf("expected a settlement conflict, got %v", err)
	}
	assertJSONErrorCodeAndFix(t, out, "KV-18", "")
	if !strings.Contains(out, reason) {
		t.Fatalf("expected KV-18 settlement refusal for %q", reason)
	}
	assertT1TargetUnchanged(t, fx)
}

func requireR1UnchangedAttempt(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	// Direct continuation only changes the bus. It cannot retroactively
	// attribute the new decision to the interrupted execution.
	attempt := requireT1IncompleteVerifyAttempt(t, ir.fx.repo)
	if attempt.Start.Stm != t1StmID || !reflect.DeepEqual(attempt, ir.verifyAtt) {
		t.Fatal("direct continuation changed the interrupted execution record")
	}
}

func requireR1ReviewerAction(t *testing.T, ir t1InterruptedReview, verdict model.Verdict) {
	t.Helper()
	action := t1StatusViewJSON(t, ir.fx).Progress.LastAction
	if action == nil || action.Verb != model.VerbDeliver || action.Stm != t1StmID || action.HandoffID != t1RevID {
		t.Fatal("missing reviewer delivery in CLI status")
	}
	if action.Actor != "codex" || action.Round != 1 || action.Epoch != 1 || action.Verdict != verdict {
		t.Fatal("delivery did not preserve the interrupted reviewer identity and decision")
	}
	args := []string{
		"--json", "context", "match-report", "--stm", t1StmID, "--id", t1RevID,
		"--round", "1", "--epoch", "1", "--commit", ir.marker.Commit,
	}
	if verdict == model.VerdictReject {
		args = append(args, "--allow-prior-rejection")
	}
	assertJSONOK(t, t1MustRunOK(t, ir.fx, args...))
}
