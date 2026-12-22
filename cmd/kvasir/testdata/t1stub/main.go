// Command t1stub is a deterministic scripted provider executable for Step 1B end-to-end tests.
package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/model"
)

const (
	reviewTestCmd   = "go test -count=1 ./..."
	implReadySource = "package p\n\n// T1Ready reports whether the implementation is ready.\nfunc T1Ready() bool { return true }\n"
	reviewTestSrc   = "package p\n\nimport \"testing\"\n\nfunc TestT1Control(t *testing.T) {\n\tif !T1Ready() {\n\t\tt.Fatal(\"expected T1Ready() to return true\")\n\t}\n}\n"
)

type readyMarker struct {
	PID      int    `json:"pid"`
	Commit   string `json:"commit"`
	Worktree string `json:"worktree"`
	Draft    string `json:"draft"`
}

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "t1stub: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	switch mode := os.Getenv("KVASIR_T1_STUB_MODE"); mode {
	case "interrupt-timeout":
		return runInterrupt("foo.go", "package p\n\n// T1Ready is partially implemented.\nfunc T1Ready() bool { return false }\n", true)
	case "interrupt-exit":
		return runInterrupt("foo.go", "package p\n\n// T1Ready is uncommitted-delivery work.\nfunc T1Ready() bool { return false }\n", false)
	case "implement-deliver":
		return runImplementDeliver(implReadySource)
	case "implement-broken":
		return runImplementDeliver(strings.Replace(implReadySource, "return true", "return false", 1))
	case "verify":
		return runVerifyDeliver()
	case "verify-interrupt":
		return runVerifyInterrupt()
	case "verify-continue":
		return runVerifyContinue()
	default:
		return fmt.Errorf("unknown KVASIR_T1_STUB_MODE %q", mode)
	}
}

func runInterrupt(fileName, content string, block bool) error {
	commit, err := commitChange(fileName, content, "t1 worker commit")
	if err != nil {
		return err
	}
	draftPath, err := resolveDraftPath()
	if err != nil {
		return err
	}
	err = writeDraft(draftPath, commit, "prepared draft before publish/deliver", []string{"none"}, "draft", nil)
	if err != nil {
		return err
	}
	if readyPath := os.Getenv("KVASIR_T1_READY_FILE"); readyPath != "" {
		if err := writeReadyMarker(readyPath, commit, draftPath); err != nil {
			return err
		}
	}
	if !block {
		_, _ = fmt.Fprintln(os.Stdout, `{"conversation_id":"t1-exit-conv","status":"SUCCESS"}`)
		return nil
	}
	return waitForInterrupt()
}

