package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/session"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func TestStatusHelpExplainsStatesAndInspectionCommands(t *testing.T) {
	for _, argv := range [][]string{{"status", "--help"}, {"status", "-h"}} {
		code, stdout, out := runCLI(t, argv...)
		if code != bus.ExitUsage || stdout != "" {
			t.Fatalf("unexpected help: %d %q", code, stdout)
		}
		for _, want := range []string{
			"running",
			"waiting",
			"blocked",
			"unknown",
			"kvasir status",
			"kvasir doctor",
			"kvasir session list",
			"kvasir context check",
			"kvasir context match-report",
			"decisions.jsonl",
			"diagnostics",
			"git -C",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("kvasir %v help missing %q:\n%s", argv, want, out)
			}
		}
	}
	code, jsonOut, stderr := runCLI(t, "--json", "status", "--help")
	if code != bus.ExitUsage || stderr != "" || !strings.Contains(jsonOut, "REPORTED STATES") {
		t.Fatalf("unexpected JSON usage: %d %q %q", code, jsonOut, stderr)
	}
}

func TestStatusAndWakeMissingLauncherBlocker(t *testing.T) {
	bin := buildTestBinary(t)
	repo := initFixtureGitRepo(t)
	missingLauncher := filepath.Join(t.TempDir(), "missing-gemini-launcher")
	okLauncher := writeExecutableStub(t, "claude-ok.sh", "#!/bin/sh\nexit 0\n")

	runFixtureCLI(t, bin, repo, "init", "--branch", "main", "--write-config")
	configureFamilyWakeCmds(t, repo, bin, okLauncher, missingLauncher)
	delegateFixture(t, bin, repo)

	assertWakeMissingLauncherErrors(t, repo, missingLauncher)

	code, humanOut, stderr := runCLI(t, "--repo", repo, "status")
	if code != bus.ExitOK || stderr != "" {
		t.Fatalf("status human failed: code=%d stderr=%q", code, stderr)
	}
	for _, want := range []string{
		"state=blocked",
		"[BLOCKED:missing_launcher]",
		"code=MISSING_CLI",
		"family=gemini",
		"role=implement",
		"stm=STM-0001",
		"handoff=H-0001",
		"round=1 epoch=0",
		"last_action: seq=2 verb=delegate actor=claude",
		missingLauncher,
		"safe_next: Install executable",
	} {
		if !strings.Contains(humanOut, want) {
			t.Fatalf("human status missing %q:\n%s", want, humanOut)
		}
	}

	view := mustStatusViewJSON(t, repo)
	assertMissingLauncherProgressJSON(t, view, missingLauncher)
	assertStarterConfigDirectMissingWakeCmd(t)
}

func assertStarterConfigDirectMissingWakeCmd(t *testing.T) {
	t.Helper()
	repo := setupGitRepo(t)
	base := []string{"--repo", repo, "--json"}
	mustRunOK(t, base, "init", "--branch", "main")
	mustRunOK(t, base, "open", "--stm", "STM-DIRECT", "--actor", "claude")
	mustRunOK(t, base, "delegate", "--stm", "STM-DIRECT", "--id", "H-DIRECT", "--dedupe", "d1",
		"--kind", "implement", "--cap", "core", "--write", "hello.txt", "--actor", "claude")

	view := mustStatusViewJSON(t, repo)
	if view.Progress.State != stateBlocked || len(view.Progress.Blockers) != 1 {
		t.Fatalf("expected missing_launcher on starter wake_cmd, got %+v", view.Progress)
	}
	bl := view.Progress.Blockers[0]
	if bl.Kind != "missing_launcher" || bl.MissingBinary != "gemini-wake" || bl.Family != "gemini" {
		t.Fatalf("expected missing_binary=gemini-wake for gemini, got %+v", bl)
	}
}

func assertWakeMissingLauncherErrors(t *testing.T, repo, missingLauncher string) {
	t.Helper()
	t.Setenv("KVASIR_WAKE_TYPE", "ready")
	t.Setenv("KVASIR_FAMILY", "gemini")
	t.Setenv("KVASIR_STM", "STM-0001")
	t.Setenv("KVASIR_HANDOFF_ID", "H-0001")
	t.Setenv("KVASIR_HANDOFF_KIND", "implement")
	t.Setenv("KVASIR_ROUND", "1")

	code, stdout, stderr := runCLI(t, "--repo", repo, "wake-worker", "--provider", "gemini", "--bin", missingLauncher)
	if code != bus.ExitConfig || stdout != "" {
		t.Fatalf("expected exit %d and empty stdout, got code=%d out=%q err=%q", bus.ExitConfig, code, stdout, stderr)
	}
	assertSingleTrailingFixLine(t, stderr, "MISSING_CLI", "kvasir status")
	if !strings.Contains(stderr, missingLauncher) || !strings.Contains(stderr, "families.gemini.wake_cmd") {
		t.Fatalf("expected missing launcher path and family config hint in stderr, got:\n%s", stderr)
	}

	jCode, jOut, jErr := runCLI(t, "--repo", repo, "--json", "wake-worker", "--provider", "gemini", "--bin", missingLauncher)
	if jCode != bus.ExitConfig || jErr != "" {
		t.Fatalf("expected json exit %d and empty stderr, got code=%d err=%q", bus.ExitConfig, jCode, jErr)
	}
	assertJSONErrorCodeAndFix(t, jOut, "MISSING_CLI", "kvasir status")

	for _, name := range []string{"KVASIR_ROUND", "KVASIR_EPOCH"} {
		for _, value := range []string{"1x", "-1"} {
			t.Setenv(name, value)
			if code, _, stderr := runCLI(t, "--repo", repo, "wake-worker", "--provider", "gemini", "--bin", "true"); code != bus.ExitUsage || !strings.Contains(stderr, name) {
				t.Errorf("%s=%s: code=%d err=%q", name, value, code, stderr)
			}
		}
		t.Setenv(name, "1")
	}
	if h := mustStatusViewJSON(t, repo).Handoffs[0]; h.ClaimEpoch != 0 || h.ReofferCount != 0 {
		t.Errorf("refused wakes used up the assignment: %+v", h)
	}
}

