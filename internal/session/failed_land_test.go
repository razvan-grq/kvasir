package session

import (
	"errors"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

const redMerge = model.CommitHash("red-merge")

// redLandSnap is the state after a failed target sync: tested_commit keeps the green head.
func redLandSnap(head model.IntegrationHead) bus.Snapshot {
	_, s := ownerWakeFixture(watch.WakeLandReady)
	failed := redMerge
	s.Stimuli[0].FailedLandCommit = &failed
	s.IntegrationHeads = map[model.StimulusID]model.IntegrationHead{s.Stimuli[0].ID: head}
	return s
}

func TestOwnerLandWakeUsesIntegrationHead(t *testing.T) {
	ev, _ := ownerWakeFixture(watch.WakeLandReady)
	tested := redLandSnap(model.IntegrationHead{}).Stimuli[0].TestedCommit
	errRef := errors.New("missing ref")
	for _, tc := range []struct {
		name string
		typ  watch.WakeType
		hint model.CommitHash
		head model.IntegrationHead
		runs int
		want error
	}{
		{"current_failure", watch.WakeFailedLand, redMerge, model.IntegrationHead{Commit: redMerge}, 1, ErrIncompleteOwnerDecision},
		{"current_failure_without_hint", watch.WakeFailedLand, "", model.IntegrationHead{Commit: redMerge}, 1, ErrIncompleteOwnerDecision},
		{"other_failure", watch.WakeFailedLand, "older", model.IntegrationHead{Commit: redMerge}, 0, nil},
		{"corrected_failure", watch.WakeFailedLand, redMerge, model.IntegrationHead{Commit: tested}, 0, nil},
		{"stale_land_ready", watch.WakeLandReady, "", model.IntegrationHead{Commit: redMerge}, 0, nil},
		{"land_ready_after_correction", watch.WakeLandReady, "", model.IntegrationHead{Commit: tested}, 1, ErrIncompleteOwnerDecision},
		{"unrecorded_head", watch.WakeLandReady, "", model.IntegrationHead{Commit: "other"}, 0, nil},
		{"unreadable_land_ready", watch.WakeLandReady, "", model.IntegrationHead{Err: errRef}, 0, errRef},
		{"unreadable_failed_land", watch.WakeFailedLand, redMerge, model.IntegrationHead{Err: errRef}, 0, errRef},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wake := ev
			wake.Type, wake.FailedLandCommit = tc.typ, tc.hint
			ad, _, _ := newOwnerFixture(t, redLandSnap(tc.head))
			fr := &fakeRunner{results: []ExecResult{{Started: true}}}
			ad.runner = fr
			if err := ad.HandleWake(t.Context(), wake); !errors.Is(err, tc.want) || len(fr.calls) != tc.runs {
				t.Fatalf("want %d launches and %v, got %d and %v", tc.runs, tc.want, len(fr.calls), err)
			}
		})
	}
}

// TestOwnerLandReadyBindsTestedHead delivers a land_ready wake for one green head after a
// correction moved the stimulus to another. The hint comes from the event or the environment.
func TestOwnerLandReadyBindsTestedHead(t *testing.T) {
	ev, before := ownerWakeFixture(watch.WakeLandReady)
	oldHead := before.Stimuli[0].TestedCommit
	const newHead = model.CommitHash("corrected-green")
	fixed := redLandSnap(model.IntegrationHead{Commit: newHead})
	fixed.Stimuli[0].TestedCommit = newHead
	unreadable := redLandSnap(model.IntegrationHead{Err: errors.New("missing ref")})
	unreadable.Stimuli[0].TestedCommit = newHead
	wakeEnv := func(typ watch.WakeType, stm model.StimulusID, head model.CommitHash) watch.WakeEvent {
		return watch.WakeEvent{Type: typ, Family: ev.Family, Stm: stm, TestedCommit: head}
	}
	none := watch.WakeEvent{}
	staleEnv := wakeEnv(watch.WakeLandReady, ev.Stm, oldHead)
	for _, tc := range []struct {
		name  string
		hint  model.CommitHash
		env   watch.WakeEvent
		first bus.Snapshot
		reads int // Status reads. Only a launch reaches the third, after the owner exits.
	}{
		{"stale_before_reservation", oldHead, none, fixed, 1},
		{"stale_on_second_read", oldHead, none, before, 2},
		{"stale_with_unreadable_ref", oldHead, none, unreadable, 1},
		{"stale_env_before_reservation", "", staleEnv, fixed, 1},
		{"stale_env_on_second_read", "", staleEnv, before, 2},
		{"stale_hint_beats_fresh_env", oldHead, wakeEnv(watch.WakeLandReady, ev.Stm, newHead), fixed, 1},
		{"fresh", newHead, none, fixed, 3},
		{"fresh_hint_beats_stale_env", newHead, staleEnv, fixed, 3},
		{"omitted", "", none, fixed, 3},
		{"env_of_other_stimulus", "", wakeEnv(watch.WakeLandReady, "STM-other", oldHead), fixed, 3},
		{"env_of_other_wake", "", wakeEnv(watch.WakeDelivered, ev.Stm, oldHead), fixed, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"KVASIR_FAMILY", "KVASIR_WAKE_TYPE", "KVASIR_STM", "KVASIR_TESTED_COMMIT"} {
				t.Setenv(name, "")
			}
			for _, kv := range tc.env.EnvVars() {
				name, value, _ := strings.Cut(kv, "=")
				t.Setenv(name, value)
			}
			wake := ev
			wake.TestedCommit = tc.hint
			ad, sb, reg := newOwnerFixture(t, tc.first, fixed)
			fr := &fakeRunner{results: []ExecResult{{Started: true}}}
			ad.runner = fr
			var want error
			launches := 0
			if tc.reads == 3 {
				want, launches = ErrIncompleteOwnerDecision, 1
			}
			err := ad.HandleWake(t.Context(), wake)
			if !errors.Is(err, want) || len(fr.calls) != launches || sb.calls != tc.reads {
				t.Fatalf("want %d launches, %d reads and %v, got %d, %d and %v", launches, tc.reads, want, len(fr.calls), sb.calls, err)
			}
			if tc.reads > 1 {
				assertSessionAndSlotReleased(t, reg, "gemini")
			}
		})
	}
}

