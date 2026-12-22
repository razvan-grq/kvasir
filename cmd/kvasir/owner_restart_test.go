package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

const (
	ownerFixID    = "H-0302"
	ownerReviewID = "H-0303"
	ownerFenceStm = "STM-0399"

	ownerDrainingLog = "owner watch helper: draining"

	// Each bound outlasts the one before it, so every process ends on its own before
	// anything above it gives up: integration run, stand-in command (100s), wake, waits.
	// Windows needs this because a wake timeout there kills only the wake-worker (GR-56).
	ownerIntegrationTimeoutS = "90"
	ownerWakeTimeout         = 120 * time.Second
	ownerWait                = 150 * time.Second

	ownerReadySource = "package p\n\n// T1Ready breaks the contract.\nfunc T1Ready() bool { return true }\n"
	ownerFixedSource = "package p\n\n// T1Ready honors the contract.\nfunc T1Ready() bool { return false }\n"
	// The contract merges cleanly with ownerReadySource, so only the test run is red.
	ownerContractTest = "package p\n\nimport \"testing\"\n\nfunc TestContract(t *testing.T) {\n\tif T1Ready() {\n\t\tt.Fatal(\"contract broken\")\n\t}\n}\n"

	// ownerProviderSource stands in for the claude CLI. Each turn runs the next planned
	// kvasir command, records what it was asked and what happened, then exits or kills itself.
	// A held turn first waits for the release file, for at most 10s, and leaves a marker.
	ownerProviderSource = `package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "owner stand-in:", err)
		os.Exit(3)
	}
}

func hold(dir string) {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
			break
		}
	}
	check(os.WriteFile(filepath.Join(dir, fmt.Sprintf("finished-%d", os.Getpid())), nil, 0o600))
}

func main() {
	dir := os.Getenv("KVASIR_OWNER_DIR")
	var plan []struct {
		Args  []string
		Crash bool
		Hold  bool
	}
	raw, err := os.ReadFile(filepath.Join(dir, "plan.json"))
	check(err)
	check(json.Unmarshal(raw, &plan))
	turnsPath := filepath.Join(dir, "turns.jsonl")
	turns, err := os.ReadFile(turnsPath)
	if !os.IsNotExist(err) {
		check(err)
	}
	record := map[string]any{
		"wake": os.Getenv("KVASIR_WAKE_TYPE"), "family": os.Getenv("KVASIR_FAMILY"),
		"stm": os.Getenv("KVASIR_STM"), "handoff": os.Getenv("KVASIR_HANDOFF_ID"),
		"failed_head": os.Getenv("KVASIR_FAILED_HEAD"), "failed_land": os.Getenv("KVASIR_FAILED_LAND_COMMIT"),
		"prompt": os.Args[len(os.Args)-1], "exit": -1, "pid": os.Getpid(), "ppid": os.Getppid(),
	}
	n := bytes.Count(turns, []byte("\n"))
	if n < len(plan) && len(plan[n].Args) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Getenv("KVASIR_OWNER_BIN"), append([]string{"--json"}, plan[n].Args...)...)
		cmd.WaitDelay = 2 * time.Second
		out, _ := cmd.CombinedOutput()
		record["output"] = string(out)
		if cmd.ProcessState != nil {
			record["exit"] = cmd.ProcessState.ExitCode()
		}
	}
	line, err := json.Marshal(record)
	check(err)
	f, err := os.OpenFile(turnsPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	check(err)
	_, err = f.Write(append(line, '\n'))
	check(err)
	check(f.Close())
	if n < len(plan) && plan[n].Hold {
		hold(dir)
	}
	if n < len(plan) && plan[n].Crash {
		self, err := os.FindProcess(os.Getpid())
		check(err)
		check(self.Kill())
		select {}
	}
	fmt.Println("{\"session_id\":\"owner-stand-in\"}")
}
`
)

type ownerPlannedTurn struct {
	Args  []string
	Crash bool
	Hold  bool
}

type ownerTurn struct {
	Wake       string `json:"wake"`
	Family     string `json:"family"`
	Stm        string `json:"stm"`
	Handoff    string `json:"handoff"`
	FailedHead string `json:"failed_head"`
	FailedLand string `json:"failed_land"`
	Prompt     string `json:"prompt"`
	Exit       int    `json:"exit"`
	PID        int    `json:"pid"`
	PPID       int    `json:"ppid"`
	Output     string `json:"output"`
}

// ownerFailure describes one red owner action and what recovery must look like.
type ownerFailure struct {
	name         string
	seed         func(*testing.T, ownerFixture)
	blind        []string // The action that goes red, then is refused when repeated unchanged.
	refusal      string   // KV-19 text for the unchanged repeat.
	corrective   []string // The one safe next action.
	repeatExit   int      // Exit when the corrective action is repeated. Both leave one handoff.
	fixID        string   // Handoff that carries the fix.
	firstKey     func(ownerState) string
	heldKey      func(ownerState) string
	assertFailed func(*testing.T, ownerFixture, ownerState)
	assertAsked  func(*testing.T, ownerState, ownerTurn)
	assertStatus func(*testing.T, ownerState, statusView)
	wantTrace    []string
}

