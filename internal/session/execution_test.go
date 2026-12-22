package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

type hookRunner struct {
	mu    sync.Mutex
	calls int
	onRun func(call int, args []string, dir string, env []string) ExecResult
}

func (r *hookRunner) Run(_ context.Context, _ string, args []string, dir string, env []string) ExecResult {
	r.mu.Lock()
	r.calls++
	call := r.calls
	fn := r.onRun
	r.mu.Unlock()
	if fn != nil {
		return fn(call, args, dir, env)
	}
	return ExecResult{Started: true, Stdout: []byte(`{"session_id":"sid-hook"}`)}
}

func listExecutionIDs(t *testing.T, repo string) []string {
	t.Helper()
	dir := filepath.Join(repo, ".kvasir", "executions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir %s: %v", dir, err)
	}
	seen := make(map[string]struct{})
	for _, e := range entries {
		name := e.Name()
		if idx := strings.LastIndex(name, "-a"); idx > 0 {
			seen[name[:idx]] = struct{}{}
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func exitCodeErr(t *testing.T, code int) error {
	t.Helper()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(t.Context(), "cmd", "/c", fmt.Sprintf("exit %d", code))
	} else {
		cmd = exec.CommandContext(t.Context(), "sh", "-c", fmt.Sprintf("exit %d", code))
	}
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != code {
		t.Fatalf("expected ExitError(%d), got %v", code, err)
	}
	return err
}

func signalExitErr(t *testing.T) error {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signal exit codes not meaningful on Windows")
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-c", "kill -TERM $$")
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() >= 0 {
		t.Fatalf("expected signal ExitError with ExitCode < 0, got %v", err)
	}
	return err
}

func newWorkerFixture(t *testing.T, fam model.FamilyID) (*WorkerAdapter, *seqBus, *Registry) {
	t.Helper()
	sb := &seqBus{
		fakeBus: fakeBus{
			cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{
				fam: {MaxWIP: 2, Tiers: map[string]model.TierConfig{"2": {Model: "test-model", Effort: "high"}}},
			}},
			snap: bus.Snapshot{
				Bus:     model.Bus{Mode: model.ModeCruise},
				Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "codex", Status: model.StimulusActive}},
				Handoffs: []model.Handoff{
					{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffReady},
				},
			},
			claimRet: model.Handoff{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2},
		},
	}
	ad, _, reg := setupAdapter(t, &sb.fakeBus, &fakeRunner{}, string(fam))
	ad.bus = sb
	return ad, sb, reg
}

func mustReadAttempt(t *testing.T, repo, id string, attempt int) execution.Attempt {
	t.Helper()
	a, err := execution.ReadAttempt(repo, id, attempt)
	if err != nil {
		t.Fatalf("ReadAttempt(%s, %d): %v", id, attempt, err)
	}
	return a
}

func TestExecutionLiveStartObservableBeforeProviderReturns(t *testing.T) {
	ad, sb, _ := newWorkerFixture(t, "gemini")
	delivered := sb.snap
	delivered.Handoffs = []model.Handoff{
		{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffDelivered},
	}
	sb.snaps = []bus.Snapshot{sb.snap, delivered}

	var observed execution.Attempt
	var observedErr error
	var observedID string
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		ids := listExecutionIDs(t, ad.primaryRepo)
		if len(ids) != 1 {
			t.Errorf("expected 1 live execution id, got %v", ids)
			return ExecResult{Started: true}
		}
		observedID = ids[0]
		observed, observedErr = execution.ReadAttempt(ad.primaryRepo, observedID, 1)
		return ExecResult{Started: true, Stdout: []byte(`{"session_id":"sid-live"}`)}
	}}

	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); err != nil {
		t.Fatalf("HandleWake: %v", err)
	}
	assertLiveStart(t, observed, observedErr)
	final := mustReadAttempt(t, ad.primaryRepo, observedID, 1)
	if !final.Complete() || final.Outcome.ExitCode == nil || *final.Outcome.ExitCode != 0 || final.Outcome.Result != execution.ResultCompletedTransition {
		t.Fatalf("unexpected final outcome: %+v", final.Outcome)
	}
}

