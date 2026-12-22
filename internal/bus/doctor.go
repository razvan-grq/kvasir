package bus

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/razvan-grq/kvasir/internal/model"
)

// Diagnose validates events.jsonl (KV-25) and compares the replayed facts with the saved
// records under one bus.lock hold, so concurrent writers cannot cause a false mismatch.
// It returns that snapshot and the event count. Drift is a KindConflict error naming every
// mismatch and is never repaired. Beyond the usual recovery on entering bus.lock,
// Diagnose writes nothing.
func (b *Bus) Diagnose(ctx context.Context) (Snapshot, int, error) {
	var snap Snapshot
	var count int
	err := b.withBusLock(ctx, func() error {
		var err error
		snap, err = b.store.snapshot()
		if err != nil {
			return err
		}
		ts, err := b.store.replayEvents()
		if err != nil {
			return err
		}
		count = int(ts.lastSeq())
		files, err := b.store.listHandoffFiles()
		if err != nil {
			return err
		}
		misfiled, err := b.store.misfiledRecords(snap)
		if err != nil {
			return err
		}
		unlisted, err := b.store.unlistedDrift()
		if err != nil {
			return err
		}
		drift := slices.Concat(ts.busDrift(snap.Bus), ts.stimulusDrift(snap.Stimuli), ts.handoffDrift(files), misfiled, unlisted)
		if len(drift) > 0 {
			return errConflict("KV-25", "saved bus state does not match events.jsonl: %s", strings.Join(drift, "; "))
		}
		return nil
	})
	return snap, count, err
}

// replayEvents validates events.jsonl under bus.lock. A missing file is an empty trace.
func (s *store) replayEvents() (*traceState, error) {
	if _, err := s.eventTail(false); err != nil {
		return nil, err
	}
	f, err := s.root.Open(eventsFileName)
	if errors.Is(err, fs.ErrNotExist) {
		return replayTrace(strings.NewReader(""))
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return replayTrace(f)
}

// busDrift skips mode for an empty trace, because init records no event.
func (ts *traceState) busDrift(saved model.Bus) []string {
	var drift []string
	if saved.Seq != ts.lastSeq() {
		drift = append(drift, fmt.Sprintf("bus.json seq is %d, last event is %d", saved.Seq, ts.lastSeq()))
	}
	if ts.mode != "" && saved.Mode != ts.mode {
		drift = append(drift, fmt.Sprintf("bus.json mode is %q, events give %q", saved.Mode, ts.mode))
	}
	return drift
}

func (ts *traceState) stimulusDrift(saved []model.Stimulus) []string {
	statuses := make([]savedStatus[model.StimulusID], 0, len(saved))
	for i := range saved {
		statuses = append(statuses, savedStatus[model.StimulusID]{saved[i].ID, model.EventStatus(saved[i].Status)})
	}
	return statusDrift("stimulus", ts.stimuli, statuses)
}

// handoffFile is a handoff record and the directory that holds it.
type handoffFile struct {
	model.Handoff
	dir string
}

// listHandoffFiles returns every record in handoffs/ and dlq/. Snapshot drops a handoffs/
// record when dlq/ has the same ID, which would hide drift. Recovery has already finished
// any interrupted move, so a second copy here is not a crash leftover. Records that only
// a lookup by ID can reach are included.
func (s *store) listHandoffFiles() ([]handoffFile, error) {
	var files []handoffFile
	for _, dir := range []string{handoffsDir, dlqDir} {
		records, err := s.listHandoffsIn(dir)
		if err != nil {
			return nil, err
		}
		for i := range records {
			files = append(files, handoffFile{records[i], dir})
		}
		names, err := s.unlistedFiles(dir)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			var h model.Handoff
			if err := s.readJSON(name, &h); err != nil {
				return nil, fmt.Errorf("read %s: %w", name, err)
			}
			files = append(files, handoffFile{h, dir})
		}
	}
	return files, nil
}

// unlistedFiles returns records in dir that the *.json listing skips but a lookup by ID
// opens. On a case-insensitive volume H-1.JSON is one, because H-1.json resolves to it.
func (s *store) unlistedFiles(dir string) ([]string, error) {
	entries, err := fs.ReadDir(s.root.FS(), dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		ext := path.Ext(entry.Name())
		if ext == ".json" || !strings.EqualFold(ext, ".json") || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		name := path.Join(dir, entry.Name())
		same, err := s.sameFile(name, strings.TrimSuffix(name, ext)+".json")
		if err != nil {
			return nil, err
		}
		if same {
			names = append(names, name)
		}
	}
	return names, nil
}

