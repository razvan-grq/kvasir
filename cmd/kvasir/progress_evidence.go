package main

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/session"
)

func sessionRoleForKind(k model.HandoffKind) session.Role {
	switch k {
	case model.KindImplement:
		return session.RoleImplement
	case model.KindVerify:
		return session.RoleVerify
	case model.KindTiebreak:
		return session.RoleTiebreak
	}
	return session.RoleImplement
}

func findWorkerSession(entries []session.Entry, fam model.FamilyID, stm model.StimulusID, role session.Role, hid model.HandoffID) (session.Entry, bool) {
	for i := range entries {
		e := entries[i]
		if e.Family == fam && e.Stm == stm && e.Role == role && e.HandoffID == hid {
			return e, true
		}
	}
	return session.Entry{}, false
}

func findOwnerSession(entries []session.Entry, fam model.FamilyID, stm model.StimulusID) (session.Entry, bool) {
	for i := range entries {
		e := entries[i]
		if e.Family == fam && e.Stm == stm && e.Role == session.RoleOwner {
			return e, true
		}
	}
	return session.Entry{}, false
}

func entryIsLive(e session.Entry) bool {
	return isPIDAlive(e.ActivePID) || isPIDAlive(e.ChildPID)
}

func liveOrZero(pid int) int {
	if isPIDAlive(pid) {
		return pid
	}
	return 0
}

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer func() { _ = proc.Release() }()
	if runtime.GOOS == "windows" {
		return true
	}
	sigErr := proc.Signal(syscall.Signal(0))
	return sigErr == nil || errors.Is(sigErr, os.ErrPermission) || errors.Is(sigErr, syscall.EPERM)
}

func findLatestWorkerDiagnostic(
	diags []diagRecord,
	fam model.FamilyID,
	stm model.StimulusID,
	hid model.HandoffID,
	round int,
	epoch model.ClaimEpoch,
) (diagRecord, bool) {
	for i := range diags {
		d := &diags[i].diag
		if d.Role == session.RoleOwner || d.Family != fam || d.Stm != stm || d.HandoffID != hid {
			continue
		}
		if (d.Round == 0 || d.Round == round) && d.Epoch == epoch {
			return diags[i], true
		}
	}
	return diagRecord{}, false
}

func findLatestOwnerReviewDiagnostic(
	diags []diagRecord,
	owner model.FamilyID,
	stm model.StimulusID,
	revID model.HandoffID,
	round int,
	epoch model.ClaimEpoch,
) (diagRecord, bool) {
	for i := range diags {
		d := &diags[i].diag
		if d.Role != session.RoleOwner || d.Family != owner || d.Stm != stm || d.HandoffID != revID {
			continue
		}
		if d.Round == round && d.Epoch == epoch {
			return diags[i], true
		}
	}
	return diagRecord{}, false
}

func findLatestCurrentOwnerDiagnostic(env *inspectEnv, stm model.Stimulus, h model.Handoff) (diagRecord, bool) {
	for i := range env.diagnostics {
		rec := &env.diagnostics[i]
		if !matchesOwnerDiagnostic(&rec.diag, stm, h) {
			continue
		}
		if env.events.byStm[stm.ID].TsNs > rec.finishedNs {
			return diagRecord{}, false
		}
		switch rec.diag.BusOutcome {
		case "owner_error", "runner_error", "incomplete_owner_decision":
			return *rec, true
		default:
			return diagRecord{}, false
		}
	}
	return diagRecord{}, false
}

func matchesOwnerDiagnostic(d *session.AttemptDiagnostic, stm model.Stimulus, h model.Handoff) bool {
	if d.Role != session.RoleOwner || d.Family != stm.Owner || d.Stm != stm.ID {
		return false
	}
	// Legacy successes and failures lacked a handoff. An incomplete
	// decision with no handoff belongs to the land decision alone.
	if d.HandoffID == "" && h.ID != "" {
		return d.BusOutcome != "incomplete_owner_decision"
	}
	return d.HandoffID == h.ID && d.Round == h.Round && d.Epoch == h.ClaimEpoch
}

