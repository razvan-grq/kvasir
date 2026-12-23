package main

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/session"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func deriveHandoffProgress(env *inspectEnv, h model.Handoff) (handoffProgress, *blockerDetail) {
	wtPath, wtExists, diffCmd := handoffWorktreeAndDiff(env.repoDir, h)
	verdict, revID, gateOK, findingIDs := resolveHandoffReviewInfo(h, env.snap.Handoffs)
	reportOK := false
	if h.DeliveredCommit != nil {
		reportOK = env.ctxReader.hasReport(h, *h.DeliveredCommit)
	}
	hp := handoffProgress{
		ID:                  h.ID,
		Stm:                 h.Stm,
		ParentID:            deref(h.ParentID),
		Kind:                h.Kind,
		Role:                string(h.Kind),
		Capability:          h.Capability,
		Status:              h.Status,
		Round:               h.Round,
		MaxRounds:           h.MaxRounds,
		Epoch:               h.ClaimEpoch,
		Holder:              deref(h.ClaimedBy),
		LeaseExpiresAt:      formatOptionalNs(h.LeaseExpiresAtNs),
		BaseCommit:          h.BaseCommit,
		DeliveredCommit:     deref(h.DeliveredCommit),
		Worktree:            wtPath,
		WorktreeExists:      wtExists,
		InspectDiff:         diffCmd,
		RequiresVerify:      h.RequiresVerify,
		Complex:             h.Complex,
		Verdict:             verdict,
		ReviewHandoffID:     revID,
		ReviewGateSatisfied: gateOK,
		FindingIDs:          findingIDs,
		ReportPublished:     reportOK,
	}
	if h.Status == model.HandoffDelivered {
		hp.Unchecked = env.ctxReader.deliveryNotes(h, env.snap.Handoffs)
	}
	blocker := classifyHandoffActivity(env, h, &hp)
	return hp, blocker
}

func handoffWorktreeAndDiff(repoDir string, h model.Handoff) (string, bool, string) {
	var wtPath string
	wtExists := false
	if h.ClaimEpoch > 0 {
		safe := fmt.Sprintf("kvasir__%s__%s__e%d", h.Stm, h.ID, h.ClaimEpoch)
		wtPath = filepath.Join(repoDir, ".kvasir", "worktrees", safe)
		if info, err := os.Stat(wtPath); err == nil && info.IsDir() {
			wtExists = true
		}
	}
	if h.DeliveredCommit != nil {
		return wtPath, wtExists, fmt.Sprintf("git -C %s diff %s..%s", shellQuotePath(repoDir), h.BaseCommit, *h.DeliveredCommit)
	}
	if wtExists {
		return wtPath, true, fmt.Sprintf("git -C %s diff %s", shellQuotePath(wtPath), h.BaseCommit)
	}
	if h.ClaimEpoch > 0 {
		branch := fmt.Sprintf("kvasir/%s/%s/e%d", h.Stm, h.ID, h.ClaimEpoch)
		return wtPath, false, fmt.Sprintf("git -C %s diff %s..%s", shellQuotePath(repoDir), h.BaseCommit, branch)
	}
	if h.ReproducerCommit != nil {
		return "", false, fmt.Sprintf("git -C %s show %s", shellQuotePath(repoDir), *h.ReproducerCommit)
	}
	return "", false, ""
}

func resolveHandoffReviewInfo(h model.Handoff, all []model.Handoff) (string, model.HandoffID, bool, []string) {
	if h.Kind.IsReview() {
		v := ""
		if h.Verdict != nil {
			v = string(*h.Verdict)
		} else if h.Status.IsActive() {
			v = "pending"
		}
		return v, "", v == string(model.VerdictApprove), extractFindingIDs(h.Findings)
	}
	gateOK := model.ReviewGateSatisfied(h, all)
	gov := model.GoverningReview(h, all)
	if gov != nil && gov.Verdict != nil {
		return string(*gov.Verdict), gov.ID, gateOK, extractFindingIDs(gov.Findings)
	}
	if activeRev, ok := findActiveReview(h, all); ok {
		return "pending", activeRev.ID, false, []string{}
	}
	return "", "", gateOK, extractFindingIDs(h.Findings)
}

