package watch_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func gr83ReviewFixture() (*fakeStore, *structuredFake, *fakeClock) {
	clk := &fakeClock{}
	clk.now.Store(100 * 1e9)
	fix := model.CommitHash("7fb5ef58b67293b91e960be8065ed745bc984f7c")
	rev := model.CommitHash("9081da6f999a5e9629def25b197384065444d6a4")
	parentID := model.HandoffID("H-0001")
	rej := model.VerdictReject
	fs := &fakeStore{
		cfg: model.Config{
			Families: map[model.FamilyID]model.FamilyConfig{
				"gemini": {MaxWIP: 1, WakeCmd: []string{"wake-gemini"}},
			},
		},
		snap: bus.Snapshot{
			Bus:     model.Bus{Seq: 14, Mode: model.ModeCruise},
			Stimuli: []model.Stimulus{{ID: "STM-0776", Owner: "gemini", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{
				{ID: "H-0001", Stm: "STM-0776", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffDelivered, RequiresVerify: true, DeliveredCommit: &fix},
				{ID: "H-0002", Stm: "STM-0776", ParentID: &parentID, Kind: model.KindVerify, Round: 1, ClaimEpoch: 2, Status: model.HandoffClaimed, BaseCommit: fix, DeliveredCommit: &rev, Verdict: &rej},
			},
		},
	}
	return fs, &structuredFake{}, clk
}

func advanceToSettledReview(t *testing.T, w *watch.Watcher, fs *fakeStore, sf *structuredFake) {
	t.Helper()
	// Tick 1 consumes deliv:H-0001:r1:e1 while H-0002 is claimed (exact R1 sequence).
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	fs.snap.Handoffs[1].Status = model.HandoffSettled
	sf.events = nil
}

func TestGR83WatcherStopsReplayWithoutFalseSuccess(t *testing.T) {
	cases := []struct {
		name    string
		errMsg  string
		wantLog string
	}{
		{
			name:    "incomplete_owner_decision",
			errMsg:  "exit status 5: error [INCOMPLETE_OWNER_DECISION]: STM-0776 review=H-0002/r1/e2\nFix: Inspect kvasir status, decisions, briefs, and the session diagnostic before acting; do not rely on exit 0 alone.",
			wantLog: "incomplete owner decision",
		},
		{
			name:    "owner_post_check_failed",
			errMsg:  "exit status 1: error [OWNER_POST_CHECK_FAILED]: STM-0776 review=H-0002/r1/e2\nFix: Run kvasir status and inspect the session diagnostic before acting; owner completion could not be verified.",
			wantLog: "owner post-turn verification failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, sf, clk := gr83ReviewFixture()
			var logBuf bytes.Buffer
			w := watch.New(fs, sf, time.Second, watch.WithClock(clk), watch.WithMaxRetries(3), watch.WithLogger(&logBuf))
			advanceToSettledReview(t, w, fs, sf)
			sf.failErr = errors.New(tc.errMsg)

			if err := w.TickOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, s := range []int64{120, 240, 600} {
				clk.now.Store(s * 1e9)
				if err := w.TickOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if len(sf.events) != 1 {
				t.Fatalf("GR-83: unchanged key must not replay, got %d wakes", len(sf.events))
			}
			if !strings.Contains(logBuf.String(), tc.wantLog) || strings.Contains(logBuf.String(), "handled wake") {
				t.Fatalf("GR-83: bad log output %q", logBuf.String())
			}
			// A distinct later epoch must still dispatch normally.
			fs.snap.Handoffs[1].ClaimEpoch = 3
			clk.now.Store(900 * 1e9)
			if err := w.TickOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(sf.events) != 2 {
				t.Fatalf("GR-83: distinct later epoch must wake, got %d wakes", len(sf.events))
			}
		})
	}
}

func TestGR83WatcherOrdinaryOwnerFailuresAndMarkerTextRetry(t *testing.T) {
	cases := []struct {
		name string
		err  string
	}{
		{"plain_transient", "exit status 1: temporary failure"},
		{"marker_in_message", "exit status 1: reading prior INCOMPLETE_OWNER_DECISION notice failed"},
		{"wrong_exit_code_for_incomplete", "exit status 1: error [INCOMPLETE_OWNER_DECISION]: spoofed"},
		{"wrong_exit_code_for_post_check", "exit status 5: error [OWNER_POST_CHECK_FAILED]: spoofed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, sf, clk := gr83ReviewFixture()
			w := watch.New(fs, sf, time.Second, watch.WithClock(clk), watch.WithMaxRetries(2))
			advanceToSettledReview(t, w, fs, sf)
			sf.failErr = errors.New(tc.err)
			if err := w.TickOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			clk.now.Store(200 * 1e9)
			if err := w.TickOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(sf.events) != 2 {
				t.Fatalf("%s: expected normal retry (2 attempts), got %d", tc.name, len(sf.events))
			}
		})
	}
}
