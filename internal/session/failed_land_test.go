package session

import (
	"errors"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func TestOwnerFailedLandWake(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  watch.WakeType
		hint model.CommitHash
		redo bool  // The slice was reworked and delivered again.
		want error // Set only when the owner runs and leaves the failure undecided.
	}{
		{"current_failure", watch.WakeFailedLand, "t1", false, ErrIncompleteOwnerDecision},
		{"current_failure_without_hint", watch.WakeFailedLand, "", false, ErrIncompleteOwnerDecision},
		{"other_failure", watch.WakeFailedLand, "older", false, nil},
		{"stale_delivered", watch.WakeDelivered, "", false, nil},
		{"round_one_failure_after_rework", watch.WakeFailedLand, "t1", true, nil},
		{"round_one_delivery_after_rework", watch.WakeDelivered, "", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev, snap := ownerWakeFixture(watch.WakeFailedLand)
			ev.Type, ev.FailedLandBase = tc.typ, tc.hint
			if h := &snap.Handoffs[0]; tc.redo {
				ev.Round, ev.Epoch = h.Round, h.ClaimEpoch
				h.Round, h.ClaimEpoch, h.FailedLandBase = h.Round+1, h.ClaimEpoch+1, nil
			}
			sb := &seqBus{fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"gemini": {Vendor: "google", MaxWIP: 1}}}, snap: snap}}
			fr := &fakeRunner{results: []ExecResult{{Started: true}}}
			ad, _, _ := setupAdapter(t, &sb.fakeBus, fr, "gemini")
			ad.bus = sb
			launches := 0
			if tc.want != nil {
				launches = 1
			}
			if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, tc.want) || len(fr.calls) != launches {
				t.Fatalf("want %d launches and %v, got %d and %v", launches, tc.want, len(fr.calls), err)
			}
		})
	}
}

func TestOwnerPromptGuidesFailedLand(t *testing.T) {
	const guidance = "Do not retry land"
	ev, snap := ownerWakeFixture(watch.WakeFailedLand)
	prompt, ok := resolveOwnerDecision(snap, ev, "ctx")
	if !ok || !strings.Contains(prompt, guidance) || !strings.Contains(prompt, "on t1") || strings.Contains(prompt, "rework, land,") {
		t.Fatalf("failed land prompt lacks corrective guidance: ok=%v\n%s", ok, prompt)
	}
	first := settledReviewSnap(model.ModeCruise, model.VerdictApprove, true).Handoffs[1]
	second := first
	second.ID, second.Kind, second.DeliveredCommit = "H-0003", model.KindTiebreak, new(model.CommitHash("tb"))
	for _, reviews := range [][]model.Handoff{{first}, {first, second}} {
		snap.Handoffs = append(snap.Handoffs[:1], reviews...)
		prompt, _ = (&WorkerAdapter{}).ownerPrompt(snap, ev, "ctx")
		if got := strings.Contains(prompt, "git diff "+string(*first.DeliveredCommit)+" tb"); got != (len(reviews) == 2) {
			t.Errorf("%d approving reviews: prompt compares two: %v\n%s", len(reviews), got, prompt)
		}
	}
	ev, snap = ownerWakeFixture(watch.WakeDelivered)
	prompt, ok = resolveOwnerDecision(snap, ev, "ctx")
	if !ok || strings.Contains(prompt, guidance) || !strings.Contains(prompt, "rework, land,") {
		t.Fatalf("delivered prompt must offer land: ok=%v\n%s", ok, prompt)
	}
}