func assertLiveStart(t *testing.T, a execution.Attempt, err error) {
	t.Helper()
	if err != nil || a.Outcome != nil || a.Complete() {
		t.Fatalf("expected live start with nil outcome before return, got attempt=%+v err=%v", a, err)
	}
	s := a.Start
	got := [7]any{s.Family, s.Role, s.HandoffID, s.Round, s.Epoch, s.RequestedModel, s.Effort}
	want := [7]any{"gemini", "implement", "H-A", 1, uint64(2), "test-model", "high"}
	if got != want {
		t.Fatalf("live start metadata = %v, want %v", got, want)
	}
}

func seedPriorSession(t *testing.T, ad *WorkerAdapter, reg *Registry, role Role, stm model.StimulusID, hid model.HandoffID, sid string) {
	t.Helper()
	fam := model.FamilyID(ad.provider.Name())
	key := Key(ad.primaryRepo, fam, stm, role, hid)
	e, err := reg.Acquire(Entry{Key: key, LogicalName: "prior", Family: fam, Provider: ad.provider.Name(), Role: role, Stm: stm})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Release(key, e.InvocationID, sid); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionWorkerRebuildDistinctAttemptsAndSingleKey(t *testing.T) {
	ad, sb, reg := newWorkerFixture(t, "claude")
	seedPriorSession(t, ad, reg, RoleImplement, "STM-1", "H-A", "expired-sid-1")
	claimed := sb.snap
	claimed.Handoffs = []model.Handoff{
		{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffClaimed, ClaimedBy: famPtr("claude")},
	}
	sb.snaps = []bus.Snapshot{sb.snap, claimed, claimed}

	exit7 := exitCodeErr(t, 7)
	ad.runner = &hookRunner{onRun: func(call int, _ []string, _ string, _ []string) ExecResult {
		if call == 1 {
			return ExecResult{Started: true, Stderr: []byte("Error: No conversation found with session ID: expired-sid-1\n"), Err: exit7}
		}
		return ExecResult{Started: true, Stdout: []byte(`{"session_id":"fresh-sid-2"}`)}
	}}

	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("expected ErrIncompleteTurn after rebuild, got %v", err)
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 {
		t.Fatalf("expected single invocation id across rebuild, got %v", ids)
	}
	assertRebuildPair(t, ad.primaryRepo, ids[0], 7, execution.ResultIncompleteClaimed)
	for i, mode := range []execution.SessionMode{execution.SessionModeResumed, execution.SessionModeRebuilt} {
		a := mustReadAttempt(t, ad.primaryRepo, ids[0], i+1)
		if a.LaunchIdentity == nil || a.LaunchIdentity.SessionMode != mode || a.ObservedIdentity != nil {
			t.Fatalf("attempt %d identity = %+v, want %s and no served model", i+1, a.LaunchIdentity, mode)
		}
	}
}

func assertRebuildPair(t *testing.T, repo, id string, firstExit int, secondResult string) {
	t.Helper()
	assertAttemptOutcome(t, repo, id, 1, true, execution.ResultSessionLostRebuilding, firstExit)
	assertAttemptOutcome(t, repo, id, 2, false, secondResult, 0)
}

func assertAttemptOutcome(t *testing.T, repo, id string, attempt int, wantLost bool, wantResult string, wantExit int) {
	t.Helper()
	a := mustReadAttempt(t, repo, id, attempt)
	if !a.Complete() || a.Outcome.SessionLost != wantLost || a.Outcome.Result != wantResult {
		t.Fatalf("unexpected attempt %d: %+v", attempt, a)
	}
	if a.Outcome.ExitCode == nil || *a.Outcome.ExitCode != wantExit {
		t.Fatalf("attempt %d exit_code = %v, want %d", attempt, a.Outcome.ExitCode, wantExit)
	}
}

func TestExecutionOwnerRebuildAndOutcomeCodes(t *testing.T) {
	pre := settledReviewSnap(model.ModeCruise, model.VerdictReject, true)
	sb := &seqBus{
		fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{
			"gemini": {MaxWIP: 1, Tiers: map[string]model.TierConfig{"2": {Model: "owner-m", Effort: "medium"}}},
		}}, snap: pre},
	}
	ad, _, reg := setupAdapter(t, &sb.fakeBus, &fakeRunner{}, "gemini")
	ad.bus = sb
	seedPriorSession(t, ad, reg, RoleOwner, "STM-0776", "", "old-owner-conv")
	exit3 := exitCodeErr(t, 3)
	ad.runner = &hookRunner{onRun: func(call int, _ []string, _ string, _ []string) ExecResult {
		if call == 1 {
			return ExecResult{Started: true, Stderr: []byte("error: conversation \"old-owner-conv\" not found\n"), Err: exit3}
		}
		return ExecResult{Started: true, Stdout: []byte(`{"conversation_id":"new-owner-conv","status":"SUCCESS"}`)}
	}}

	if err := ad.HandleWake(t.Context(), settledReviewEvent()); !errors.Is(err, ErrIncompleteOwnerDecision) {
		t.Fatalf("expected ErrIncompleteOwnerDecision, got %v", err)
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 {
		t.Fatalf("expected 1 invocation id, got %v", ids)
	}
	a1 := mustReadAttempt(t, ad.primaryRepo, ids[0], 1)
	if a1.Start.Role != "owner" || a1.Start.HandoffID != "H-0002" || a1.Start.Round != 1 || a1.Start.Epoch != 2 {
		t.Fatalf("unexpected owner start tuple: %+v", a1.Start)
	}
	if a1.Start.RequestedModel != "owner-m" || a1.Start.Effort != "medium" {
		t.Fatalf("unexpected owner launch metadata: %+v", a1.Start)
	}
	assertRebuildPair(t, ad.primaryRepo, ids[0], 3, execution.ResultIncompleteOwnerDecision)
}

