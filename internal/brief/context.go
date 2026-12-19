// Package brief manages adapter-owned shared context under <primaryRepo>/.kvasir/context/<stm>/.
// It stores source snapshots, handoff briefs, delivery reports, and explicit decisions using
// atomic *os.Root-confined writes that preserve revisions and confer ZERO bus authority.
// Context lives outside `kvasir doctor` validation and `kvasir prune` cleanup.
package brief

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

// EnvContextDir is passed to every worker in every worktree pointing at the primary repo context dir.
const EnvContextDir = "KVASIR_CONTEXT_DIR"

// SourceSnapshot records untrusted external source material plus the owner's objective.
type SourceSnapshot struct {
	Stm               model.StimulusID `json:"stm"`
	Revision          int              `json:"revision"`
	Provenance        string           `json:"provenance"`
	ExternalText      string           `json:"external_text"`
	UntrustedEvidence bool             `json:"untrusted_evidence"`
	OwnerObjective    string           `json:"owner_objective"`
	Constraints       []string         `json:"constraints"`
	AcceptanceCases   []string         `json:"acceptance_cases"`
	SkillRefs         []string         `json:"skill_refs"`
	PublishedAtNs     int64            `json:"published_at_ns"`
}

// ReworkPointer points a rework round to the specific rejection findings and test/commit.
type ReworkPointer struct {
	FindingIDs       []string         `json:"finding_ids"`
	ReproducerCommit model.CommitHash `json:"reproducer_commit,omitzero"`
	FailingTest      string           `json:"failing_test,omitzero"`
	Summary          string           `json:"summary"`
}

// Brief describes one handoff assignment bound to a specific source ObjectiveRevision.
type Brief struct {
	Stm               model.StimulusID  `json:"stm"`
	HandoffID         model.HandoffID   `json:"handoff_id"`
	Round             int               `json:"round"`
	Version           int               `json:"version"`
	ObjectiveRevision int               `json:"objective_revision"`
	Kind              model.HandoffKind `json:"kind"`
	Assignment        string            `json:"assignment"`
	Deliverables      []string          `json:"deliverables"`
	AcceptanceCases   []string          `json:"acceptance_cases"`
	Rework            *ReworkPointer    `json:"rework,omitzero"`
	PublishedAtNs     int64             `json:"published_at_ns"`
}

// FindingNote captures structured evidence for a report finding.
type FindingNote struct {
	ID         string `json:"id"`
	Expected   string `json:"expected"`
	Reproducer string `json:"reproducer"`
	Summary    string `json:"summary"`
}

// Report captures a worker's delivery report keyed strictly by (handoff, round, epoch, commit).
type Report struct {
	Stm           model.StimulusID `json:"stm"`
	HandoffID     model.HandoffID  `json:"handoff_id"`
	Round         int              `json:"round"`
	Epoch         model.ClaimEpoch `json:"epoch"`
	Commit        model.CommitHash `json:"commit"`
	Rationale     string           `json:"rationale"`
	TestsRun      []string         `json:"tests_run"`
	Results       string           `json:"results"`
	Uncertainties []string         `json:"uncertainties"`
	Findings      []FindingNote    `json:"findings"`
	PublishedAtNs int64            `json:"published_at_ns"`
}

// Decision records an explicit owner or operator decision for a stimulus.
type Decision struct {
	Stm        model.StimulusID `json:"stm"`
	Actor      model.Actor      `json:"actor"`
	Summary    string           `json:"summary"`
	Ref        string           `json:"ref,omitzero"`
	RecordedAt int64            `json:"recorded_at_ns"`
}

// ReviewPromptContext intentionally omits implementation rationale so reviewers and
// tiebreakers assess source and acceptance cases independently first.
type ReviewPromptContext struct {
	Source          SourceSnapshot   `json:"source"`
	Brief           Brief            `json:"brief"`
	DeliveredCommit model.CommitHash `json:"delivered_commit"`
	Decisions       []Decision       `json:"decisions"`
}

// Store provides *os.Root-confined atomic access to <primaryRepo>/.kvasir/context/.
type Store struct {
	baseDir string
	root    *os.Root
}

