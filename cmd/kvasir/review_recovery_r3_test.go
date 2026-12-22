package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestT1RecoveryR3Decision(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	for _, tc := range []struct {
		implementation string
		want           model.Verdict
	}{
		{"implement-broken", model.VerdictReject},
		{"implement-deliver", model.VerdictApprove},
	} {
		t.Run(string(tc.want), func(t *testing.T) {
			ir := setupT1InterruptedReview(t, bin, stub, tc.implementation)
			fx := ir.fx
			reject := tc.want == model.VerdictReject
			assertT1InterruptedReport(t, ir, reject)
			assertT1R3SettleConflict(t, fx, "while a review is ready or claimed")
			assertT1R3NoReplay(t, ir)

			out, err := runT1VerifyContinue(t, ir, ir.revWT, nil)
			if err != nil {
				t.Fatalf("resume held review: %v", err)
			}
			var result struct {
				Verdict model.Verdict `json:"verdict"`
			}
			if err := json.Unmarshal([]byte(out), &result); err != nil || result.Verdict != tc.want {
				t.Fatalf("worker verdict = %q, want %q (decode error %v)", result.Verdict, tc.want, err)
			}
			assertT1RecoveredReview(t, ir, tc.want, reject)
			if reject {
				assertT1R3SettleConflict(t, fx, "review gate unsatisfied")
			} else {
				t1MustRunOK(t, fx, "settle", "--id", t1ImplID, "--actor", "claude")
				t1Git(t, fx, fx.repo, "checkout", "--detach", "HEAD")
				t1MustRunOK(t, fx, "land", "--stm", t1StmID, "--actor", "claude")
				assertT1ControlRefsAndState(t, fx, ir.implDraft.Commit, ir.marker.Commit)
			}
			assertT1SingleClaimAndDeliver(t, ir)
			assertJSONOK(t, t1MustRunOK(t, fx, "--json", "doctor"))
		})
	}
}

func assertT1R3SettleConflict(t *testing.T, fx t1Fixture, reason string) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, 30*time.Second, fx.baseEnv, fx.bin,
		"--repo", fx.repo, "settle", "--id", t1ImplID, "--actor", "claude")
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exit.ExitCode() != bus.ExitConflict || !strings.Contains(out, "KV-18") || !strings.Contains(out, reason) {
		t.Fatalf("expected KV-18 conflict for %q, got %v", reason, err)
	}
	impl := indexT1Handoffs(inspectT1BusReadOnly(t, fx.repo).Handoffs)[t1ImplID]
	if impl.Status != model.HandoffDelivered || impl.FailedSettleHead != nil {
		t.Fatal("review gate refusal must precede integration")
	}
	assertT1TargetUnchanged(t, fx)
}

func assertT1R3NoReplay(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	fx := ir.fx
	before := captureT1State(t, fx, ir.revDraft)
	for _, override := range []map[string]string{
		{"KVASIR_STM": "STM-0302"},
		{"KVASIR_HANDOFF_ID": t1ImplID},
		{"KVASIR_T1_EXPECT_WORKTREE": t1ClaimWorktree(fx.repo)},
		{"KVASIR_EPOCH": "1st"},
	} {
		assertT1VerifyContinueRefused(t, ir, override)
	}
	assertT1FreshWatcherNoReplay(t, fx, ir.revDraft, ir.marker, ir.reportPath, ir.reportRaw, ir.verifyAtt)
	if !maps.Equal(before, captureT1State(t, fx, ir.revDraft)) {
		t.Fatal("refused continuations or fresh watcher changed claim, session, report or refs")
	}
}

func TestT1RecoveryR3Evidence(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	t.Run("other_package", func(t *testing.T) {
		ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
		assertT1InterruptedReport(t, ir, false)
		// Change only the package in the actual passing transcript. Keep
		// the draft and publication in agreement, including the tuple.
		replaceT1R3Package(t, ir.revDraft)
		ir.reportRaw = replaceT1R3Package(t, ir.reportPath)
		if _, err := runT1VerifyContinue(t, ir, ir.revWT, nil); err == nil {
			assertT1RecoveredReview(t, ir, model.VerdictApprove, false)
			t.Fatal("reviewer delivered approval with a report for a different package")
		}
		assertT1StillClaimedNoDelivery(t, ir)
	})
	t.Run("substituted_test", func(t *testing.T) {
		ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
		assertT1InterruptedReport(t, ir, false)
		assertT1R3CommittedRerun(t, ir)
	})
}

func replaceT1R3Package(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	pkg := []byte("example.com/t1")
	if bytes.Count(raw, pkg) != 1 {
		t.Fatal("expected a single T1 package result")
	}
	raw = bytes.Replace(raw, pkg, []byte("example.com/other"), 1)
	writeT1File(t, name, string(raw))
	return raw
}

// A Go overlay leaves Git status, the committed bytes on disk and the
// published report untouched. Detect execution of the replacement separately
// so that either refusing the override or running the original test is safe.
func assertT1R3CommittedRerun(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "replacement-ran")
	src := filepath.Join(dir, "replacement.go")
	writeT1File(t, src, `package p

import (
	"os"
	"testing"
)

func TestT1Control(t *testing.T) {
	if err := os.WriteFile(os.Getenv("T1_REPLACEMENT_MARKER"), []byte("ran"), 0o600); err != nil {
		t.Fatal(err)
	}
}
`)
	data, err := json.Marshal(map[string]map[string]string{"Replace": {"foo_test.go": src}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	writeT1File(t, overlay, string(data))
	_, err = runT1VerifyContinue(t, ir, ir.revWT, map[string]string{
		"GOFLAGS":               `"-overlay=` + filepath.ToSlash(overlay) + `"`,
		"T1_REPLACEMENT_MARKER": marker,
	})
	if err != nil {
		assertT1StillClaimedNoDelivery(t, ir)
		return
	}
	assertT1RecoveredReview(t, ir, model.VerdictApprove, false)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("reviewer delivered approval after running a replacement for the committed regression test")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("could not check replacement test marker")
	}
}