// TestOwnerLandHeadBecomesUnreadable loses the ref at each later check of one wake. Neither
// may pass as a stale wake, because the owner still has a failed land to correct.
func TestOwnerLandHeadBecomesUnreadable(t *testing.T) {
	ev, _ := ownerWakeFixture(watch.WakeFailedLand)
	errRef := errors.New("missing ref")
	red := redLandSnap(model.IntegrationHead{Commit: redMerge})
	unreadable := redLandSnap(model.IntegrationHead{Err: errRef})
	for _, tc := range []struct {
		name     string
		snaps    []bus.Snapshot
		runs     int
		postExit bool
	}{
		{"before_launch", []bus.Snapshot{red, unreadable}, 0, false},
		{"after_exit", []bus.Snapshot{red, red, unreadable}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ad, _, reg := newOwnerFixture(t, tc.snaps...)
			fr := &fakeRunner{results: []ExecResult{{Started: true}}}
			ad.runner = fr
			err := ad.HandleWake(t.Context(), ev)
			if !errors.Is(err, errRef) || errors.Is(err, ErrOwnerPostCheckFailed) != tc.postExit || len(fr.calls) != tc.runs {
				t.Fatalf("want %d launches and the ref error, got %d and %v", tc.runs, len(fr.calls), err)
			}
			assertSessionAndSlotReleased(t, reg, "gemini")
		})
	}
}

func TestOwnerLandDecisionAfterExit(t *testing.T) {
	ev, _ := ownerWakeFixture(watch.WakeFailedLand)
	green := func() bus.Snapshot {
		s := redLandSnap(model.IntegrationHead{})
		s.IntegrationHeads[ev.Stm] = model.IntegrationHead{Commit: s.Stimuli[0].TestedCommit}
		return s
	}
	red := redLandSnap(model.IntegrationHead{Commit: redMerge})
	delegated := redLandSnap(model.IntegrationHead{Commit: redMerge})
	delegated.Handoffs = append(delegated.Handoffs, model.Handoff{ID: "H-fix", Stm: ev.Stm, Kind: model.KindImplement, Status: model.HandoffReady})
	again := redLandSnap(model.IntegrationHead{Commit: "red-again"})
	next := model.CommitHash("red-again")
	again.Stimuli[0].FailedLandCommit = &next
	for _, tc := range []struct {
		name      string
		typ       watch.WakeType
		pre, post bus.Snapshot
	}{
		{"correction_delegated", watch.WakeFailedLand, red, delegated},
		{"correction_settled", watch.WakeFailedLand, red, green()},
		{"new_failure", watch.WakeFailedLand, red, again},
		{"land_went_red", watch.WakeLandReady, green(), red},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wake := ev
			wake.Type = tc.typ
			checkOwnerExit(t, wake, tc.pre, tc.post, nil)
		})
	}
}

func TestOwnerPromptGuidesFailedLand(t *testing.T) {
	const guidance = "Do not retry land at this head"
	ev, _ := ownerWakeFixture(watch.WakeFailedLand)
	red := redLandSnap(model.IntegrationHead{Commit: redMerge})
	prompt, ok := resolveOwnerDecision(red, ev, "ctx")
	if !ok || !strings.Contains(prompt, "land failed at "+string(redMerge)) || !strings.Contains(prompt, guidance) || strings.Contains(prompt, "settle, land,") {
		t.Fatalf("failed land prompt lacks corrective guidance: ok=%v\n%s", ok, prompt)
	}

	green := redLandSnap(model.IntegrationHead{Commit: red.Stimuli[0].TestedCommit})
	ev.Type = watch.WakeLandReady
	prompt, ok = resolveOwnerDecision(green, ev, "ctx")
	if !ok || strings.Contains(prompt, guidance) || strings.Contains(prompt, string(redMerge)) {
		t.Fatalf("corrected failure must not be reported as current: ok=%v\n%s", ok, prompt)
	}
}

func newOwnerFixture(t *testing.T, snaps ...bus.Snapshot) (*WorkerAdapter, *seqBus, *Registry) {
	t.Helper()
	sb := &seqBus{
		fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{
			"gemini": {MaxWIP: 1, Tiers: map[string]model.TierConfig{"2": {Model: "owner-model", Effort: "low"}}},
		}}, snap: snaps[0]},
		snaps: snaps,
	}
	ad, _, reg := setupAdapter(t, &sb.fakeBus, &fakeRunner{}, "gemini")
	ad.bus = sb
	return ad, sb, reg
}