func waitForInterrupt() error {
	// Hold until watch --wake-timeout terminates the process group; cap wait for safety.
	abortFile := os.Getenv("KVASIR_T1_ABORT_FILE")
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if abortFile != "" {
			if _, err := os.Stat(abortFile); os.IsNotExist(err) {
				return errors.New("abort file removed before timeout")
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.New("timed out waiting to be interrupted")
}

func runImplementDeliver(source string) error {
	commit, err := commitChange("foo.go", source, "t1 implement commit")
	if err != nil {
		return err
	}
	testOut, testErr := runCmdOutput("go", "test", "-count=1", "./...")
	if testErr != nil {
		return fmt.Errorf("implement test failed: %w (%s)", testErr, testOut)
	}
	return publishAndDeliver("implement", commit, "", []string{"go test -count=1 ./..."}, testOut, nil)
}

// Both review modes commit the same test on the same parent. A reoffered
// claim needs a distinct commit even if Git timestamps coincide.
func commitReviewTest() (string, error) {
	return commitChange("foo_test.go", reviewTestSrc, "t1 verify epoch "+os.Getenv("KVASIR_EPOCH"))
}

func runVerifyDeliver() error {
	commit, err := commitReviewTest()
	if err != nil {
		return err
	}
	testOut, findings := runReviewTest()
	return publishAndDeliver("verify", commit, reviewVerdict(findings), []string{reviewTestCmd}, testOut, findings)
}

func runReviewTest() (string, []brief.FindingNote) {
	testOut, err := runCmdOutput("go", "test", "-count=1", "./...")
	if err == nil {
		return testOut, nil
	}
	return testOut, []brief.FindingNote{{
		ID: "T1_CONTROL_TEST_FAILED", Expected: "T1Ready returns true", Reproducer: reviewTestCmd, Summary: testOut,
	}}
}

func reviewVerdict(findings []brief.FindingNote) string {
	if len(findings) > 0 {
		return "reject"
	}
	return "approve"
}

// runVerifyInterrupt publishes the review report and exits without delivering.
func runVerifyInterrupt() error {
	commit, err := commitReviewTest()
	if err != nil {
		return err
	}
	draftPath, err := resolveDraftPath()
	if err != nil {
		return err
	}
	testOut, findings := runReviewTest()
	if err := writeDraft(draftPath, commit, "t1 verify report", []string{reviewTestCmd}, testOut, findings); err != nil {
		return err
	}
	if err := runKvasir(os.Getenv("KVASIR_T1_BIN"), "context", "publish-report", "--file", draftPath); err != nil {
		return err
	}
	if readyPath := os.Getenv("KVASIR_T1_READY_FILE"); readyPath != "" {
		if err := writeReadyMarker(readyPath, commit, draftPath); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintln(os.Stdout, `{"session_id":"t1-verify-interrupt-conv","conversation_id":"t1-verify-interrupt-conv","status":"SUCCESS"}`)
	return nil
}

// runVerifyContinue delivers the verdict of the report published before the
// interruption, from the worktree the reviewer still holds.
func runVerifyContinue() error {
	round, err := strconv.Atoi(os.Getenv("KVASIR_ROUND"))
	if err != nil {
		return err
	}
	epoch, err := strconv.ParseUint(os.Getenv("KVASIR_EPOCH"), 10, 64)
	if err != nil {
		return err
	}
	commit, err := runCmdOutput("git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	store, err := brief.OpenExisting(os.Getenv("KVASIR_REPO"))
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	report, err := store.MatchAcceptedReport(brief.Report{
		Stm: model.StimulusID(os.Getenv("KVASIR_STM")), HandoffID: model.HandoffID(os.Getenv("KVASIR_HANDOFF_ID")),
		Round: round, Epoch: model.ClaimEpoch(epoch), Commit: model.CommitHash(commit),
	})
	if err != nil {
		return err
	}
	verdict := reviewVerdict(report.Findings)
	if err := deliverHandoff(os.Getenv("KVASIR_T1_BIN"), commit, verdict); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(os.Stdout, `{"mode":"verify-continue","status":"SUCCESS","verdict":%q}`+"\n", verdict)
	return nil
}

func publishAndDeliver(kind, commit, verdict string, testsRun []string, results string, findings []brief.FindingNote) error {
	draftPath, err := resolveDraftPath()
	if err != nil {
		return err
	}
	if err := writeDraft(draftPath, commit, "t1 "+kind+" report", testsRun, results, findings); err != nil {
		return err
	}
	kvasirBin := os.Getenv("KVASIR_T1_BIN")
	if kvasirBin == "" {
		return errors.New("KVASIR_T1_BIN is required")
	}
	if err := runKvasir(kvasirBin, "context", "publish-report", "--file", draftPath); err != nil {
		return err
	}
	if err := deliverHandoff(kvasirBin, commit, verdict); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(os.Stdout, `{"session_id":"t1-%s-conv","conversation_id":"t1-%s-conv","status":"SUCCESS"}`+"\n", kind, kind)
	return nil
}

func deliverHandoff(kvasirBin, commit, verdict string) error {
	args := []string{
		"deliver",
		"--id", os.Getenv("KVASIR_HANDOFF_ID"),
		"--actor", os.Getenv("KVASIR_FAMILY"),
		"--epoch", os.Getenv("KVASIR_EPOCH"),
		"--commit", commit,
		"--fidelity", "reproduced",
		"--permanence", "automated",
	}
	if verdict != "" {
		args = append(args, "--verdict", verdict)
	}
	if verdict == "reject" {
		args = append(args, "--findings", `[{"id":"T1_CONTROL_TEST_FAILED","path":"foo.go","severity":"medium","confirmed":true}]`)
	}
	return runKvasir(kvasirBin, args...)
}

func resolveDraftPath() (string, error) {
	if p := os.Getenv("KVASIR_T1_DRAFT_FILE"); p != "" {
		return p, nil
	}
	name := os.Getenv("KVASIR_T1_DRAFT_NAME")
	if name == "" {
		return "", errors.New("KVASIR_T1_DRAFT_FILE or KVASIR_T1_DRAFT_NAME is required")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(cwd, name), nil
}

func commitChange(fileName, content, msg string) (string, error) {
	if err := os.WriteFile(fileName, []byte(content), 0o600); err != nil {
		return "", err
	}
	if _, err := runCmdOutput("git", "add", "--", fileName); err != nil {
		return "", err
	}
	if _, err := runCmdOutput("git", "commit", "-q", "-m", msg, "--", fileName); err != nil {
		return "", err
	}
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func writeDraft(path, commit, rationale string, testsRun []string, results string, findings []brief.FindingNote) error {
	round, epoch := 1, 1
	_, _ = fmt.Sscanf(os.Getenv("KVASIR_ROUND"), "%d", &round)
	_, _ = fmt.Sscanf(os.Getenv("KVASIR_EPOCH"), "%d", &epoch)
	r := brief.Report{
		Stm:           model.StimulusID(os.Getenv("KVASIR_STM")),
		HandoffID:     model.HandoffID(os.Getenv("KVASIR_HANDOFF_ID")),
		Round:         round,
		Epoch:         model.ClaimEpoch(epoch),
		Commit:        model.CommitHash(commit),
		Rationale:     rationale,
		TestsRun:      testsRun,
		Results:       results,
		Uncertainties: []string{},
		Findings:      findings,
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeAtomic(path, data)
}

func writeReadyMarker(path, commit, draftPath string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	data, err := json.Marshal(readyMarker{PID: os.Getpid(), Commit: commit, Worktree: cwd, Draft: draftPath})
	if err != nil {
		return err
	}
	return writeAtomic(path, data)
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func runKvasir(bin string, args ...string) error {
	var full []string
	if repo := os.Getenv("KVASIR_REPO"); repo != "" {
		full = append(full, "--repo", repo)
	}
	full = append(full, args...)
	_, err := runCmdOutput(bin, full...)
	return err
}

func runCmdOutput(bin string, args ...string) (string, error) {
	cmd := exec.Command(bin, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := strings.TrimSpace(buf.String())
	if err != nil {
		return out, fmt.Errorf("%s %v: %w (%s)", bin, args, err, out)
	}
	return out, nil
}