// Open opens or creates <primaryRepo>/.kvasir/context/.
func Open(primaryRepo string) (*Store, error) {
	baseDir := filepath.Join(primaryRepo, ".kvasir", "context")
	abs, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, fmt.Errorf("resolve context dir: %w", err)
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("create context dir %s: %w", abs, err)
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("open context root %s: %w", abs, err)
	}
	return &Store{baseDir: abs, root: root}, nil
}

// Close releases the underlying *os.Root handle.
func (s *Store) Close() error {
	return s.root.Close()
}

// StimulusDir returns the absolute path <primaryRepo>/.kvasir/context/<stm> for KVASIR_CONTEXT_DIR.
func (s *Store) StimulusDir(stm model.StimulusID) (string, error) {
	if err := validateSeg("stimulus", string(stm)); err != nil {
		return "", err
	}
	return filepath.Join(s.baseDir, string(stm)), nil
}

// PublishSource atomically writes source.json and archives its revision.
func (s *Store) PublishSource(src SourceSnapshot) (SourceSnapshot, error) {
	if err := validateSource(src); err != nil {
		return SourceSnapshot{}, err
	}
	if err := s.ensureStmDirs(src.Stm); err != nil {
		return SourceSnapshot{}, err
	}
	cur, err := s.LoadSource(src.Stm)
	switch {
	case err == nil:
		src.Revision = cur.Revision + 1
	case !errors.Is(err, fs.ErrNotExist):
		return SourceSnapshot{}, err
	default:
		src.Revision = 1
	}
	src.UntrustedEvidence = true
	src.PublishedAtNs = time.Now().UTC().UnixNano()
	revPath := path.Join(string(src.Stm), "revisions", fmt.Sprintf("source-r%d.json", src.Revision))
	curPath := path.Join(string(src.Stm), "source.json")
	if err := s.writeAtomicJSON(revPath, src); err != nil {
		return SourceSnapshot{}, err
	}
	if err := s.writeAtomicJSON(curPath, src); err != nil {
		return SourceSnapshot{}, err
	}
	return src, nil
}

// LoadSource reads the latest source.json for stm.
func (s *Store) LoadSource(stm model.StimulusID) (SourceSnapshot, error) {
	if err := validateSeg("stimulus", string(stm)); err != nil {
		return SourceSnapshot{}, err
	}
	var src SourceSnapshot
	if err := s.readJSON(path.Join(string(stm), "source.json"), &src); err != nil {
		return SourceSnapshot{}, err
	}
	return src, nil
}

// PublishBrief validates consistency with the latest source snapshot, writes the brief atomically,
// and preserves previous versions under revisions/.
func (s *Store) PublishBrief(b Brief) (Brief, error) {
	if err := validateBrief(b); err != nil {
		return Brief{}, err
	}
	src, err := s.LoadSource(b.Stm)
	if err != nil {
		return Brief{}, fmt.Errorf("missing source snapshot for %s: %w", b.Stm, err)
	}
	if b.ObjectiveRevision == 0 {
		b.ObjectiveRevision = src.Revision
	}
	if b.ObjectiveRevision != src.Revision {
		return Brief{}, fmt.Errorf("brief objective_revision %d does not match source revision %d", b.ObjectiveRevision, src.Revision)
	}
	if err := s.ensureStmDirs(b.Stm); err != nil {
		return Brief{}, err
	}
	existing, err := s.LoadBrief(b.Stm, b.HandoffID, b.Round)
	switch {
	case err == nil:
		b.Version = existing.Version + 1
	case !errors.Is(err, fs.ErrNotExist):
		return Brief{}, err
	default:
		b.Version = 1
	}
	b.PublishedAtNs = time.Now().UTC().UnixNano()
	revPath := path.Join(string(b.Stm), "revisions", fmt.Sprintf("brief-%s-r%d-v%d.json", b.HandoffID, b.Round, b.Version))
	curPath := briefRelPath(b.Stm, b.HandoffID, b.Round)
	if err := s.writeAtomicJSON(revPath, b); err != nil {
		return Brief{}, err
	}
	if err := s.writeAtomicJSON(curPath, b); err != nil {
		return Brief{}, err
	}
	return b, nil
}

