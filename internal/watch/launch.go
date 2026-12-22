package watch

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

// LaunchTarget identifies a wake independently of paths and provider output.
type LaunchTarget struct {
	Type     WakeType
	Family   model.FamilyID
	Stm      model.StimulusID
	ID       model.HandoffID
	Round    int
	Epoch    model.ClaimEpoch
	Reoffers int
	Head     model.CommitHash
}

// HandoffTarget binds evidence to the exact handoff generation.
func HandoffTarget(typ WakeType, family model.FamilyID, h model.Handoff) LaunchTarget {
	return LaunchTarget{Type: typ, Family: family, Stm: h.Stm, ID: h.ID, Round: h.Round, Epoch: h.ClaimEpoch, Reoffers: h.ReofferCount}
}

// RecordAssignment lets the watcher correlate a killed wrapper even if KV-12
// selected a different handoff than the ready hint.
func RecordAssignment(family model.FamilyID, h model.Handoff) error {
	path := os.Getenv(EnvWakeResult)
	if path == "" {
		return nil
	}
	target := HandoffTarget("claimed", family, h)
	return writeResult(path, wakeResult{Assigned: &target})
}

type launchRecord struct {
	Target LaunchTarget
	Code   string
	Time   time.Time
}

func (t LaunchTarget) file() string {
	// One replaceable record per family, wake type and subject.
	key := fmt.Sprintf("%q/%q/%q/%q", t.Type, t.Family, t.Stm, t.ID)
	return fmt.Sprintf("launch-%x.json", sha256.Sum256([]byte(key)))
}

// Failure is read-only and ignores stale or malformed observations.
func (t LaunchTarget) Failure(repo string) string {
	root, err := os.OpenRoot(filepath.Join(repo, ".kvasir"))
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(t.file())
	var record launchRecord
	if err != nil || json.Unmarshal(data, &record) != nil || record.Target != t {
		return ""
	}
	return record.Code
}

func (t LaunchTarget) record(repo, code string) error {
	root, err := os.OpenRoot(filepath.Join(repo, ".kvasir"))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if code == "" {
		err := root.Remove(t.file())
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	data, err := json.Marshal(launchRecord{Target: t, Code: code, Time: time.Now().UTC()})
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf(".%s.%d.tmp", t.file(), time.Now().UnixNano())
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return root.Rename(tmp, t.file())
}

func launchCode(ctx context.Context, err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return wakeTimeoutCode
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return "MISSING_CLI"
	}
	if rule, ok := resultRule(err); ok {
		return structuredLaunchCode(rule, err)
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return "" // Watcher shutdown.
	}
	return "LAUNCH_FAILED"
}

// Usage and configuration errors stop the wrapper before a turn. Busy,
// context and provider failures have their own diagnostics.
func structuredLaunchCode(rule string, err error) string {
	if hasExitCode(err, bus.ExitConfig) {
		if rule == "MISSING_CLI" {
			return rule
		}
		return "LAUNCH_FAILED"
	}
	if rule == "USAGE" && hasExitCode(err, bus.ExitUsage) {
		return "LAUNCH_FAILED"
	}
	return ""
}

func (n ExecNotifier) observe(ctx context.Context, ev WakeEvent, result wakeResult, err error) {
	if n.Dir == "" || ev.Stm == "" {
		return
	}
	target := LaunchTarget{Type: ev.Type, Family: ev.Family, Stm: ev.Stm, ID: ev.HandoffID, Round: ev.Round, Epoch: ev.Epoch, Reoffers: ev.Reoffers, Head: ev.TestedCommit}
	code := launchCode(ctx, err)
	if result.Assigned != nil && result.Assigned.Family == ev.Family && ev.Type == WakeReady {
		if clearErr := target.record(n.Dir, ""); clearErr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "clear wake evidence: %v\n", clearErr)
		}
		target = *result.Assigned
	}
	if saveErr := target.record(n.Dir, code); saveErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "save wake evidence: %v\n", saveErr)
	}
}

// PruneLaunchRecords only removes records whose content and name agree on
// the target. An unknown stimulus or malformed observation stays untouched.
func PruneLaunchRecords(repo string, stimuli []model.Stimulus, dryRun bool) (int, error) {
	terminal := make(map[model.StimulusID]bool, len(stimuli))
	for i := range stimuli {
		terminal[stimuli[i].ID] = stimuli[i].Status.IsTerminal()
	}
	root, err := os.OpenRoot(filepath.Join(repo, ".kvasir"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return 0, err
	}
	var count int
	for _, entry := range entries {
		if !terminalLaunch(root, entry, terminal) {
			continue
		}
		if !dryRun {
			if err := root.Remove(entry.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
				return count, err
			}
		}
		count++
	}
	return count, nil
}

func terminalLaunch(root *os.Root, entry fs.DirEntry, terminal map[model.StimulusID]bool) bool {
	name := entry.Name()
	if !entry.Type().IsRegular() || !strings.HasPrefix(name, "launch-") || !strings.HasSuffix(name, ".json") {
		return false
	}
	data, err := root.ReadFile(name)
	var record launchRecord
	return err == nil && json.Unmarshal(data, &record) == nil && terminal[record.Target.Stm] && record.Target.file() == name
}