type ownerFixture struct {
	t1Fixture
	dir    string
	fences *int
}

// ownerState is everything a blind repeat or a false landing would change.
type ownerState struct {
	Stimulus    model.Stimulus
	Handoffs    []model.Handoff
	Main        string
	Integration string
}

// TestOwnerCrashAfterRedIntegration ends the owner straight after a red settle or a red
// land. It covers a watcher that keeps running and one that is replaced, using the real
// CLI and watch loop, real Git and one process each for the watcher, wake-worker and owner.
func TestOwnerCrashAfterRedIntegration(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildOwnerProvider(t)
	for _, tc := range []ownerFailure{ownerRedSettle(), ownerRedLand()} {
		t.Run(tc.name+"/watcher_keeps_running", func(t *testing.T) {
			t.Parallel()
			fx := setupOwnerFixture(t, bin, stub, tc)
			writeOwnerPlan(t, fx, ownerPlannedTurn{Args: tc.blind, Crash: true}, ownerPlannedTurn{Args: tc.blind})
			w := startOwnerWatch(t, fx)
			held := assertOwnerHeld(t, fx, tc, w)
			w.waitLog(t, "attempt 1/3 failed for "+tc.firstKey(held), 1)

			// The operator acts while the same watcher is live.
			t1MustRunOK(t, fx.t1Fixture, tc.corrective...)
			assertOwnerCorrectedOnce(t, fx, tc, w, 2)
			w.stop(t)
			finishOwnerRecovery(t, fx, tc)
		})
		t.Run(tc.name+"/watcher_restarts", func(t *testing.T) {
			t.Parallel()
			fx := setupOwnerFixture(t, bin, stub, tc)
			writeOwnerPlan(t, fx, ownerPlannedTurn{Args: tc.blind, Crash: true}, ownerPlannedTurn{Args: tc.blind}, ownerPlannedTurn{Args: tc.corrective})
			// One tick starts the owner. The watcher exits before it can ask again.
			out, err := runCmdWithIsolatedEnv(t, ownerWait, ownerWatchEnv(fx), fx.bin,
				"--repo", fx.repo, "watch", "--once", "--wake-timeout", ownerWakeTimeout.String())
			if err != nil {
				t.Fatalf("watch --once: %v\n%s", err, out)
			}
			crashed := captureOwnerState(t, fx)
			if want := "attempt 1/3 failed for " + tc.firstKey(crashed); len(readOwnerTurns(t, fx)) != 1 || !strings.Contains(out, want) {
				t.Fatalf("expected one crashed owner turn and %q, got:\n%s", want, out)
			}
			tc.assertFailed(t, fx, crashed)

			w := startOwnerWatch(t, fx)
			if held := assertOwnerHeld(t, fx, tc, w); !sameOwnerState(t, crashed, held) {
				t.Fatalf("restart changed the failed state:\nbefore=%+v\nafter=%+v", crashed, held)
			}
			w.stop(t)

			// Holds live in watcher memory (GUIDE.md section 9), so a restart asks once more.
			w = startOwnerWatch(t, fx)
			turns := waitOwnerTurns(t, fx, 3)
			tc.assertAsked(t, crashed, turns[2])
			if turns[2].Exit != bus.ExitOK {
				t.Fatalf("restarted owner could not correct the failure: %+v", turns[2])
			}
			assertOwnerCorrectedOnce(t, fx, tc, w, 3)
			w.stop(t)
			finishOwnerRecovery(t, fx, tc)
		})
	}
}

// TestOwnerWatchStopJoinsActiveWakes stops the watcher while an owner turn and a concurrent
// ready turn are still running. A recorded turn is not a finished one, so stop must wait for
// both providers and both wake-workers, whether a test stops the watcher or ends early.
func TestOwnerWatchStopJoinsActiveWakes(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildOwnerProvider(t)
	for _, name := range []string{"explicit_stop", "early_exit"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := setupOwnerFixture(t, bin, stub, ownerRedSettle())
			writeT1SourceAndBrief(t, fx.t1Fixture)
			writeT1Brief(t, fx.t1Fixture, ownerFixID, "implement", "hold a ready wake")
			t1MustRunOK(t, fx.t1Fixture, "delegate", "--stm", t1StmID, "--id", ownerFixID, "--dedupe", "owner-ready",
				"--kind", "implement", "--cap", "core", "--exclude", "claude,codex", "--write", "bar.go", "--actor", "claude")
			writeOwnerPlan(t, fx, ownerPlannedTurn{Hold: true}, ownerPlannedTurn{Hold: true})

			var turns []ownerTurn
			atDrain := make(chan []int, 1)
			watching, returned := context.WithCancel(t.Context())
			defer returned()
			t.Run("watch", func(t *testing.T) {
				w := startOwnerWatch(t, fx)
				pollOwner(t, "an owner turn and a ready turn", func() bool {
					turns = readStandInTurns(t, fx)
					return len(turns) >= 2
				}, func() string { return w.log(t) })
				go func() { atDrain <- releaseOwnerAtDrain(watching, fx, w.logPath, turns) }()
				if name == "early_exit" {
					// SkipNow unwinds like FailNow, so only cleanup can stop the watcher.
					t.Skip("expected: leaves cleanup to stop the watcher")
				}
				w.stop(t)
			})
			returned()
			assertOwnerTurnsJoined(t, fx, turns, atDrain)
		})
	}
}

