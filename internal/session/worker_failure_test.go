package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

const (
	envWorkerHelper = "KVASIR_TEST_WORKER_HELPER"
	envWorkerStdout = "KVASIR_TEST_WORKER_STDOUT"
	envWorkerStderr = "KVASIR_TEST_WORKER_STDERR"
	workerHang      = "hang"
	workerSID       = "00000000-0000-4000-8000-0000000000aa"
)

// workerTurn scripts one provider process: its output, then an exit code or workerHang.
type workerTurn struct {
	stdout, stderr string
	end            string
}

// TestWorkerFailureHelper is the stand-in provider process, not a test of its own.
func TestWorkerFailureHelper(t *testing.T) {
	end := os.Getenv(envWorkerHelper)
	if end == "" {
		t.Skip("subprocess helper")
	}
	_, _ = os.Stdout.WriteString(os.Getenv(envWorkerStdout))
	_, _ = os.Stderr.WriteString(os.Getenv(envWorkerStderr))
	if end == workerHang {
		time.Sleep(time.Minute) // Far past any kill. A surviving helper exits 0 and fails the caller.
		os.Exit(0)
	}
	code, err := strconv.Atoi(end)
	if err != nil {
		os.Exit(99)
	}
	os.Exit(code)
}

// processRunner runs each scripted turn as a real child through OSRunner and records
// the arguments the adapter meant for the provider CLI.
type processRunner struct {
	OSRunner
	exe     string
	turns   []workerTurn
	calls   [][]string
	pids    []int
	started func()
}

func newProcessRunner(t *testing.T, turns ...workerTurn) *processRunner {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return &processRunner{exe: exe, turns: turns}
}

func (r *processRunner) RunWithGuard(ctx context.Context, _ string, args []string, dir string, env []string, files []*os.File, onStart func(int)) ExecResult {
	r.calls = append(r.calls, args)
	if len(r.calls) > len(r.turns) {
		return ExecResult{Err: fmt.Errorf("unexpected provider launch %d", len(r.calls))}
	}
	turn := r.turns[len(r.calls)-1]
	env = append(slices.Clone(env), envWorkerHelper+"="+turn.end, envWorkerStdout+"="+turn.stdout, envWorkerStderr+"="+turn.stderr)
	return r.OSRunner.RunWithGuard(ctx, r.exe, []string{"-test.run=^TestWorkerFailureHelper$"}, dir, env, files, func(pid int) {
		r.pids = append(r.pids, pid)
		onStart(pid)
		if r.started != nil {
			r.started()
		}
	})
}

// newClaimedFixture is newWorkerFixture with H-A held by fam, its worktree present and
// workerSID stored from an earlier turn.
func newClaimedFixture(t *testing.T, fam model.FamilyID) (*WorkerAdapter, *seqBus, *Registry) {
	t.Helper()
	ad, sb, reg := newWorkerFixture(t, fam)
	sb.snap.Handoffs[0].Status = model.HandoffClaimed
	sb.snap.Handoffs[0].ClaimedBy = famPtr(fam)
	if err := os.MkdirAll(worktreeDir(ad.primaryRepo, "STM-1", "H-A", 2), 0o755); err != nil {
		t.Fatal(err)
	}
	seedPriorSession(t, ad, reg, RoleImplement, "STM-1", "H-A", workerSID)
	return ad, sb, reg
}

func wakeWorker(ctx context.Context, ad *WorkerAdapter, fam model.FamilyID) error {
	return ad.HandleWake(ctx, watch.WakeEvent{Type: watch.WakeReady, Family: fam, Stm: "STM-1"})
}

type wantAttempt struct {
	lost   bool
	result string
	exit   int
}

type workerFailureCase struct {
	name     string
	turns    []workerTurn
	attempts []wantAttempt
	wantSID  string
}

func workerFailureCases(loss, fresh string) []workerFailureCase {
	rebuilding := wantAttempt{true, execution.ResultSessionLostRebuilding, 1}
	return []workerFailureCase{
		{
			"ordinary exit",
			[]workerTurn{{stderr: "tool failed\n", end: "7"}},
			[]wantAttempt{{false, execution.ResultProviderError, 7}},
			workerSID,
		},
		{
			"loss line on stdout",
			[]workerTurn{{stdout: loss, end: "1"}},
			[]wantAttempt{{false, execution.ResultProviderError, 1}},
			workerSID,
		},
		{
			"quoted loss line",
			[]workerTurn{{stderr: "wrapper: " + loss, end: "1"}},
			[]wantAttempt{{false, execution.ResultProviderError, 1}},
			workerSID,
		},
		{
			"loss line with exit 0",
			[]workerTurn{{stderr: loss, end: "0"}},
			[]wantAttempt{{false, execution.ResultIncompleteClaimed, 0}},
			workerSID,
		},
		{
			"loss rebuilds once",
			[]workerTurn{{stderr: loss, end: "1"}, {stdout: fresh, end: "0"}},
			[]wantAttempt{rebuilding, {false, execution.ResultIncompleteClaimed, 0}},
			"rebuilt-1",
		},
		{
			"repeated loss stops after one rebuild",
			[]workerTurn{{stderr: loss, end: "1"}, {stderr: loss, end: "3"}},
			[]wantAttempt{rebuilding, {false, execution.ResultProviderError, 3}},
			"",
		},
	}
}

