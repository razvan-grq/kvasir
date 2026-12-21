package main

import (
	"cmp"
	"fmt"
	"strings"
	"time"
)

func formatStatusHuman(view statusView) string {
	p := view.Progress
	var b strings.Builder
	b.Grow(512)
	fmt.Fprintf(&b, "bus: mode=%s seq=%d target=%s state=%s stimuli=%d handoffs=%d",
		view.Bus.Mode, view.Bus.Seq, view.Bus.TargetBranch, p.State, len(view.Stimuli), len(view.Handoffs))
	if p.TargetCommit != "" {
		fmt.Fprintf(&b, "\ntarget_head: %s (%s)", p.TargetCommit, p.TargetBranch)
	}
	fmt.Fprintf(&b, "\nstate: %s — %s", p.State, p.Summary)
	writeLastActionLine(&b, p.LastAction)
	writeBlockersSection(&b, p.Blockers)
	writeStimuliSection(&b, p.Stimuli, p.Handoffs)
	for _, branch := range view.RetainedWorktrees {
		fmt.Fprintf(&b, "\nRetained worktree %s. Inspect local files before running kvasir prune.", branch)
	}
	return b.String()
}

func writeLastActionLine(b *strings.Builder, act *confirmedAction) {
	if act == nil {
		b.WriteString("\nlast_action: none (seq=0)")
		return
	}
	fmt.Fprintf(b, "\nlast_action: seq=%d verb=%s actor=%s", act.Seq, act.Verb, act.Actor)
	if act.Stm != "" {
		fmt.Fprintf(b, " stm=%s", act.Stm)
	}
	if act.HandoffID != "" {
		fmt.Fprintf(b, " handoff=%s kind=%s round=%d epoch=%d", act.HandoffID, act.Kind, act.Round, act.Epoch)
	}
	if act.FromStatus != "" || act.ToStatus != "" {
		fmt.Fprintf(b, " transition=%s->%s", cmp.Or(act.FromStatus, "none"), cmp.Or(act.ToStatus, "none"))
	}
	if act.Verdict != "" {
		fmt.Fprintf(b, " verdict=%s", act.Verdict)
	}
}

func writeBlockersSection(b *strings.Builder, blockers []blockerDetail) {
	if len(blockers) == 0 {
		return
	}
	fmt.Fprintf(b, "\nblockers: %d", len(blockers))
	for i := range blockers {
		bl := &blockers[i]
		fmt.Fprintf(b, "\n  [BLOCKED:%s] code=%s family=%s role=%s", bl.Kind, bl.Code, bl.Family, bl.Role)
		if bl.Stm != "" {
			fmt.Fprintf(b, " stm=%s", bl.Stm)
		}
		if bl.HandoffID != "" {
			fmt.Fprintf(b, " handoff=%s", bl.HandoffID)
		}
		if bl.ReviewID != "" {
			fmt.Fprintf(b, " review=%s", bl.ReviewID)
		}
		if bl.Round > 0 || bl.Epoch > 0 {
			fmt.Fprintf(b, " round=%d epoch=%d", bl.Round, bl.Epoch)
		}
		fmt.Fprintf(b, ": %s", bl.Summary)
		if bl.Diagnostic != "" {
			fmt.Fprintf(b, "\n    diagnostic: %s", bl.Diagnostic)
		}
		if bl.Decision != "" {
			fmt.Fprintf(b, "\n    decision: %s", bl.Decision)
		}
		fmt.Fprintf(b, "\n    safe_next: %s", bl.NextAction)
	}
}

func writeStimuliSection(b *strings.Builder, stimuli []stimulusProgress, handoffs []handoffProgress) {
	for i := range stimuli {
		sp := &stimuli[i]
		fmt.Fprintf(b, "\nstimulus %s status=%s state=%s owner=%s", sp.ID, sp.Status, sp.State, sp.Owner)
		if sp.LandingBranch != "" {
			fmt.Fprintf(b, "\n  landed: branch=%s commit=%s", sp.LandingBranch, cmp.Or(sp.LandingCommit, "unknown"))
		} else if sp.IntegrationBranch != "" {
			fmt.Fprintf(b, "\n  integration: branch=%s tested_commit=%s", sp.IntegrationBranch, sp.TestedCommit)
		}
		if sp.LastDecision != "" {
			fmt.Fprintf(b, "\n  last_decision: %s", sp.LastDecision)
		}
		if sp.InspectDiff != "" {
			fmt.Fprintf(b, "\n  diff: %s", sp.InspectDiff)
		}
		for j := range handoffs {
			if handoffs[j].Stm == sp.ID {
				writeHandoffLines(b, &handoffs[j])
			}
		}
	}
}

func writeHandoffLines(b *strings.Builder, hp *handoffProgress) {
	fmt.Fprintf(b, "\n  handoff %s kind=%s status=%s state=%s round=%d/%d epoch=%d",
		hp.ID, hp.Kind, hp.Status, hp.State, hp.Round, hp.MaxRounds, hp.Epoch)
	if hp.ParentID != "" {
		fmt.Fprintf(b, " parent=%s", hp.ParentID)
	}
	if hp.Holder != "" {
		fmt.Fprintf(b, " holder=%s", hp.Holder)
	}
	if hp.ResponsibleFamily != "" {
		fmt.Fprintf(b, " responsible=%s(%s)", hp.ResponsibleFamily, hp.ResponsibleRole)
	}
	writeHandoffEvidenceLines(b, hp)
}

func writeHandoffEvidenceLines(b *strings.Builder, hp *handoffProgress) {
	if hp.DeliveredCommit != "" {
		fmt.Fprintf(b, "\n    delivered_commit: %s (report=%v)", hp.DeliveredCommit, hp.ReportPublished)
	}
	writeHandoffReviewLine(b, hp)
	writeHandoffLocationLines(b, hp)
}

func writeHandoffReviewLine(b *strings.Builder, hp *handoffProgress) {
	if hp.Verdict == "" && !hp.RequiresVerify {
		return
	}
	v := cmp.Or(hp.Verdict, "awaiting_review")
	fmt.Fprintf(b, "\n    review: verdict=%s gate_satisfied=%v", v, hp.ReviewGateSatisfied)
	if hp.ReviewHandoffID != "" {
		fmt.Fprintf(b, " review_id=%s", hp.ReviewHandoffID)
	}
	if len(hp.FindingIDs) > 0 {
		fmt.Fprintf(b, " findings=[%s]", strings.Join(hp.FindingIDs, ","))
	}
}

func writeHandoffLocationLines(b *strings.Builder, hp *handoffProgress) {
	if hp.Worktree != "" {
		fmt.Fprintf(b, "\n    worktree: %s (present=%v)", hp.Worktree, hp.WorktreeExists)
	}
	if hp.InspectDiff != "" {
		fmt.Fprintf(b, "\n    diff: %s", hp.InspectDiff)
	}
	if hp.ActivePID > 0 || hp.ChildPID > 0 {
		fmt.Fprintf(b, "\n    session: %s active_pid=%d child_pid=%d", hp.SessionName, hp.ActivePID, hp.ChildPID)
		return
	}
	if hp.Reason != "" && (hp.State == stateUnknown || hp.State == stateWaiting) {
		fmt.Fprintf(b, "\n    detail: %s", hp.Reason)
	}
}

func shellQuotePath(p string) string {
	if strings.Trim(p, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./") == "" {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", "'\\''") + "'"
}

func formatOptionalNs(p *int64) string {
	if p == nil || *p <= 0 {
		return ""
	}
	return time.Unix(0, *p).UTC().Format(time.RFC3339)
}