// releaseOwnerAtDrain waits until the watcher has been told to stop, records which of the
// held processes are alive, and lets them finish. It gives up if ctx ends first, because the
// watcher then returned without draining. It runs outside the test goroutine.
func releaseOwnerAtDrain(ctx context.Context, fx ownerFixture, logPath string, turns []ownerTurn) []int {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if raw, err := os.ReadFile(logPath); err == nil && bytes.Contains(raw, []byte(ownerDrainingLog)) {
			break
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	var alive []int
	for _, turn := range turns {
		for _, pid := range []int{turn.PID, turn.PPID} {
			if isPIDAlive(pid) {
				alive = append(alive, pid)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(fx.dir, "release"), nil, 0o600); err != nil {
		return nil
	}
	return alive
}

func assertOwnerTurnsJoined(t *testing.T, fx ownerFixture, turns []ownerTurn, atDrain <-chan []int) {
	t.Helper()
	wakes := make([]string, 0, len(turns))
	for _, turn := range turns {
		wakes = append(wakes, turn.Wake)
	}
	slices.Sort(wakes)
	if !slices.Equal(wakes, []string{"delivered", "ready"}) {
		t.Fatalf("expected one owner and one ready turn, got %+v", turns)
	}
	for _, turn := range turns {
		if _, err := os.Stat(filepath.Join(fx.dir, fmt.Sprintf("finished-%d", turn.PID))); err != nil {
			t.Errorf("stop returned before the %s provider finished: %v", turn.Wake, err)
		}
		// Windows can keep a finished process's PID open.
		if runtime.GOOS != "windows" && (isPIDAlive(turn.PID) || isPIDAlive(turn.PPID)) {
			t.Errorf("stop returned with live %s processes: %+v", turn.Wake, turn)
		}
	}
	if alive := <-atDrain; len(alive) != 4 {
		t.Errorf("live PIDs when draining began=%v, want both providers and wake-workers of %+v", alive, turns)
	}
}

func ownerRedSettle() ownerFailure {
	return ownerFailure{
		name: "red_settle",
		seed: func(t *testing.T, fx ownerFixture) {
			t.Helper()
			commitOwnerContract(t, fx)
			openOwnerStimulus(t, fx)
			deliverOwnerSlice(t, fx, t1ImplID, ownerReadySource)
		},
		blind:      []string{"settle", "--id", t1ImplID, "--actor", "claude"},
		refusal:    "already failed settle",
		corrective: []string{"rework", "--id", t1ImplID, "--actor", "claude"},
		repeatExit: bus.ExitConflict,
		fixID:      t1ImplID,
		firstKey: func(st ownerState) string {
			return fmt.Sprintf("deliv:%s:r1:e1:%s", t1ImplID, st.Stimulus.TestedCommit)
		},
		heldKey: func(st ownerState) string {
			return fmt.Sprintf("failed_settle:%s:r1:%s", t1ImplID, st.Integration)
		},
		assertFailed: assertRedSettleState,
		assertAsked: func(t *testing.T, st ownerState, turn ownerTurn) {
			t.Helper()
			want := fmt.Sprintf("Wake: failed_settle — failed settle %s at %s\n", t1ImplID, st.Integration)
			if turn.Wake != "failed_settle" || turn.Handoff != t1ImplID || turn.FailedHead != st.Integration || !strings.Contains(turn.Prompt, want) {
				t.Fatalf("owner was not asked about the failed settle at %s: %+v", st.Integration, turn)
			}
		},
		assertStatus: func(t *testing.T, _ ownerState, view statusView) {
			t.Helper()
			i := slices.IndexFunc(view.Progress.Blockers, func(b blockerDetail) bool { return b.Kind == "failed_settle" })
			if i < 0 || !strings.Contains(view.Progress.Blockers[i].NextAction, "kvasir rework --id "+t1ImplID) {
				t.Fatalf("expected an actionable failed_settle blocker, got %+v", view.Progress.Blockers)
			}
		},
		wantTrace: []string{
			"open", "delegate", "claim", "deliver", "settle=red",
			"rework", "claim", "deliver",
			"delegate", "claim", "deliver", // The gate asks for a review after a red settle.
			"settle=green", "land=green",
		},
	}
}

func ownerRedLand() ownerFailure {
	return ownerFailure{
		name: "red_land",
		seed: func(t *testing.T, fx ownerFixture) {
			t.Helper()
			openOwnerStimulus(t, fx)
			deliverOwnerSlice(t, fx, t1ImplID, ownerReadySource)
			t1MustRunOK(t, fx.t1Fixture, "settle", "--id", t1ImplID, "--actor", "claude")
			commitOwnerContract(t, fx) // The target moves, so land must merge and test again.
		},
		blind:   []string{"land", "--stm", t1StmID, "--actor", "claude"},
		refusal: "tested_commit",
		corrective: []string{
			"delegate", "--stm", t1StmID, "--id", ownerFixID, "--dedupe", "owner-fix", "--kind", "implement",
			"--cap", "core", "--exclude", "claude,codex", "--write", "foo.go", "--actor", "claude",
		},
		repeatExit: bus.ExitOK, // The dedupe key returns the existing handoff.
		fixID:      ownerFixID,
		firstKey: func(st ownerState) string {
			return fmt.Sprintf("land:%s:%s", t1StmID, st.Stimulus.TestedCommit)
		},
		heldKey: func(st ownerState) string {
			return fmt.Sprintf("failed_land:%s:%s", t1StmID, st.Integration)
		},
		assertFailed: assertRedLandState,
		assertAsked: func(t *testing.T, st ownerState, turn ownerTurn) {
			t.Helper()
			want := fmt.Sprintf("Wake: failed_land — failed land %s at %s\n", t1StmID, st.Integration)
			if turn.Wake != "failed_land" || turn.FailedLand != st.Integration || !strings.Contains(turn.Prompt, want) {
				t.Fatalf("owner was not asked about the failed land at %s: %+v", st.Integration, turn)
			}
			if !strings.Contains(turn.Prompt, "Do not retry land at this head") {
				t.Fatalf("prompt lacks corrective guidance: %s", turn.Prompt)
			}
		},
		assertStatus: func(t *testing.T, st ownerState, view statusView) {
			t.Helper()
			i := slices.IndexFunc(view.Progress.Stimuli, func(s stimulusProgress) bool { return s.ID == t1StmID })
			if i < 0 || string(view.Progress.Stimuli[i].FailedLandCommit) != st.Integration {
				t.Fatalf("status must name the failed land commit %s, got %+v", st.Integration, view.Progress.Stimuli)
			}
			i = slices.IndexFunc(view.Progress.Blockers, func(b blockerDetail) bool { return b.Kind == "failed_land" })
			if i < 0 || !strings.Contains(view.Progress.Blockers[i].NextAction, "Delegate a corrective slice") {
				t.Fatalf("expected an actionable failed_land blocker, got %+v", view.Progress.Blockers)
			}
		},
		wantTrace: []string{
			"open", "delegate", "claim", "deliver", "settle=green", "land=red",
			"delegate", "claim", "deliver", "settle=green", "land=green",
		},
	}
}

func assertRedSettleState(t *testing.T, fx ownerFixture, st ownerState) {
	t.Helper()
	h := st.Handoffs[0]
	if len(st.Handoffs) != 1 || h.Status != model.HandoffDelivered || h.Round != 1 || h.FailedSettleHead == nil || string(*h.FailedSettleHead) != st.Integration {
		t.Fatalf("expected round 1 delivered with failed head %s, got %+v", st.Integration, st.Handoffs)
	}
	if st.Integration != fx.baseSHA || string(st.Stimulus.TestedCommit) != fx.baseSHA {
		t.Fatalf("red settle moved integration from %s: %+v", fx.baseSHA, st)
	}
	assertOwnerNotLanded(t, fx, st)
}

func assertRedLandState(t *testing.T, fx ownerFixture, st ownerState) {
	t.Helper()
	failed := st.Stimulus.FailedLandCommit
	if failed == nil || string(*failed) != st.Integration || st.Stimulus.TestedCommit == *failed {
		t.Fatalf("expected the red merge kept as failed_land_commit and integration head, got %+v", st)
	}
	parents := strings.Fields(t1Git(t, fx.t1Fixture, fx.repo, "rev-list", "--parents", "-n", "1", st.Integration))
	if want := []string{st.Integration, string(st.Stimulus.TestedCommit), fx.baseSHA}; !slices.Equal(parents, want) {
		t.Fatalf("failed land merge=%v, want %v", parents, want)
	}
	if len(st.Handoffs) != 1 || st.Handoffs[0].Status != model.HandoffSettled {
		t.Fatalf("expected one settled handoff, got %+v", st.Handoffs)
	}
	assertOwnerNotLanded(t, fx, st)
}

func assertOwnerNotLanded(t *testing.T, fx ownerFixture, st ownerState) {
	t.Helper()
	if st.Main != fx.baseSHA || st.Stimulus.Status != model.StimulusActive || st.Stimulus.PendingHead != nil {
		t.Fatalf("false landing: main=%s want=%s stimulus=%+v", st.Main, fx.baseSHA, st.Stimulus)
	}
}

// assertOwnerHeld checks the turn after the crash. It repeats the red action unchanged,
// the bus refuses it, and the watcher stops asking with an actionable message.
func assertOwnerHeld(t *testing.T, fx ownerFixture, tc ownerFailure, w *ownerWatch) ownerState {
	t.Helper()
	turns := waitOwnerTurns(t, fx, 2)
	st := captureOwnerState(t, fx)
	w.waitLog(t, "watch: "+tc.heldKey(st)+" incomplete owner decision (no automatic retry; inspect status", 1)
	w.waitLaterTicks(t, fx)

	turns = requireOwnerTurns(t, fx, 2, turns)
	// A red run exits 0 with a warning, so only the recorded state shows the failure.
	if turns[0].Exit != bus.ExitOK || !strings.Contains(turns[0].Output, "integration failed at head "+st.Integration) {
		t.Fatalf("first turn was not a red integration at %s: %+v", st.Integration, turns[0])
	}
	if turns[1].Exit != bus.ExitConflict || !strings.Contains(turns[1].Output, "KV-19") || !strings.Contains(turns[1].Output, tc.refusal) {
		t.Fatalf("unchanged repeat was not refused with %q: %+v", tc.refusal, turns[1])
	}
	tc.assertAsked(t, st, turns[1])
	tc.assertFailed(t, fx, captureOwnerState(t, fx))
	tc.assertStatus(t, st, t1StatusViewJSON(t, fx.t1Fixture))
	red := slices.IndexFunc(tc.wantTrace, func(s string) bool { return strings.HasSuffix(s, "=red") })
	assertOwnerTrace(t, fx, tc.wantTrace[:red+1])
	return st
}

// assertOwnerCorrectedOnce checks that the corrective action happened once, cannot be
// repeated, and leaves no owner decision for the live watcher to ask about.
func assertOwnerCorrectedOnce(t *testing.T, fx ownerFixture, tc ownerFailure, w *ownerWatch, turns int) {
	t.Helper()
	before := captureOwnerState(t, fx)
	i := slices.IndexFunc(before.Handoffs, func(h model.Handoff) bool { return string(h.ID) == tc.fixID })
	if i < 0 || before.Handoffs[i].Status != model.HandoffReady || string(before.Handoffs[i].BaseCommit) != before.Integration {
		t.Fatalf("expected %s ready on failed head %s, got %+v", tc.fixID, before.Integration, before.Handoffs)
	}
	assertOwnerExit(t, fx, tc.repeatExit, tc.corrective)
	assertOwnerExit(t, fx, bus.ExitConflict, tc.blind)
	w.waitLaterTicks(t, fx)
	requireOwnerTurns(t, fx, turns, nil)
	if after := captureOwnerState(t, fx); !sameOwnerState(t, before, after) {
		t.Fatalf("state changed after the correction:\nbefore=%+v\nafter=%+v", before, after)
	}
	assertOwnerNotLanded(t, fx, before)
}

func assertOwnerExit(t *testing.T, fx ownerFixture, want int, args []string) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, ownerWait, fx.baseEnv, fx.bin, append([]string{"--repo", fx.repo, "--json"}, args...)...)
	got := bus.ExitOK
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		got = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	if got != want {
		t.Fatalf("%v exited %d, want %d\n%s", args, got, want, out)
	}
}

// finishOwnerRecovery is the positive control: a real fix settles and lands.
func finishOwnerRecovery(t *testing.T, fx ownerFixture, tc ownerFailure) {
	t.Helper()
	failed := captureOwnerState(t, fx)
	// Retire the fence so the next claim can only return the fix.
	t1MustRunOK(t, fx.t1Fixture, "escalate", "--stm", ownerFenceStm, "--actor", "claude")
	if fix := deliverOwnerSlice(t, fx, tc.fixID, ownerFixedSource); fix.RequiresVerify {
		approveOwnerSlice(t, fx, fix)
	}
	t1MustRunOK(t, fx.t1Fixture, "settle", "--id", tc.fixID, "--actor", "claude")
	t1MustRunOK(t, fx.t1Fixture, "land", "--stm", t1StmID, "--actor", "claude")

	st := captureOwnerState(t, fx)
	if st.Stimulus.Status != model.StimulusSettled || st.Main != st.Integration || st.Main == fx.baseSHA {
		t.Fatalf("fix did not land: %+v", st)
	}
	t1Git(t, fx.t1Fixture, fx.repo, "merge-base", "--is-ancestor", failed.Integration, st.Main)
	if got := t1Git(t, fx.t1Fixture, fx.repo, "show", "refs/heads/main:foo.go"); got != ownerFixedSource {
		t.Fatalf("landed foo.go=%q, want the fix", got)
	}
	assertOwnerTrace(t, fx, tc.wantTrace)
	assertJSONOK(t, t1MustRunOK(t, fx.t1Fixture, "--json", "doctor"))
}

func buildOwnerProvider(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	writeT1File(t, filepath.Join(src, "main.go"), ownerProviderSource)
	return buildGoBinary(t, "ownerstub", filepath.Join(src, "main.go"))
}

func setupOwnerFixture(t *testing.T, bin, stub string, tc ownerFailure) ownerFixture {
	t.Helper()
	fx := ownerFixture{
		t1Fixture: t1Fixture{bin: bin, stub: stub, repo: filepath.Join(t.TempDir(), "repo"), baseEnv: t1IsolatedEnv(t, t.TempDir())},
		dir:       t.TempDir(),
		fences:    new(int),
	}
	initT1GitRepo(t, fx.t1Fixture)
	t1MustRunOK(t, fx.t1Fixture, "init", "--branch", "main", "--write-config")
	writeT1Config(t, fx.t1Fixture)
	// These cases are about integration, so small slices need no review.
	cfgPath := filepath.Join(fx.repo, "kvasir.toml")
	cfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(cfg), "threshold = 0", "threshold = 40", 1)
	updated = strings.Replace(updated, "integration_timeout_s = 600", "integration_timeout_s = "+ownerIntegrationTimeoutS, 1)
	writeT1File(t, cfgPath, updated)
	commitOwnerFile(t, fx, fx.repo, "kvasir.toml")

	tc.seed(t, fx)
	fx.baseSHA = strings.TrimSpace(t1Git(t, fx.t1Fixture, fx.repo, "rev-parse", "refs/heads/main"))
	t1MustRunOK(t, fx.t1Fixture, "open", "--stm", ownerFenceStm, "--actor", "claude")
	// Land refuses to move a branch that is checked out.
	t1Git(t, fx.t1Fixture, fx.repo, "checkout", "-q", "--detach", "HEAD")
	return fx
}