func extractFindingIDs(findings []model.Finding) []string {
	if len(findings) == 0 {
		return []string{}
	}
	ids := make([]string, 0, len(findings))
	for i := range findings {
		ids = append(ids, findings[i].ID)
	}
	return ids
}

func findActiveReview(impl model.Handoff, all []model.Handoff) (model.Handoff, bool) {
	for i := range all {
		r := &all[i]
		if !r.Kind.IsReview() || r.ParentID == nil || *r.ParentID != impl.ID || r.Round != impl.Round {
			continue
		}
		if r.Status.IsOpen() {
			return *r, true
		}
	}
	return model.Handoff{}, false
}

func classifyHandoffActivity(env *inspectEnv, h model.Handoff, hp *handoffProgress) *blockerDetail {
	stm := env.stmByID[h.Stm]
	switch h.Status {
	case model.HandoffSettled:
		hp.State = stateSettled
		return nil
	case model.HandoffEscalated:
		hp.State = stateBlocked
		hp.Blocker = "handoff_escalated"
		hp.Reason = "handoff terminated via escalation"
		return nil
	case model.HandoffDLQ:
		return classifyDLQHandoff(env, stm, h, hp)
	case model.HandoffReady:
		return classifyReadyHandoff(env, stm, h, hp)
	case model.HandoffAsked:
		return classifyAskedHandoff(env, stm, h, hp)
	case model.HandoffClaimed:
		return classifyClaimedHandoff(env, h, hp)
	case model.HandoffDelivered:
		return classifyDeliveredHandoff(env, stm, h, hp)
	}
	hp.State = stateUnknown
	return nil
}

func classifyDLQHandoff(env *inspectEnv, stm model.Stimulus, h model.Handoff, hp *handoffProgress) *blockerDetail {
	if stm.Status != model.StimulusActive && !h.Kind.IsReview() {
		hp.State = stateBlocked
		hp.Blocker = "handoff_dlq"
		return nil
	}
	if h.Kind.IsReview() && h.ParentID != nil {
		i := slices.IndexFunc(env.snap.Handoffs, func(p model.Handoff) bool {
			return p.ID == *h.ParentID && p.Status == model.HandoffDelivered && p.Round == h.Round && !model.ReviewGateSatisfied(p, env.snap.Handoffs)
		})
		if i < 0 {
			hp.State = stateIdle
			hp.Reason = fmt.Sprintf("%s ran out of attempts and no longer holds anything up", h.Kind)
			return nil
		}
		parent := env.snap.Handoffs[i]
		hp.NextAction = deliveredOwnerNextAction(env, stm, parent, model.GoverningReview(parent, env.snap.Handoffs))
	}
	hp.State = stateBlocked
	hp.ResponsibleFamily = stm.Owner
	hp.ResponsibleRole = string(session.RoleOwner)
	hp.Blocker = "handoff_dlq"
	hp.Reason = fmt.Sprintf("handoff %s exhausted reoffer budget into dlq", h.ID)
	if h.Kind == model.KindImplement {
		hp.NextAction = fmt.Sprintf("Run: kvasir escalate --stm %s --actor %s, then open a new stimulus for the work", stm.ID, stm.Owner)
	}
	return &blockerDetail{
		Kind:       "handoff_dlq",
		Code:       "KV-15",
		Family:     stm.Owner,
		Role:       string(session.RoleOwner),
		Stm:        stm.ID,
		HandoffID:  h.ID,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Summary:    hp.Reason,
		NextAction: hp.NextAction,
	}
}

