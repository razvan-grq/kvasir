package main

import (
	"fmt"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/session"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func landLaunchBlocker(env *inspectEnv, stm model.Stimulus) *blockerDetail {
	t := watch.LaunchTarget{Type: watch.WakeLandReady, Stm: stm.ID, Family: stm.Owner, Head: stm.TestedCommit}
	return launchBlocker(env, t, string(session.RoleOwner), nil)
}

func ownerLaunchBlocker(env *inspectEnv, stm model.Stimulus, h model.Handoff, gov *model.Handoff, hp *handoffProgress) *blockerDetail {
	t := watch.HandoffTarget(watch.WakeDelivered, stm.Owner, h)
	if h.RequiresVerify && gov != nil {
		t = watch.HandoffTarget(watch.WakeReviewSettled, stm.Owner, *gov)
	}
	t.Head = stm.TestedCommit
	if b := launchBlocker(env, t, string(session.RoleOwner), hp); b != nil {
		return b
	}
	return checkOwnerLauncherBlocker(env, stm, h, hp)
}

func launchBlocker(env *inspectEnv, t watch.LaunchTarget, role string, hp *handoffProgress) *blockerDetail {
	code := t.Failure(env.repoDir)
	var kind, fix string
	switch code {
	case "MISSING_CLI":
		kind = "missing_launcher"
		fix = "Check the watcher PATH and families." + string(t.Family) + ".wake_cmd, then retry kvasir watch --once."
	case "WAKE_TIMEOUT":
		kind = "wake_timeout"
		fix = "Inspect kvasir session list and the worktree before retrying or increasing --wake-timeout."
	case "LAUNCH_FAILED":
		kind = "launch_failed"
		fix = "Inspect the watcher log and wake_cmd before retrying."
	default:
		return nil
	}
	summary := fmt.Sprintf("watcher recorded %s for %s (%s)", code, t.Family, t.Type)
	if hp != nil {
		hp.State = stateBlocked
		hp.Blocker = kind
		hp.Reason = summary
		hp.NextAction = fix
	}
	return &blockerDetail{Kind: kind, Code: code, Family: t.Family, Role: role, Stm: t.Stm, HandoffID: t.ID, Round: t.Round, Epoch: t.Epoch, Summary: summary, NextAction: fix}
}
