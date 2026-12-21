package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type readyMarker struct {
	PID      int    `json:"pid"`
	Commit   string `json:"commit"`
	Worktree string `json:"worktree"`
}

type draftReport struct {
	Stm           string   `json:"stm"`
	HandoffID     string   `json:"handoff_id"`
	Round         int      `json:"round"`
	Epoch         int      `json:"epoch"`
	Commit        string   `json:"commit"`
	Rationale     string   `json:"rationale"`
	TestsRun      []string `json:"tests_run"`
	Results       string   `json:"results"`
	Uncertainties []string `json:"uncertainties"`
	Findings      []string `json:"findings"`
}

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "t1stub: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	mode := os.Getenv("KVASIR_T1_STUB_MODE")
	switch mode {
	case "interrupt-timeout":
		return runInterrupt("foo.go", "package p\n\n// t1 partial implementation\n", true)
	case "interrupt-exit":
		return runInterrupt("foo.go", "package p\n\n// t1 exit-before-delivery\n", false)
	case "implement-deliver":
		return runDeliver("foo.go", "package p\n\n// t1 completed implementation\n", "implement", "")
	case "verify-approve":
		return runDeliver("foo_test.go", "package p\n\nimport \"testing\"\n\nfunc TestT1Control(t *testing.T) {}\n", "verify", "approve")
	default:
		return fmt.Errorf("unknown KVASIR_T1_STUB_MODE %q", mode)
	}
}

func runInterrupt(fileName, content string, block bool) error {
	commit, err := commitChange(fileName, content, "t1 worker commit")
	if err != nil {
		return err
	}
	draftPath := os.Getenv("KVASIR_T1_DRAFT_FILE")
	if err := writeDraft(draftPath, commit, "prepared draft before publish/deliver"); err != nil {
		return err
	}
	if readyPath := os.Getenv("KVASIR_T1_READY_FILE"); readyPath != "" {
		if err := writeReadyMarker(readyPath, commit); err != nil {
			return err
		}
	}
	if !block {
		_, _ = fmt.Fprintln(os.Stdout, `{"conversation_id":"t1-exit-conv","status":"SUCCESS"}`)
		return nil
	}
	// Hold until watch --wake-timeout terminates the process; cap wait for safety.
	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()
	<-timer.C
	return errors.New("timed out waiting to be interrupted")
}

func runDeliver(fileName, content, kind, verdict string) error {
	commit, err := commitChange(fileName, content, "t1 "+kind+" commit")
	if err != nil {
		return err
	}
	draftPath := os.Getenv("KVASIR_T1_DRAFT_FILE")
	if err := writeDraft(draftPath, commit, "t1 "+kind+" report"); err != nil {
		return err
	}
	kvasirBin := os.Getenv("KVASIR_T1_BIN")
	if kvasirBin == "" {
		return errors.New("KVASIR_T1_BIN is required")
	}
	if err := runKvasir(kvasirBin, "context", "publish-report", "--file", draftPath); err != nil {
		return err
	}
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
	if err := runKvasir(kvasirBin, args...); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(os.Stdout, `{"session_id":"t1-%s-conv","conversation_id":"t1-%s-conv","status":"SUCCESS"}`+"\n", kind, kind)
	return nil
}

func commitChange(fileName, content, msg string) (string, error) {
	if err := os.WriteFile(fileName, []byte(content), 0o600); err != nil {
		return "", err
	}
	if err := runCmd("git", "add", "--", fileName); err != nil {
		return "", err
	}
	if err := runCmd("git", "commit", "-q", "-m", msg, "--", fileName); err != nil {
		return "", err
	}
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func writeDraft(path, commit, rationale string) error {
	if path == "" {
		return errors.New("KVASIR_T1_DRAFT_FILE is required")
	}
	round, epoch := 1, 1
	_, _ = fmt.Sscanf(os.Getenv("KVASIR_ROUND"), "%d", &round)
	_, _ = fmt.Sscanf(os.Getenv("KVASIR_EPOCH"), "%d", &epoch)
	r := draftReport{
		Stm:           os.Getenv("KVASIR_STM"),
		HandoffID:     os.Getenv("KVASIR_HANDOFF_ID"),
		Round:         round,
		Epoch:         epoch,
		Commit:        commit,
		Rationale:     rationale,
		TestsRun:      []string{"stub:none"},
		Results:       "ok",
		Uncertainties: []string{},
		Findings:      []string{},
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeAtomic(path, data)
}

func writeReadyMarker(path, commit string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	data, err := json.Marshal(readyMarker{PID: os.Getpid(), Commit: commit, Worktree: cwd})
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
	return runCmd(bin, full...)
}

func runCmd(bin string, args ...string) error {
	cmd := exec.Command(bin, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %v: %w (%s)", bin, args, err, strings.TrimSpace(buf.String()))
	}
	return nil
}