func classifyReadyHandoff(env *inspectEnv, stm model.Stimulus, h model.Handoff, hp *handoffProgress) *blockerDetail {
	if env.snap.Bus.Mode == model.ModeIncident || env.cfgErr != nil {
		hp.State = stateBlocked
		hp.Blocker = cmp.Or(incidentBlockerName(env.snap.Bus.Mode), "invalid_config")
		return nil
	}
	fam, waitingOnWIP, ok := env.nextFamily(h)
	if !ok {
		return markNoEligibleFamily(stm, h, hp)
	}
	hp.ResponsibleFamily = fam
	hp.ResponsibleRole = string(h.Kind)

	target := watch.HandoffTarget(watch.WakeReady, fam, h)
	if b := launchBlocker(env, target, hp.ResponsibleRole, hp); b != nil {
		return b
	}
	lc := env.launchers[fam]
	if lc.missingBin != "" {
		return markMissingLauncher(target, string(h.Kind), lc, hp)
	}
	if lc.usesWakeWorker {
		if err := env.ctxReader.checkAssignmentBrief(h.Stm, h.ID, h.Round, h.Kind); err != nil {
			return markContextMissing(stm, h, err, hp)
		}
	}
	hp.State = stateWaiting
	hp.Reason = readyWaitReason(fam, h.Kind, waitingOnWIP, env.nowNs < h.ReadyAfterNs)
	if lc.manual {
		hp.NextAction = fmt.Sprintf("Kvasir does not launch %s. Run: kvasir claim --actor %s", fam, fam)
		return nil
	}
	hp.NextAction = fmt.Sprintf("Run 'kvasir watch --once' or keep 'kvasir watch' running so %s (%s) claims %s", fam, h.Kind, h.ID)
	return nil
}

func readyWaitReason(fam model.FamilyID, kind model.HandoffKind, waitingOnWIP, inBackoff bool) string {
	switch {
	case waitingOnWIP:
		return fmt.Sprintf("waiting for %s (%s) execution capacity slot to free", fam, kind)
	case inBackoff:
		return fmt.Sprintf("waiting in retry backoff for %s (%s)", fam, kind)
	default:
		return fmt.Sprintf("ready and waiting for %s (%s) to claim", fam, kind)
	}
}

func incidentBlockerName(mode model.Mode) string {
	if mode == model.ModeIncident {
		return "bus_incident"
	}
	return ""
}

func markNoEligibleFamily(stm model.Stimulus, h model.Handoff, hp *handoffProgress) *blockerDetail {
	hp.State = stateBlocked
	hp.ResponsibleFamily = stm.Owner
	hp.ResponsibleRole = string(session.RoleOwner)
	hp.Blocker = "no_eligible_family"
	hp.Reason = fmt.Sprintf("no untried non-excluded family remains eligible for %s (%s/%s)", h.ID, h.Kind, h.Capability)
	hp.NextAction = fmt.Sprintf("Run: kvasir escalate --stm %s --id %s --actor %s", h.Stm, h.ID, stm.Owner)
	return &blockerDetail{
		Kind:       "no_eligible_family",
		Code:       "KV-12",
		Family:     stm.Owner,
		Role:       string(session.RoleOwner),
		Stm:        h.Stm,
		HandoffID:  h.ID,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Summary:    hp.Reason,
		NextAction: hp.NextAction,
	}
}

func markMissingLauncher(target watch.LaunchTarget, role string, lc launcherCheck, hp *handoffProgress) *blockerDetail {
	fix := missingCLIFixHint(target.Family, lc.missingBin, lc.hasBinOverride)
	if hp != nil {
		hp.State = stateBlocked
		hp.ResponsibleFamily = target.Family
		hp.ResponsibleRole = role
		hp.Blocker = "missing_launcher"
		hp.Reason = lc.detail
		hp.NextAction = fix
	}
	return &blockerDetail{
		Kind:          "missing_launcher",
		Code:          "MISSING_CLI",
		Family:        target.Family,
		Role:          role,
		Stm:           target.Stm,
		HandoffID:     target.ID,
		Round:         target.Round,
		Epoch:         target.Epoch,
		MissingBinary: lc.missingBin,
		Summary:       lc.detail,
		NextAction:    fix,
	}
}

