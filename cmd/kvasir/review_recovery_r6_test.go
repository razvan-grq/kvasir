package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func TestT1RecoveryR6Decisions(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	for _, tc := range []struct {
		mode string
		want model.Verdict
	}{
		{"implement-broken", model.VerdictReject},
		{"implement-deliver", model.VerdictApprove},
	} {
		t.Run(string(tc.want), func(t *testing.T) {
			ir := setupT1InterruptedReview(t, bin, stub, tc.mode)
			reject := tc.want == model.VerdictReject
			assertT1InterruptedReport(t, ir, reject)
			checkR6Transcripts(t, ir)
			// A temporary directory inside the held checkout and settings that
			// select another toolchain or module mode must not change the result.
			_, err := runT1VerifyContinue(t, ir, ir.revWT, map[string]string{
				"TMPDIR": ir.revWT, "TMP": ir.revWT, "TEMP": ir.revWT,
				"GOROOT": t.TempDir(), "GO111MODULE": "off",
				"GOTOOLCHAIN": "go1.0.0", "GOEXPERIMENT": "invalid",
			})
			if err != nil {
				t.Fatalf("isolated continuation failed: %v", err)
			}
			assertT1RecoveredReview(t, ir, tc.want, reject)
			requireR1ReviewerAction(t, ir, tc.want)
			checkR6NoSecondDelivery(t, ir)
		})
	}
}

// CRLF output is genuine on some hosts, but it must not relax the transcript.
func checkR6Transcripts(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	original := readT1Draft(t, ir.reportPath).Results
	crlf := strings.ReplaceAll(original, "\n", "\r\n")
	for _, tc := range []struct{ name, results string }{
		{"another_test", strings.Replace(crlf, "--- ", "=== RUN   TestExtra\r\n--- PASS: TestExtra (0.00s)\r\n--- ", 1)},
		{"unknown_line", strings.Replace(crlf, "\r\n", "\r\n    unexpected\r\n", 1)},
		{"second_summary", crlf + "\r\nok  \texample.com/t1\t0.001s"},
		{"empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rewriteT1ReportResults(t, &ir, tc.results)
			assertR2Refusal(t, ir, nil)
		})
	}
	rewriteT1ReportResults(t, &ir, original)
}

// A repeated launch must see the finished claim. Delivery may prune the held
// checkout, so fall back to the primary one.
func checkR6NoSecondDelivery(t *testing.T, ir t1InterruptedReview) {
	t.Helper()
	dir := ir.revWT
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		dir = ir.fx.repo
	}
	_, err := runT1VerifyContinue(t, ir, dir, nil)
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Fatalf("expected a repeated continuation to refuse, got %v", err)
	}
	assertT1SingleClaimAndDeliver(t, ir)
}

// Without an expected commit from the launcher, the published report alone
// must still bind the decision to the commit that the reviewer tested.
func TestT1RecoveryR6MovedHead(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
	t1Git(t, ir.fx, ir.revWT, "commit", "-q", "--allow-empty", "-m", "later work")
	if head := strings.TrimSpace(t1Git(t, ir.fx, ir.revWT, "rev-parse", "HEAD")); head == ir.marker.Commit {
		t.Fatal("expected the held branch to move")
	}
	assertR2Refusal(t, ir, map[string]string{"KVASIR_T1_EXPECT_COMMIT": ""})
}

// The stub launches this replay from PATH, where os.Args[0] is only "go".
// Locate the events from the executable so a missing file cannot pass as a
// refusal.
const r6GoReplay = `package main

import (
	"os"
	"path/filepath"
)

func main() {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(exe), "events.json"))
	if err != nil {
		os.Exit(2)
	}
	_, _ = os.Stdout.Write(data)
}
`

func TestT1RecoveryR6RerunPackage(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	src := filepath.Join(t.TempDir(), "main.go")
	writeT1File(t, src, r6GoReplay)
	replay := buildGoBinary(t, "go", src)
	ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")

	const result = `"Action":"pass","Package":"example.com/t1","Test":"TestT1Control"`
	genuine := t1FakeJSONEvents("example.com/t1")
	if strings.Count(genuine, result) != 1 {
		t.Fatal("expected exactly one control pass event")
	}
	for _, tc := range []struct{ name, events string }{
		{"other_package", t1FakeJSONEvents("example.com/other")},
		{"missing_package", t1FakeJSONEvents("")},
		{"mixed_packages", genuine + t1FakeJSONEvents("example.com/other")},
		{"duplicate_summary", genuine + `{"Action":"pass","Package":"example.com/t1"}` + "\n"},
		{"other_result", strings.Replace(genuine, result, strings.Replace(result, "/t1", "/t1/sub", 1), 1)},
		{"missing_control", strings.ReplaceAll(genuine, "TestT1Control", "TestOther")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := replayR6Events(t, ir, replay, tc.events)
			if err == nil || !strings.Contains(out, "did not produce conclusive TestT1Control") {
				t.Fatalf("expected the rerun events to be inconclusive, got %v\n%s", err, out)
			}
			assertT1StillClaimedNoDelivery(t, ir)
		})
	}
	// The same replay must deliver when every event names the control package.
	// Otherwise the refusals above could come from a broken replay.
	if out, err := replayR6Events(t, ir, replay, genuine); err != nil {
		t.Fatalf("replay of matching events failed: %v\n%s", err, out)
	}
	assertT1RecoveredReview(t, ir, model.VerdictApprove, false)
}

func replayR6Events(t *testing.T, ir t1InterruptedReview, replay, events string) (string, error) {
	t.Helper()
	path := installT1FakeGoCase(t, replay, events) + string(os.PathListSeparator) + os.Getenv("PATH")
	return runT1VerifyContinue(t, ir, ir.revWT, map[string]string{"PATH": path})
}