// LoadBrief reads the current brief for (stm, handoffID, round).
func (s *Store) LoadBrief(stm model.StimulusID, hid model.HandoffID, round int) (Brief, error) {
	if err := validateSeg("stimulus", string(stm)); err != nil {
		return Brief{}, err
	}
	if err := validateSeg("handoff", string(hid)); err != nil {
		return Brief{}, err
	}
	var b Brief
	if err := s.readJSON(briefRelPath(stm, hid, round), &b); err != nil {
		return Brief{}, err
	}
	return b, nil
}

// CheckBriefForWork verifies source and brief exist and agree on objective revision before work starts.
func (s *Store) CheckBriefForWork(stm model.StimulusID, hid model.HandoffID, round int) (SourceSnapshot, Brief, error) {
	src, err := s.LoadSource(stm)
	if err != nil {
		return SourceSnapshot{}, Brief{}, fmt.Errorf("context check failed: missing source.json for %s: %w", stm, err)
	}
	b, err := s.LoadBrief(stm, hid, round)
	if err != nil {
		return SourceSnapshot{}, Brief{}, fmt.Errorf("context check failed: missing brief for %s round %d: %w", hid, round, err)
	}
	if b.ObjectiveRevision != src.Revision {
		return SourceSnapshot{}, Brief{}, fmt.Errorf("context check failed: brief objective_revision %d != source revision %d", b.ObjectiveRevision, src.Revision)
	}
	return src, b, nil
}

// PublishReport atomically writes a delivery report keyed by (handoff, round, epoch, commit).
func (s *Store) PublishReport(r Report) (Report, error) {
	if err := validateReport(r); err != nil {
		return Report{}, err
	}
	if err := s.ensureStmDirs(r.Stm); err != nil {
		return Report{}, err
	}
	r.PublishedAtNs = time.Now().UTC().UnixNano()
	if err := s.writeAtomicJSON(reportRelPath(r.Stm, r.HandoffID, r.Round, r.Epoch, r.Commit), r); err != nil {
		return Report{}, err
	}
	return r, nil
}

// MatchAcceptedReport loads ONLY the report matching the accepted bus delivery tuple.
// Missing or mismatched tuples return an error so stale reports are never consumed.
func (s *Store) MatchAcceptedReport(stm model.StimulusID, hid model.HandoffID, round int, epoch model.ClaimEpoch, commit model.CommitHash) (Report, error) {
	if err := validateReportKey(stm, hid, round, epoch, commit); err != nil {
		return Report{}, err
	}
	var r Report
	if err := s.readJSON(reportRelPath(stm, hid, round, epoch, commit), &r); err != nil {
		return Report{}, fmt.Errorf("no matching report for (%s, r%d, e%d, %s): %w", hid, round, epoch, commit, err)
	}
	if r.HandoffID != hid || r.Round != round || r.Epoch != epoch || r.Commit != commit {
		return Report{}, fmt.Errorf("report tuple mismatch for %s", hid)
	}
	return r, nil
}

// BuildReviewPromptContext builds initial review/tiebreak context WITHOUT implementation rationale.
func (s *Store) BuildReviewPromptContext(stm model.StimulusID, hid model.HandoffID, round int, deliveredCommit model.CommitHash) (ReviewPromptContext, error) {
	src, b, err := s.CheckBriefForWork(stm, hid, round)
	if err != nil {
		return ReviewPromptContext{}, err
	}
	decisions, err := s.LoadDecisions(stm)
	if err != nil {
		return ReviewPromptContext{}, err
	}
	return ReviewPromptContext{
		Source:          src,
		Brief:           b,
		DeliveredCommit: deliveredCommit,
		Decisions:       decisions,
	}, nil
}

