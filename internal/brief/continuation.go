package brief

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/razvan-grq/kvasir/internal/model"
)

var errContinuationReport = errors.New("unconfirmed continuation report")

// CheckContinuationReport compares the operator's fingerprint with the worker's
// original bytes. A pending report is never exposed as an accepted delivery.
// Empty digest explicitly requires no report, for implementation only.
func (s *Store) CheckContinuationReport(h model.Handoff, commit model.CommitHash, digest string) error {
	if !s.sameContextDirectory() {
		return errContinuationReport
	}
	if err := validateReportKey(h.Stm, h.ID, h.Round, h.ClaimEpoch, commit); err != nil {
		return errContinuationReport
	}
	if digest == "" && h.Kind != model.KindImplement {
		return errContinuationReport
	}
	rel := reportRelPath(h.Stm, h.ID, h.Round, h.ClaimEpoch, commit)
	return s.checkReportDirectory(h, rel, commit, digest)
}

func (s *Store) checkReportDirectory(h model.Handoff, rel string, commit model.CommitHash, digest string) error {
	dir := path.Dir(rel)
	for _, part := range []string{string(h.Stm), dir} {
		info, err := s.root.Lstat(part)
		if part == dir && errors.Is(err, fs.ErrNotExist) && digest == "" {
			return nil
		}
		if err != nil || !info.IsDir() {
			return errContinuationReport
		}
	}
	return s.compareClaimReports(h, rel, commit, digest)
}

func (s *Store) compareClaimReports(h model.Handoff, rel string, commit model.CommitHash, digest string) error {
	prefix := fmt.Sprintf("%s-r%d-e%d-", h.ID, h.Round, h.ClaimEpoch)
	entries, err := fs.ReadDir(s.root.FS(), path.Dir(rel))
	if err != nil {
		return errContinuationReport
	}
	found := false
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		if entry.Name() != path.Base(rel) || digest == "" {
			return errContinuationReport
		}
		found = true
	}
	if !found && digest == "" {
		return nil
	}
	data, err := s.readClaimReport(rel)
	if err != nil {
		return errContinuationReport
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != digest {
		return errContinuationReport
	}
	return checkReportContents(data, h, commit)
}

func (s *Store) sameContextDirectory() bool {
	info, err := os.Lstat(s.baseDir)
	if err != nil || !info.IsDir() {
		return false
	}
	root, err := s.root.Stat(".")
	return err == nil && os.SameFile(info, root)
}

func checkReportContents(data []byte, h model.Handoff, commit model.CommitHash) error {
	var report Report
	if json.Unmarshal(data, &report, json.RejectUnknownMembers(true)) != nil || validateReport(report) != nil {
		return errContinuationReport
	}
	if report.Stm != h.Stm || report.HandoffID != h.ID || report.Round != h.Round || report.Epoch != h.ClaimEpoch || report.Commit != commit {
		return errContinuationReport
	}
	return nil
}

func (s *Store) readClaimReport(rel string) ([]byte, error) {
	const limit = 1 << 20
	info, err := s.root.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errContinuationReport
	}
	f, err := s.root.Open(rel)
	if err != nil {
		return nil, errContinuationReport
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errContinuationReport
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, errContinuationReport
	}
	return data, nil
}
