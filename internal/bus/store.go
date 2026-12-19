package bus

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

const (
	busFileName    = "bus.json"
	eventsFileName = "events.jsonl"
	busLockName    = "bus.lock"
	mergeLockName  = "merge.lock"
	stimuliDir     = "stimuli"
	handoffsDir    = "handoffs"
	dlqDir         = "dlq"
	defaultLockPol = 10 * time.Millisecond
)

// store wraps *os.Root confinement for all .kvasir/ file and lock operations (KV-03).
type store struct {
	root *os.Root
}

func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create bus dir %s: %w", dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open bus root %s: %w", dir, err)
	}
	for _, sub := range []string{stimuliDir, handoffsDir, dlqDir} {
		if err := root.MkdirAll(sub, 0o755); err != nil {
			_ = root.Close()
			return nil, fmt.Errorf("create %s: %w", sub, err)
		}
	}
	return &store{root: root}, nil
}

func (s *store) close() error {
	return s.root.Close()
}

func (s *store) acquireLock(ctx context.Context, name string, wait time.Duration, notify LockWaitNotifier) (*os.File, error) {
	f, err := s.root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", name, err)
	}
	ok, err := tryFlock(f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", name, err)
	}
	if ok {
		return f, nil
	}
	return s.pollLock(ctx, f, name, wait, notify)
}

func (s *store) pollLock(ctx context.Context, f *os.File, name string, wait time.Duration, notify LockWaitNotifier) (*os.File, error) {
	start := time.Now()
	if notify != nil {
		notify(name, 0)
	}
	deadline := start.Add(wait)
	ticker := time.NewTicker(defaultLockPol)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			return nil, errLockBusy("KV-03", "cancelled while waiting for %s: %v", name, err)
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, errLockBusy("KV-03", "timed out after %s waiting for %s", wait, name)
		}
		<-ticker.C
		ok, err := tryFlock(f)
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("lock %s: %w", name, err)
		}
		if ok {
			return f, nil
		}
	}
}

func releaseLock(f *os.File) {
	if f == nil {
		return
	}
	_ = unlockFlock(f)
	_ = f.Close()
}

