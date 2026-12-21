package bus

import (
	"context"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

type cleanupProbe struct {
	*probeGit
	removed, deleted []string
}

func (g *cleanupProbe) RemoveWorktree(_ context.Context, branch string) error {
	g.removed = append(g.removed, branch)
	return nil
}

func (g *cleanupProbe) DeleteRef(_ context.Context, ref string, _ model.CommitHash) error {
	g.deleted = append(g.deleted, ref)
	return nil
}

func TestSettleCleansEveryEpoch(t *testing.T) {
	b, clock, g := openProbeBus(t)
	ctx := t.Context()
	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	git := &cleanupProbe{probeGit: g}
	b.git = git
	cfg := b.configs.(probeCfgLoader)
	cfg.cfg.Roles.Implement = []model.FamilyID{"gemini"}
	b.configs = cfg
	h := claimFixture(t, b, "H-1")
	h, err := b.Release(ctx, h.ID, "gemini", h.ClaimEpoch, 0)
	if err != nil {
		t.Fatal(err)
	}
	clock.now = h.ReadyAfterNs
	h, err = b.Claim(ctx, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	g.diffWrite = []string{"H-1.go"}
	_, err = b.Deliver(ctx, DeliverRequest{ID: h.ID, Actor: "gemini", Epoch: h.ClaimEpoch, DeliveredCommit: "d1", Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Settle(ctx, h.ID, "claude"); err != nil {
		t.Fatal(err)
	}
	if len(git.removed) != 2 || len(git.deleted) != 2 {
		t.Fatalf("removed %v deleted %v", git.removed, git.deleted)
	}
}

func TestSettledFamilyIncludesDeadReview(t *testing.T) {
	parent := model.Handoff{Stm: "S", ID: "P", Status: model.HandoffSettled}
	child := model.Handoff{Stm: "S", ID: "R", Status: model.HandoffDLQ, ParentID: &parent.ID}
	if len(settledFamily(parent, []model.Handoff{child})) != 2 {
		t.Fatal("leaked dead review")
	}
}