func assertMissingLauncherProgressJSON(t *testing.T, view statusView, missingLauncher string) {
	t.Helper()
	p := view.Progress
	if p.State != stateBlocked || len(p.Blockers) != 1 {
		t.Fatalf("expected 1 blocked missing_launcher, got state=%s blockers=%+v", p.State, p.Blockers)
	}
	assertBlockerActor(t, p.Blockers[0], "missing_launcher", "MISSING_CLI", "gemini", "implement")
	bl := p.Blockers[0]
	if bl.MissingBinary != missingLauncher || !strings.Contains(bl.NextAction, "kvasir status") {
		t.Fatalf("unexpected missing binary or next_action: %+v", bl)
	}
	assertLastActionVerb(t, p.LastAction, "delegate", "H-0001")
}

func assertBlockerActor(t *testing.T, bl blockerDetail, kind, code, family, role string) {
	t.Helper()
	if bl.Kind != kind || bl.Code != code {
		t.Fatalf("expected blocker %s/%s, got %+v", kind, code, bl)
	}
	if string(bl.Family) != family || bl.Role != role {
		t.Fatalf("expected family=%s role=%s, got %+v", family, role, bl)
	}
}

func assertLastActionVerb(t *testing.T, act *confirmedAction, wantVerb, wantHandoff string) {
	t.Helper()
	if act == nil || string(act.Verb) != wantVerb || string(act.HandoffID) != wantHandoff {
		t.Fatalf("expected last_action verb=%s handoff=%s, got %+v", wantVerb, wantHandoff, act)
	}
}

func TestStatusAndWakeIncompleteOwnerDecisionBlocker(t *testing.T) {
	t.Parallel()
	bin, repo := setupRejectedReviewFixture(t)
	okLauncher := writeExecutableStub(t, "ok-launcher.sh", "#!/bin/sh\nexit 0\n")
	configureFamilyWakeCmds(t, repo, bin, okLauncher, okLauncher)

	noop := writeExecutableStub(t, "owner-noop.sh",
		"#!/bin/sh\nset -eu\n"+
			bin+" --repo "+repo+" context decision --stm STM-0776 --actor gemini --summary 'triggering rework' >/dev/null\n"+
			"echo '{\"conversation_id\":\"conv-owner-noop\",\"status\":\"SUCCESS\"}'\n")

	errOut := runIncompleteOwnerWake(t, bin, repo, noop, false)
	assertSingleTrailingFixLine(t, errOut, "INCOMPLETE_OWNER_DECISION", "kvasir status")

	jsonErrOut := runIncompleteOwnerWake(t, bin, repo, noop, true)
	assertJSONErrorCodeAndFix(t, jsonErrOut, "INCOMPLETE_OWNER_DECISION", "kvasir status")

	code, humanOut, stderr := runCLI(t, "--repo", repo, "status")
	if code != bus.ExitOK || stderr != "" {
		t.Fatalf("status human failed: code=%d stderr=%q", code, stderr)
	}
	for _, want := range []string{
		"state=blocked",
		"[BLOCKED:incomplete_owner_decision]",
		"code=INCOMPLETE_OWNER_DECISION",
		"family=gemini role=owner",
		"stm=STM-0776 handoff=H-0001 review=H-0002 round=1 epoch=1",
		"decision: triggering rework",
		"diagnostics",
		"verdict=reject",
		"findings=[F-01]",
		"delegate second review: kvasir delegate --stm STM-0776 --id <tiebreak-id>",
	} {
		if !strings.Contains(humanOut, want) {
			t.Fatalf("human status missing %q:\n%s", want, humanOut)
		}
	}

	view := mustStatusViewJSON(t, repo)
	assertIncompleteOwnerDecisionJSON(t, view)
}

func runIncompleteOwnerWake(t *testing.T, bin, repo, noop string, asJSON bool) string {
	t.Helper()
	args := []string{"--repo", repo}
	if asJSON {
		args = append(args, "--json")
	}
	args = append(args, "wake-worker", "--provider", "gemini", "--bin", noop)
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Env = append(os.Environ(),
		"KVASIR_WAKE_TYPE=review_settled",
		"KVASIR_FAMILY=gemini",
		"KVASIR_STM=STM-0776",
		"KVASIR_HANDOFF_ID=H-0002",
		"KVASIR_HANDOFF_KIND=verify",
		"KVASIR_ROUND=1",
		"KVASIR_EPOCH=1",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		t.Fatalf("expected exit 5 on incomplete owner decision, got 0")
	}
	if asJSON {
		if stderr.Len() != 0 {
			t.Fatalf("expected empty stderr with --json, got %q", stderr.String())
		}
		return stdout.String()
	}
	return stderr.String()
}