func (s *store) writeJSONAtomic(relPath string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", relPath, err)
	}
	dir := path.Dir(relPath)
	base := path.Base(relPath)
	tmpName := path.Join(dir, fmt.Sprintf(".%s.%d.tmp", base, time.Now().UnixNano()))
	if dir == "." {
		tmpName = fmt.Sprintf(".%s.%d.tmp", base, time.Now().UnixNano())
	}
	f, err := s.root.OpenFile(tmpName, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("create temp %s: %w", tmpName, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = s.root.Remove(tmpName)
		return fmt.Errorf("write temp %s: %w", tmpName, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = s.root.Remove(tmpName)
		return fmt.Errorf("sync temp %s: %w", tmpName, err)
	}
	if err := f.Close(); err != nil {
		_ = s.root.Remove(tmpName)
		return fmt.Errorf("close temp %s: %w", tmpName, err)
	}
	if err := s.root.Rename(tmpName, relPath); err != nil {
		_ = s.root.Remove(tmpName)
		return fmt.Errorf("rename %s -> %s: %w", tmpName, relPath, err)
	}
	return nil
}

func (s *store) readJSON(relPath string, dst any) error {
	data, err := s.root.ReadFile(relPath)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

func (s *store) loadBus() (model.Bus, error) {
	var b model.Bus
	if err := s.readJSON(busFileName, &b); err != nil {
		return model.Bus{}, err
	}
	if b.Gates == nil {
		b.Gates = make(map[model.Capability]model.GateState)
	}
	return b, nil
}

func (s *store) saveBus(b model.Bus) error {
	if b.Gates == nil {
		b.Gates = make(map[model.Capability]model.GateState)
	}
	return s.writeJSONAtomic(busFileName, b)
}

// validateRecordID rejects empty IDs, path separators, dotfiles, and traversal segments
// so record names can never escape stimuli/, handoffs/, or dlq/ inside *os.Root (KV-03).
func validateRecordID(kind, id string) error {
	if id == "" || id == "." || id == ".." || strings.HasPrefix(id, ".") {
		return errConflict("KV-03", "invalid %s id %q", kind, id)
	}
	if strings.ContainsAny(id, "/\\\x00") {
		return errConflict("KV-03", "invalid %s id %q: must be a single path segment", kind, id)
	}
	return nil
}

func stimulusPath(id model.StimulusID) (string, error) {
	if err := validateRecordID("stimulus", string(id)); err != nil {
		return "", err
	}
	return path.Join(stimuliDir, string(id)+".json"), nil
}

func handoffPath(id model.HandoffID) (string, error) {
	if err := validateRecordID("handoff", string(id)); err != nil {
		return "", err
	}
	return path.Join(handoffsDir, string(id)+".json"), nil
}

func dlqPath(id model.HandoffID) (string, error) {
	if err := validateRecordID("handoff", string(id)); err != nil {
		return "", err
	}
	return path.Join(dlqDir, string(id)+".json"), nil
}

func (s *store) loadStimulus(id model.StimulusID) (model.Stimulus, error) {
	p, err := stimulusPath(id)
	if err != nil {
		return model.Stimulus{}, err
	}
	var stm model.Stimulus
	err = s.readJSON(p, &stm)
	if errors.Is(err, fs.ErrNotExist) {
		return model.Stimulus{}, errNotFound("KV-01", "stimulus %q not found", id)
	}
	return stm, err
}

func (s *store) saveStimulus(stm model.Stimulus) error {
	p, err := stimulusPath(stm.ID)
	if err != nil {
		return err
	}
	return s.writeJSONAtomic(p, stm)
}

func (s *store) loadHandoff(id model.HandoffID) (model.Handoff, error) {
	hp, err := handoffPath(id)
	if err != nil {
		return model.Handoff{}, err
	}
	dp, err := dlqPath(id)
	if err != nil {
		return model.Handoff{}, err
	}
	var h model.Handoff
	err = s.readJSON(hp, &h)
	if err == nil {
		return h, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return model.Handoff{}, err
	}
	err = s.readJSON(dp, &h)
	if errors.Is(err, fs.ErrNotExist) {
		return model.Handoff{}, errNotFound("KV-03", "handoff %q not found", id)
	}
	return h, err
}

func (s *store) saveHandoff(h model.Handoff) error {
	hp, err := handoffPath(h.ID)
	if err != nil {
		return err
	}
	if h.Status == model.HandoffDLQ {
		dp, err := dlqPath(h.ID)
		if err != nil {
			return err
		}
		if err := s.writeJSONAtomic(dp, h); err != nil {
			return err
		}
		err = s.root.Remove(hp)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return s.writeJSONAtomic(hp, h)
}

func (s *store) listStimuli() ([]model.Stimulus, error) {
	names, err := fs.Glob(s.root.FS(), path.Join(stimuliDir, "*.json"))
	if err != nil {
		return nil, err
	}
	out := make([]model.Stimulus, 0, len(names))
	for _, name := range names {
		var stm model.Stimulus
		if err := s.readJSON(name, &stm); err != nil {
			return nil, err
		}
		out = append(out, stm)
	}
	return out, nil
}

func (s *store) listHandoffs(includeDLQ bool) ([]model.Handoff, error) {
	out, err := s.listHandoffsIn(handoffsDir)
	if err != nil || !includeDLQ {
		return out, err
	}
	dead, err := s.listHandoffsIn(dlqDir)
	if err != nil {
		return nil, err
	}
	return append(out, dead...), nil
}

func (s *store) listHandoffsIn(dir string) ([]model.Handoff, error) {
	names, err := fs.Glob(s.root.FS(), path.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	out := make([]model.Handoff, 0, len(names))
	for _, name := range names {
		if strings.HasPrefix(path.Base(name), ".") {
			continue
		}
		var h model.Handoff
		if err := s.readJSON(name, &h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}

func (s *store) appendEvent(ev model.Event) error {
	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal event %d: %w", ev.Seq, err)
	}
	line = append(line, '\n')
	f, err := s.root.OpenFile(eventsFileName, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open %s: %w", eventsFileName, err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("append %s: %w", eventsFileName, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync %s: %w", eventsFileName, err)
	}
	return f.Close()
}

func (s *store) readEvents() ([]model.Event, error) {
	data, err := s.root.ReadFile(eventsFileName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []model.Event
	for line := range strings.Lines(string(data)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var ev model.Event
		if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, nil
}
