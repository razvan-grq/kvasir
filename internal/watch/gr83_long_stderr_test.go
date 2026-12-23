package watch

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestStderrRuleTrackerFindsOnlyTrailingRule(t *testing.T) {
	longPad := strings.Repeat("a/b/", 800) // 3200 bytes > 1024-byte tail limit
	cases := []struct {
		name      string
		input     string
		chunkSize int
		wantRule  string
		wantOK    bool
	}{
		{"short_with_fix", "error [INCOMPLETE_OWNER_DECISION]: msg\nFix: inspect\n", 1024, "INCOMPLETE_OWNER_DECISION", true},
		{"long_split_1byte_with_fix", "error [INCOMPLETE_OWNER_DECISION]: " + longPad + "SESSION_BUSY/diag.json\nFix: inspect " + longPad + "\n", 1, "INCOMPLETE_OWNER_DECISION", true},
		{"long_split_7byte_eof_no_newline", "error [OWNER_POST_CHECK_FAILED]: " + longPad + "CONTEXT_MISSING/diag.json", 7, "OWNER_POST_CHECK_FAILED", true},
		{"blank_lines_after_fix", "error [INCOMPLETE_OWNER_DECISION]: " + longPad + "\nFix: inspect\n\n  \t\r\n", 13, "INCOMPLETE_OWNER_DECISION", true},
		{"prior_rule_then_unrelated", "error [INCOMPLETE_OWNER_DECISION]: msg\nFix: inspect\ntrailing noise\n", 5, "", false},
		{"two_trailing_fix_lines", "error [INCOMPLETE_OWNER_DECISION]: msg\nFix: one\nFix: two\n", 9, "", false},
		{"quoted_marker_only", "note: error [INCOMPLETE_OWNER_DECISION]: quoted\nFix: inspect\n", 11, "", false},
		{"fix_only_spaces_after_colon", "error [INCOMPLETE_OWNER_DECISION]: msg\nFix: " + strings.Repeat(" ", 300) + "\n", 17, "", false},
		{"blank_stderr", "  \n\t\r\n", 2, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var tr stderrRuleTracker
			for i := 0; i < len(tc.input); i += tc.chunkSize {
				end := min(i+tc.chunkSize, len(tc.input))
				if _, err := tr.Write([]byte(tc.input[i:end])); err != nil {
					t.Fatal(err)
				}
			}
			gotRule, gotOK := tr.result()
			if gotRule != tc.wantRule || gotOK != tc.wantOK {
				t.Fatalf("got (%q, %v), want (%q, %v)", gotRule, gotOK, tc.wantRule, tc.wantOK)
			}
		})
	}
}

func TestExecNotifierLongStderrHoldsOwnerWake(t *testing.T) {
	rules := []struct {
		name    string
		rule    string
		code    int
		wantLog string
	}{
		{"incomplete_exit_5", "INCOMPLETE_OWNER_DECISION", bus.ExitConflict, "incomplete owner decision"},
		{"post_check_exit_1", "OWNER_POST_CHECK_FAILED", bus.ExitInternal, "owner post-turn verification failed"},
	}
	markers := []string{"unmarked", "SESSION_BUSY", "CONTEXT_MISSING"}
	for _, budget := range []int{1, 3} {
		for _, r := range rules {
			for _, m := range markers {
				name := fmt.Sprintf("b%d/%s/%s", budget, r.name, m)
				t.Run(name, func(t *testing.T) {
					assertLongStderrHold(t, budget, r.rule, r.code, m, r.wantLog)
				})
			}
		}
	}
}

func assertLongStderrHold(t *testing.T, budget int, rule string, code int, marker, wantLog string) {
	t.Helper()
	pad := strings.Repeat("x", 1500)
	script := fmt.Sprintf(`[ "$KVASIR_WAKE_TYPE" = delivered ] && exit 0; printf 'error [%s]: %s/%s/diag.json\nFix: inspect %s\n' >&2; exit %d`, rule, pad, marker, pad, code)
	fs, cn, w, logBuf, clk := newInternalWatchFixture(t, script, budget)
	advanceInternalToReview(t, w, fs)
	logBuf.Reset()
	for _, s := range []int64{100, 120, 200} {
		clk.now = s * 1e9
		if err := w.TickOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	want := 1
	if budget > 1 && code == bus.ExitConflict {
		want = 2 // A land may have been refused, so the owner is asked once more.
	}
	if cn.review != want {
		t.Fatalf("GR-83.2: want %d review wakes, got %d log=%s", want, cn.review, logBuf.String())
	}
	out := logBuf.String()
	if !strings.Contains(out, wantLog) || strings.Contains(out, "deferred (") || strings.Contains(out, "exhausted ") || strings.Contains(out, "handled wake") {
		t.Fatalf("GR-83.2: unexpected log %q", out)
	}
	assertLongStderrError(t, cn.lastErr, rule)
}

func assertLongStderrError(t *testing.T, err error, rule string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "error ["+rule+"]: ") {
		t.Fatalf("GR-83.2: error must preserve rule %s when stderr truncated, got %v", rule, err)
	}
	if len(err.Error()) > maxCapturedStderr+128 {
		t.Fatalf("GR-83.2: error string exceeded bound: %d bytes", len(err.Error()))
	}
}