func TestExecutionOwnerFailedSettleLedgerMatchesPostCheck(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*bus.Snapshot)
		wantErr    error
		wantResult string
	}{
		{
			name:       "unchanged actionable decision",
			mutate:     func(s *bus.Snapshot) { s.Bus.Seq++ },
			wantErr:    ErrIncompleteOwnerDecision,
			wantResult: execution.ResultIncompleteOwnerDecision,
		},
		{
			name: "rework advances round",
			mutate: func(s *bus.Snapshot) {
				s.Handoffs[0].Status = model.HandoffReady
				s.Handoffs[0].Round++
			},
			wantErr:    nil,
			wantResult: execution.ResultOwnerExitOK,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runOwnerFailedSettleLedgerCase(t, tc.mutate, tc.wantErr, tc.wantResult)
		})
	}
}

func runOwnerFailedSettleLedgerCase(t *testing.T, mutate func(*bus.Snapshot), wantErr error, wantResult string) {
	t.Helper()
	ev, pre := ownerWakeFixture(watch.WakeFailedSettle)
	_, post := ownerWakeFixture(watch.WakeFailedSettle)
	mutate(&post)
	sb := &seqBus{
		fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{
			"gemini": {MaxWIP: 1, Tiers: map[string]model.TierConfig{"2": {Model: "owner-fs-model", Effort: "high"}}},
		}}},
		snaps: []bus.Snapshot{pre, pre, post},
	}
	hr := &hookRunner{}
	ad, _, reg := setupAdapter(t, &sb.fakeBus, &fakeRunner{}, "gemini")
	ad.bus = sb
	ad.runner = hr

	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, wantErr) {
		t.Fatalf("HandleWake err = %v, want %v", err, wantErr)
	}
	if hr.calls != 1 {
		t.Fatalf("runner calls = %d, want 1", hr.calls)
	}
	assertOwnerFailedSettleAttempt(t, ad.primaryRepo, reg, wantResult)
	assertSessionAndSlotReleased(t, reg, "gemini")
}

func assertOwnerFailedSettleAttempt(t *testing.T, repo string, reg *Registry, wantResult string) {
	t.Helper()
	ids := listExecutionIDs(t, repo)
	if len(ids) != 1 {
		t.Fatalf("expected 1 invocation id, got %v", ids)
	}
	d, _ := readLatestDiag(t, reg)
	a := mustReadAttempt(t, repo, ids[0], 1)
	if d.InvocationID != ids[0] || d.BusOutcome != wantResult {
		t.Fatalf("diagnostic mismatch: id=%q outcome=%q want id=%q outcome=%q", d.InvocationID, d.BusOutcome, ids[0], wantResult)
	}
	// Original launch tuple must be retained from pre-turn state, matching diagnostics.
	gotTuple := [6]any{a.Start.Role, a.Start.Stm, a.Start.HandoffID, a.Start.Round, a.Start.Epoch, a.Start.RequestedModel + ":" + a.Start.Effort}
	diagTuple := [6]any{string(d.Role), string(d.Stm), string(d.HandoffID), d.Round, uint64(d.Epoch), d.Model + ":" + d.Effort}
	wantTuple := [6]any{"owner", "STM-0776", "H-0001", 1, uint64(1), "owner-fs-model:high"}
	if gotTuple != wantTuple || gotTuple != diagTuple {
		t.Fatalf("launch tuple mismatch: start=%v diag=%v want=%v", gotTuple, diagTuple, wantTuple)
	}
	assertAttemptOutcome(t, repo, ids[0], 1, false, wantResult, 0)
}