func markContextMissing(stm model.Stimulus, h model.Handoff, briefErr error, hp *handoffProgress) *blockerDetail {
	fix := fmt.Sprintf("Publish matching source.json and round %d brief, then verify with: kvasir context check --stm %s --id %s --round %d --kind %s",
		h.Round, h.Stm, h.ID, h.Round, h.Kind)
	hp.State = stateBlocked
	hp.ResponsibleFamily = stm.Owner
	hp.ResponsibleRole = string(session.RoleOwner)
	hp.Blocker = "context_missing"
	hp.Reason = briefErr.Error()
	hp.NextAction = fix
	return &blockerDetail{
		Kind:       "context_missing",
		Code:       "CONTEXT_MISSING",
		Family:     stm.Owner,
		Role:       string(session.RoleOwner),
		Stm:        h.Stm,
		HandoffID:  h.ID,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Summary:    briefErr.Error(),
		NextAction: fix,
	}
}

// classifyAskedHandoff shows the question, and who has to answer it (KV-26).
func classifyAskedHandoff(env *inspectEnv, stm model.Stimulus, h model.Handoff, hp *handoffProgress) *blockerDetail {
	hp.ResponsibleFamily = stm.Owner
	hp.ResponsibleRole = string(session.RoleOwner)
	if markLiveOwnerSession(env.sessions, stm, hp) {
		return nil
	}
	q := h.Questions[len(h.Questions)-1]
	hp.State = stateBlocked
	hp.Blocker = "question_open"
	hp.Reason = fmt.Sprintf("%s (%s) asks about %s: %s", q.Family, h.Kind, h.ID, q.Question)
	if env.cfgErr == nil && len(env.cfg.NotifyCmd) == 0 {
		hp.Reason += " (no notify_cmd is set, so nobody is alerted)"
	}
	hp.NextAction = fmt.Sprintf("Answer it: kvasir answer --id %s --actor human --epoch %d --text \"<answer>\"", h.ID, q.ClaimEpoch)
	return &blockerDetail{
		Kind:       "question_open",
		Code:       "KV-26",
		Family:     stm.Owner,
		Role:       string(session.RoleOwner),
		Stm:        h.Stm,
		HandoffID:  h.ID,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Summary:    hp.Reason,
		NextAction: hp.NextAction,
	}
}

func classifyClaimedHandoff(env *inspectEnv, h model.Handoff, hp *handoffProgress) *blockerDetail {
	holder := deref(h.ClaimedBy)
	role := sessionRoleForKind(h.Kind)
	hp.ResponsibleFamily = holder
	hp.ResponsibleRole = string(h.Kind)

	entry, hasEntry := findWorkerSession(env.sessions, holder, h.Stm, role, h.ID)
	if hasEntry {
		hp.SessionName = entry.LogicalName
	}
	if isLiveClaimEntry(entry, hasEntry, h.ClaimEpoch) {
		markRunningClaim(h, holder, entry, hp)
		return nil
	}
	if b := launchBlocker(env, watch.HandoffTarget("claimed", holder, h), hp.ResponsibleRole, hp); b != nil {
		return b
	}
	if rec, ok := findLatestWorkerDiagnostic(env.diagnostics, holder, h); ok {
		return classifyClaimedDiagnostic(h, holder, rec, hp)
	}
	if hasEntry && entry.Epoch == h.ClaimEpoch && entry.InvocationID != "" {
		return markOrphanedClaimSession(h, holder, entry, hp)
	}
	if isExpiredClaim(h, env.nowNs) {
		return markExpiredClaim(h, holder, hp)
	}
	hp.State = stateUnknown
	hp.Reason = fmt.Sprintf("claimed by %s (r%d/e%d) with unexpired lease, no live tracked session PID, and no attempt diagnostic",
		holder, h.Round, h.ClaimEpoch)
	hp.NextAction = "Check 'kvasir session list' and inspect worktree changes with: " + hp.InspectDiff
	return nil
}

func isLiveClaimEntry(entry session.Entry, hasEntry bool, epoch model.ClaimEpoch) bool {
	return hasEntry && (entry.Epoch == 0 || entry.Epoch == epoch) && entryIsLive(entry)
}

