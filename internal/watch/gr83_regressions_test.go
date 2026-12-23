package watch_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func rejectedReviewFixture() (*fakeStore, *structuredFake, *fakeClock) {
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

func TestUnfinishedOwnerDecisionNotReplayed(t *testing.T) {
	cases := []struct {
		name    string
		errMsg  string
		wantLog string
		wakes   int
	}{
		{
			// The target can move during a land, or another land can be running. Ask once more.
			name:    "incomplete_owner_decision",
			wakes:   2,
			errMsg:  "exit status 5: error [INCOMPLETE_OWNER_DECISION]: STM-0776 review=H-0002/r1/e2\nFix: Inspect kvasir status, decisions, briefs, and the session diagnostic before acting; do not rely on exit 0 alone.",
			wantLog: "incomplete owner decision",
		},
		{
			name:    "owner_post_check_failed",
			wakes:   1,
			errMsg:  "exit status 1: error [OWNER_POST_CHECK_FAILED]: STM-0776 review=H-0002/r1/e2\nFix: Run kvasir status and inspect the session diagnostic before acting; owner completion could not be verified.",
			wantLog: "owner post-turn verification failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, sf, clk := rejectedReviewFixture()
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
			if len(sf.events) != tc.wakes {
				t.Fatalf("GR-83: want %d wakes for an unchanged key, got %d", tc.wakes, len(sf.events))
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
			if len(sf.events) != tc.wakes+1 {
				t.Fatalf("GR-83: distinct later epoch must wake, got %d wakes", len(sf.events))
			}
		})
	}
}

func TestOrdinaryOwnerFailuresRetryDespiteMarkerText(t *testing.T) {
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
			fs, sf, clk := rejectedReviewFixture()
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

func TestPausePreservesSuppressionAndRetiresObsolete(t *testing.T) {
	errs := []struct {
		name string
		msg  string
	}{
		{"exit_5", "exit status 5: error [INCOMPLETE_OWNER_DECISION]: STM-0776 review=H-0002/r1/e2\nFix: inspect"},
		{"exit_1", "exit status 1: error [OWNER_POST_CHECK_FAILED]: STM-0776 review=H-0002/r1/e2\nFix: inspect"},
	}
	for _, pauseMode := range []string{"drain", "incident"} {
		for _, tc := range errs {
			t.Run(pauseMode+"/"+tc.name, func(t *testing.T) {
				assertPauseCase(t, pauseMode, tc.msg)
			})
		}
	}
}

func mustTickAt(t *testing.T, w *watch.Watcher, clk *fakeClock, sec int64) {
	t.Helper()
	if sec > 0 {
		clk.now.Store(sec * 1e9)
	}
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func assertPauseCase(t *testing.T, pauseMode, errMsg string) {
	t.Helper()
	fs, sf, clk := rejectedReviewFixture()
	var logBuf bytes.Buffer
	w := watch.New(fs, sf, time.Second, watch.WithClock(clk), watch.WithMaxRetries(1), watch.WithLogger(&logBuf))
	advanceToSettledReview(t, w, fs, sf)

	sf.failErr = errors.New(errMsg)
	mustTickAt(t, w, clk, 0)
	// Pause for one tick; dispatch must pause and suppression must survive.
	if pauseMode == "drain" {
		fs.snap.Bus.DrainUntilNs = clk.now.Load() + int64(time.Minute)
	} else {
		fs.snap.Bus.Mode = model.ModeIncident
	}
	mustTickAt(t, w, clk, 110)
	// Resume; unchanged rev: key must remain held (1 total review dispatch).
	fs.snap.Bus.DrainUntilNs = 0
	fs.snap.Bus.Mode = model.ModeCruise
	sf.failErr = nil
	mustTickAt(t, w, clk, 200)
	if len(sf.events) != 1 || sf.events[0].Key != "rev:H-0002:r1:e2" {
		t.Fatalf("GR-83.1: expected single review wake across %s pause, got %+v", pauseMode, sf.events)
	}
	// Obsolete decision retired when parent advances to round 2; new delivered wake then new review wake fire.
	fs.snap.Handoffs[0].Round = 2
	fs.snap.Handoffs[1].ID = "H-0003"
	fs.snap.Handoffs[1].Round = 2
	mustTickAt(t, w, clk, 300)
	mustTickAt(t, w, clk, 310)
	if len(sf.events) != 3 || sf.events[2].Key != "rev:H-0003:r2:e2" {
		t.Fatalf("GR-83.1: expected new round review wake, got %+v", sf.events)
	}
}

func TestPathSubstringsDoNotBypassOwnerHold(t *testing.T) {
	markers := []string{"SESSION_BUSY", "CONTEXT_MISSING"}
	rules := []struct {
		name string
		code int
		rule string
	}{
		{"incomplete_exit_5", bus.ExitConflict, "INCOMPLETE_OWNER_DECISION"},
		{"post_check_exit_1", bus.ExitInternal, "OWNER_POST_CHECK_FAILED"},
	}
	for _, budget := range []int{1, 3} {
		for _, m := range markers {
			for _, r := range rules {
				t.Run(m+"/"+r.name, func(t *testing.T) {
					fs, sf, clk := rejectedReviewFixture()
					var logBuf bytes.Buffer
					w := watch.New(fs, sf, time.Second, watch.WithClock(clk), watch.WithMaxRetries(budget), watch.WithLogger(&logBuf))
					advanceToSettledReview(t, w, fs, sf)
					sf.failErr = errors.New("exit status " + string(rune('0'+r.code)) + ": error [" + r.rule + "]: /tmp/" + m + "/diag.json\nFix: inspect")
					for _, s := range []int64{100, 120, 200, 400} {
						clk.now.Store(s * 1e9)
						if err := w.TickOnce(t.Context()); err != nil {
							t.Fatal(err)
						}
					}
					launches := 1
					if budget > 1 && r.code == bus.ExitConflict {
						launches = 2
					}
					if len(sf.events) != launches {
						t.Fatalf("GR-83.2: budget=%d marker=%s expected %d launches, got %d log=%s", budget, m, launches, len(sf.events), logBuf.String())
					}
					if strings.Contains(logBuf.String(), "deferred (") {
						t.Fatalf("GR-83.2: must not misclassify as deferral: %s", logBuf.String())
					}
				})
			}
		}
	}
}

func TestExecNotifierJSONEnvelopeParsing(t *testing.T) {
	cases := []struct {
		name       string
		script     string
		maxRetries int
		wantWakes  int
	}{
		{
			name:       "valid_json_exit_5_holds",
			script:     `printf '{"status":"error","error":{"code":"INCOMPLETE_OWNER_DECISION","message":"unfinished","fix":"inspect","transient":false}}\n'; exit 5`,
			maxRetries: 3, wantWakes: 2,
		},
		{
			name:       "valid_json_exit_1_holds",
			script:     `printf '{"status":"error","error":{"code":"OWNER_POST_CHECK_FAILED","message":"io err","fix":"inspect","transient":false}}\n'; exit 1`,
			maxRetries: 3, wantWakes: 1,
		},
		{
			name:       "json_with_extra_field_retries",
			script:     `printf '{"status":"error","error":{"code":"INCOMPLETE_OWNER_DECISION","message":"x","fix":"y","transient":false},"extra":1}\n'; exit 5`,
			maxRetries: 2, wantWakes: 2,
		},
		{
			name:       "json_wrong_exit_code_retries",
			script:     `printf '{"status":"error","error":{"code":"INCOMPLETE_OWNER_DECISION","message":"x","fix":"y","transient":false}}\n'; exit 1`,
			maxRetries: 2, wantWakes: 2,
		},
		{
			name:       "malformed_json_retries",
			script:     `printf '{"status":"error",broken\n'; exit 5`,
			maxRetries: 2, wantWakes: 2,
		},
		{
			name:       "bare_exit_5_retries",
			script:     `printf 'raw secret stdout token=abc\n'; exit 5`,
			maxRetries: 2, wantWakes: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, _, _ := rejectedReviewFixture()
			var logBuf bytes.Buffer
			runJSONExecCase(t, fs, tc.script, tc.maxRetries, tc.wantWakes, &logBuf)
		})
	}
}

type countingExecNotifier struct {
	inner  watch.ExecNotifier
	review int
}

func (c *countingExecNotifier) Wake(ctx context.Context, f model.FamilyID, cmd []string, reason string) error {
	return c.inner.Wake(ctx, f, cmd, reason)
}

func (c *countingExecNotifier) Notify(ctx context.Context, cmd []string, reason string) error {
	return c.inner.Notify(ctx, cmd, reason)
}

func (c *countingExecNotifier) WakeEvent(ctx context.Context, ev watch.WakeEvent, cmd []string) error {
	if ev.Type == watch.WakeReviewSettled {
		c.review++
	}
	return c.inner.WakeEvent(ctx, ev, cmd)
}

func (c *countingExecNotifier) NotifyAlert(ctx context.Context, ev watch.WakeEvent, cmd []string) error {
	return c.inner.NotifyAlert(ctx, ev, cmd)
}

func runJSONExecCase(t *testing.T, fs *fakeStore, script string, maxRetries, wantWakes int, logBuf *bytes.Buffer) {
	t.Helper()
	clk := &fakeClock{}
	clk.now.Store(100 * 1e9)
	fs.cfg.Families["gemini"] = model.FamilyConfig{MaxWIP: 1, WakeCmd: []string{"/bin/sh", "-c", script}}
	cn := &countingExecNotifier{}
	w := watch.New(fs, cn, time.Second, watch.WithClock(clk), watch.WithMaxRetries(maxRetries), watch.WithLogger(logBuf))
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	fs.snap.Handoffs[1].Status = model.HandoffSettled
	for _, s := range []int64{100, 120, 200, 400} {
		clk.now.Store(s * 1e9)
		if err := w.TickOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if cn.review != wantWakes {
		t.Fatalf("GR-83.3: want %d review wakes, got %d log=%s", wantWakes, cn.review, logBuf.String())
	}
	if strings.Contains(logBuf.String(), "raw secret stdout") {
		t.Fatalf("GR-83.3: raw stdout leaked into watcher log: %s", logBuf.String())
	}
}