func TestExecutionStartFailurePreventsSpawnAndReleasesResources(t *testing.T) {
	ad, sb, reg := newWorkerFixture(t, "gemini")
	if err := os.WriteFile(filepath.Join(ad.primaryRepo, ".kvasir", "executions"), []byte("block"), 0o600); err != nil {
		t.Fatal(err)
	}
	hr := &hookRunner{}
	ad.runner = hr

	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}
	err := ad.HandleWake(t.Context(), ev)
	if err == nil || !strings.Contains(err.Error(), "persist execution start") {
		t.Fatalf("expected actionable start persistence error, got %v", err)
	}
	if hr.calls != 0 || !slices.Contains(sb.releases, "H-A") {
		t.Fatalf("expected 0 calls and claim release, calls=%d releases=%v", hr.calls, sb.releases)
	}
	list, listErr := reg.List()
	if listErr != nil || len(list) != 1 || list[0].InvocationID != "" {
		t.Fatalf("expected registry session released, list=%+v err=%v", list, listErr)
	}
	if err := reg.ReserveSlot("gemini", 1, "check-slot", "verify"); err != nil {
		t.Fatalf("expected capacity slot released: %v", err)
	}
}

func TestExecutionOutcomeFailureLogsSafeWarningAndPreservesResult(t *testing.T) {
	ad, sb, reg := newWorkerFixture(t, "gemini")
	var warnBuf bytes.Buffer
	ad.logger = &warnBuf
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		ids := listExecutionIDs(t, ad.primaryRepo)
		if len(ids) == 1 {
			bad := filepath.Join(ad.primaryRepo, ".kvasir", "executions", ids[0]+"-a1.outcome.json")
			_ = os.WriteFile(bad, []byte(`{"conflict":true}`), 0o600)
		}
		return ExecResult{
			Started: true,
			Stdout:  []byte(`{"session_id":"secret-sid-123","cost_usd":9.99}`),
			Stderr:  []byte("sk-secret-token-xyz prompt=my-secret-prompt"),
		}
	}}
	claimed := sb.snap
	claimed.Handoffs = []model.Handoff{
		{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffClaimed, ClaimedBy: famPtr("gemini")},
	}
	sb.snaps = []bus.Snapshot{sb.snap, claimed}

	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("expected original ErrIncompleteTurn preserved, got %v", err)
	}
	assertSafeOutcomeWarning(t, warnBuf.String(), reg)
}

func assertSafeOutcomeWarning(t *testing.T, warn string, reg *Registry) {
	t.Helper()
	if !strings.Contains(warn, "failed to write execution outcome") {
		t.Fatalf("expected outcome failure warning, got %q", warn)
	}
	for _, secret := range []string{"secret-sid-123", "sk-secret-token-xyz", "my-secret-prompt"} {
		if strings.Contains(warn, secret) {
			t.Fatalf("warning leaked sensitive value %q: %q", secret, warn)
		}
	}
	list, _ := reg.List()
	if len(list) != 1 || list[0].InvocationID != "" || list[0].ProviderSessionID != "secret-sid-123" {
		t.Fatalf("expected session released and provider ID preserved, list=%+v", list)
	}
	d, _ := readLatestDiag(t, reg)
	if d.BusOutcome != execution.ResultIncompleteClaimed {
		t.Fatalf("expected diagnostic preserved, got %+v", d)
	}
}

func TestExecutionRunnerErrorSignalExitAndSessionLossWithoutRebuild(t *testing.T) {
	t.Run("runner error records unstarted nil exit", testExecutionRunnerError)
	t.Run("signal termination records nil exit code", testExecutionSignalExit)
	t.Run("session loss without reverify records provider_error", testExecutionSessionLossNoRebuild)
}