func markRunningClaim(h model.Handoff, holder model.FamilyID, entry session.Entry, hp *handoffProgress) {
	hp.State = stateRunning
	hp.ActivePID = liveOrZero(entry.ActivePID)
	hp.ChildPID = liveOrZero(entry.ChildPID)
	hp.Reason = fmt.Sprintf("%s (%s) session %s is running", holder, h.Kind, entry.LogicalName)
	hp.NextAction = "Monitor live PIDs with 'kvasir session list' or inspect worktree diff: " + hp.InspectDiff
}

func isExpiredClaim(h model.Handoff, nowNs int64) bool {
	return h.LeaseExpiresAtNs != nil && *h.LeaseExpiresAtNs > 0 && nowNs >= *h.LeaseExpiresAtNs
}

func classifyClaimedDiagnostic(h model.Handoff, holder model.FamilyID, rec diagRecord, hp *handoffProgress) *blockerDetail {
	hp.Diagnostic = rec.path
	hp.DiagnosticOutcome = rec.diag.BusOutcome
	if rec.diag.BusOutcome == "post_check_failed" {
		hp.State = stateUnknown
		hp.Reason = fmt.Sprintf("post-turn verification failed after %s (%s) exit; inspect diagnostic %s", holder, h.Kind, rec.path)
		hp.NextAction = fmt.Sprintf("Inspect diagnostic %s and worktree diff (%s) before acting", rec.path, hp.InspectDiff)
		return nil
	}
	hp.State = stateBlocked
	hp.Blocker = "incomplete_turn"
	hp.Reason = fmt.Sprintf("%s (%s) exited (%s) while %s r%d/e%d remains claimed",
		holder, h.Kind, rec.diag.BusOutcome, h.ID, h.Round, h.ClaimEpoch)
	hp.NextAction = fmt.Sprintf("Inspect worktree (%s) and diagnostic %s, then release if stalled: kvasir release --id %s --actor %s --epoch %d",
		hp.InspectDiff, rec.path, h.ID, holder, h.ClaimEpoch)
	return &blockerDetail{
		Kind:       "incomplete_turn",
		Code:       "INCOMPLETE_TURN",
		Family:     holder,
		Role:       string(h.Kind),
		Stm:        h.Stm,
		HandoffID:  h.ID,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Diagnostic: rec.path,
		Summary:    hp.Reason,
		NextAction: hp.NextAction,
	}
}

func markOrphanedClaimSession(h model.Handoff, holder model.FamilyID, entry session.Entry, hp *handoffProgress) *blockerDetail {
	hp.State = stateBlocked
	hp.Blocker = "orphaned_session"
	hp.Reason = fmt.Sprintf("session %s for %s r%d/e%d has no live PID (active_pid=%d, child_pid=%d)",
		entry.LogicalName, h.ID, h.Round, h.ClaimEpoch, entry.ActivePID, entry.ChildPID)
	hp.NextAction = fmt.Sprintf("Clear dead session via 'kvasir session clear --name %s' after inspecting worktree (%s)",
		entry.LogicalName, hp.InspectDiff)
	return &blockerDetail{
		Kind:       "orphaned_session",
		Code:       "SESSION_BUSY",
		Family:     holder,
		Role:       string(h.Kind),
		Stm:        h.Stm,
		HandoffID:  h.ID,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Summary:    hp.Reason,
		NextAction: hp.NextAction,
	}
}

func markExpiredClaim(h model.Handoff, holder model.FamilyID, hp *handoffProgress) *blockerDetail {
	hp.State = stateBlocked
	hp.Blocker = "lease_expired"
	hp.Reason = fmt.Sprintf("claim lease on %s r%d/e%d held by %s expired at %s without a watcher sweep",
		h.ID, h.Round, h.ClaimEpoch, holder, hp.LeaseExpiresAt)
	hp.NextAction = fmt.Sprintf("Inspect worktree (%s) then release via: kvasir release --id %s --actor %s --epoch %d",
		hp.InspectDiff, h.ID, holder, h.ClaimEpoch)
	return &blockerDetail{
		Kind:       "lease_expired",
		Code:       "KV-12",
		Family:     holder,
		Role:       string(h.Kind),
		Stm:        h.Stm,
		HandoffID:  h.ID,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Summary:    hp.Reason,
		NextAction: hp.NextAction,
	}
}

