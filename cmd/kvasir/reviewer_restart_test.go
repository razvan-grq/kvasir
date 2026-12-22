package main

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
)

// A published report supports one explicit continuation. Watchers started
// before, between and after the operator's commands must never act on it.
func TestReviewerRestartContinuesPublishedReviewOnce(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
	valid := publishedReviewFlags(ir, ir.reportRaw)

	for _, tc := range []struct {
		name string
		flag string
		val  string
	}{
		{"next_epoch", "epoch", "2"},
		{"next_round", "round", "2"},
		{"other_family", "actor", "gemini"},
		{"other_invocation", "from", "00000000-0000-4000-8000-000000000000"},
		{"other_commit", "commit", ir.fx.baseSHA},
		{"other_digest", "report-sha256", strings.Repeat("0", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := maps.Clone(valid)
			flags[tc.flag] = tc.val
			refuseReviewerContinue(t, ir, flags, bus.ExitConflict)
		})
	}
	t.Run("no_report", func(t *testing.T) {
		refuseReviewerContinue(t, ir, noReportFlags(valid), bus.ExitConflict)
	})
	t.Run("changed_reports", func(t *testing.T) { refuseChangedReports(t, ir) })
	assertT1StillClaimedNoDelivery(t, ir)
	restartWatcherUnchanged(t, ir)

	// The refusals above must not have used up the one continuation.
	if out, err := runReviewerContinue(t, ir, valid, nil); err != nil {
		t.Fatalf("valid continuation failed: %v\n%s", err, out)
	}
	assertT1Approved(t, ir.fx.repo)
	assertT1SingleClaimAndDeliver(t, ir)
	assertContinuationLedger(t, ir)

	restartWatcherUnchanged(t, ir)
	refuseReviewerContinue(t, ir, valid, bus.ExitConflict)
	refuseStaleReviewDelivery(t, ir)
}

// refuseChangedReports passes the digest of the bytes on disk where it can, so
// that the report itself and not a wrong fingerprint causes the refusal.
func refuseChangedReports(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	var stale brief.Report
	if err := json.Unmarshal(ir.reportRaw, &stale); err != nil {
		t.Fatal(err)
	}
	stale.Epoch++
	staleRaw, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	edited := append(slices.Clone(ir.reportRaw), '\n')
	second := filepath.Join(filepath.Dir(ir.reportPath), fmt.Sprintf("%s-r1-e1-%s.json", t1RevID, ir.fx.baseSHA))
	for _, tc := range []struct {
		name, path   string
		data, digest []byte
	}{
		{"edited_after_digest", ir.reportPath, edited, ir.reportRaw},
		{"stale_epoch_contents", ir.reportPath, staleRaw, staleRaw},
		{"second_report_for_claim", second, ir.reportRaw, ir.reportRaw},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeT1File(t, tc.path, string(tc.data))
			refuseReviewerContinue(t, ir, publishedReviewFlags(ir, tc.digest), bus.ExitConflict)
			if tc.path != ir.reportPath {
				if err := os.Remove(tc.path); err != nil {
					t.Fatal(err)
				}
			}
			writeT1File(t, ir.reportPath, string(ir.reportRaw))
		})
	}
}

// A continuation that also stops still uses up the claim's one opportunity,
// even with a valid report and a live lease. Only a new epoch can finish.
func TestReviewerRestartDoesNotRepeatFailedContinuation(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	ir := setupT1InterruptedReview(t, bin, stub, "implement-broken")
	valid := publishedReviewFlags(ir, ir.reportRaw)

	// The stub exits with an error for a mode that it does not know.
	out, err := runReviewerContinue(t, ir, valid, map[string]string{"KVASIR_T1_STUB_MODE": "stop"})
	if err == nil {
		t.Fatalf("expected the continued reviewer to stop:\n%s", out)
	}
	assertT1StillClaimedNoDelivery(t, ir)
	after := readReviewerRecords(t, ir.fx.repo)
	if len(after.attempts) != 2 || len(after.continuations) != 1 {
		t.Fatalf("expected one recorded continuation, got %+v", after)
	}
	next := after.attempts[1]
	if next.Outcome == nil || !next.Outcome.Started || next.Outcome.Result != execution.ResultProviderError {
		t.Fatalf("expected a started continuation with a provider error, got %+v", next.Outcome)
	}

	restartWatcherUnchanged(t, ir)
	refuseReviewerContinue(t, ir, valid, bus.ExitConflict)
	latest := maps.Clone(valid)
	latest["from"] = next.Start.InvocationID
	refuseReviewerContinue(t, ir, latest, bus.ExitConflict)

	expireReviewClaim(t, ir)
	// The original report is still valid for epoch 1, which has ended.
	refuseReviewerContinue(t, ir, valid, bus.ExitConflict)
	assertFreshReviewDelivers(t, ir, model.VerdictReject)
}

