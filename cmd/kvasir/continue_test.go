package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestContinueUsesConfiguredLauncher(t *testing.T) {
	for _, cmd := range [][]string{nil, {"custom-script", "wake-worker"}, {"kvasir", "--repo", t.TempDir(), "wake-worker"}, {"kvasir", "status"}, {"kvasir", "wake-worker", "--invalid"}} {
		if _, _, err := continuationProvider(t.TempDir(), "claude", cmd); err == nil {
			t.Errorf("accepted %v", cmd)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The shell passes a bare name for a command found on PATH. The absolute
	// launcher must match the running binary, not a file in the working directory.
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = []string{"kvasir"}
	for _, bin := range []string{"kvasir", exe} {
		cmd := []string{bin, "wake-worker", "--bin", "scoped", "--tier", "2"}
		p, o, err := continuationProvider(t.TempDir(), "claude", cmd)
		if err != nil || p.Binary() != "scoped" || o.Tier != 2 {
			t.Fatalf("%s: launcher changed: %v %+v", bin, err, o)
		}
	}
}

// Drive the real adapter with the same interrupted-review fixtures that
// demonstrate the attribution gap when the stub is launched directly.
func TestContinueInterruptedReviewer(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	for _, tc := range []struct {
		mode    string
		verdict model.Verdict
	}{{"implement-broken", model.VerdictReject}, {"implement-deliver", model.VerdictApprove}} {
		t.Run(tc.mode, func(t *testing.T) {
			ir := setupT1InterruptedReview(t, bin, stub, tc.mode)
			exerciseContinuation(t, ir)
			rev := indexT1Handoffs(inspectT1BusReadOnly(t, ir.fx.repo).Handoffs)[t1RevID]
			if rev.Verdict == nil || *rev.Verdict != tc.verdict {
				t.Fatalf("expected %s, got %+v", tc.verdict, rev)
			}
			assertT1SingleClaimAndDeliver(t, ir)
			assertT1RecoveredFindings(t, rev, tc.verdict == model.VerdictReject)
			if tc.verdict == model.VerdictReject {
				assertT1RejectionBlocksSettle(t, ir)
			}
			assertContinuationLedger(t, ir)
		})
	}
}

func exerciseContinuation(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	digest := fmt.Sprintf("%x", sha256.Sum256(ir.reportRaw))
	run := func(hash string, ok bool) {
		t.Helper()
		args := []string{"--repo", ir.fx.repo, "--json", "continue", "--id", t1RevID, "--actor", "codex", "--epoch", "1", "--stm", t1StmID, "--round", "1", "--from", ir.verifyAtt.Start.InvocationID, "--commit", ir.marker.Commit, "--report-sha256", hash}
		out, err := runCmdWithIsolatedEnv(t, 90*time.Second, t1RecoveryContinueEnv(ir, nil), ir.fx.bin, args...)
		if (err == nil) != ok {
			t.Fatalf("continued=%t: %v %s", ok, err, out)
		}
	}
	run(strings.Repeat("0", 64), false)
	assertT1VerifyHandoffHeld(t, ir.fx)
	run(digest, true)
	run(digest, false)
}

func assertContinuationLedger(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	attempts, err := execution.ListAttempts(ir.fx.repo)
	if err != nil {
		t.Fatal(err)
	}
	var reviews []execution.Attempt
	for _, a := range attempts {
		if a.Start.HandoffID == t1RevID {
			reviews = append(reviews, a)
		}
	}
	if len(reviews) != 2 {
		t.Fatalf("expected interrupted and fresh attempts, got %d", len(reviews))
	}
	before, after := reviews[0], reviews[1]
	if before.Start.InvocationID == after.Start.InvocationID || before.Outcome.Result != execution.ResultIncompleteClaimed || after.Outcome.Result != execution.ResultCompletedTransition {
		t.Fatal("missing separate continuation")
	}
	if after.LaunchIdentity.SessionMode != execution.SessionModeFresh || after.Start.Epoch != before.Start.Epoch {
		t.Fatal("continuation must be fresh in the same epoch")
	}
	assertContinuationLink(t, ir.fx.repo, before.Start.InvocationID, after.Start.InvocationID)
}

func assertContinuationLink(t *testing.T, repo, prior, next string) {
	t.Helper()
	dir := filepath.Join(repo, ".kvasir", "continuations")
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one continuation: %v %v", files, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil || !strings.Contains(string(raw), prior) || !strings.Contains(string(raw), next) {
		t.Fatal("missing invocation link")
	}
}