func classifyDeliveredHandoff(env *inspectEnv, stm model.Stimulus, h model.Handoff, hp *handoffProgress) *blockerDetail {
	if activeRev, ok := findActiveReview(h, env.snap.Handoffs); ok {
		return classifyDeliveredWithActiveReview(env, stm.Owner, activeRev, hp)
	}
	hp.ResponsibleFamily = stm.Owner
	hp.ResponsibleRole = string(session.RoleOwner)
	if h.FailedLandBase != nil {
		return markFailedLand(stm, h, hp)
	}
	if markLiveOwnerSession(env.sessions, stm, hp) {
		return nil
	}
	gov := model.GoverningReview(h, env.snap.Handoffs)
	if h.RequiresVerify && gov != nil {
		if b := checkSettledReviewOwnerBlocker(env, stm, h, *gov, hp); b != nil {
			return b
		}
	}
	if b := ownerLaunchBlocker(env, stm, h, gov, hp); b != nil {
		return b
	}
	if b := checkGeneralOwnerDiagBlocker(env, stm, h, gov, hp); b != nil {
		return b
	}
	if len(env.targetHolders) > 0 && model.ReviewGateSatisfied(h, env.snap.Handoffs) {
		return markTargetCheckedOut(env, stm, h, hp)
	}
	hp.State = stateWaiting
	hp.NextAction = deliveredOwnerNextAction(env, stm, h, gov)
	hp.Reason = fmt.Sprintf("delivered and waiting for owner %s to act (%s)", stm.Owner, hp.NextAction)
	return nil
}

func markLiveOwnerSession(sessions []session.Entry, stm model.Stimulus, hp *handoffProgress) bool {
	entry, ok := findOwnerSession(sessions, stm.Owner, stm.ID)
	if !ok || !entryIsLive(entry) {
		return false
	}
	hp.State = stateRunning
	hp.SessionName = entry.LogicalName
	hp.ActivePID = liveOrZero(entry.ActivePID)
	hp.ChildPID = liveOrZero(entry.ChildPID)
	hp.Reason = fmt.Sprintf("owner %s session %s is running on %s", stm.Owner, entry.LogicalName, stm.ID)
	hp.NextAction = "Monitor live owner PIDs with: kvasir session list"
	return true
}

func checkOwnerLauncherBlocker(env *inspectEnv, stm model.Stimulus, h model.Handoff, hp *handoffProgress) *blockerDetail {
	if env.snap.Bus.Mode == model.ModeIncident || env.cfgErr != nil {
		return nil
	}
	lc := env.launchers[stm.Owner]
	if lc.missingBin == "" {
		return nil
	}
	return markMissingLauncher(watch.HandoffTarget("", stm.Owner, h), string(session.RoleOwner), lc, hp)
}

func checkGeneralOwnerDiagBlocker(
	env *inspectEnv,
	stm model.Stimulus,
	h model.Handoff,
	gov *model.Handoff,
	hp *handoffProgress,
) *blockerDetail {
	rec, ok := findLatestCurrentOwnerDiagnostic(env, stm, h)
	if !ok {
		return nil
	}
	b := ownerDiagnosticBlocker(stm, h, rec, deliveredOwnerNextAction(env, stm, h, gov))
	hp.State = stateBlocked
	hp.Blocker = b.Kind
	hp.Diagnostic = rec.path
	hp.DiagnosticOutcome = rec.diag.BusOutcome
	hp.Reason = b.Summary
	hp.NextAction = b.NextAction
	return b
}