func commitOwnerFile(t *testing.T, fx ownerFixture, dir, name string) {
	t.Helper()
	t1Git(t, fx.t1Fixture, dir, "add", name)
	t1Git(t, fx.t1Fixture, dir, "commit", "-q", "-m", "update "+name)
}

func commitOwnerContract(t *testing.T, fx ownerFixture) {
	t.Helper()
	writeT1File(t, filepath.Join(fx.repo, "contract_test.go"), ownerContractTest)
	commitOwnerFile(t, fx, fx.repo, "contract_test.go")
}

func openOwnerStimulus(t *testing.T, fx ownerFixture) {
	t.Helper()
	t1MustRunOK(t, fx.t1Fixture, "open", "--stm", t1StmID, "--actor", "claude")
	t1MustRunOK(t, fx.t1Fixture, "delegate", "--stm", t1StmID, "--id", t1ImplID, "--dedupe", "owner-impl",
		"--kind", "implement", "--cap", "core", "--exclude", "claude,codex", "--write", "foo.go", "--actor", "claude")
}

// deliverOwnerSlice claims id as gemini and delivers source as foo.go.
func deliverOwnerSlice(t *testing.T, fx ownerFixture, id, source string) model.Handoff {
	t.Helper()
	h := ownerHandoffCmd(t, fx, "claim", "--actor", "gemini")
	if string(h.ID) != id {
		t.Fatalf("claimed %s, want %s", h.ID, id)
	}
	epoch := strconv.FormatUint(uint64(h.ClaimEpoch), 10)
	wt := filepath.Join(fx.repo, ".kvasir", "worktrees", "kvasir__"+t1StmID+"__"+id+"__e"+epoch)
	writeT1File(t, filepath.Join(wt, "foo.go"), source)
	commitOwnerFile(t, fx, wt, "foo.go")
	sha := strings.TrimSpace(t1Git(t, fx.t1Fixture, wt, "rev-parse", "HEAD"))
	return ownerHandoffCmd(t, fx, "deliver", "--id", id, "--actor", "gemini", "--epoch", epoch,
		"--commit", sha, "--fidelity", "reproduced", "--permanence", "automated")
}

