package main

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
)

type compareView struct {
	FilterStm   string        `json:"filter_stm,omitzero"`
	Rows        []*compareRow `json:"rows"`
	Limitations []string      `json:"limitations"`
}

// compareKey is one launch setting. Model and effort are what was requested.
type compareKey struct {
	Role   string `json:"role"`
	Family string `json:"family"`
	Model  string `json:"requested_model"`
	Effort string `json:"requested_effort"`
}

// compareRow counts first reviews on an implement row, for the handoffs whose first
// round it delivered, and the verdicts it gave on a review row.
type compareRow struct {
	compareKey
	Handoffs     int     `json:"handoffs"`
	Approved     int     `json:"approved"`
	Rejected     int     `json:"rejected"`
	ReworkRounds int     `json:"rework_rounds"`
	Attempts     int     `json:"attempts"`
	Unfinished   int     `json:"unfinished"`
	Minutes      float64 `json:"minutes"`
	CostReports  int     `json:"cost_reports"`
	CostUSD      float64 `json:"reported_cost_usd"`
}

func compareUsage(ctx context.Context, opts globalOpts, attempts []execution.Attempt, stm string) int {
	p := newPrinter(opts)
	snap, _, err := bus.Inspect(ctx, filepath.Join(opts.repo, ".kvasir"))
	if err != nil {
		return p.fail(err, "")
	}
	view := buildCompareView(attempts, snap.Handoffs, stm)
	return p.ok(view, formatCompare(view), "Inspect single attempts with: kvasir usage --identity")
}

// buildCompareView joins the attempts with the verdicts on the bus.
func buildCompareView(attempts []execution.Attempt, handoffs []model.Handoff, stm string) compareView {
	work := slices.DeleteFunc(slices.Clone(attempts), func(a execution.Attempt) bool {
		return a.Start.HandoffID == "" || a.Start.Role == "owner" || (stm != "" && a.Start.Stm != stm)
	})
	slices.SortStableFunc(work, func(a, b execution.Attempt) int { return cmp.Compare(a.Start.StartedAtNS, b.Start.StartedAtNS) })

	rows := map[compareKey]*compareRow{}
	deliverers := map[string]*compareRow{} // the last attempt of a round is the one that delivered it
	sessionCost := map[string]float64{}
	for _, a := range work {
		s := a.Start
		key := compareKey{s.Role, s.Family, identityText(displayLaunchValue(s.RequestedModel)), identityText(displayLaunchValue(s.Effort))}
		if rows[key] == nil {
			rows[key] = &compareRow{compareKey: key}
		}
		rows[key].addAttempt(a, sessionCost)
		deliverers[roundKey(s.HandoffID, s.Round)] = rows[key]
	}
	for _, h := range handoffs {
		if h.Kind == model.KindImplement {
			deliverers[roundKey(string(h.ID), 1)].addHandoff(h.Round-1, firstVerdict(h, handoffs))
		} else {
			deliverers[roundKey(string(h.ID), h.Round)].addHandoff(0, h.Verdict)
		}
	}
	view := compareView{FilterStm: stm, Rows: []*compareRow{}, Limitations: []string{
		"counts are small and tasks differ, so read a gap as a question and not as a ranking",
		"rework rounds count for the setting that delivered round 1, minutes and cost for the setting that ran",
		"minutes are wall time of finished attempts, and cost covers only attempts whose provider reported it",
		"owner turns and work done outside kvasir wake-worker are not included",
	}}
	for _, r := range rows {
		view.Rows = append(view.Rows, r)
	}
	slices.SortFunc(view.Rows, func(a, b *compareRow) int {
		return cmp.Or(cmp.Compare(a.Role, b.Role), cmp.Compare(a.Family, b.Family), cmp.Compare(a.Model, b.Model), cmp.Compare(a.Effort, b.Effort))
	})
	return view
}

func roundKey(handoffID string, round int) string { return fmt.Sprintf("%s/r%d", handoffID, round) }

func firstVerdict(impl model.Handoff, handoffs []model.Handoff) *model.Verdict {
	for _, h := range handoffs {
		if h.Kind == model.KindVerify && h.ParentID != nil && *h.ParentID == impl.ID && h.Round == 1 && h.Verdict != nil {
			return h.Verdict
		}
	}
	return nil
}

// addAttempt adds time and cost. sessionCost holds the last total per worker session,
// because a resumed session reports its cost since the start.
func (r *compareRow) addAttempt(a execution.Attempt, sessionCost map[string]float64) {
	r.Attempts++
	if a.Outcome == nil {
		r.Unfinished++
		return
	}
	r.Minutes += time.Duration(a.Outcome.FinishedAtNS - a.Start.StartedAtNS).Minutes()
	if a.Usage == nil || a.Usage.ReportedCostUSD == nil {
		return
	}
	session := a.Start.Family + "/" + a.Start.HandoffID
	cost := *a.Usage.ReportedCostUSD
	switch a.Usage.Attribution {
	case execution.AttributionTurn:
		r.CostUSD += cost
	case execution.AttributionCumulative:
		r.CostUSD += max(cost-sessionCost[session], 0)
	case execution.AttributionAmbiguous, execution.AttributionUnknown:
		return
	}
	sessionCost[session] = cost
	r.CostReports++
}

// addHandoff ignores a nil row: that round was not run by kvasir wake-worker.
func (r *compareRow) addHandoff(rework int, verdict *model.Verdict) {
	if r == nil {
		return
	}
	r.Handoffs++
	r.ReworkRounds += rework
	if verdict == nil {
		return
	}
	if *verdict == model.VerdictApprove {
		r.Approved++
	} else {
		r.Rejected++
	}
}

func formatCompare(view compareView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "usage by launch setting: %d %s", len(view.Rows), pluralWord(len(view.Rows), "setting", "settings"))
	for _, r := range view.Rows {
		fmt.Fprintf(&b, "\n\n%s family=%s requested_model=%s requested_effort=%s", r.Role, r.Family, r.Model, r.Effort)
		label := "verdicts given"
		if r.Role == string(model.KindImplement) {
			label = "first reviews"
		}
		fmt.Fprintf(&b, "\n  handoffs=%d %s: approved=%d rejected=%d none=%d", r.Handoffs, label, r.Approved, r.Rejected, r.Handoffs-r.Approved-r.Rejected)
		if r.Role == string(model.KindImplement) {
			fmt.Fprintf(&b, " rework_rounds=%d", r.ReworkRounds)
		}
		fmt.Fprintf(&b, "\n  attempts=%d unfinished=%d minutes=%.1f", r.Attempts, r.Unfinished, r.Minutes)
		cost := "unknown"
		if r.CostReports > 0 {
			cost = fmt.Sprintf("%.2f", r.CostUSD)
		}
		fmt.Fprintf(&b, " cost_usd=%s (reported by %d of %d attempts)", cost, r.CostReports, r.Attempts)
	}
	b.WriteString("\n\nlimitations:")
	for _, note := range view.Limitations {
		fmt.Fprintf(&b, "\n  - %s", note)
	}
	return b.String()
}
