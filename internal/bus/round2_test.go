package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func claimFixture(t *testing.T, b *Bus, id model.HandoffID) model.Handoff {
	t.Helper()
	ctx := t.Context()
	_, err := b.Delegate(ctx, DelegateRequest{ID: id, Stm: "STM-1", Actor: "claude", DedupeKey: model.DedupeKey(id), Kind: model.KindImplement, Capability: "core", WriteScope: []model.ScopeEntry{model.MustParseScopeEntry(string(id) + ".go")}, Priority: model.Priority{DurationEst: 1}})
	if err != nil {
		t.Fatal(err)
	}
	h, err := b.Claim(ctx, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestRenewAfterExpiry(t *testing.T) {
	b, clock, _ := openProbeBus(t)
	_, _ = b.OpenStimulus(t.Context(), "STM-1", "claude")
	h := claimFixture(t, b, "H-1")
	clock.now = *h.LeaseExpiresAtNs
	if _, err := b.Renew(t.Context(), h.ID, "gemini", h.ClaimEpoch); !IsKind(err, KindConflict) {
		t.Fatalf("renewed at expiry: %v", err)
	}
}

type brokenAncestor struct {
	*probeGit
	err error
}

func (g brokenAncestor) IsAncestor(context.Context, model.CommitHash, model.CommitHash) (bool, error) {
	return false, g.err
}
func TestLandPropagatesAncestryError(t *testing.T) {
	b, _, git := openProbeBus(t)
	failure := errors.New("cannot establish ancestry")
	b.git = brokenAncestor{git, failure}
	_, _, _, _, err := b.runLandMergeAndTests(t.Context(), landSnapshot{})
	if !errors.Is(err, failure) || git.nextSeq != 0 {
		t.Fatalf("merge count %d err %v", git.nextSeq, err)
	}
}