// approveOwnerSlice supplies the independent review that the gate requires.
func approveOwnerSlice(t *testing.T, fx ownerFixture, h model.Handoff) {
	t.Helper()
	ownerHandoffCmd(t, fx, "delegate", "--stm", t1StmID, "--id", ownerReviewID, "--dedupe", "owner-review",
		"--kind", "verify", "--cap", "core", "--parent", string(h.ID), "--exclude", "gemini,claude", "--actor", "claude")
	if got := ownerHandoffCmd(t, fx, "claim", "--actor", "codex"); got.ID != ownerReviewID {
		t.Fatalf("claimed %s, want %s", got.ID, ownerReviewID)
	}
	ownerHandoffCmd(t, fx, "deliver", "--id", ownerReviewID, "--actor", "codex", "--epoch", "1", "--commit", string(*h.DeliveredCommit),
		"--verdict", "approve", "--fidelity", "reproduced", "--permanence", "automated")
}

func ownerHandoffCmd(t *testing.T, fx ownerFixture, args ...string) model.Handoff {
	t.Helper()
	var env struct {
		Data model.Handoff `json:"data"`
	}
	out := t1MustRunOK(t, fx.t1Fixture, append([]string{"--json"}, args...)...)
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("kvasir %v: %v\n%s", args, err, out)
	}
	return env.Data
}

