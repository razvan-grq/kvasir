package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

const reviewerBusTimeEnv = "KVASIR_TEST_BUS_TIME_NS"

// A reviewer that stopped before publishing leaves a commit and a private
// draft. Neither is a verdict, and no form of continue may accept them. The
// claim must end, by expiry or release, and a new epoch must review again.
func TestReviewerReofferAfterUnpublishedReview(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	for _, tc := range []struct {
		name, implementation string
		end                  func(*testing.T, t1InterruptedReview)
		verdict              model.Verdict
	}{
		{"expiry", "implement-broken", expireReviewClaim, model.VerdictReject},
		{"release", "implement-deliver", releaseReviewClaim, model.VerdictApprove},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir := setupUnpublishedReview(t, bin, stub, tc.implementation)
			restartWatcherUnchanged(t, ir)
			refuseUnpublishedReview(t, ir)
			restartWatcherUnchanged(t, ir)

			tc.end(t, ir)
			publishLateReview(t, ir)
			assertFreshReviewDelivers(t, ir, tc.verdict)
			if tc.verdict == model.VerdictReject {
				assertT1RejectionBlocksLand(t, ir)
				return
			}
			approveSecondReview(t, ir.fx.repo, t1StmID, t1ImplID, "claude")
			t1Git(t, ir.fx, ir.fx.repo, "checkout", "-q", "--detach")
			t1MustRunOK(t, ir.fx, "land", "--stm", t1StmID, "--actor", "claude")
		})
	}
}

// setupUnpublishedReview stops a reviewer after its commit and draft. The
// interrupt-exit stub changes foo.go, but this commit is never delivered.
func setupUnpublishedReview(t *testing.T, bin, stub, implementation string) t1InterruptedReview {
	t.Helper()
	fx, draft := setupT1InterruptOnlyReview(t, bin, stub, implementation)
	ir := t1InterruptedReview{fx: fx, revDraft: draft}
	restartWatcher(t, ir, "interrupt-exit")
	ir.marker = requireT1ReadyMarker(t, fx, "unpublished review")
	ir.revWT = filepath.Join(fx.repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+t1RevID+"__e1")
	ir.reportPath = filepath.Join(fx.repo, ".kvasir", "context", t1StmID, "reports",
		fmt.Sprintf("%s-r1-e1-%s.json", t1RevID, ir.marker.Commit))
	ir.verifyAtt = assertT1VerifyInterruptedState(t, fx, ir.marker, ir.revWT)
	assertNoReviewReport(t, ir)
	return ir
}

func assertNoReviewReport(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	files, err := os.ReadDir(filepath.Dir(ir.reportPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name(), t1RevID+"-") {
			t.Fatalf("expected no reviewer report, found %s", f.Name())
		}
	}
}

func refuseUnpublishedReview(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	draft, err := os.ReadFile(ir.revDraft)
	if err != nil {
		t.Fatal(err)
	}
	withDigest := publishedReviewFlags(ir, draft)
	refuseReviewerContinue(t, ir, withDigest, bus.ExitConflict)
	refuseReviewerContinue(t, ir, noReportFlags(withDigest), bus.ExitConflict)
	both := noReportFlags(withDigest)
	both["report-sha256"] = withDigest["report-sha256"]
	refuseReviewerContinue(t, ir, both, bus.ExitUsage)
	neither := noReportFlags(withDigest)
	delete(neither, "no-report")
	refuseReviewerContinue(t, ir, neither, bus.ExitUsage)

	assertT1VerifyHandoffHeld(t, ir.fx)
	assertT1MatchReportRefusedWhileClaimed(t, ir)
	requireT1LandGate(t, ir.fx, "is ready or claimed")
	assertNoReviewReport(t, ir)
}

// expireReviewClaim lets a restarted watcher end the claim at its exact expiry.
func expireReviewClaim(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	held := readReviewerRecords(t, ir.fx.repo)
	if held.review.LeaseExpiresAtNs == nil {
		t.Fatal("expected a held lease")
	}
	expiry := *held.review.LeaseExpiresAtNs
	setReviewerBusTime(t, ir.fx, expiry-1)
	restartWatcherUnchanged(t, ir)

	setReviewerBusTime(t, ir.fx, expiry)
	restartWatcher(t, ir, "verify")
	if n := countT1Events(t, ir.fx.repo, t1RevID, model.VerbExpire); n != 1 {
		t.Fatalf("expected one expiry, got %d", n)
	}
	assertReviewReoffered(t, ir, held)
}

// releaseReviewClaim ends the claim early, as status suggests for a stopped worker.
func releaseReviewClaim(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	held := readReviewerRecords(t, ir.fx.repo)
	t1MustRunOK(t, ir.fx, "release", "--id", t1RevID, "--actor", "codex", "--epoch", "1")
	assertReviewReoffered(t, ir, held)
}

// assertReviewReoffered requires a ready review without a new claim or verdict.
func assertReviewReoffered(t *testing.T, ir t1InterruptedReview, held reviewerRecords) {
	t.Helper()
	now := readReviewerRecords(t, ir.fx.repo)
	h := now.review
	if h.Status != model.HandoffReady || h.ClaimedBy != nil || h.LeaseExpiresAtNs != nil {
		t.Fatalf("expected a ready review without a holder, got %+v", h)
	}
	if h.Round != 1 || h.ClaimEpoch != 1 || h.ReofferCount != 1 || h.Verdict != nil || h.DeliveredCommit != nil {
		t.Fatalf("expected one reoffer without a decision, got %+v", h)
	}
	// Only the handoff may differ from the held state.
	now.review = held.review
	if !reflect.DeepEqual(held, now) {
		t.Fatalf("ending the claim changed other records:\nbefore %+v\nafter  %+v", held, now)
	}
}