func ownerDiagnosticBlocker(stm model.Stimulus, h model.Handoff, rec diagRecord, next string) *blockerDetail {
	subject := string(h.ID)
	if subject == "" {
		subject = "landing " + string(stm.ID)
	}
	b := &blockerDetail{
		Kind:       "owner_wake_failed",
		Code:       "INTERNAL",
		Family:     stm.Owner,
		Role:       string(session.RoleOwner),
		Stm:        stm.ID,
		HandoffID:  h.ID,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Diagnostic: rec.path,
		Summary:    fmt.Sprintf("owner %s wake failed (%s) for %s", stm.Owner, rec.diag.BusOutcome, subject),
		NextAction: next,
	}
	if rec.diag.BusOutcome == "incomplete_owner_decision" {
		b.Kind = "incomplete_owner_decision"
		b.Code = "INCOMPLETE_OWNER_DECISION"
		b.Summary = fmt.Sprintf("owner %s exited without completing the decision for %s", stm.Owner, subject)
	}
	return b
}

func classifyDeliveredWithActiveReview(env *inspectEnv, owner model.FamilyID, activeRev model.Handoff, hp *handoffProgress) *blockerDetail {
	hp.State = stateWaiting
	hp.ResponsibleRole = string(activeRev.Kind)
	switch {
	case activeRev.Status == model.HandoffAsked:
		hp.ResponsibleFamily, hp.ResponsibleRole = owner, string(session.RoleOwner)
	case activeRev.ClaimedBy != nil:
		hp.ResponsibleFamily = *activeRev.ClaimedBy
	case env.cfgErr == nil:
		hp.ResponsibleFamily, _, _ = env.nextFamily(activeRev)
	}
	hp.Reason = fmt.Sprintf("waiting on active %s handoff %s (status=%s, r%d/e%d)",
		activeRev.Kind, activeRev.ID, activeRev.Status, activeRev.Round, activeRev.ClaimEpoch)
	hp.NextAction = fmt.Sprintf("Inspect active %s handoff %s in 'kvasir status'", activeRev.Kind, activeRev.ID)
	return nil
}

func markFailedLand(stm model.Stimulus, h model.Handoff, hp *handoffProgress) *blockerDetail {
	hp.State = stateBlocked
	hp.Blocker = "failed_land"
	hp.Reason = fmt.Sprintf("%s r%d conflicted or failed its checks when merged onto target commit %s", h.ID, h.Round, *h.FailedLandBase)
	if h.Round < h.MaxRounds {
		hp.NextAction = fmt.Sprintf("Publish round %d rework brief if needed and run: kvasir rework --id %s --actor %s",
			h.Round+1, h.ID, stm.Owner)
	} else {
		hp.NextAction = fmt.Sprintf("Max rounds (%d/%d) reached after a failed land; run: kvasir escalate --stm %s --id %s --actor %s",
			h.Round, h.MaxRounds, stm.ID, h.ID, stm.Owner)
	}
	return &blockerDetail{
		Kind:       "failed_land",
		Code:       "KV-19",
		Family:     stm.Owner,
		Role:       string(session.RoleOwner),
		Stm:        stm.ID,
		HandoffID:  h.ID,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Summary:    hp.Reason,
		NextAction: hp.NextAction,
	}
}

func markTargetCheckedOut(env *inspectEnv, stm model.Stimulus, h model.Handoff, hp *handoffProgress) *blockerDetail {
	holder := env.targetHolders[0]
	hp.State = stateBlocked
	hp.Blocker = "target_branch_checked_out"
	hp.Reason = fmt.Sprintf("target branch %s is checked out in worktree %s", env.snap.Bus.TargetBranch, holder)
	hp.NextAction = fmt.Sprintf("Detach target branch %s in %s (git -C %s checkout --detach) then run: kvasir land --stm %s --actor %s",
		env.snap.Bus.TargetBranch, holder, shellQuotePath(holder), stm.ID, stm.Owner)
	return &blockerDetail{
		Kind:       "target_branch_checked_out",
		Code:       "KV-19",
		Family:     stm.Owner,
		Role:       string(session.RoleOwner),
		Stm:        stm.ID,
		HandoffID:  h.ID,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Summary:    hp.Reason,
		NextAction: hp.NextAction,
	}
}