// sameFile reports whether both names open one file. A missing file matches nothing.
func (s *store) sameFile(a, b string) (bool, error) {
	infoA, errA := s.root.Stat(a)
	infoB, errB := s.root.Stat(b)
	if errors.Is(errA, fs.ErrNotExist) || errors.Is(errB, fs.ErrNotExist) {
		return false, nil
	}
	if err := errors.Join(errA, errB); err != nil {
		return false, err
	}
	return os.SameFile(infoA, infoB), nil
}

// unlistedDrift reports every unlisted file. Even a lone copy is drift, because verbs
// that list records cannot see it.
func (s *store) unlistedDrift() ([]string, error) {
	var drift []string
	for _, dir := range []string{stimuliDir, handoffsDir, dlqDir} {
		names, err := s.unlistedFiles(dir)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			drift = append(drift, name+" is opened by ID but skipped by listing")
		}
	}
	return drift, nil
}

// handoffHome is the directory txnRecord.putHandoff uses for status.
func handoffHome(status model.EventStatus) string {
	if status == model.EventStatus(model.HandoffDLQ) {
		return dlqDir
	}
	return handoffsDir
}

func (ts *traceState) handoffDrift(saved []handoffFile) []string {
	statuses := make([]savedStatus[model.HandoffID], 0, len(saved))
	var fields []string
	for i := range saved {
		h := &saved[i]
		statuses = append(statuses, savedStatus[model.HandoffID]{h.ID, model.EventStatus(h.Status)})
		status, known := ts.handoffs[h.ID]
		if !known {
			continue
		}
		if home := handoffHome(status); h.dir != home {
			fields = append(fields, fmt.Sprintf("handoff %q is in %s/, events place it in %s/", h.ID, h.dir, home))
		}
		if h.Stm != ts.parents[h.ID] {
			fields = append(fields, fmt.Sprintf("handoff %q belongs to stimulus %q, events give %q", h.ID, h.Stm, ts.parents[h.ID]))
		}
		if h.ClaimEpoch != ts.epochs[h.ID] {
			fields = append(fields, fmt.Sprintf("handoff %q claim_epoch is %d, events give %d", h.ID, h.ClaimEpoch, ts.epochs[h.ID]))
		}
	}
	return append(statusDrift("handoff", ts.handoffs, statuses), fields...)
}

type savedStatus[ID ~string] struct {
	id     ID
	status model.EventStatus
}

// statusDrift reports extra, repeated and mismatched records in saved order, then
// missing ones by ID.
func statusDrift[ID ~string](kind string, replayed map[ID]model.EventStatus, saved []savedStatus[ID]) []string {
	var drift []string
	seen := make(map[ID]bool, len(saved))
	for _, rec := range saved {
		if seen[rec.id] {
			drift = append(drift, fmt.Sprintf("%s %q is saved more than once", kind, rec.id))
		}
		want, known := replayed[rec.id]
		if !known {
			drift = append(drift, fmt.Sprintf("%s %q is saved but has no event", kind, rec.id))
		} else if rec.status != want {
			drift = append(drift, fmt.Sprintf("%s %q is %q, events give %q", kind, rec.id, rec.status, want))
		}
		seen[rec.id] = true
	}
	for _, id := range slices.Sorted(maps.Keys(replayed)) {
		if !seen[id] {
			drift = append(drift, fmt.Sprintf("%s %q has events but no saved record", kind, id))
		}
	}
	return drift
}

// misfiledRecords finds records stored under another ID's filename. Listing accepts
// them, but every verb that loads by ID would miss them or read the wrong record.
func (s *store) misfiledRecords(snap Snapshot) ([]string, error) {
	var drift []string
	for i := range snap.Stimuli {
		id := snap.Stimuli[i].ID
		got, err := s.loadStimulus(id)
		if err != nil && !IsKind(err, KindNotFound) {
			return nil, err
		}
		if got.ID != id {
			drift = append(drift, fmt.Sprintf("stimulus %q is not saved under its own filename", id))
		}
	}
	for i := range snap.Handoffs {
		id := snap.Handoffs[i].ID
		got, err := s.loadHandoff(id)
		if err != nil && !IsKind(err, KindNotFound) {
			return nil, err
		}
		if got.ID != id {
			drift = append(drift, fmt.Sprintf("handoff %q is not saved under its own filename", id))
		}
	}
	return drift, nil
}
