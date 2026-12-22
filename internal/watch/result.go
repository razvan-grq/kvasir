package watch

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// EnvWakeResult is private to the watcher and the wrapper for one invocation.
const EnvWakeResult = "KVASIR_WAKE_RESULT_FILE"

// wakeTimeoutCode names a deadline in both the returned error and the recorded evidence.
const wakeTimeoutCode = "WAKE_TIMEOUT"

type wakeResult struct {
	Assigned *LaunchTarget `json:"assigned,omitzero"`
	Rule     string        `json:"rule"`
	Exit     int           `json:"exit"`
}

// WriteWakeResult publishes only the wrapper's classification, never provider output.
func WriteWakeResult(rule string, exit int) error {
	path := os.Getenv(EnvWakeResult)
	if path == "" {
		return nil
	}
	prior, _ := readResult(path)
	return writeResult(path, wakeResult{Assigned: prior.Assigned, Rule: rule, Exit: exit})
}

func writeResult(path string, result wakeResult) error {
	if !filepath.IsAbs(path) {
		return errors.New("wake result path must be absolute")
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".wake-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func readResult(path string) (wakeResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return wakeResult{}, err
	}
	defer func() { _ = f.Close() }()
	var result wakeResult
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return wakeResult{}, err
	}
	if len(data) > 4096 {
		return wakeResult{}, errors.New("oversized wake result")
	}
	err = json.Unmarshal(data, &result, json.RejectUnknownMembers(true))
	if err != nil {
		return wakeResult{}, err
	}
	if len(result.Rule) > 64 || strings.ContainsAny(result.Rule, "\r\n") {
		return wakeResult{}, errors.New("invalid wake rule")
	}
	return result, nil
}

func (n ExecNotifier) runWake(ctx context.Context, ev WakeEvent, cmd, env []string) error {
	dir, err := os.MkdirTemp("", "kvasir-wake-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path, err := filepath.Abs(filepath.Join(dir, "result.json"))
	if err != nil {
		return err
	}
	runErr := n.exec(ctx, cmd, append(env, EnvWakeResult+"="+path)...)
	ctxErr := ctx.Err() // Before anything else can outlast the deadline.
	result, err := readResult(path)
	classified := classifyResult(ctxErr, runErr, result, err)
	n.observe(ctx, ev, result, classified)
	return classified
}

// classifyResult decides once how a wake ended, so the returned error, the retry log and
// the recorded evidence agree. A result that matches how the process exited outranks a
// deadline, which outranks anything a killed wrapper left behind.
func classifyResult(ctxErr, runErr error, result wakeResult, err error) error {
	if runErr == nil {
		return nil
	}
	if ctxErr != nil && err == nil && publishedSuccess(runErr, result) {
		return nil
	}
	if err == nil && matchesExit(runErr, result) {
		return &execWakeError{err: runErr, structured: true, stderrRule: result.Rule}
	}
	if errors.Is(ctxErr, context.DeadlineExceeded) && interrupted(runErr) {
		return newWakeTimeoutError(runErr)
	}
	return classifyUnpublished(runErr, result, err)
}

// classifyUnpublished handles a failed wake whose wrapper left no usable classification.
func classifyUnpublished(runErr error, result wakeResult, err error) error {
	if result.Assigned != nil && result.Rule == "" {
		return runErr
	}
	if errors.Is(err, os.ErrNotExist) {
		return runErr
	} // Legacy hooks have no result channel.
	return &execWakeError{err: runErr, structured: true, stderrRule: "INVALID_RESULT"}
}

func matchesExit(runErr error, result wakeResult) bool {
	exit, ok := errors.AsType[*exec.ExitError](runErr)
	return ok && result.Rule != "" && result.Exit == exit.ExitCode()
}

// publishedSuccess reports a wrapper that finished and exited 0 just as its context ended.
// Without an ExitError, os/exec is only reporting the context, not a failed process.
func publishedSuccess(runErr error, result wakeResult) bool {
	_, failed := errors.AsType[*exec.ExitError](runErr)
	return !failed && result.Rule == "OK" && result.Exit == 0
}

// interrupted reports whether the ended context, rather than the command itself, stopped the
// wake. A killed process has no exit code on Unix. On Windows it has code 1, which an own
// exit at the deadline can share.
func interrupted(runErr error) bool {
	exit, ok := errors.AsType[*exec.ExitError](runErr)
	if !ok {
		return errors.Is(runErr, context.DeadlineExceeded)
	}
	return exit.ExitCode() == -1 || runtime.GOOS == "windows" && exit.ExitCode() == 1
}

// newWakeTimeoutError is structured so that text the killed wrapper printed, such as
// SESSION_BUSY, cannot exempt a hung wake from the retry limit.
func newWakeTimeoutError(runErr error) error {
	if !errors.Is(runErr, context.DeadlineExceeded) {
		runErr = fmt.Errorf("%w: %w", context.DeadlineExceeded, runErr)
	}
	return &execWakeError{err: runErr, structured: true, stderrRule: wakeTimeoutCode}
}

func resultRule(err error) (string, bool) {
	var e *execWakeError
	if errors.As(err, &e) && e.structured {
		return e.stderrRule, true
	}
	return "", false
}
