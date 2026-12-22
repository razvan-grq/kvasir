package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

func TestT1RecoveryR4Decisions(t *testing.T) {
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
			assertR2HeldReview(t, ir)
			assertR2SettleConflict(t, ir.fx, "ready or claimed")
			assertR2Refusal(t, ir, map[string]string{"KVASIR_T1_EXPECT_COMMIT": ir.implDraft.Commit})

			// A user Go configuration would skip the control, while the
			// caller's workspace and target would prevent a local rerun.
			dir := t.TempDir()
			goenv := filepath.Join(dir, "goenv")
			writeT1File(t, goenv, "GOFLAGS=-skip=^TestT1Control$\n")
			_, err := runT1VerifyContinue(t, ir, ir.revWT, map[string]string{
				"GOENV":  goenv,
				"GOWORK": filepath.Join(dir, "missing.work"),
				"GOOS":   "invalid",
			})
			if err != nil {
				t.Fatalf("isolated continuation failed: %v", err)
			}
			assertT1RecoveredReview(t, ir, tc.want, reject)
			requireR1ReviewerAction(t, ir, tc.want)
			requireR1UnchangedAttempt(t, ir)
			if reject {
				assertR2SettleConflict(t, ir.fx, "review gate unsatisfied")
				return
			}
			t1MustRunOK(t, ir.fx, "settle", "--id", t1ImplID, "--actor", "claude")
			t1Git(t, ir.fx, ir.fx.repo, "checkout", "--detach", "HEAD")
			t1MustRunOK(t, ir.fx, "land", "--stm", t1StmID, "--actor", "claude")
			assertT1ControlRefsAndState(t, ir.fx, ir.implDraft.Commit, ir.marker.Commit)
		})
	}
}

func TestT1RecoveryR4ReportPackage(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	// The package summary belongs to TestOther. The transcript ends
	// before the package containing TestT1Control can be identified.
	const first = "=== RUN   TestOther\n--- PASS: TestOther (0.00s)\nPASS\nok  \texample.com/t1\t0.005s\n"
	const control = "=== RUN   TestT1Control\n--- PASS: TestT1Control (0.00s)\nPASS\n"
	for _, tc := range []struct {
		name, results string
	}{
		{"missing_control_package", first + control},
		{"mixed_packages", first + control + "ok      example.com/other    0.005s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
			assertT1InterruptedReport(t, ir, false)
			rewriteT1ReportResults(t, &ir, tc.results)
			assertR2Refusal(t, ir, nil)
		})
	}
}

func TestT1RecoveryR4IgnoredInputs(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	// A local TestMain can run a different function under the same test
	// and package names. A subpackage produces mixed real Go JSON events.
	const harness = `import "regexp"

func TestMain(_ *testing.M) {
	testing.Main(regexp.MatchString, []testing.InternalTest{
		{Name: "TestT1Control", F: alternate},
	}, nil, nil)
}
`
	for _, tc := range []struct {
		name, dir, source string
	}{
		{"substitute", "", harness},
		{"mixed_packages", "extra", "func TestT1Control(t *testing.T) { alternate(t) }\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
			assertT1InterruptedReport(t, ir, false)
			dir := filepath.Join(ir.revWT, tc.dir)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			// Delivery may prune the checkout. Keep the marker outside it.
			marker := filepath.Join(t.TempDir(), "alternate-ran")
			writeT1File(t, filepath.Join(ir.revWT, ".gitignore"), ".gitignore\nalternate_test.go\n")
			writeT1File(t, filepath.Join(dir, "alternate_test.go"), `package p
import (
	"os"
	"testing"
)
`+tc.source+`
func alternate(t *testing.T) {
	if err := os.WriteFile(`+strconv.Quote(marker)+`, []byte("ran"), 0o600); err != nil {
		t.Fatal(err)
	}
}
`)
			assertR4NoAlternateDelivery(t, ir, marker)
		})
	}
}

func assertR4NoAlternateDelivery(t *testing.T, ir t1InterruptedReview, marker string) {
	t.Helper()
	if t1Git(t, ir.fx, ir.revWT, "status", "--porcelain") != "" {
		t.Fatal("expected ignored files to leave Git status clean")
	}
	// Prove the alternate runs with the real Go tool before testing the
	// reviewer. A build error must not look like a successful refusal.
	if _, err := runCmdWithIsolatedEnv(t, 60*time.Second, ir.fx.baseEnv, "go",
		"test", "-C", ir.revWT, "-json", "-count=1", "./..."); err != nil {
		t.Fatalf("alternate control failed: %v", err)
	}
	if err := os.Rename(marker, marker+".baseline"); err != nil {
		t.Fatal("alternate test did not record its baseline run")
	}
	_, err := runT1VerifyContinue(t, ir, ir.revWT, nil)
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
			t.Fatalf("expected an explicit reviewer refusal, got %v", err)
		}
		assertT1StillClaimedNoDelivery(t, ir)
		return
	}
	assertT1RecoveredReview(t, ir, model.VerdictApprove, false)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("reviewer delivered approval after running an uncommitted TestT1Control")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("could not check alternate test marker")
	}
}