func writeOwnerPlan(t *testing.T, fx ownerFixture, turns ...ownerPlannedTurn) {
	t.Helper()
	raw, err := json.Marshal(turns)
	if err != nil {
		t.Fatal(err)
	}
	writeT1File(t, filepath.Join(fx.dir, "plan.json"), string(raw))
}

func readOwnerTurns(t *testing.T, fx ownerFixture) []ownerTurn {
	t.Helper()
	turns := readStandInTurns(t, fx)
	for _, turn := range turns {
		if turn.Family != "claude" || turn.Stm != t1StmID {
			t.Fatalf("stand-in ran for the wrong assignment: %+v", turn)
		}
	}
	return turns
}

func readStandInTurns(t *testing.T, fx ownerFixture) []ownerTurn {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fx.dir, "turns.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var turns []ownerTurn
	for line := range bytes.Lines(raw) {
		if !bytes.HasSuffix(line, []byte("\n")) {
			break // The stand-in is still writing this record.
		}
		var turn ownerTurn
		if err := json.Unmarshal(line, &turn); err != nil {
			t.Fatalf("owner turn %q: %v", line, err)
		}
		turns = append(turns, turn)
	}
	return turns
}

func waitOwnerTurns(t *testing.T, fx ownerFixture, want int) []ownerTurn {
	t.Helper()
	var turns []ownerTurn
	pollOwner(t, fmt.Sprintf("%d owner turns", want), func() bool {
		turns = readOwnerTurns(t, fx)
		return len(turns) >= want
	}, func() string { return fmt.Sprintf("turns=%+v", turns) })
	return requireOwnerTurns(t, fx, want, turns)
}

