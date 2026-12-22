package bus

import (
	"bytes"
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
	"github.com/razvan-grq/kvasir/internal/platform"
)

const (
	busFileName    = "bus.json"
	txnFileName    = "txn.json"
	eventsFileName = "events.jsonl"
	busLockName    = "bus.lock"
	mergeLockName  = "merge.lock"
	stimuliDir     = "stimuli"
	handoffsDir    = "handoffs"
	dlqDir         = "dlq"
	defaultLockPol = 10 * time.Millisecond
)

var errInjectedCrash = errors.New("injected crash during write")

type txnFile struct {
	Path string `json:"path"`
	Data []byte `json:"data"`
}

type txnRecord struct {
	Files   []txnFile     `json:"files"`
	Deletes []string      `json:"deletes"`
	Events  []model.Event `json:"events,omitzero"`
}

func newTxn() *txnRecord {
	return &txnRecord{
		Files:   make([]txnFile, 0, 4),
		Deletes: make([]string, 0, 1),
	}
}

func (t *txnRecord) putJSON(relPath string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", relPath, err)
	}
	t.Files = append(t.Files, txnFile{Path: relPath, Data: data})
	return nil
}

func (t *txnRecord) putBus(b model.Bus) error {
	if b.Gates == nil {
		b.Gates = make(map[model.Capability]model.GateState)
	}
	return t.putJSON(busFileName, b)
}

func (t *txnRecord) putStimulus(stm model.Stimulus) error {
	p, err := stimulusPath(stm.ID)
	if err != nil {
		return err
	}
	return t.putJSON(p, stm)
}

func (t *txnRecord) putHandoff(h model.Handoff) error {
	hp, err := handoffPath(h.ID)
	if err != nil {
		return err
	}
	if h.Status == model.HandoffDLQ {
		dp, err := dlqPath(h.ID)
		if err != nil {
			return err
		}
		if err := t.putJSON(dp, h); err != nil {
			return err
		}
		t.Deletes = append(t.Deletes, hp)
		return nil
	}
	return t.putJSON(hp, h)
}

func (t *txnRecord) setEvent(ev model.Event) {
	t.Events = append(t.Events, ev)
}

// store wraps *os.Root confinement for all .kvasir/ file and lock operations (KV-03).
type store struct {
	root        *os.Root
	crashAfterN int // test-only crash-injection countdown (>0 fails on Nth write)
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

func (s *store) tickCrash() error {
	if s.crashAfterN <= 0 {
		return nil
	}
	s.crashAfterN--
	if s.crashAfterN == 0 {
		return errInjectedCrash
	}
	return nil
}

func (s *store) acquireLock(ctx context.Context, name string, wait time.Duration, notify LockWaitNotifier) (*os.File, error) {
	f, err := s.root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", name, err)
	}
	return s.lockFile(ctx, f, name, wait, notify)
}

func (s *store) lockFile(ctx context.Context, f *os.File, name string, wait time.Duration, notify LockWaitNotifier) (*os.File, error) {
	ok, err := platform.TryLock(f)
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
		ok, err := platform.TryLock(f)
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
	_ = platform.Unlock(f)
	_ = f.Close()
}

// commitTxn persists txn.json atomically as the single commit point, replays all
// file writes, deletes, and the idempotent event append, then clears txn.json.
func (s *store) commitTxn(txn *txnRecord) error {
	if _, err := s.eventTail(false); err != nil {
		return err
	}
	if err := s.writeJSONAtomic(txnFileName, txn); err != nil {
		return err
	}
	return s.applyTxn(txn)
}

func (s *store) replayTxnIfPresent() error {
	var txn txnRecord
	err := s.readJSON(txnFileName, &txn)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load pending txn: %w", err)
	}
	if _, err := s.eventTail(true); err != nil {
		return err
	}
	return s.applyTxn(&txn)
}

func (s *store) applyTxn(txn *txnRecord) error {
	for i := range txn.Files {
		if err := s.writeBytesAtomic(txn.Files[i].Path, txn.Files[i].Data); err != nil {
			return err
		}
	}
	if err := s.applyDeletes(txn); err != nil {
		return err
	}
	if err := s.appendMissing(txn.Events); err != nil {
		return err
	}
	if err := s.root.Remove(txnFileName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clear %s: %w", txnFileName, err)
	}
	return platform.SyncDir(s.root, ".")
}

func (s *store) writeJSONAtomic(relPath string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", relPath, err)
	}
	return s.writeBytesAtomic(relPath, data)
}

