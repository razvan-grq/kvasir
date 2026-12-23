package main

import (
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestCompareJoinsVerdictsTimeAndCost(t *testing.T) {
	const minute = int64(60e9)
	attempt := func(role, modelName, id string, round int, start int64, u *execution.Usage) execution.Attempt {
		return execution.Attempt{
			Start:   execution.Start{Family: "claude", Role: role, Stm: "STM-1", HandoffID: id, Round: round, StartedAtNS: start * minute, RequestedModel: modelName, Effort: "high"},
			Outcome: &execution.Outcome{Started: true, FinishedAtNS: (start + 2) * minute},
			Usage:   u,
		}
	}
	cost := func(scope execution.UsageAttribution, usd float64) *execution.Usage {
		return &execution.Usage{Attribution: scope, ReportedCostUSD: &usd}
	}
	crashed := attempt("implement", "small", "H-1", 1, 0, nil)
	crashed.Outcome = nil
	attempts := []execution.Attempt{
		// Round 2 resumes the session of round 1, so its total includes round 1.
		attempt("implement", "small", "H-1", 2, 20, cost(execution.AttributionCumulative, 5)),
		attempt("implement", "small", "H-1", 1, 5, cost(execution.AttributionTurn, 3)),
		crashed,
		attempt("implement", "big", "H-2", 1, 5, cost(execution.AttributionAmbiguous, 9)),
		attempt("verify", "judge", "V-1", 1, 10, nil),
		attempt("verify", "judge", "V-2", 2, 30, nil),
		attempt("owner", "big", "", 0, 40, cost(execution.AttributionTurn, 99)),
	}
	h1, approve, reject := model.HandoffID("H-1"), model.VerdictApprove, model.VerdictReject
	handoffs := []model.Handoff{
		{ID: "H-1", Kind: model.KindImplement, Round: 2},
		{ID: "V-2", Kind: model.KindVerify, ParentID: &h1, Round: 2, Verdict: &approve},
		{ID: "V-1", Kind: model.KindVerify, ParentID: &h1, Round: 1, Verdict: &reject},
		{ID: "H-2", Kind: model.KindImplement, Round: 1},
		{ID: "H-3", Kind: model.KindImplement, Round: 1}, // done by hand, without an attempt
	}
	view := buildCompareView(attempts, handoffs, "")
	want := []compareRow{
		{compareKey: compareKey{"implement", "claude", "big", "high"}, Handoffs: 1, Attempts: 1, Minutes: 2},
		{compareKey: compareKey{"implement", "claude", "small", "high"}, Handoffs: 1, Rejected: 1, ReworkRounds: 1, Attempts: 3, Unfinished: 1, Minutes: 4, CostReports: 2, CostUSD: 5},
		{compareKey: compareKey{"verify", "claude", "judge", "high"}, Handoffs: 2, Approved: 1, Rejected: 1, Attempts: 2, Minutes: 4},
	}
	if len(view.Rows) != len(want) {
		t.Fatalf("got %d rows, want %d:\n%s", len(view.Rows), len(want), formatCompare(view))
	}
	for i := range want {
		if *view.Rows[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, *view.Rows[i], want[i])
		}
	}
	text := formatCompare(view)
	for _, line := range []string{"cost_usd=unknown (reported by 0 of 1 attempts)", "cost_usd=5.00 (reported by 2 of 3 attempts)", "approved=0 rejected=0 none=1"} {
		if !strings.Contains(text, line) {
			t.Errorf("missing %q:\n%s", line, text)
		}
	}
	if rows := buildCompareView(attempts, handoffs, "STM-2").Rows; len(rows) != 0 {
		t.Errorf("--stm did not filter: %d rows", len(rows))
	}
}

func TestUsageCompareReadsAFreshRepository(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	mustRunOK(t, []string{"--repo", repo}, "init")
	if out := mustRunOK(t, []string{"--repo", repo}, "usage", "--compare"); !strings.Contains(out, "0 settings") {
		t.Errorf("unexpected output: %s", out)
	}
}