func assertIncompleteOwnerDecisionJSON(t *testing.T, view statusView) {
	t.Helper()
	p := view.Progress
	if p.State != stateBlocked || len(p.Blockers) != 1 {
		t.Fatalf("expected 1 incomplete_owner_decision blocker, got state=%s blockers=%+v", p.State, p.Blockers)
	}
	assertBlockerActor(t, p.Blockers[0], "incomplete_owner_decision", "INCOMPLETE_OWNER_DECISION", "gemini", "owner")
	assertOwnerReviewBlockerCorrelation(t, p.Blockers[0])
	if len(p.Handoffs) != 2 || p.Handoffs[0].Verdict != "reject" || len(p.Handoffs[0].FindingIDs) != 1 {
		t.Fatalf("expected reject verdict and finding IDs on H-0001, got %+v", p.Handoffs)
	}
}

func assertOwnerReviewBlockerCorrelation(t *testing.T, bl blockerDetail) {
	t.Helper()
	if bl.HandoffID != "H-0001" || bl.ReviewID != "H-0002" {
		t.Fatalf("expected handoff=H-0001 review=H-0002, got %+v", bl)
	}
	if bl.Decision != "triggering rework" || bl.Diagnostic == "" {
		t.Fatalf("expected decision and diagnostic path on blocker, got %+v", bl)
	}
	if !strings.Contains(bl.NextAction, "--kind tiebreak --cap core --parent H-0001") {
		t.Fatalf("expected the second review as next action, got %q", bl.NextAction)
	}
}

func TestStatusOmitsUnchangedStimulusDiff(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	base := []string{"--repo", repo}
	mustRunOK(t, base, "init")
	mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
	if out := mustRunOK(t, base, "status"); strings.Contains(out, "diff: git") {
		t.Errorf("empty diff in status: %s", out)
	}
	if diff := mustStatusViewJSON(t, repo).Progress.Stimuli[0].InspectDiff; diff != "" {
		t.Errorf("empty JSON diff: %s", diff)
	}
}