func testExecutionRunnerError(t *testing.T) {
	ad, sb, _ := newWorkerFixture(t, "gemini")
	ad.provider = failingBuildProvider{Provider: ad.provider, err: errors.New("bad binary sk-secret")}
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); err == nil {
		t.Fatal("expected runner error")
	}
	if !slices.Contains(sb.releases, "H-A") {
		t.Fatalf("expected claim released on unstarted runner error, releases=%v", sb.releases)
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	a := mustReadAttempt(t, ad.primaryRepo, ids[0], 1)
	if !a.Complete() || a.Outcome.Started || a.Outcome.ExitCode != nil || a.Outcome.Result != execution.ResultRunnerError {
		t.Fatalf("unexpected runner error attempt: %+v", a)
	}
}

func testExecutionSignalExit(t *testing.T) {
	sigErr := signalExitErr(t)
	ad, _, _ := newWorkerFixture(t, "gemini")
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		return ExecResult{Started: true, Err: sigErr}
	}}
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, sigErr) {
		t.Fatalf("expected sigErr, got %v", err)
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	a := mustReadAttempt(t, ad.primaryRepo, ids[0], 1)
	if !a.Complete() || !a.Outcome.Started || a.Outcome.ExitCode != nil || a.Outcome.Result != execution.ResultProviderError {
		t.Fatalf("unexpected signal exit attempt: %+v", a)
	}
}

func testExecutionSessionLossNoRebuild(t *testing.T) {
	ad, sb, reg := newWorkerFixture(t, "claude")
	seedPriorSession(t, ad, reg, RoleImplement, "STM-1", "H-A", "old-sid-lost")
	sb.snap.Handoffs[0].Status = model.HandoffDelivered
	exit1 := exitCodeErr(t, 1)
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		return ExecResult{Started: true, Stderr: []byte("Error: No conversation found with session ID: old-sid-lost\n"), Err: exit1}
	}}
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"}
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, exit1) {
		t.Fatalf("expected exit1, got %v", err)
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	a1 := mustReadAttempt(t, ad.primaryRepo, ids[0], 1)
	if !a1.Complete() || !a1.Outcome.SessionLost || a1.Outcome.Result != execution.ResultProviderError {
		t.Fatalf("unexpected attempt 1: %+v", a1)
	}
	if _, err := execution.ReadAttempt(ad.primaryRepo, ids[0], 2); !errors.Is(err, execution.ErrStartNotFound) {
		t.Fatalf("attempt 2 must not exist when reverify failed, err=%v", err)
	}
}

type failingBuildProvider struct {
	Provider
	err error
}

func (f failingBuildProvider) BuildInvocation(InvocationRequest) (string, []string, string, error) {
	return "", nil, "", f.err
}

func TestExecutionPrivacyAndAttempt2StartFailure(t *testing.T) {
	t.Run("no sensitive values persisted", testExecutionPrivacy)
	t.Run("attempt 2 start failure blocks rebuild and releases resources", testExecutionAttempt2StartFailure)
	t.Run("attempt 2 build failure releases claim", testExecutionAttempt2BuildFailureReleasesClaim)
	t.Run("attempt 2 started provider error preserves claim", testExecutionAttempt2StartedErrorPreservesClaim)
	t.Run("missing outcome after interruption is unknown", testExecutionMissingOutcomeUnknown)
}