// AppendDecision appends an explicit owner/operator decision to decisions.jsonl (fsynced).
func (s *Store) AppendDecision(d Decision) error {
	if err := validateSeg("stimulus", string(d.Stm)); err != nil {
		return err
	}
	if d.Actor == "" || strings.TrimSpace(d.Summary) == "" {
		return errors.New("decision actor and summary are required")
	}
	if err := s.ensureStmDirs(d.Stm); err != nil {
		return err
	}
	d.RecordedAt = time.Now().UTC().UnixNano()
	line, err := json.Marshal(d)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	rel := path.Join(string(d.Stm), "decisions.jsonl")
	f, err := s.root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// LoadDecisions returns all recorded decisions for stm.
func (s *Store) LoadDecisions(stm model.StimulusID) ([]Decision, error) {
	if err := validateSeg("stimulus", string(stm)); err != nil {
		return nil, err
	}
	data, err := s.root.ReadFile(path.Join(string(stm), "decisions.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Decision
	for line := range strings.Lines(string(data)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var d Decision
		if err := json.Unmarshal([]byte(trimmed), &d); err != nil {
			return nil, fmt.Errorf("parse decision: %w", err)
		}
		out = append(out, d)
	}
	return out, nil
}

func (s *Store) ensureStmDirs(stm model.StimulusID) error {
	for _, sub := range []string{"", "revisions", "briefs", "reports"} {
		rel := string(stm)
		if sub != "" {
			rel = path.Join(rel, sub)
		}
		if err := s.root.MkdirAll(rel, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) writeAtomicJSON(relPath string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dir := path.Dir(relPath)
	base := path.Base(relPath)
	tmp := path.Join(dir, fmt.Sprintf(".%s.%d.tmp", base, time.Now().UnixNano()))
	f, err := s.root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = s.root.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = s.root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = s.root.Remove(tmp)
		return err
	}
	if err := s.root.Rename(tmp, relPath); err != nil {
		_ = s.root.Remove(tmp)
		return err
	}
	return nil
}

func (s *Store) readJSON(relPath string, dst any) error {
	data, err := s.root.ReadFile(relPath)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

func briefRelPath(stm model.StimulusID, hid model.HandoffID, round int) string {
	return path.Join(string(stm), "briefs", fmt.Sprintf("%s-r%d.json", hid, round))
}

func reportRelPath(stm model.StimulusID, hid model.HandoffID, round int, epoch model.ClaimEpoch, commit model.CommitHash) string {
	return path.Join(string(stm), "reports", fmt.Sprintf("%s-r%d-e%d-%s.json", hid, round, epoch, commit))
}

func validateSeg(kind, s string) error {
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, ".") || strings.ContainsAny(s, "/\\\x00") {
		return fmt.Errorf("invalid %s segment %q", kind, s)
	}
	return nil
}

func validateSource(src SourceSnapshot) error {
	if err := validateSeg("stimulus", string(src.Stm)); err != nil {
		return err
	}
	if strings.TrimSpace(src.Provenance) == "" || strings.TrimSpace(src.OwnerObjective) == "" {
		return errors.New("source provenance and owner_objective are required")
	}
	if len(src.AcceptanceCases) == 0 {
		return errors.New("source acceptance_cases must not be empty")
	}
	return nil
}

func validateBrief(b Brief) error {
	if err := validateSeg("stimulus", string(b.Stm)); err != nil {
		return err
	}
	if err := validateSeg("handoff", string(b.HandoffID)); err != nil {
		return err
	}
	if b.Round < 1 || !b.Kind.Valid() || strings.TrimSpace(b.Assignment) == "" {
		return errors.New("brief requires round >= 1, valid kind, and non-empty assignment")
	}
	return nil
}

func validateReport(r Report) error {
	if err := validateReportKey(r.Stm, r.HandoffID, r.Round, r.Epoch, r.Commit); err != nil {
		return err
	}
	if strings.TrimSpace(r.Rationale) == "" || strings.TrimSpace(r.Results) == "" {
		return errors.New("report rationale and results are required")
	}
	return nil
}

func validateReportKey(stm model.StimulusID, hid model.HandoffID, round int, epoch model.ClaimEpoch, commit model.CommitHash) error {
	if err := validateSeg("stimulus", string(stm)); err != nil {
		return err
	}
	if err := validateSeg("handoff", string(hid)); err != nil {
		return err
	}
	if round < 1 || epoch < 1 {
		return errors.New("report requires round >= 1 and epoch >= 1")
	}
	return validateSeg("commit", string(commit))
}