func TestStatusSuccessfulVerifiedLandingAndDiffInspection(t *testing.T) {
	t.Parallel()
	bin := buildTestBinary(t)
	repo := seedDeliveredRepo(t, bin)
	okLauncher := writeExecutableStub(t, "ok.sh", "#!/bin/sh\nexit 0\n")
	configureFamilyWakeCmds(t, repo, bin, okLauncher, okLauncher)

	// Delegate and approve a verify review, advance main separately, then land.
	runFixtureCLI(t, bin, repo, "delegate", "--stm", "STM-0001", "--id", "H-0002", "--dedupe", "v1",
		"--kind", "verify", "--cap", "core", "--parent", "H-0001", "--exclude", "gemini", "--write", "foo_test.go", "--actor", "claude")
	runFixtureCLI(t, bin, repo, "claim", "--actor", "claude")
	wtRev := filepath.Join(repo, ".kvasir", "worktrees", "kvasir__STM-0001__H-0002__e1")
	if err := os.WriteFile(filepath.Join(wtRev, "foo_test.go"), []byte("package p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, wtRev, "foo_test.go", "add review test")
	revSHA := strings.TrimSpace(runGitOut(t, wtRev, "rev-parse", "HEAD"))
	runFixtureCLI(t, bin, repo, "deliver", "--id", "H-0002", "--actor", "claude", "--epoch", "1",
		"--commit", revSHA, "--verdict", "approve", "--fidelity", "reproduced", "--permanence", "automated")

	// Advance main independently so land merges onto a moved target, then detach HEAD.
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("independent main commit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, repo, "README.md", "advance main before land")
	runGitOut(t, repo, "checkout", "-q", "--detach", "HEAD")
	runFixtureCLI(t, bin, repo, "land", "--stm", "STM-0001", "--actor", "claude")

	actualMainHead := strings.TrimSpace(runGitOut(t, repo, "rev-parse", "refs/heads/main"))
	assertLandedStatusHumanAndJSON(t, repo, actualMainHead)
}

func TestStatusShowsWhatADeliveryLeavesUnchecked(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	maintenanceClaim(t, repo)
	sha := commitInClaimWorktree(t, filepath.Join(repo, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1"))
	mustRunOK(t, []string{"--repo", repo}, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1",
		"--commit", sha, "--fidelity", "reproduced", "--permanence", "automated")
	cs, err := brief.Open(repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	if out := mustRunOK(t, []string{"--repo", repo}, "status"); !strings.Contains(out, `unchecked: "H-1: no matching report`) {
		t.Errorf("status hides the missing report:\n%s", out)
	}
	if _, err := cs.PublishReport(brief.Report{
		Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1, Commit: model.CommitHash(sha),
		Rationale: "done", Results: "ok", Uncertainties: []string{"the Docker suite did not run"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := mustStatusViewJSON(t, repo).Progress.Handoffs[0].Unchecked; !slices.Equal(got, []string{"H-1: the Docker suite did not run"}) {
		t.Errorf("unchecked = %q", got)
	}
}

func assertLandedStatusHumanAndJSON(t *testing.T, repo, actualMainHead string) {
	t.Helper()
	assertLandedStatusHuman(t, repo, actualMainHead)
	view := mustStatusViewJSON(t, repo)
	p := view.Progress
	if p.State != stateSettled || len(p.Blockers) != 0 || len(p.Stimuli) != 1 {
		t.Fatalf("expected settled progress without blockers, got %+v", p)
	}
	sp := p.Stimuli[0]
	if sp.LandingBranch != "main" || string(sp.LandingCommit) != actualMainHead {
		t.Fatalf("expected landing branch=main commit=%s, got branch=%q commit=%q",
			actualMainHead, sp.LandingBranch, sp.LandingCommit)
	}
	if own := runReportedGitDiffCommand(t, sp.InspectDiff); !strings.Contains(own, "+ok") || strings.Contains(own, "independent main commit") {
		t.Fatalf("expected %q to show only the landed stimulus, got:\n%s", sp.InspectDiff, own)
	}
	diffOut := runReportedGitDiffCommand(t, p.Handoffs[0].InspectDiff)
	if !strings.Contains(diffOut, "+ok") {
		t.Fatalf("expected reported diff command %q to show worker edit '+ok', got:\n%s", p.Handoffs[0].InspectDiff, diffOut)
	}
}

func assertLandedStatusHuman(t *testing.T, repo, actualMainHead string) {
	t.Helper()
	code, humanOut, stderr := runCLI(t, "--repo", repo, "status")
	if code != bus.ExitOK || stderr != "" {
		t.Fatalf("status human failed: code=%d stderr=%q", code, stderr)
	}
	for _, want := range []string{
		"state=settled",
		"last_action: seq=",
		"verb=land actor=claude stm=STM-0001",
		"landed: branch=main commit=" + actualMainHead,
		"verdict=approve gate_satisfied=true review_id=H-0002",
		"worktree:",
		"diff: git -C",
	} {
		if !strings.Contains(humanOut, want) {
			t.Fatalf("landed human status missing %q:\n%s", want, humanOut)
		}
	}
}

func runReportedGitDiffCommand(t *testing.T, cmdLine string) string {
	t.Helper()
	fields := strings.Fields(cmdLine)
	if len(fields) < 4 || fields[0] != "git" {
		t.Fatalf("unexpected diff command format %q", cmdLine)
	}
	cmd := exec.CommandContext(t.Context(), fields[0], fields[1:]...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("diff command %q failed: %v\n%s", cmdLine, err, out)
	}
	return string(out)
}

func TestStatusDistinguishesRunningWaitingBlockedAndUnknown(t *testing.T) {
	t.Parallel()
	bin := buildTestBinary(t)
	repo := initFixtureGitRepo(t)
	okLauncher := writeExecutableStub(t, "ok.sh", "#!/bin/sh\nexit 0\n")
	runFixtureCLI(t, bin, repo, "init", "--branch", "main", "--write-config")
	configureFamilyWakeCmds(t, repo, bin, okLauncher, okLauncher)
	delegateFixture(t, bin, repo)

	// 1. waiting: ready handoff with valid wake_cmd and published brief.
	assertStatusState(t, repo, stateWaiting)

	// 2. unknown: manually claimed handoff without tracked session PID or diagnostic.
	runFixtureCLI(t, bin, repo, "claim", "--actor", "gemini")
	assertStatusState(t, repo, stateUnknown)

	// 3. running: live tracked session PID in registry.json owns the claimed handoff.
	reg, err := session.OpenRegistry(repo)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := reg.Acquire(session.Entry{
		LogicalName: session.LogicalName("gemini", filepath.Base(repo), "STM-0001", session.RoleImplement, "H-0001"),
		Family:      "gemini",
		Provider:    "gemini",
		Role:        session.RoleImplement,
		Stm:         "STM-0001",
		HandoffID:   "H-0001",
		Epoch:       1,
	})
	if err != nil {
		_ = reg.Close()
		t.Fatal(err)
	}
	assertStatusState(t, repo, stateRunning)

	// 4. blocked: session released after incomplete turn diagnostic while handoff remains claimed.
	if err := reg.Release(entry.Key, entry.InvocationID, "conv-1"); err != nil {
		_ = reg.Close()
		t.Fatal(err)
	}
	_ = reg.Close()
	writeIncompleteTurnDiagnostic(t, repo)
	assertStatusState(t, repo, stateBlocked)
}

// A family without a wake_cmd is not a broken launcher. Status names the command to run.
func TestStatusAsksForClaimWhenFamilyIsNotLaunched(t *testing.T) {
	t.Parallel()
	repo := initFixtureGitRepo(t)
	base := []string{"--repo", repo}
	mustRunOK(t, base, "init", "--branch", "main", "--write-config")
	changeFixtureConfig(t, repo, "wake_cmd = [\"gemini-wake\"]\n", "", `"claude-wake"`, `"true"`)
	mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "gemini")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "H-1", "--dedupe", "d", "--write", "foo.go", "--exclude", "claude", "--actor", "gemini")

	hp := mustStatusViewJSON(t, repo).Progress.Handoffs[0]
	if hp.State != stateWaiting || hp.Blocker != "" || !strings.Contains(hp.NextAction, "kvasir claim --actor gemini") {
		t.Fatalf("state=%s blocker=%q next=%q", hp.State, hp.Blocker, hp.NextAction)
	}
	_, out, _ := runCLI(t, "--repo", repo, "--json", "doctor", "--setup")
	if strings.Contains(out, "families.gemini.wake_cmd") {
		t.Errorf("doctor --setup checks a launcher that does not exist: %s", out)
	}
}

// The owner has to get a step that the bus accepts after a review ran out of attempts, and an
// old round must not hide the current one.
func TestStatusAfterReviewOfComplexChangeRunsOutOfAttempts(t *testing.T) {
	t.Parallel()
	repo := initFixtureGitRepo(t)
	base := []string{"--repo", repo}
	mustRunOK(t, base, "init", "--branch", "main", "--write-config")
	changeFixtureConfig(t, repo, "max_reoffers = 3", "max_reoffers = 1", "base_backoff_s = 5", "base_backoff_s = 1",
		`"claude-wake"`, `"true"`, `"gemini-wake"`, `"true"`)
	mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "H-1", "--dedupe", "d", "--write", "foo.go", "--complex", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "gemini")
	head := gitOut(t, repo, "rev-parse", "HEAD")
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1", "--commit", head, "--fidelity", "reproduced", "--permanence", "automated")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "V-1", "--dedupe", "v", "--kind", "verify", "--parent", "H-1", "--exclude", "gemini", "--actor", "claude")
	for epoch := range 2 {
		deadline := time.Now().Add(10 * time.Second)
		for {
			if code, _, _ := runCLI(t, "--repo", repo, "claim", "--actor", "claude"); code == bus.ExitOK {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the review never became ready again")
			}
			time.Sleep(50 * time.Millisecond)
		}
		mustRunOK(t, base, "fail", "--id", "V-1", "--actor", "claude", "--epoch", strconv.Itoa(epoch+1))
	}
	if out := mustRunOK(t, base, "status"); !strings.Contains(out, "complex=true") {
		t.Errorf("status does not show that H-1 is complex:\n%s", out)
	}
	for _, hp := range mustStatusViewJSON(t, repo).Progress.Handoffs {
		if !strings.Contains(hp.NextAction, "kvasir rework --id H-1") {
			t.Errorf("%s suggests %q", hp.ID, hp.NextAction)
		}
	}
	mustRunOK(t, base, "rework", "--id", "H-1", "--actor", "claude")
	view := mustStatusViewJSON(t, repo).Progress
	if got := view.Stimuli[0].Responsible; got == nil || got.HandoffID != "H-1" || len(view.Blockers) != 0 {
		t.Errorf("the old review hides round 2: %+v, blockers %+v", got, view.Blockers)
	}
}

func assertStatusState(t *testing.T, repo string, want progressState) {
	t.Helper()
	code, humanOut, stderr := runCLI(t, "--repo", repo, "status")
	if code != bus.ExitOK || stderr != "" {
		t.Fatalf("status (%s) failed: code=%d stderr=%q", want, code, stderr)
	}
	if !strings.Contains(humanOut, "state="+string(want)) {
		t.Fatalf("expected human status to contain state=%s, got:\n%s", want, humanOut)
	}
	view := mustStatusViewJSON(t, repo)
	if view.Progress.State != want || view.Progress.Handoffs[0].State != want {
		t.Fatalf("expected JSON state=%s, got bus=%s handoff=%s", want, view.Progress.State, view.Progress.Handoffs[0].State)
	}
}

func writeIncompleteTurnDiagnostic(t *testing.T, repo string) {
	t.Helper()
	diagDir := filepath.Join(repo, ".kvasir", "sessions", "diagnostics")
	if err := os.MkdirAll(diagDir, 0o700); err != nil {
		t.Fatal(err)
	}
	zero := 0
	rec := session.AttemptDiagnostic{
		SchemaVersion: 1,
		InvocationID:  "inv-test-1",
		Attempt:       1,
		Role:          session.RoleImplement,
		Family:        "gemini",
		Provider:      "gemini",
		Stm:           "STM-0001",
		HandoffID:     "H-0001",
		Round:         1,
		Epoch:         1,
		StartedAt:     "2026-12-20T00:00:00Z",
		FinishedAt:    "2026-12-20T00:00:05Z",
		Started:       true,
		ExitCode:      &zero,
		BusOutcome:    "incomplete_claimed",
		SignalState:   "parsed",
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(diagDir, "inv-test-1-a1.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStatusIsStrictlyReadOnlyAndPreservesJSONContract(t *testing.T) {
	t.Parallel()
	// Uninitialized repo check: status fails cleanly without creating .kvasir/.
	uninit := setupGitRepo(t)
	if code, _, _ := runCLI(t, "--repo", uninit, "status"); code == bus.ExitOK {
		t.Fatalf("expected non-zero exit on uninitialized repo")
	}
	if _, err := os.Stat(filepath.Join(uninit, ".kvasir")); !os.IsNotExist(err) {
		t.Fatalf("status on uninitialized repo must not create .kvasir/, stat err=%v", err)
	}

	bin, repo := setupRejectedReviewFixture(t)
	_ = bin
	reg, err := session.OpenRegistry(repo)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := reg.Acquire(session.Entry{
		LogicalName: "gemini-owner-test",
		Family:      "gemini",
		Provider:    "gemini",
		Role:        session.RoleOwner,
		Stm:         "STM-0776",
	})
	if err != nil {
		_ = reg.Close()
		t.Fatal(err)
	}
	_ = reg.Release(entry.Key, entry.InvocationID, "conv-ro")
	_ = reg.Close()

	before := captureBusAndSessionFiles(t, repo)
	rawSnap := readRawBusSnapshot(t, repo)

	if code, _, stderr := runCLI(t, "--repo", repo, "status"); code != bus.ExitOK || stderr != "" {
		t.Fatalf("human status failed: code=%d stderr=%q", code, stderr)
	}
	jsonCode, jsonOut, jsonErr := runCLI(t, "--repo", repo, "--json", "status")
	if jsonCode != bus.ExitOK || jsonErr != "" {
		t.Fatalf("json status failed: code=%d stderr=%q", jsonCode, jsonErr)
	}

	after := captureBusAndSessionFiles(t, repo)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("kvasir status mutated on-disk bus/event/handoff/session files")
	}
	assertStatusJSONBackwardCompatible(t, jsonOut, rawSnap)
}

func captureBusAndSessionFiles(t *testing.T, repo string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	kvasirDir := filepath.Join(repo, ".kvasir")
	for _, rel := range []string{"bus.json", "events.jsonl"} {
		data, err := os.ReadFile(filepath.Join(kvasirDir, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		files[rel] = string(data)
	}
	for _, sub := range []string{"stimuli", "handoffs", "dlq", "sessions", filepath.Join("sessions", "diagnostics")} {
		dir := filepath.Join(kvasirDir, sub)
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatalf("readdir %s: %v", sub, err)
		}
		for _, e := range entries {
			if e.IsDir() || strings.HasSuffix(e.Name(), ".lock") {
				continue
			}
			rel := filepath.Join(sub, e.Name())
			data, err := os.ReadFile(filepath.Join(kvasirDir, rel))
			if err != nil {
				t.Fatalf("read %s: %v", rel, err)
			}
			files[rel] = string(data)
		}
	}
	return files
}

func readRawBusSnapshot(t *testing.T, repo string) bus.Snapshot {
	t.Helper()
	b, _, err := openBus(globalOpts{repo: repo, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	snap, err := b.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func assertStatusJSONBackwardCompatible(t *testing.T, jsonOut string, wantSnap bus.Snapshot) {
	t.Helper()
	if strings.Count(strings.TrimSpace(jsonOut), "\n") != 0 {
		t.Fatalf("expected single-line JSON envelope on stdout, got:\n%s", jsonOut)
	}
	env := assertJSONOK(t, jsonOut)
	if _, ok := env["warnings"].([]any); !ok {
		t.Fatalf("expected warnings array in JSON envelope, got %T", env["warnings"])
	}
	dataMap, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("expected data object, got %T", env["data"])
	}
	wantRaw, err := json.Marshal(wantSnap)
	if err != nil {
		t.Fatal(err)
	}
	var wantMap map[string]any
	if err := json.Unmarshal(wantRaw, &wantMap); err != nil {
		t.Fatal(err)
	}
	for k, wantVal := range wantMap {
		gotVal, exists := dataMap[k]
		if !exists || !reflect.DeepEqual(gotVal, wantVal) {
			t.Fatalf("existing JSON key %q changed:\ngot:  %#v\nwant: %#v", k, gotVal, wantVal)
		}
	}
	if _, hasProgress := dataMap["progress"]; !hasProgress {
		t.Fatalf("expected additive progress key in status data: %v", dataMap)
	}
}

func buildTestBinary(t *testing.T) string {
	t.Helper()
	return buildGoBinary(t, "kvasir", ".")
}

func writeExecutableStub(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func configureFamilyWakeCmds(t *testing.T, repo, kvasirBin, claudeBin, geminiBin string) {
	t.Helper()
	cfgPath := filepath.Join(repo, "kvasir.toml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	claudeWake := fmt.Sprintf(`wake_cmd = [%q, "--repo", %q, "wake-worker", "--provider", "claude", "--bin", %q]`, kvasirBin, repo, claudeBin)
	geminiWake := fmt.Sprintf(`wake_cmd = [%q, "--repo", %q, "wake-worker", "--provider", "gemini", "--bin", %q]`, kvasirBin, repo, geminiBin)
	updated := strings.Replace(string(raw), `wake_cmd = ["claude-wake"]`, claudeWake, 1)
	updated = strings.Replace(updated, `wake_cmd = ["gemini-wake"]`, geminiWake, 1)
	updated = strings.Replace(updated, `integration_cmd = ["go", "test", "./..."]`, `integration_cmd = ["true"]`, 1)
	if err := os.WriteFile(cfgPath, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(runGitOut(t, repo, "status", "--porcelain", "kvasir.toml")) != "" {
		commitFixtureFile(t, repo, "kvasir.toml", "configure wake_cmd launchers")
	}
}

func mustStatusViewJSON(t *testing.T, repo string) statusView {
	t.Helper()
	code, out, stderr := runCLI(t, "--repo", repo, "--json", "status")
	if code != bus.ExitOK || stderr != "" {
		t.Fatalf("kvasir --json status: code=%d stderr=%q out=%s", code, stderr, out)
	}
	var env struct {
		Status string     `json:"status"`
		Data   statusView `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("unmarshal statusView: %v\n%s", err, out)
	}
	if env.Status != "ok" {
		t.Fatalf("expected status=ok, got %q", env.Status)
	}
	return env.Data
}

func assertSingleTrailingFixLine(t *testing.T, stderr, wantRule, wantFixSubstr string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected error + Fix lines on stderr, got:\n%s", stderr)
	}
	errLine := lines[len(lines)-2]
	fixLine := lines[len(lines)-1]
	if !strings.HasPrefix(errLine, "error ["+wantRule+"]: ") {
		t.Fatalf("expected error [%s] line before Fix, got %q in:\n%s", wantRule, errLine, stderr)
	}
	if !strings.HasPrefix(fixLine, "Fix: ") || !strings.Contains(fixLine, wantFixSubstr) {
		t.Fatalf("expected single trailing Fix line containing %q, got %q", wantFixSubstr, fixLine)
	}
}

func assertJSONErrorCodeAndFix(t *testing.T, stdout, wantCode, wantFixSubstr string) {
	t.Helper()
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal json error envelope: %v\n%s", err, stdout)
	}
	if env.Status != "error" || env.Error.Code != wantCode || !strings.Contains(env.Error.Fix, wantFixSubstr) {
		t.Fatalf("unexpected json error envelope (want code=%s fix~=%s): %+v", wantCode, wantFixSubstr, env)
	}
}

func TestStatusOwnerDiagnostic(t *testing.T) {
	stm := model.Stimulus{ID: "STM-0001", Owner: "gemini", Status: model.StimulusActive}
	h := model.Handoff{Stm: stm.ID, ID: "H-0001", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 2, ClaimEpoch: 3}
	env := &inspectEnv{repoDir: t.TempDir(), events: eventsSummary{byStm: make(map[model.StimulusID]confirmedAction)}}
	d := session.AttemptDiagnostic{Role: session.RoleOwner, Family: stm.Owner, Stm: stm.ID, HandoffID: h.ID, Round: h.Round, Epoch: h.ClaimEpoch}
	for _, tc := range []struct {
		outcome, code string
	}{
		{"owner_error", "INTERNAL"},
		{"incomplete_owner_decision", "INCOMPLETE_OWNER_DECISION"},
	} {
		d.BusOutcome = tc.outcome
		env.diagnostics = []diagRecord{{diag: d, path: "owner.json", finishedNs: 10}}
		hp := handoffProgress{}
		b := classifyDeliveredHandoff(env, stm, h, &hp)
		if b == nil || b.Code != tc.code || b.Diagnostic != "owner.json" || hp.State != stateBlocked || hp.DiagnosticOutcome != tc.outcome {
			t.Errorf("delivered %s: blocker=%+v progress=%+v", tc.outcome, b, hp)
		}
	}
	h.ClaimEpoch++
	if b := classifyDeliveredHandoff(env, stm, h, &handoffProgress{}); b != nil {
		t.Errorf("stale epoch: %+v", b)
	}
	h.ClaimEpoch--
	env.events.byStm[stm.ID] = confirmedAction{TsNs: 11}
	if b := classifyDeliveredHandoff(env, stm, h, &handoffProgress{}); b != nil {
		t.Errorf("stale delivery: %+v", b)
	}
}

func TestStatusRemembersLaunchFailure(t *testing.T) {
	t.Parallel()
	bin := buildTestBinary(t)
	repo := setupBoundaryRepo(t, bin)
	stub := writeExecutableStub(t, "provider", "#!/bin/sh\nexit 0\n")
	configureFamilyWakeCmds(t, repo, bin, stub, stub)
	ev := watch.WakeEvent{Family: "gemini", Type: watch.WakeReady, Stm: "STM-0001", HandoffID: "H-0001", Kind: "implement", Round: 1}
	n := watch.ExecNotifier{Dir: repo}
	if err := n.WakeEvent(t.Context(), ev, []string{bin, "--repo", repo, "--json", "wake-worker", "--tier", "4"}); err == nil || !strings.HasPrefix(err.Error(), "error [USAGE]") {
		t.Errorf("invalid tier should return USAGE, got %v", err)
	}
	requireLaunchBlocker(t, repo, "LAUNCH_FAILED")
	if err := n.WakeEvent(t.Context(), ev, []string{bin, "--repo", repo, "--json", "wake-worker", "--provider", "gemini", "--bin", filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("missing provider started")
	}
	requireLaunchBlocker(t, repo, "MISSING_CLI")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := n.WakeEvent(ctx, ev, []string{"sh", "-c", "exec sleep 5"}); err == nil {
		t.Fatal("timeout succeeded")
	}
	requireLaunchBlocker(t, repo, "WAKE_TIMEOUT")
	if err := n.WakeEvent(t.Context(), ev, []string{"sh", "-c", "exit 0"}); err != nil {
		t.Fatal(err)
	}
	if view := mustStatusViewJSON(t, repo); len(view.Progress.Blockers) > 0 && view.Progress.Blockers[0].Code == "WAKE_TIMEOUT" {
		t.Fatal("old failure survived success")
	}
}

func requireLaunchBlocker(t *testing.T, repo, code string) {
	t.Helper()
	view := mustStatusViewJSON(t, repo)
	if len(view.Progress.Blockers) != 1 || view.Progress.Blockers[0].Code != code || !strings.Contains(view.Progress.Blockers[0].Summary, "watcher") {
		t.Errorf("want %s from watcher, got %+v", code, view.Progress.Blockers)
	}
}

// Status names who has to act on a review, and is silent about one that no longer matters.
func TestStatusOfReviewThatStopped(t *testing.T) {
	stm := model.Stimulus{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}
	parent := model.Handoff{Stm: stm.ID, ID: "H-1", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1}
	review := model.Handoff{Stm: stm.ID, ID: "V-1", ParentID: &parent.ID, Kind: model.KindVerify, Status: model.HandoffAsked, Round: 1}
	env := &inspectEnv{snap: bus.Snapshot{Handoffs: []model.Handoff{parent, review}}}
	var hp handoffProgress
	classifyDeliveredHandoff(env, stm, parent, &hp)
	if hp.State != stateWaiting || hp.ResponsibleFamily != stm.Owner || hp.ResponsibleRole != string(session.RoleOwner) {
		t.Errorf("a paused review waits for its owner: %+v", hp)
	}

	stm.Status, parent.Status, parent.Round, review.Status = model.StimulusSettled, model.HandoffSettled, 2, model.HandoffDLQ
	env.snap.Handoffs = []model.Handoff{parent, review}
	hp = handoffProgress{}
	if b := classifyDLQHandoff(env, stm, review, &hp); b != nil || hp.State != stateIdle {
		t.Errorf("an old review of a settled stimulus: blocker=%+v progress=%+v", b, hp)
	}
}

// A question shows up as blocked work with the command that answers it, and the answer lets the
// same worker continue.
func TestStatusShowsOpenQuestion(t *testing.T) {
	t.Setenv(session.EnvTier, "1")
	repo := initFixtureGitRepo(t)
	base := []string{"--repo", repo}
	mustRunOK(t, base, "init", "--branch", "main", "--write-config")
	commitFixtureFile(t, repo, "kvasir.toml", "config")
	mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "H-1", "--dedupe", "d", "--write", "foo.go", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "gemini")
	dir := t.TempDir()
	question, blank, missing := filepath.Join(dir, "question.txt"), filepath.Join(dir, "blank.txt"), filepath.Join(dir, "missing.txt")
	for path, text := range map[string]string{question: "json or toml?\nThe floor is permanence=automated.\n", blank: " \n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, verb := range []string{"ask", "answer"} {
		for _, tc := range []struct {
			source []string
			want   string
		}{
			{nil, "exactly one of --text and --file"},
			{[]string{"--text", "json", "--file", question}, "exactly one of --text and --file"},
			{[]string{"--file", blank}, "blank.txt is empty"},
			{[]string{"--file", missing}, "missing.txt: no such file"},
		} {
			args := slices.Concat(base, []string{verb, "--id", "H-1", "--actor", "gemini", "--epoch", "1"}, tc.source)
			if code, _, stderr := runCLI(t, args...); code != bus.ExitUsage || !strings.Contains(stderr, tc.want) {
				t.Errorf("%s %q: exit %d, %s", verb, tc.source, code, stderr)
			}
		}
	}
	mustRunOK(t, base, "ask", "--id", "H-1", "--actor", "gemini", "--epoch", "1", "--file", question)

	view := mustStatusViewJSON(t, repo)
	hp := view.Progress.Handoffs[0]
	if hp.State != stateBlocked || hp.Blocker != "question_open" || !strings.Contains(hp.Reason, "json or toml?\nThe floor is permanence=automated.") ||
		!strings.Contains(hp.NextAction, "kvasir answer --id H-1 --actor human --epoch 1 ") || !strings.Contains(hp.Reason, "nobody is alerted") {
		t.Fatalf("state=%s blocker=%q reason=%q next=%q", hp.State, hp.Blocker, hp.Reason, hp.NextAction)
	}
	if code, _, _ := runCLI(t, "--repo", repo, "claim", "--actor", "codex"); code == 0 {
		t.Fatal("an open question was claimed")
	}
	mustRunOK(t, base, "answer", "--id", "H-1", "--actor", "human", "--epoch", "1", "--text", "json")
	mustRunOK(t, base, "claim", "--actor", "gemini")
	mustRunOK(t, base, "ask", "--id", "H-1", "--actor", "gemini", "--epoch", "2", "--text", "tabs?")
	mustRunOK(t, base, "answer", "--id", "H-1", "--actor", "human", "--epoch", "2", "--file", question)
	mustRunOK(t, base, "claim", "--actor", "gemini")
	mustRunOK(t, base, "doctor")
	events, err := os.ReadFile(filepath.Join(repo, ".kvasir", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"verb":"ask"`, `"tier":1`, `"question":"tabs?"`, `"answer":"json"`, `"answer":"json or toml?\nThe floor is permanence=automated.","answered_by":"human"`} {
		if !strings.Contains(string(events), want) {
			t.Errorf("events lack %s", want)
		}
	}
}