func requireOwnerTurns(t *testing.T, fx ownerFixture, want int, seen []ownerTurn) []ownerTurn {
	t.Helper()
	turns := readOwnerTurns(t, fx)
	if len(turns) != want || (seen != nil && !slices.Equal(turns, seen)) {
		t.Fatalf("got %d owner turns, want exactly %d: %+v", len(turns), want, turns)
	}
	return turns
}

func pollOwner(t *testing.T, what string, done func() bool, detail func() string) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(ownerWait)
	for !done() {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for %s\n%s", what, detail())
		case <-ticker.C:
		}
	}
}

func captureOwnerState(t *testing.T, fx ownerFixture) ownerState {
	t.Helper()
	snap := inspectT1BusReadOnly(t, fx.repo)
	i := slices.IndexFunc(snap.Stimuli, func(s model.Stimulus) bool { return s.ID == t1StmID })
	if i < 0 {
		t.Fatalf("missing %s in %+v", t1StmID, snap.Stimuli)
	}
	return ownerState{
		Stimulus:    snap.Stimuli[i],
		Handoffs:    slices.DeleteFunc(snap.Handoffs, func(h model.Handoff) bool { return h.Stm != t1StmID }),
		Main:        strings.TrimSpace(t1Git(t, fx.t1Fixture, fx.repo, "rev-parse", "refs/heads/main")),
		Integration: strings.TrimSpace(t1Git(t, fx.t1Fixture, fx.repo, "rev-parse", "refs/heads/kvasir/"+t1StmID+"/integration")),
	}
}

func sameOwnerState(t *testing.T, a, b ownerState) bool {
	t.Helper()
	rawA, errA := json.Marshal(a)
	rawB, errB := json.Marshal(b)
	if err := errors.Join(errA, errB); err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(rawA, rawB)
}

// assertOwnerTrace validates events.jsonl and compares the stimulus's complete history.
func assertOwnerTrace(t *testing.T, fx ownerFixture, want []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fx.repo, ".kvasir", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.ValidateTrace(bytes.NewReader(raw)); err != nil {
		t.Fatalf("invalid trace: %v", err)
	}
	var got []string
	for line := range bytes.Lines(raw) {
		var ev model.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatalf("event %q: %v", line, err)
		}
		if ev.Stm != nil && *ev.Stm == t1StmID {
			got = append(got, ownerEventLabel(ev))
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("trace=%v, want %v", got, want)
	}
}

func ownerEventLabel(ev model.Event) string {
	switch {
	case ev.IntegrationPassed == nil:
		return string(ev.Verb)
	case *ev.IntegrationPassed:
		return string(ev.Verb) + "=green"
	default:
		return string(ev.Verb) + "=red"
	}
}

