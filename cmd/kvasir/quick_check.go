package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

// quickCheck runs the optional quick_cmd in the claim worktree of an implementation, so
// that no review is spent on a commit that fails it. Command output goes to stderr.
func quickCheck(ctx context.Context, b *bus.Bus, g *worktree.GitAdapter, req bus.DeliverRequest) error {
	cfg, err := b.LoadConfig(ctx)
	if err != nil || len(cfg.QuickCmd) == 0 {
		return err
	}
	snap, err := b.Status(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(snap.Handoffs, func(h model.Handoff) bool { return h.ID == req.ID && h.Kind == model.KindImplement }) {
		return nil // Reviews skip the check, and deliver itself refuses an unknown ID.
	}
	t, err := claimKey{string(req.ID), string(req.Actor), uint64(req.Epoch)}.target(ctx, b, g)
	if err == nil && t.head != req.DeliveredCommit {
		err = errors.New("the claim worktree is not at the delivered commit")
	}
	if err != nil {
		return &bus.Error{Kind: bus.KindConflict, Rule: "CLAIM_CONFLICT", Msg: "quick_cmd did not run: " + err.Error()}
	}
	timeout := time.Duration(cfg.Limits.IntegrationTimeoutS) * time.Second
	err = worktree.NewExecRunner(func() string { return t.dir }).Run(ctx, cfg.QuickCmd, timeout, false)
	if errors.Is(err, bus.ErrCheckFailed) {
		return &bus.Error{Kind: bus.KindConflict, Rule: "QUICK_CHECK_FAILED", Msg: fmt.Sprintf("quick_cmd %q: %v", cfg.QuickCmd, err)}
	}
	if err != nil {
		return fmt.Errorf("quick_cmd %q could not run: %w", cfg.QuickCmd, err)
	}
	return nil
}
