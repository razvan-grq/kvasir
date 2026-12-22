package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/watch"
)

// TestStatusFailedLandFollowsIntegrationHead uses real Git. A failed target sync moves only
// the integration ref, so status must follow that ref and not the recorded failed hash.
func TestStatusFailedLandFollowsIntegrationHead(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	fx := setupOwnerFixture(t, bin, buildOwnerProvider(t), ownerRedLand())
	land := ownerRedLand().blind
	t1MustRunOK(t, fx.t1Fixture, land...)
	failed := captureOwnerState(t, fx)
	assertRedLandState(t, fx, failed)

	requireLandBlocker(t, fx, "failed_land", failed.Integration)
	next := ownerStimulusProgress(t, fx).NextAction
	for _, want := range []string{"Do not retry", failed.Integration, "Delegate a corrective slice", "kvasir escalate --stm " + t1StmID} {
		if !strings.Contains(next, want) {
			t.Errorf("next action lacks %q: %s", want, next)
		}
	}

	ref := "refs/heads/kvasir/" + t1StmID + "/integration"
	t1Git(t, fx.t1Fixture, fx.repo, "update-ref", ref, fx.baseSHA)
	requireLandBlocker(t, fx, "integration_head_unverified", fx.baseSHA)
	t1Git(t, fx.t1Fixture, fx.repo, "update-ref", "-d", ref)
	requireLandBlocker(t, fx, "integration_head_unverified", "cannot be read")
	t1Git(t, fx.t1Fixture, fx.repo, "update-ref", ref, failed.Integration)
	requireLandBlocker(t, fx, "failed_land", failed.Integration)
	assertOwnerExit(t, fx, bus.ExitConflict, land)

	// A settled correction retires the failure even though its hash stays recorded.
	settleOwnerCorrection(t, fx)
	sp := ownerStimulusProgress(t, fx)
	if string(sp.FailedLandCommit) != failed.Integration || sp.Blocker == "failed_land" || sp.Blocker == "integration_head_unverified" {
		t.Fatalf("recorded failure still blocks landing: %+v", sp)
	}
	t1MustRunOK(t, fx.t1Fixture, land...)
}

// TestOwnerLandWakeReplayAcrossCorrection replays saved wake environments through the real CLI
// while the stimulus moves from green A, through failed sync B, to corrected green C.
func TestOwnerLandWakeReplayAcrossCorrection(t *testing.T) {
	t.Parallel()
	tc := ownerRedLand()
	fx := setupOwnerFixture(t, buildGoBinary(t, "kvasir", "."), buildOwnerProvider(t), tc)
	writeOwnerPlan(t, fx, ownerPlannedTurn{}) // Any launched owner exits without acting.
	ready := watch.WakeEvent{Type: watch.WakeLandReady, Family: "claude", Stm: t1StmID, Reason: "ready to land " + t1StmID}

	ready.TestedCommit = captureOwnerState(t, fx).Stimulus.TestedCommit
	readyA := ready.EnvVars()
	t1MustRunOK(t, fx.t1Fixture, tc.blind...)
	red := captureOwnerState(t, fx)
	assertRedLandState(t, fx, red)
	failedB := watch.WakeEvent{Type: watch.WakeFailedLand, Family: "claude", Stm: t1StmID, FailedLandCommit: *red.Stimulus.FailedLandCommit}.EnvVars()
	requireOwnerReplay(t, fx, "ready A at B", readyA, 0)

	settleOwnerCorrection(t, fx)
	corrected := captureOwnerState(t, fx)
	if corrected.Stimulus.TestedCommit == ready.TestedCommit || string(corrected.Stimulus.TestedCommit) != corrected.Integration {
		t.Fatalf("correction did not advance the tested head: %+v", corrected)
	}
	ready.TestedCommit = corrected.Stimulus.TestedCommit
	requireOwnerReplay(t, fx, "ready A at C", readyA, 0)
	requireOwnerReplay(t, fx, "failed B at C", failedB, 0)
	requireOwnerReplay(t, fx, "ready C at C", ready.EnvVars(), 1)
	if !sameOwnerState(t, corrected, captureOwnerState(t, fx)) {
		t.Fatal("replayed wakes changed the corrected state")
	}
	t1MustRunOK(t, fx.t1Fixture, tc.blind...)
	assertOwnerTrace(t, fx, tc.wantTrace)
}

// requireOwnerReplay runs one wake-worker with a saved wake environment. The stand-in takes no
// action, so a launched owner must be reported as an incomplete decision.
func requireOwnerReplay(t *testing.T, fx ownerFixture, name string, wake []string, launches int) {
	t.Helper()
	before := len(readOwnerTurns(t, fx))
	out, err := runCmdWithIsolatedEnv(t, ownerWait, append(ownerWatchEnv(fx), wake...), fx.bin,
		"--repo", fx.repo, "wake-worker", "--provider", "claude", "--bin", fx.stub)
	if got := len(readOwnerTurns(t, fx)) - before; got != launches {
		t.Fatalf("%s launched %d owners, want %d\n%s", name, got, launches, out)
	}
	if (err != nil) != (launches > 0) || strings.Contains(out, "INCOMPLETE_OWNER_DECISION") != (launches > 0) {
		t.Fatalf("%s: unexpected result %v\n%s", name, err, out)
	}
}

// settleOwnerCorrection delegates, delivers and settles the fix for a red land.
func settleOwnerCorrection(t *testing.T, fx ownerFixture) {
	t.Helper()
	t1MustRunOK(t, fx.t1Fixture, ownerRedLand().corrective...)
	// Retire the fence so the next claim can only return the fix.
	t1MustRunOK(t, fx.t1Fixture, "escalate", "--stm", ownerFenceStm, "--actor", "claude")
	if fix := deliverOwnerSlice(t, fx, ownerFixID, ownerFixedSource); fix.RequiresVerify {
		approveOwnerSlice(t, fx, fix)
	}
	t1MustRunOK(t, fx.t1Fixture, "settle", "--id", ownerFixID, "--actor", "claude")
}

func ownerStimulusProgress(t *testing.T, fx ownerFixture) stimulusProgress {
	t.Helper()
	stimuli := t1StatusViewJSON(t, fx.t1Fixture).Progress.Stimuli
	i := slices.IndexFunc(stimuli, func(s stimulusProgress) bool { return s.ID == t1StmID })
	if i < 0 {
		t.Fatalf("missing %s in %+v", t1StmID, stimuli)
	}
	return stimuli[i]
}

func requireLandBlocker(t *testing.T, fx ownerFixture, kind, detail string) {
	t.Helper()
	blockers := t1StatusViewJSON(t, fx.t1Fixture).Progress.Blockers
	i := slices.IndexFunc(blockers, func(b blockerDetail) bool { return b.Stm == t1StmID && b.Kind == kind })
	if i < 0 || !strings.Contains(blockers[i].Summary, detail) {
		t.Fatalf("want a %s blocker naming %q, got %+v", kind, detail, blockers)
	}
	if strings.Contains(blockers[i].NextAction, "Run: kvasir land") {
		t.Fatalf("%s blocker suggests landing: %s", kind, blockers[i].NextAction)
	}
}