func TestExecNotifierUnconfirmedOwnerRuleRetries(t *testing.T) {
	pad := strings.Repeat("z", 1500)
	cases := []struct {
		name   string
		script string
	}{
		{"wrong_exit_for_incomplete", fmt.Sprintf("printf 'error [INCOMPLETE_OWNER_DECISION]: %s\\nFix: x\\n' >&2; exit 1", pad)},
		{"wrong_exit_for_post_check", fmt.Sprintf("printf 'error [OWNER_POST_CHECK_FAILED]: %s\\nFix: x\\n' >&2; exit 5", pad)},
		{"trailing_unrelated_line", fmt.Sprintf("printf 'error [INCOMPLETE_OWNER_DECISION]: %s\\nFix: x\\nnoise\\n' >&2; exit 5", pad)},
		{"bare_exit_5", "printf 'raw secret stdout\\n'; exit 5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, cn, w, logBuf, clk := newInternalWatchFixture(t, tc.script, 2)
			advanceInternalToReview(t, w, fs)
			logBuf.Reset()
			for _, s := range []int64{100, 120, 200} {
				clk.now = s * 1e9
				if err := w.TickOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if cn.review != 2 {
				t.Fatalf("%s: want 2 normal retries, got %d log=%s", tc.name, cn.review, logBuf.String())
			}
			if strings.Contains(logBuf.String(), "raw secret stdout") {
				t.Fatalf("raw stdout leaked into log: %s", logBuf.String())
			}
		})
	}
}

type internalCountingNotifier struct {
	inner   ExecNotifier
	review  int
	lastErr error
}

func (c *internalCountingNotifier) Wake(ctx context.Context, f model.FamilyID, cmd []string, reason string) error {
	return c.inner.Wake(ctx, f, cmd, reason)
}

func (c *internalCountingNotifier) Notify(ctx context.Context, cmd []string, reason string) error {
	return c.inner.Notify(ctx, cmd, reason)
}

func (c *internalCountingNotifier) WakeEvent(ctx context.Context, ev WakeEvent, cmd []string) error {
	err := c.inner.WakeEvent(ctx, ev, cmd)
	if ev.Type == WakeReviewSettled {
		c.review++
		c.lastErr = err
	}
	return err
}

func (c *internalCountingNotifier) NotifyAlert(ctx context.Context, ev WakeEvent, cmd []string) error {
	return c.inner.NotifyAlert(ctx, ev, cmd)
}

type internalFakeStore struct {
	snap bus.Snapshot
	cfg  model.Config
}

func (s *internalFakeStore) SweepExpired(context.Context) error           { return nil }
func (s *internalFakeStore) Status(context.Context) (bus.Snapshot, error) { return s.snap, nil }
func (s *internalFakeStore) LoadConfig(context.Context) (model.Config, error) {
	return s.cfg, nil
}

type zeroClock struct{ now int64 }

func (c *zeroClock) NowNs() int64 { return c.now }

func newInternalWatchFixture(t *testing.T, script string, maxRetries int) (*internalFakeStore, *internalCountingNotifier, *Watcher, *bytes.Buffer, *zeroClock) {
	t.Helper()
	fix := model.CommitHash("7fb5ef58b67293b91e960be8065ed745bc984f7c")
	rev := model.CommitHash("9081da6f999a5e9629def25b197384065444d6a4")
	parentID := model.HandoffID("H-0001")
	rej := model.VerdictReject
	fs := &internalFakeStore{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{
			"gemini": {MaxWIP: 1, WakeCmd: []string{"/bin/sh", "-c", script}},
		}},
		snap: bus.Snapshot{
			Bus:     model.Bus{Seq: 14, Mode: model.ModeCruise},
			Stimuli: []model.Stimulus{{ID: "STM-0776", Owner: "gemini", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{
				{ID: "H-0001", Stm: "STM-0776", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffDelivered, RequiresVerify: true, DeliveredCommit: &fix},
				{ID: "H-0002", Stm: "STM-0776", ParentID: &parentID, Kind: model.KindVerify, Round: 1, ClaimEpoch: 2, Status: model.HandoffClaimed, BaseCommit: fix, DeliveredCommit: &rev, Verdict: &rej},
			},
		},
	}
	cn := &internalCountingNotifier{}
	var logBuf bytes.Buffer
	clk := &zeroClock{now: 100 * 1e9}
	w := New(fs, cn, time.Second, WithClock(clk), WithMaxRetries(maxRetries), WithRetryBackoff(time.Nanosecond), WithLogger(&logBuf))
	return fs, cn, w, &logBuf, clk
}

func advanceInternalToReview(t *testing.T, w *Watcher, fs *internalFakeStore) {
	t.Helper()
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	fs.snap.Handoffs[1].Status = model.HandoffSettled
}