func (s *store) writeBytesAtomic(relPath string, data []byte) error {
	if err := s.tickCrash(); err != nil {
		return err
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
	if err := platform.Sync(f); err != nil {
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
	return platform.SyncDir(s.root, dir)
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

// loadHandoff reads dlq/ FIRST so a crash between writing dlq/ and removing handoffs/
// never returns a stale non-terminal copy.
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
	err = s.readJSON(dp, &h)
	if err == nil {
		return h, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return model.Handoff{}, err
	}
	err = s.readJSON(hp, &h)
	if errors.Is(err, fs.ErrNotExist) {
		return model.Handoff{}, errNotFound("KV-03", "handoff %q not found", id)
	}
	return h, err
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

// listHandoffs deduplicates dlq/ over handoffs/ so a crash mid-move never yields duplicates.
func (s *store) listHandoffs(includeDLQ bool) ([]model.Handoff, error) {
	dead, err := s.listHandoffsIn(dlqDir)
	if err != nil {
		return nil, err
	}
	deadIDs := make(map[model.HandoffID]struct{}, len(dead))
	for i := range dead {
		deadIDs[dead[i].ID] = struct{}{}
	}
	live, err := s.listHandoffsIn(handoffsDir)
	if err != nil {
		return nil, err
	}
	out := make([]model.Handoff, 0, len(live)+len(dead))
	for i := range live {
		if _, isDead := deadIDs[live[i].ID]; isDead {
			continue
		}
		out = append(out, live[i])
	}
	if includeDLQ {
		out = append(out, dead...)
	}
	return out, nil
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

// lastLine expands the read window only when the final record spans it.
func lastLine(f *os.File, size int64) ([]byte, int64, error) {
	for width := int64(4096); ; width *= 2 {
		start := max(0, size-width)
		data := make([]byte, size-start)
		if _, err := f.ReadAt(data, start); err != nil {
			return nil, 0, err
		}
		offset := bytes.LastIndexByte(data[:len(data)-1], '\n') + 1
		if offset > 0 || start == 0 {
			return data[offset:], start + int64(offset), nil
		}
	}
}

// Only replay of a durable txn.json may discard an incomplete append.
func (s *store) eventTail(replay bool) (model.Seq, error) {
	flags := os.O_RDONLY
	if replay {
		flags = os.O_RDWR
	}
	f, err := s.root.OpenFile(eventsFileName, flags, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if info.Size() == 0 {
		return 0, nil
	}
	return parseTail(f, info.Size(), replay)
}

func parseTail(f *os.File, size int64, replay bool) (model.Seq, error) {
	line, offset, err := lastLine(f, size)
	if err != nil {
		return 0, err
	}
	var hdr struct {
		Seq model.Seq `json:"seq"`
	}
	if line[len(line)-1] == '\n' && json.Unmarshal(line, &hdr) == nil {
		// A complete line in page cache can survive a writer crash before Sync.
		// Make it durable before replay skips the seq and removes txn.json.
		if replay {
			return hdr.Seq, platform.Sync(f)
		}
		return hdr.Seq, nil
	}
	if !replay {
		return 0, fmt.Errorf("corrupt %s tail at byte %d without pending transaction. Stop writers, back up .kvasir and Git refs, and restore a verified matching snapshot before running kvasir doctor", eventsFileName, offset)
	}
	if err := f.Truncate(offset); err != nil {
		return 0, err
	}
	return 0, platform.Sync(f)
}

func (s *store) appendMissing(events []model.Event) error {
	if len(events) == 0 {
		return nil
	}
	last, err := s.eventTail(false)
	if err != nil {
		return err
	}
	for i := range events {
		if last >= events[i].Seq {
			continue
		}
		if err := s.appendEvent(events[i]); err != nil {
			return err
		}
		last = events[i].Seq
	}
	return nil
}

// recentReoffers scans backwards only until the threshold, the end of the
// time window, or a human clock rebase. Older timestamps use the old clock.
func (s *store) recentReoffers(cutoff int64, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	f, err := s.root.Open(eventsFileName)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return countReoffers(f, info.Size(), cutoff, limit)
}

func countReoffers(f *os.File, end, cutoff int64, limit int) (int, error) {
	count := 0
	for end > 0 && count < limit {
		line, start, err := lastLine(f, end)
		if err != nil {
			return 0, err
		}
		var ev model.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			return 0, err
		}
		if ev.TsNs < cutoff || ev.Verb == model.VerbReset && ev.Actor == model.ActorHuman {
			break
		}
		if ev.Verb == model.VerbExpire || ev.Verb == model.VerbFail {
			count++
		}
		end = start
	}
	return count, nil
}

func (s *store) appendEvent(ev model.Event) error {
	if err := s.tickCrash(); err != nil {
		return err
	}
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
	if err := platform.Sync(f); err != nil {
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

func (s *store) applyDeletes(txn *txnRecord) error {
	for _, rel := range txn.Deletes {
		if err := s.root.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", rel, err)
		}
		if err := platform.SyncDir(s.root, path.Dir(rel)); err != nil {
			return err
		}
	}
	return nil
}
