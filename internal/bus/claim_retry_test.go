package bus

import (
	"context"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

type claimRace struct {
	*probeGit
	attempts int
	onSetup  func(int)
}

func (g *claimRace) CreateWorktree(context.Context, string, model.CommitHash) error {
	g.attempts++
	g.onSetup(g.attempts)
	return nil
}

func TestClaimRetriesOnce(t *testing.T) {
	for _, changes := range []int{1, 2} {
		b, _, git := openProbeBus(t)
		ctx := t.Context()
		add := func(i int) {
			if i <= changes {
				delegatePriority(t, b, i)
			}
		}
		add(0)
		race := &claimRace{probeGit: git, onSetup: add}
		b.git = race
		h, err := b.Claim(ctx, "gemini")
		if race.attempts != 2 {
			t.Errorf("%d changes: got %d attempts", changes, race.attempts)
		}
		checkRetriedClaim(t, changes, h, err)
		if _, err := b.ValidateTraceFile(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func delegatePriority(t *testing.T, b *Bus, i int) {
	t.Helper()
	id := []string{"A", "B", "C"}[i]
	stm := model.StimulusID("STM-" + id)
	if _, err := b.OpenStimulus(t.Context(), stm, "claude"); err != nil {
		t.Fatal(err)
	}
	_, err := b.Delegate(t.Context(), DelegateRequest{
		ID: model.HandoffID(id), Stm: stm, Actor: "claude", DedupeKey: model.DedupeKey(id),
		Kind: model.KindImplement, Capability: "core", WriteScope: []model.ScopeEntry{model.MustParseScopeEntry(id + ".go")},
		Priority: model.Priority{DurationEst: 1, CostOfDelay: i + 1},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkRetriedClaim(t *testing.T, changes int, h model.Handoff, err error) {
	t.Helper()
	if changes == 1 && (err != nil || h.ID != "B" || h.ClaimEpoch != 1) {
		t.Errorf("claim %s: %v", h.ID, err)
	}
	if changes == 2 && !IsKind(err, KindConflict) {
		t.Errorf("wanted conflict after retry, got %v", err)
	}
}