// Only a loss line that a failed provider prints on stderr for the stored session may
// start a second process, and never a third. Everything else keeps the session and claim.
func TestWorkerExitFailureVersusSessionLoss(t *testing.T) {
	const fresh = `{"session_id":"rebuilt-1","conversation_id":"rebuilt-1","thread_id":"rebuilt-1"}` + "\n"
	for fam, loss := range map[model.FamilyID]string{
		"claude": "No conversation found with session ID: " + workerSID + "\n",
		"codex":  "Error: thread/resume: thread/resume failed: no rollout found for thread id " + workerSID + " (code -32600)\n",
		"gemini": "error: conversation \"" + workerSID + "\" not found\n",
	} {
		for _, tc := range workerFailureCases(loss, fresh) {
			t.Run(string(fam)+"/"+tc.name, func(t *testing.T) {
				runWorkerFailureCase(t, fam, tc)
			})
		}
	}
}

func runWorkerFailureCase(t *testing.T, fam model.FamilyID, tc workerFailureCase) {
	t.Helper()
	ad, sb, reg := newClaimedFixture(t, fam)
	pr := newProcessRunner(t, tc.turns...)
	ad.runner = pr

	assertWorkerExit(t, wakeWorker(t.Context(), ad, fam), tc.attempts[len(tc.attempts)-1].exit)
	if len(pr.calls) != len(tc.attempts) || !slices.Contains(pr.calls[0], workerSID) {
		t.Fatalf("got %d launches, first resumed=%v, want %d launches and a resume",
			len(pr.calls), slices.Contains(pr.calls[0], workerSID), len(tc.attempts))
	}
	for _, args := range pr.calls[1:] {
		if slices.Contains(args, workerSID) {
			t.Error("rebuilt launch reused the lost session")
		}
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 {
		t.Fatalf("got %d invocations, want 1", len(ids))
	}
	for i, want := range tc.attempts {
		assertAttemptOutcome(t, ad.primaryRepo, ids[0], i+1, want.lost, want.result, want.exit)
	}
	assertHeldClaim(t, sb, reg, fam, tc.wantSID)
}

// assertWorkerExit requires the provider's own exit code, or the unfinished-work error
// when the provider claimed success.
func assertWorkerExit(t *testing.T, err error, exit int) {
	t.Helper()
	if exit == 0 {
		if !errors.Is(err, ErrIncompleteTurn) {
			t.Fatalf("exit 0 with a live claim returned %v, want ErrIncompleteTurn", err)
		}
		return
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != exit {
		t.Fatalf("HandleWake = %v, want exit code %d", err, exit)
	}
}

func assertHeldClaim(t *testing.T, sb *seqBus, reg *Registry, fam model.FamilyID, wantSID string) {
	t.Helper()
	if sb.claims != 1 || len(sb.releases) != 0 {
		t.Errorf("claims=%d releases=%v, want one claim kept for the lease sweep", sb.claims, sb.releases)
	}
	assertSessionAndSlotReleased(t, reg, fam)
	entries, err := reg.List()
	if err != nil || len(entries) != 1 || entries[0].ProviderSessionID != wantSID {
		t.Errorf("stored session does not match %q (err=%v)", wantSID, err)
	}
}

// A recognized loss must not replay work the worker no longer owns, or whose ownership
// cannot be read.
func TestSessionLossNotReplayedWithoutLiveClaim(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*seqBus)
		calls  int
	}{
		{"control: claim still held", func(*seqBus) {}, 2},
		{"newer epoch", func(b *seqBus) { b.snap.Handoffs[0].ClaimEpoch++ }, 1},
		{"another holder", func(b *seqBus) { b.snap.Handoffs[0].ClaimedBy = famPtr("gemini") }, 1},
		{"reoffered", func(b *seqBus) { b.snap.Handoffs[0].Status = model.HandoffReady }, 1},
		{"handoff gone", func(b *seqBus) { b.snap.Handoffs = nil }, 1},
		{"bus unreadable", func(b *seqBus) { b.errAfter, b.postErr = 1, errors.New("bus unreadable") }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ad, sb, reg := newClaimedFixture(t, "claude")
			tc.change(sb)
			failure := errors.New("exit status 1")
			hr := &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
				return ExecResult{Started: true, Err: failure, Stderr: []byte("No conversation found with session ID: " + workerSID + "\n")}
			}}
			ad.runner = hr
			if err := wakeWorker(t.Context(), ad, "claude"); !errors.Is(err, failure) {
				t.Fatalf("HandleWake = %v, want the provider failure", err)
			}
			if hr.calls != tc.calls {
				t.Fatalf("got %d launches, want %d", hr.calls, tc.calls)
			}
			wantSID := workerSID
			if tc.calls == 2 {
				wantSID = ""
			}
			assertHeldClaim(t, sb, reg, "claude", wantSID)
		})
	}
}