// ownerWatch is one long-running watcher in its own process (TestOwnerWatchHelper).
type ownerWatch struct {
	cmd     *exec.Cmd
	stdin   io.Closer
	logPath string
	done    chan error
	stopped bool
}

// ownerDrainNotifier runs wakes like `kvasir watch` but lets them finish after the watcher
// is canceled. Canceling them would leave the owner behind on Windows, where only the
// direct wake-worker is killed. The wake timeout still applies.
type ownerDrainNotifier struct{ watch.ExecNotifier }

func (n ownerDrainNotifier) WakeEvent(ctx context.Context, ev watch.WakeEvent, cmd []string) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		return errors.New("wake has no deadline")
	}
	wakeCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	return n.ExecNotifier.WakeEvent(wakeCtx, ev, cmd)
}

// TestOwnerWatchHelper is the watcher process. It runs the real watch loop until stdin
// closes, which also happens if the parent test process dies. Run then stops dispatching
// and returns only after every owner and ready wake has exited.
func TestOwnerWatchHelper(t *testing.T) {
	repo := os.Getenv("KVASIR_OWNER_WATCH_REPO")
	if repo == "" {
		t.Skip("helper subprocess for owner restart tests")
	}
	b, _, err := openBus(globalOpts{repo: repo, stderr: os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
		_, _ = fmt.Fprintln(os.Stderr, ownerDrainingLog)
	}()
	// Match the CLI interval. At 50 ms a slow Windows tick can leave another
	// tick queued, starving the owner and fence commands of bus.lock.
	w := watch.New(b, ownerDrainNotifier{watch.ExecNotifier{Dir: repo}}, watch.DefaultPollInterval,
		watch.WithRetryBackoff(200*time.Millisecond), watch.WithWakeTimeout(ownerWakeTimeout))
	if err := w.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func ownerWatchEnv(fx ownerFixture) []string {
	return append(slices.Clone(fx.baseEnv), "KVASIR_OWNER_DIR="+fx.dir, "KVASIR_OWNER_BIN="+fx.bin)
}

func startOwnerWatch(t *testing.T, fx ownerFixture) *ownerWatch {
	t.Helper()
	w := &ownerWatch{logPath: filepath.Join(t.TempDir(), "watch.log"), done: make(chan error, 1)}
	logFile, err := os.Create(w.logPath)
	if err != nil {
		t.Fatal(err)
	}
	// The child keeps its own handle. A file avoids a pipe that descendants could hold open.
	defer func() { _ = logFile.Close() }()
	// Cleanup owns the lifetime because t.Context ends before cleanup can drain the wakes.
	w.cmd = exec.CommandContext(context.WithoutCancel(t.Context()), os.Args[0], "-test.run=^TestOwnerWatchHelper$")
	w.cmd.Env = append(ownerWatchEnv(fx), "KVASIR_OWNER_WATCH_REPO="+fx.repo)
	w.cmd.Stdout, w.cmd.Stderr = logFile, logFile
	if w.stdin, err = w.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := w.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { w.done <- w.cmd.Wait() }()
	t.Cleanup(func() { w.stop(t) })
	return w
}

// stop ends dispatch and returns after the watcher has joined every wake it started. It
// takes the same path on every platform. The kill is a last resort that fails the test.
func (w *ownerWatch) stop(t *testing.T) {
	t.Helper()
	if w.stopped {
		return
	}
	w.stopped = true
	_ = w.stdin.Close()
	select {
	case err := <-w.done:
		if err != nil {
			t.Errorf("watcher stopped with %v\n%s", err, w.log(t))
		}
	case <-time.After(ownerWait):
		_ = w.cmd.Process.Kill()
		t.Errorf("watcher did not join its wakes: %v\n%s", <-w.done, w.log(t))
	}
}

func (w *ownerWatch) log(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(w.logPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (w *ownerWatch) waitLog(t *testing.T, want string, count int) {
	t.Helper()
	pollOwner(t, fmt.Sprintf("%d x %q", count, want), func() bool {
		return strings.Count(w.log(t), want) >= count
	}, func() string { return w.log(t) })
}

// waitLaterTicks proves that the watcher kept working without sleeping for a guess. A new
// handoff without a brief is woken, deferred before any claim, and retried with backoff.
// Its third deferral means later ticks passed over every held key.
func (w *ownerWatch) waitLaterTicks(t *testing.T, fx ownerFixture) {
	t.Helper()
	*fx.fences++
	id := fmt.Sprintf("H-039%d", *fx.fences)
	t1MustRunOK(t, fx.t1Fixture, "delegate", "--stm", ownerFenceStm, "--id", id, "--dedupe", id, "--kind", "implement",
		"--cap", "core", "--exclude", "claude,codex", "--write", id+".txt", "--actor", "claude")
	w.waitLog(t, "watch: ready:"+id+":e0:r1:o0:gemini deferred (context_missing)", 3)
}