func readEventsSummary(data []byte) eventsSummary {
	out := eventsSummary{byStm: make(map[model.StimulusID]confirmedAction)}
	for line := range strings.Lines(string(data)) {
		if !strings.HasSuffix(line, "\n") {
			break
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var wire model.Event
		if err := json.Unmarshal([]byte(trimmed), &wire); err != nil {
			break
		}
		act := wireToConfirmedAction(wire)
		out.count++
		actCopy := act
		out.last = &actCopy
		if act.Stm != "" {
			out.byStm[act.Stm] = act
		}
	}
	return out
}

func wireToConfirmedAction(w model.Event) confirmedAction {
	act := confirmedAction{
		Seq:        w.Seq,
		TsNs:       w.TsNs,
		Verb:       w.Verb,
		Actor:      w.Actor,
		Stm:        deref(w.Stm),
		HandoffID:  deref(w.HandoffID),
		Kind:       deref(w.Kind),
		Round:      deref(w.Round),
		Epoch:      deref(w.ClaimEpoch),
		FromStatus: string(deref(w.FromStatus)),
		ToStatus:   string(deref(w.ToStatus)),
		Verdict:    deref(w.Verdict),
		Reason:     deref(w.Reason),
	}
	if w.TsNs > 0 {
		act.Timestamp = time.Unix(0, w.TsNs).UTC().Format(time.RFC3339)
	}
	return act
}

// readSessionsReadOnly inspects .kvasir/sessions without creating directories,
// lock files, or rewriting registry.json.
func readSessionsReadOnly(repoDir string) ([]session.Entry, []diagRecord) {
	sessDir := filepath.Join(repoDir, ".kvasir", "sessions")
	root, err := os.OpenRoot(sessDir)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = root.Close() }()

	entries := loadRegistryEntriesRO(root)
	diags := loadDiagnosticsRO(root, sessDir)
	return entries, diags
}

func loadRegistryEntriesRO(root *os.Root) []session.Entry {
	data, err := root.ReadFile("registry.json")
	if err != nil {
		return nil
	}
	var m map[string]session.Entry
	if err := json.Unmarshal(data, &m); err != nil || len(m) == 0 {
		return nil
	}
	out := make([]session.Entry, 0, len(m))
	for _, e := range m {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b session.Entry) int {
		return cmp.Compare(a.Key, b.Key)
	})
	return out
}

func loadDiagnosticsRO(root *os.Root, sessDir string) []diagRecord {
	dirEntries, err := fs.ReadDir(root.FS(), "diagnostics")
	if err != nil {
		return nil
	}
	out := make([]diagRecord, 0, len(dirEntries))
	for _, de := range dirEntries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") || strings.HasPrefix(de.Name(), ".") {
			continue
		}
		raw, err := root.ReadFile("diagnostics/" + de.Name())
		if err != nil {
			continue
		}
		var d session.AttemptDiagnostic
		if err := json.Unmarshal(raw, &d); err != nil {
			continue
		}
		out = append(out, diagRecord{
			diag:       d,
			path:       filepath.Join(sessDir, "diagnostics", de.Name()),
			finishedNs: parseRFC3339Ns(d.FinishedAt, d.StartedAt),
		})
	}
	slices.SortFunc(out, func(a, b diagRecord) int {
		if c := cmp.Compare(b.finishedNs, a.finishedNs); c != 0 {
			return c
		}
		if c := cmp.Compare(b.diag.Attempt, a.diag.Attempt); c != 0 {
			return c
		}
		return cmp.Compare(b.path, a.path)
	})
	return out
}

func parseRFC3339Ns(primary, fallback string) int64 {
	if t, err := time.Parse(time.RFC3339Nano, primary); err == nil {
		return t.UnixNano()
	}
	if t, err := time.Parse(time.RFC3339Nano, fallback); err == nil {
		return t.UnixNano()
	}
	return 0
}

// roContextReader reads .kvasir/context without creating directories or lock files.
type roContextReader struct{ store *brief.Store }

func openROContext(repo string) *roContextReader {
	st, _ := brief.OpenExisting(repo)
	return &roContextReader{st}
}

func (r *roContextReader) close() {
	if r.store != nil {
		_ = r.store.Close()
	}
}

func (r *roContextReader) hasSource(id model.StimulusID) bool {
	if r.store == nil {
		return false
	}
	_, err := r.store.LoadSource(id)
	return err == nil
}

func (r *roContextReader) checkAssignmentBrief(stm model.StimulusID, id model.HandoffID, round int, kind model.HandoffKind) error {
	if r.store == nil {
		return errors.New("shared context unavailable")
	}
	_, _, err := r.store.CheckBriefForAssignment(stm, id, round, kind)
	return err
}

func (r *roContextReader) hasReport(stm model.StimulusID, id model.HandoffID, round int, epoch model.ClaimEpoch, commit model.CommitHash) bool {
	if r.store == nil {
		return false
	}
	_, err := r.store.MatchAcceptedReport(stm, id, round, epoch, commit)
	return err == nil
}

func (r *roContextReader) latestDecision(stm model.StimulusID) (brief.Decision, bool) {
	if r.store != nil {
		ds, err := r.store.LoadDecisions(stm)
		if err == nil && len(ds) > 0 {
			return ds[len(ds)-1], true
		}
	}
	return brief.Decision{}, false
}
