package watch_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

// TestOwnerLandWakeFollowsIntegrationHead walks one stimulus from a red land to its
// correction. The recorded failed hash never changes, so only the live head may decide.
func TestOwnerLandWakeFollowsIntegrationHead(t *testing.T) {
	fs, fn, w := reconcileFixture()
	red := model.CommitHash("red-merge")
	fs.snap.Stimuli[0].FailedLandCommit = &red
	fs.snap.Handoffs[0].Status = model.HandoffSettled
	fn.failErr = errors.New("error [INCOMPLETE_OWNER_DECISION]: exit status 5: error [INCOMPLETE_OWNER_DECISION]: owner exited 0")

	var want []watch.WakeEvent
	for _, step := range []struct {
		name   string
		tested model.CommitHash
		head   model.IntegrationHead
		wake   watch.WakeType
	}{
		{"red_merge_is_head", "old", model.IntegrationHead{Commit: red}, watch.WakeFailedLand},
		{"unchanged", "old", model.IntegrationHead{Commit: red}, ""},
		{"unreadable", "old", model.IntegrationHead{Err: errors.New("missing ref")}, ""},
		{"unrecorded", "old", model.IntegrationHead{Commit: "other"}, ""},
		{"hold_survives_bad_reads", "old", model.IntegrationHead{Commit: red}, ""},
		{"corrected", "new", model.IntegrationHead{Commit: "new"}, watch.WakeLandReady},
	} {
		fs.snap.Stimuli[0].TestedCommit = step.tested
		fs.snap.IntegrationHeads = map[model.StimulusID]model.IntegrationHead{"S": step.head}
		if err := w.TickOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		if step.wake != "" {
			want = append(want, watch.WakeEvent{Type: step.wake})
		}
		if len(fn.events) != len(want) || (step.wake != "" && fn.events[len(want)-1].Type != step.wake) {
			t.Fatalf("%s: want %d wakes ending in %q, got %+v", step.name, len(want), step.wake, fn.events)
		}
	}
	if got := fn.events[0]; got.FailedLandCommit != red || got.Key != "failed_land:S:red-merge" {
		t.Fatalf("failed land wake must name the failed merge: %+v", got)
	}
	// A subprocess sees only the environment, so it must carry the head the key was built from.
	if env := fn.events[1].EnvVars(); !slices.Contains(env, "KVASIR_TESTED_COMMIT=new") {
		t.Fatalf("land_ready environment lacks its tested head: %v", env)
	}
}
