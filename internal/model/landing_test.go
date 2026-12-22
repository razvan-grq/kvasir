package model_test

import (
	"errors"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func TestLandStateFollowsIntegrationHead(t *testing.T) {
	t.Parallel()
	failed := model.CommitHash("red-merge")
	same := model.CommitHash("green")
	for _, tc := range []struct {
		name   string
		failed *model.CommitHash
		head   model.IntegrationHead
		want   model.LandState
	}{
		{"never_failed", nil, model.IntegrationHead{Commit: "green"}, model.LandEligible},
		{"red_merge_is_head", &failed, model.IntegrationHead{Commit: failed}, model.LandFailed},
		{"failed_at_tested_head", &same, model.IntegrationHead{Commit: same}, model.LandFailed},
		{"historical_failure", &failed, model.IntegrationHead{Commit: "green"}, model.LandEligible},
		{"unrecorded_head", &failed, model.IntegrationHead{Commit: "other"}, model.LandHeadUnverified},
		{"missing_head", nil, model.IntegrationHead{}, model.LandHeadUnverified},
		{"unreadable_head", &failed, model.IntegrationHead{Commit: failed, Err: errors.New("no ref")}, model.LandHeadUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stm := model.Stimulus{ID: "S", TestedCommit: "green", FailedLandCommit: tc.failed}
			if got := stm.LandState(tc.head); got != tc.want {
				t.Fatalf("LandState(%+v)=%v, want %v", tc.head, got, tc.want)
			}
		})
	}
}

func TestReadyToLandNeedsSettledWorkAndNoActiveHandoff(t *testing.T) {
	t.Parallel()
	settled := model.Handoff{Stm: "S", Kind: model.KindImplement, Status: model.HandoffSettled}
	for _, tc := range []struct {
		name  string
		extra model.Handoff
		want  bool
	}{
		{"active_correction", model.Handoff{Stm: "S", Kind: model.KindImplement, Status: model.HandoffReady}, false},
		{"other_stimulus", model.Handoff{Stm: "T", Kind: model.KindImplement, Status: model.HandoffReady}, true},
		{"dlq_correction", model.Handoff{Stm: "S", Kind: model.KindImplement, Status: model.HandoffDLQ}, true},
	} {
		if got := model.ReadyToLand("S", []model.Handoff{settled, tc.extra}); got != tc.want {
			t.Errorf("%s: ReadyToLand=%v, want %v", tc.name, got, tc.want)
		}
	}
	review := model.Handoff{Stm: "S", Kind: model.KindVerify, Status: model.HandoffSettled}
	if model.ReadyToLand("S", []model.Handoff{review}) {
		t.Error("a settled review alone must not be ready to land")
	}
}