func testExecutionPrivacy(t *testing.T) {
	ad, _, _ := newWorkerFixture(t, "gemini")
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		return ExecResult{
			Started: true,
			Stdout:  []byte(`{"session_id":"raw-prov-sid-999","usage":{"total_tokens":987654321},"cost_usd":12.34}`),
			Stderr:  []byte("Bearer supersecret sk-1234567890 /private/secret/path prompt-secret-text"),
		}
	}}
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}
	_ = ad.HandleWake(t.Context(), ev)
	ids := listExecutionIDs(t, ad.primaryRepo)
	execDir := filepath.Join(ad.primaryRepo, ".kvasir", "executions")
	forbidden := []string{
		"raw-prov-sid-999", "12.34", "supersecret",
		"sk-1234567890", "/private/secret/path", "prompt-secret-text",
		"do H-A", "KVASIR_REPO", ad.primaryRepo,
	}
	startRaw, err := os.ReadFile(filepath.Join(execDir, ids[0]+"-a1.start.json"))
	if err != nil {
		t.Fatal(err)
	}
	assertNoForbiddenSubstrings(t, "-a1.start.json", startRaw, append(slices.Clone(forbidden), "987654321"))
	outcomeRaw, err := os.ReadFile(filepath.Join(execDir, ids[0]+"-a1.outcome.json"))
	if err != nil {
		t.Fatal(err)
	}
	assertNoForbiddenSubstrings(t, "-a1.outcome.json", outcomeRaw, forbidden)
	if count := strings.Count(string(outcomeRaw), "987654321"); count != 1 {
		t.Fatalf("expected 987654321 exactly once in v2 outcome usage total, got %d in %s", count, outcomeRaw)
	}
	got := mustReadAttempt(t, ad.primaryRepo, ids[0], 1)
	if got.Usage == nil || got.Usage.TotalTokens == nil || *got.Usage.TotalTokens != 987654321 {
		t.Fatalf("expected v2 usage total_tokens=987654321, got %+v", got.Usage)
	}
	if got.Usage.Coverage != execution.CoveragePartial || got.Usage.ReportedCostUSD != nil {
		t.Fatalf("expected partial coverage and unknown reported cost, got %+v", got.Usage)
	}
}

func assertNoForbiddenSubstrings(t *testing.T, name string, raw []byte, forbidden []string) {
	t.Helper()
	text := string(raw)
	for _, s := range forbidden {
		if strings.Contains(text, s) {
			t.Fatalf("%s leaked forbidden value %q in %s", name, s, raw)
		}
	}
}

func testExecutionAttempt2StartFailure(t *testing.T) {
	ad, sb, reg := newWorkerFixture(t, "claude")
	seedPriorSession(t, ad, reg, RoleImplement, "STM-1", "H-A", "old-sid-r2")
	claimed := sb.snap
	claimed.Handoffs = []model.Handoff{
		{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffClaimed, ClaimedBy: famPtr("claude")},
	}
	sb.snaps = []bus.Snapshot{sb.snap, claimed}
	exit1 := exitCodeErr(t, 1)
	hr := &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		ids := listExecutionIDs(t, ad.primaryRepo)
		if len(ids) == 1 {
			p2 := filepath.Join(ad.primaryRepo, ".kvasir", "executions", ids[0]+"-a2.start.json")
			_ = os.WriteFile(p2, []byte("conflict"), 0o600)
		}
		return ExecResult{Started: true, Stderr: []byte("Error: No conversation found with session ID: old-sid-r2\n"), Err: exit1}
	}}
	ad.runner = hr
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1", HandoffID: "H-A"}
	err := ad.HandleWake(t.Context(), ev)
	if err == nil || !strings.Contains(err.Error(), "attempt 2") {
		t.Fatalf("expected attempt 2 start persistence error, got %v", err)
	}
	if hr.calls != 1 || !slices.Contains(sb.releases, "H-A") {
		t.Fatalf("attempt 2 start failure must not spawn and must release claim, calls=%d releases=%v", hr.calls, sb.releases)
	}
	assertSessionAndSlotReleased(t, reg, "claude")
	ids := listExecutionIDs(t, ad.primaryRepo)
	assertAttemptOutcome(t, ad.primaryRepo, ids[0], 1, true, execution.ResultSessionLostRebuilding, 1)
}

type secondBuildFailProvider struct {
	Provider
	mu    sync.Mutex
	calls int
}

func (p *secondBuildFailProvider) BuildInvocation(req InvocationRequest) (string, []string, string, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	if n > 1 {
		return "", nil, "", errors.New("rebuild build failed")
	}
	return p.Provider.BuildInvocation(req)
}

func (p *secondBuildFailProvider) IsSessionLostFor(sessionID string, res ExecResult) bool {
	return isSessionLostForEntry(p.Provider, sessionID, res)
}