// publishLateReview publishes the draft after the claim ended. The report is
// evidence of old work, so it must not revive epoch 1 or its delivery.
func publishLateReview(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	before := readReviewerRecords(t, ir.fx.repo)
	t1MustRunOK(t, ir.fx, "context", "publish-report", "--file", ir.revDraft)
	assertReviewerUnchanged(t, ir.fx.repo, before)
	raw, err := os.ReadFile(ir.reportPath)
	if err != nil {
		t.Fatal(err)
	}
	refuseReviewerContinue(t, ir, publishedReviewFlags(ir, raw), bus.ExitConflict)
	refuseStaleReviewDelivery(t, ir)
}

// assertFreshReviewDelivers passes the reoffer backoff and requires a new
// reviewer to claim epoch 2 once and to deliver its own decision once.
func assertFreshReviewDelivers(t *testing.T, ir t1InterruptedReview, want model.Verdict) {
	t.Helper()
	before := readReviewerRecords(t, ir.fx.repo)
	setReviewerBusTime(t, ir.fx, before.review.ReadyAfterNs)
	restartWatcher(t, ir, "verify")

	after := readReviewerRecords(t, ir.fx.repo)
	assertFreshReviewDecision(t, after.review, ir.marker.Commit, want)
	if after.claims != 2 || after.deliveries != 1 || !reflect.DeepEqual(after.continuations, before.continuations) {
		t.Fatalf("expected one new claim and one delivery, got %+v", after)
	}
	assertOneNewAttempt(t, before, after)
	branch := "refs/heads/kvasir/" + t1StmID + "/" + t1RevID + "/e1"
	if got := strings.TrimSpace(t1Git(t, ir.fx, ir.fx.repo, "rev-parse", branch)); got != ir.marker.Commit {
		t.Fatalf("interrupted work moved from %s to %s", ir.marker.Commit, got)
	}

	restartWatcherUnchanged(t, ir)
	refuseStaleReviewDelivery(t, ir)
}

func assertFreshReviewDecision(t *testing.T, h model.Handoff, interrupted string, want model.Verdict) {
	t.Helper()
	if h.Status != model.HandoffSettled || h.ClaimEpoch != 2 || h.Round != 1 || h.Verdict == nil || *h.Verdict != want {
		t.Fatalf("expected epoch 2 to settle with %s, got %+v", want, h)
	}
	if h.DeliveredCommit == nil || string(*h.DeliveredCommit) == interrupted {
		t.Fatalf("expected a commit from the new reviewer, got %v", h.DeliveredCommit)
	}
}

func assertOneNewAttempt(t *testing.T, before, after reviewerRecords) {
	t.Helper()
	n := len(before.attempts)
	if len(after.attempts) != n+1 || !reflect.DeepEqual(after.attempts[:n], before.attempts) {
		t.Fatalf("expected one new attempt and unchanged earlier ones, got %+v", after.attempts)
	}
	if got := after.attempts[n].Start.Epoch; got != 2 {
		t.Fatalf("expected the new attempt in epoch 2, got %d", got)
	}
}

// setReviewerBusTime moves the bus to ns without waiting. The bus never reads
// a clock behind its last transition, so one ordinary transition at ns also
// sets the time for later CLI processes. It runs in a subprocess so that the
// caller's Git settings cannot reach the fixture.
func setReviewerBusTime(t *testing.T, fx t1Fixture, ns int64) {
	t.Helper()
	env := append([]string{}, fx.baseEnv...)
	env = append(env, reviewerBusTimeEnv+"="+strconv.FormatInt(ns, 10), "KVASIR_T1_HELPER_REPO="+fx.repo)
	out, err := runCmdWithIsolatedEnv(t, 30*time.Second, env, os.Args[0], "-test.run=^TestReviewerBusTimeHelper$")
	if err != nil {
		t.Fatalf("set bus time: %v\n%s", err, out)
	}
	if got := inspectT1BusReadOnly(t, fx.repo).Bus.LastNowNs; got != ns {
		t.Fatalf("bus time is %d, want %d", got, ns)
	}
}

type reviewerClock int64

func (c reviewerClock) NowNs() int64 { return int64(c) }

// TestReviewerBusTimeHelper opens an unrelated stimulus at the requested time.
func TestReviewerBusTimeHelper(t *testing.T) {
	raw := os.Getenv(reviewerBusTimeEnv)
	if raw == "" {
		t.Skip("helper subprocess for fixture bus time")
	}
	ns, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	repo := os.Getenv("KVASIR_T1_HELPER_REPO")
	git := worktree.NewGitAdapter(repo, "main")
	b, err := bus.Open(filepath.Join(repo, ".kvasir"), bus.Options{
		Clock: reviewerClock(ns), Git: git, ConfigLoader: worktree.NewTOMLConfigLoader(git),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if _, err := b.OpenStimulus(t.Context(), model.StimulusID("STM-CLOCK-"+raw), "claude"); err != nil {
		t.Fatal(err)
	}
}