func checkSettledReviewOwnerBlocker(
	env *inspectEnv,
	stm model.Stimulus,
	parent model.Handoff,
	rev model.Handoff,
	hp *handoffProgress,
) *blockerDetail {
	rec, ok := findLatestOwnerReviewDiagnostic(env.diagnostics, stm.Owner, rev)
	if !ok {
		return nil
	}
	hp.Diagnostic = rec.path
	hp.DiagnosticOutcome = rec.diag.BusOutcome
	if rec.diag.BusOutcome == "owner_post_check_failed" {
		hp.State = stateUnknown
		hp.Reason = fmt.Sprintf("owner %s post-turn verification failed for settled %s %s", stm.Owner, rev.Kind, rev.ID)
		hp.NextAction = fmt.Sprintf("Inspect diagnostic %s and resolve %s via owner %s", rec.path, parent.ID, stm.Owner)
		return nil
	}
	if rec.diag.BusOutcome != "incomplete_owner_decision" && rec.diag.BusOutcome != "owner_error" && rec.diag.BusOutcome != "runner_error" {
		return nil
	}
	vLabel := "none"
	if rev.Verdict != nil {
		vLabel = string(*rev.Verdict)
	}
	decText := ""
	if dec, hasDec := env.ctxReader.latestDecision(stm.ID); hasDec {
		decText = dec.Summary
	}
	nextAct := deliveredOwnerNextAction(env, stm, parent, &rev)
	hp.State = stateBlocked
	hp.Blocker = "incomplete_owner_decision"
	hp.Reason = fmt.Sprintf("owner %s exited without completing decision for settled %s %s (r%d/e%d, verdict=%s) on delivered parent %s",
		stm.Owner, rev.Kind, rev.ID, rev.Round, rev.ClaimEpoch, vLabel, parent.ID)
	hp.NextAction = nextAct
	return &blockerDetail{
		Kind:       "incomplete_owner_decision",
		Code:       "INCOMPLETE_OWNER_DECISION",
		Family:     stm.Owner,
		Role:       string(session.RoleOwner),
		Stm:        stm.ID,
		HandoffID:  parent.ID,
		ReviewID:   rev.ID,
		Round:      parent.Round,
		Epoch:      parent.ClaimEpoch,
		Diagnostic: rec.path,
		Decision:   decText,
		Summary:    hp.Reason,
		NextAction: nextAct,
	}
}

func deliveredOwnerNextAction(env *inspectEnv, stm model.Stimulus, parent model.Handoff, gov *model.Handoff) string {
	if !parent.RequiresVerify || model.ReviewGateSatisfied(parent, env.snap.Handoffs) {
		return fmt.Sprintf("Run: kvasir land --stm %s --actor %s", stm.ID, stm.Owner)
	}
	// A review that ran out of attempts still used its place, so it cannot be asked for again.
	if parent.ChildBudget == 2 || (parent.NeedsSecondReview() && gov != nil) {
		which, kind := "", model.KindVerify
		if gov != nil {
			which, kind = "second ", model.KindTiebreak
		}
		return fmt.Sprintf("Publish %s brief and delegate %sreview: kvasir delegate --stm %s --id <%s-id> --dedupe <key> --kind %s --cap %s --parent %s --actor %s",
			kind, which, stm.ID, kind, kind, parent.Capability, parent.ID, stm.Owner)
	}
	if parent.Round >= parent.MaxRounds {
		return fmt.Sprintf("Run: kvasir escalate --stm %s --id %s --actor %s", stm.ID, parent.ID, stm.Owner)
	}
	nextRound := parent.Round + 1
	if env.ctxReader.hasSource(stm.ID) {
		if err := env.ctxReader.checkAssignmentBrief(stm.ID, parent.ID, nextRound, model.KindImplement); err != nil {
			return fmt.Sprintf("Publish round %d brief for %s and run: kvasir rework --id %s --actor %s",
				nextRound, parent.ID, parent.ID, stm.Owner)
		}
	}
	return fmt.Sprintf("Run: kvasir rework --id %s --actor %s", parent.ID, stm.Owner)
}