func testExecutionAttempt2BuildFailureReleasesClaim(t *testing.T) {
	ad, sb, reg := newWorkerFixture(t, "claude")
	seedPriorSession(t, ad, reg, RoleImplement, "STM-1", "H-A", "old-sid-bf")
	claimed := sb.snap
	claimed.Handoffs = []model.Handoff{
		{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffClaimed, ClaimedBy: famPtr("claude")},
	}
	sb.snaps = []bus.Snapshot{sb.snap, claimed}
	ad.provider = &secondBuildFailProvider{Provider: ad.provider}
	exit1 := exitCodeErr(t, 1)
	hr := &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		return ExecResult{Started: true, Stderr: []byte("Error: No conversation found with session ID: old-sid-bf\n"), Err: exit1}
	}}
	ad.runner = hr
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); err == nil {
		t.Fatal("expected attempt 2 build error")
	}
	if hr.calls != 1 || !slices.Contains(sb.releases, "H-A") {
		t.Fatalf("unstarted rebuild must not launch and must release claim: calls=%d releases=%v", hr.calls, sb.releases)
	}
	assertSessionAndSlotReleased(t, reg, "claude")
	ids := listExecutionIDs(t, ad.primaryRepo)
	assertAttemptOutcome(t, ad.primaryRepo, ids[0], 1, true, execution.ResultSessionLostRebuilding, 1)
	a2 := mustReadAttempt(t, ad.primaryRepo, ids[0], 2)
	if !a2.Complete() || a2.Outcome.Started || a2.Outcome.ExitCode != nil || a2.Outcome.Result != execution.ResultRunnerError {
		t.Fatalf("unexpected attempt 2 outcome: %+v", a2.Outcome)
	}
}

func testExecutionAttempt2StartedErrorPreservesClaim(t *testing.T) {
	ad, sb, reg := newWorkerFixture(t, "claude")
	seedPriorSession(t, ad, reg, RoleImplement, "STM-1", "H-A", "old-sid-se")
	claimed := sb.snap
	claimed.Handoffs = []model.Handoff{
		{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffClaimed, ClaimedBy: famPtr("claude")},
	}
	sb.snaps = []bus.Snapshot{sb.snap, claimed}
	exit1 := exitCodeErr(t, 1)
	exit2 := exitCodeErr(t, 2)
	hr := &hookRunner{onRun: func(call int, _ []string, _ string, _ []string) ExecResult {
		if call == 1 {
			return ExecResult{Started: true, Stderr: []byte("Error: No conversation found with session ID: old-sid-se\n"), Err: exit1}
		}
		return ExecResult{Started: true, Err: exit2}
	}}
	ad.runner = hr
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, exit2) {
		t.Fatalf("expected attempt 2 exit2, got %v", err)
	}
	if hr.calls != 2 || slices.Contains(sb.releases, "H-A") {
		t.Fatalf("started attempt 2 error must preserve claim: calls=%d releases=%v", hr.calls, sb.releases)
	}
	assertSessionAndSlotReleased(t, reg, "claude")
	ids := listExecutionIDs(t, ad.primaryRepo)
	assertAttemptOutcome(t, ad.primaryRepo, ids[0], 1, true, execution.ResultSessionLostRebuilding, 1)
	assertAttemptOutcome(t, ad.primaryRepo, ids[0], 2, false, execution.ResultProviderError, 2)
}

func assertSessionAndSlotReleased(t *testing.T, reg *Registry, fam model.FamilyID) {
	t.Helper()
	list, err := reg.List()
	if err != nil || len(list) != 1 || list[0].InvocationID != "" {
		t.Fatalf("expected session released, list=%+v err=%v", list, err)
	}
	if err := reg.ReserveSlot(fam, 1, "probe-released", "verify"); err != nil {
		t.Fatalf("expected capacity slot released: %v", err)
	}
	_ = reg.ReleaseSlot("probe-released")
}

func testExecutionMissingOutcomeUnknown(t *testing.T) {
	ad, _, reg := newWorkerFixture(t, "gemini")
	e, err := reg.Acquire(Entry{LogicalName: "interrupted", Family: "gemini", Provider: "gemini", Role: RoleImplement, Stm: "STM-1", HandoffID: "H-A", Epoch: 4})
	if err != nil {
		t.Fatal(err)
	}
	run := &attemptRun{entry: e, assigned: &model.Handoff{ID: "H-A", Round: 2, ClaimEpoch: 4}, attempt: 1, startAt: time.Now().UTC(), dir: ad.primaryRepo}
	if err := ad.persistExecutionStart(run, "interrupted"); err != nil {
		t.Fatal(err)
	}
	got := mustReadAttempt(t, ad.primaryRepo, e.InvocationID, 1)
	if got.Outcome != nil || got.Complete() {
		t.Fatalf("interrupted attempt must be unknown, got %+v", got)
	}
}
