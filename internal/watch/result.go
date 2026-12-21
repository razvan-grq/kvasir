package watch

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// EnvWakeResult is private to the watcher and the wrapper for one invocation.
const EnvWakeResult = "KVASIR_WAKE_RESULT_FILE"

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
	result, err := readResult(path)
	classified := classifyResult(runErr, result, err)
	n.observe(ctx, ev, result, classified)
	return classified
}

func classifyResult(runErr error, result wakeResult, err error) error {
	if runErr == nil {
		return nil
	}
	if result.Assigned != nil && result.Rule == "" {
		return runErr
	}
	if errors.Is(err, os.ErrNotExist) {
		return runErr
	} // Legacy hooks have no result channel.
	var exit *exec.ExitError
	if err != nil || !errors.As(runErr, &exit) || result.Exit != exit.ExitCode() || result.Rule == "" {
		return &execWakeError{err: runErr, structured: true, stderrRule: "INVALID_RESULT"}
	}
	return &execWakeError{err: runErr, structured: true, stderrRule: result.Rule}
}

func resultRule(err error) (string, bool) {
	var e *execWakeError
	if errors.As(err, &e) && e.structured {
		return e.stderrRule, true
	}
	return "", false
}