// reviewerRecords is everything that a replay, a second continuation or a
// duplicate delivery would change.
type reviewerRecords struct {
	review             model.Handoff
	attempts           []execution.Attempt
	continuations      []string
	claims, deliveries int
}

func readReviewerRecords(t *testing.T, repo string) reviewerRecords {
	t.Helper()
	attempts, err := execution.ListAttempts(repo)
	if err != nil {
		t.Fatal(err)
	}
	r := reviewerRecords{
		review:     indexT1Handoffs(inspectT1BusReadOnly(t, repo).Handoffs)[t1RevID],
		claims:     countT1Events(t, repo, t1RevID, model.VerbClaim),
		deliveries: countT1Events(t, repo, t1RevID, model.VerbDeliver),
	}
	for _, a := range attempts {
		if a.Start.HandoffID == t1RevID {
			r.attempts = append(r.attempts, a)
		}
	}
	files, err := os.ReadDir(filepath.Join(repo, ".kvasir", "continuations"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	for _, f := range files {
		r.continuations = append(r.continuations, f.Name())
	}
	return r
}

func assertReviewerUnchanged(t *testing.T, repo string, before reviewerRecords) {
	t.Helper()
	if after := readReviewerRecords(t, repo); !reflect.DeepEqual(before, after) {
		t.Fatalf("review records changed:\nbefore %+v\nafter  %+v", before, after)
	}
}

// restartWatcher runs a new watcher process, which has no memory of earlier
// wakes. Any reviewer that it starts runs the stub in mode.
func restartWatcher(t *testing.T, ir t1InterruptedReview, mode string) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, 90*time.Second, t1RecoveryStubEnv(ir.fx, mode, ir.revDraft),
		ir.fx.bin, "--repo", ir.fx.repo, "watch", "--once")
	if err != nil {
		t.Fatalf("restarted watcher failed: %v\n%s", err, out)
	}
}

// restartWatcherUnchanged uses a reviewer that would claim and deliver, so a
// wrong wake cannot go unnoticed.
func restartWatcherUnchanged(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	before := readReviewerRecords(t, ir.fx.repo)
	restartWatcher(t, ir, "verify")
	assertReviewerUnchanged(t, ir.fx.repo, before)
}

func publishedReviewFlags(ir t1InterruptedReview, report []byte) map[string]string {
	return map[string]string{
		"id": t1RevID, "actor": "codex", "epoch": "1", "stm": t1StmID, "round": "1",
		"from": ir.verifyAtt.Start.InvocationID, "commit": ir.marker.Commit,
		"report-sha256": fmt.Sprintf("%x", sha256.Sum256(report)),
	}
}

func noReportFlags(flags map[string]string) map[string]string {
	out := maps.Clone(flags)
	delete(out, "report-sha256")
	out["no-report"] = "true"
	return out
}

func runReviewerContinue(t *testing.T, ir t1InterruptedReview, flags, env map[string]string) (string, error) {
	t.Helper()
	args := make([]string, 0, 4+len(flags))
	args = append(args, "--repo", ir.fx.repo, "--json", "continue")
	for _, name := range slices.Sorted(maps.Keys(flags)) {
		args = append(args, "--"+name+"="+flags[name])
	}
	return runCmdWithIsolatedEnv(t, 90*time.Second, t1RecoveryContinueEnv(ir, env), ir.fx.bin, args...)
}

func refuseReviewerContinue(t *testing.T, ir t1InterruptedReview, flags map[string]string, code int) {
	t.Helper()
	before := readReviewerRecords(t, ir.fx.repo)
	out, err := runReviewerContinue(t, ir, flags, nil)
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != code {
		t.Fatalf("expected continue to exit with %d, got %v\n%s", code, err, out)
	}
	if code == bus.ExitConflict && !strings.Contains(out, "continuation refused") {
		t.Fatalf("expected a refused continuation, got:\n%s", out)
	}
	assertReviewerUnchanged(t, ir.fx.repo, before)
}

// refuseStaleReviewDelivery repeats the interrupted reviewer's own delivery.
func refuseStaleReviewDelivery(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	before := readReviewerRecords(t, ir.fx.repo)
	out, err := runCmdWithIsolatedEnv(t, 30*time.Second, ir.fx.baseEnv, ir.fx.bin, "--repo", ir.fx.repo,
		"deliver", "--id", t1RevID, "--actor", "codex", "--epoch", "1", "--commit", ir.marker.Commit,
		"--fidelity", "reproduced", "--permanence", "automated", "--verdict", "approve")
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != bus.ExitConflict {
		t.Fatalf("expected a delivery conflict, got %v\n%s", err, out)
	}
	assertReviewerUnchanged(t, ir.fx.repo, before)
}
