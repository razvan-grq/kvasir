package execution

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"strings"

	"github.com/razvan-grq/kvasir/internal/platform"
)

// WriteCheckReceipt durably persists one immutable version 1 JSON check
// receipt at <repo>/.kvasir/evidence/<id>.json using *os.Root confinement.
// repo must be a trusted primary checkout with an existing .kvasir directory.
// It creates .kvasir/evidence with mode 0700 (on Unix) as needed, tightens
// group/other bits on a pre-existing evidence directory, and writes the file
// with mode 0600 (on Unix) via a synced temp file and atomic hard link so
// readers never see a partial record and duplicate or concurrent writes never
// overwrite an existing receipt (even with identical content).
func WriteCheckReceipt(repo string, r CheckReceipt) error {
	if strings.TrimSpace(repo) == "" {
		return fmt.Errorf("%w: repository path is required", ErrInvalidCheckReceipt)
	}
	if err := validateCheckReceipt(r); err != nil {
		return err
	}
	data, err := json.Marshal(checkReceiptRecord{
		SchemaVersion: evidenceSchemaVersion,
		CheckReceipt:  r,
	})
	if err != nil {
		return fmt.Errorf("%w: unable to encode receipt", ErrInvalidCheckReceipt)
	}
	if len(data) > maxEvidenceBytes {
		return fmt.Errorf("%w: receipt exceeds maximum size", ErrInvalidCheckReceipt)
	}
	finalName := receiptFileName(r.ID)
	return withEvidenceRoot(repo, true, func(evRoot *os.Root) error {
		return writeImmutableEvidence(evRoot, finalName, data)
	})
}

// ReadCheckReceipt reads and strictly validates the immutable check receipt
// stored at <repo>/.kvasir/evidence/<id>.json. It is strictly read-only: it
// never creates, modifies, chmods, or locks repository files. Returned errors
// omit raw file contents, field values, paths, and arbitrary names.
func ReadCheckReceipt(repo, id string) (CheckReceipt, error) {
	if strings.TrimSpace(repo) == "" {
		return CheckReceipt{}, fmt.Errorf("%w: repository path is required", ErrInvalidCheckReceipt)
	}
	if !isValidUUIDv4(id) {
		return CheckReceipt{}, fmt.Errorf("%w: id must be a canonical lowercase uuid v4", ErrInvalidCheckReceipt)
	}
	finalName := receiptFileName(id)
	var out CheckReceipt
	err := withEvidenceRoot(repo, false, func(evRoot *os.Root) error {
		data, err := readEvidenceFile(evRoot, finalName)
		if err != nil {
			return err
		}
		rec, err := decodeCheckReceiptRecord(data)
		if err != nil {
			return err
		}
		if err := validateCheckReceipt(rec); err != nil {
			return err
		}
		if rec.ID != id {
			return fmt.Errorf("%w: receipt id mismatch", ErrInvalidCheckReceipt)
		}
		out = rec
		return nil
	})
	if err != nil {
		return CheckReceipt{}, err
	}
	return out, nil
}

func receiptFileName(id string) string {
	return id + ".json"
}

func withEvidenceRoot(repo string, create bool, fn func(*os.Root) error) error {
	repoRoot, err := os.OpenRoot(repo)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("unable to open repository root: %w", fs.ErrNotExist)
		}
		return errors.New("unable to open repository root")
	}
	defer func() { _ = repoRoot.Close() }()

	kvasirRoot, err := openEvidenceKvasirRoot(repoRoot)
	if err != nil {
		return err
	}
	defer func() { _ = kvasirRoot.Close() }()

	evRoot, err := openEvidenceDirRoot(kvasirRoot, create)
	if err != nil {
		return err
	}
	defer func() { _ = evRoot.Close() }()

	return fn(evRoot)
}

func openEvidenceKvasirRoot(repoRoot *os.Root) (*os.Root, error) {
	info, err := repoRoot.Lstat(kvasirDirName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %w", ErrKvasirNotFound, fs.ErrNotExist)
		}
		return nil, errors.New("unable to inspect kvasir directory")
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: kvasir directory must not be a symlink", ErrInvalidCheckReceipt)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: kvasir path is not a directory", ErrInvalidCheckReceipt)
	}
	kvasirRoot, err := repoRoot.OpenRoot(kvasirDirName)
	if err != nil {
		return nil, errors.New("unable to open kvasir directory")
	}
	return kvasirRoot, nil
}

func openEvidenceDirRoot(kvasirRoot *os.Root, create bool) (*os.Root, error) {
	info, err := statOrCreateEvidenceDir(kvasirRoot, create)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: evidence directory must not be a symlink", ErrInvalidCheckReceipt)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: evidence path is not a directory", ErrInvalidCheckReceipt)
	}
	evRoot, err := kvasirRoot.OpenRoot(evidenceDirName)
	if err != nil {
		return nil, errors.New("unable to open evidence directory")
	}
	if create {
		if err := tightenEvidenceDirPerm(evRoot); err != nil {
			_ = evRoot.Close()
			return nil, err
		}
	}
	return evRoot, nil
}

func statOrCreateEvidenceDir(kvasirRoot *os.Root, create bool) (fs.FileInfo, error) {
	info, err := kvasirRoot.Lstat(evidenceDirName)
	if errors.Is(err, fs.ErrNotExist) {
		if !create {
			return nil, fmt.Errorf("%w: %w", ErrCheckReceiptNotFound, fs.ErrNotExist)
		}
		if mkErr := kvasirRoot.Mkdir(evidenceDirName, 0o700); mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
			return nil, errors.New("unable to create evidence directory")
		}
		info, err = kvasirRoot.Lstat(evidenceDirName)
	}
	if err != nil {
		return nil, errors.New("unable to inspect evidence directory")
	}
	return info, nil
}

func tightenEvidenceDirPerm(evRoot *os.Root) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := evRoot.Open(".")
	if err != nil {
		return errors.New("unable to open evidence directory")
	}
	defer func() { _ = d.Close() }()
	info, err := d.Stat()
	if err != nil {
		return errors.New("unable to inspect evidence directory")
	}
	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	if err := d.Chmod(info.Mode().Perm() &^ 0o077); err != nil {
		return errors.New("unable to tighten evidence directory permissions")
	}
	return nil
}

func writeImmutableEvidence(evRoot *os.Root, finalName string, data []byte) error {
	if err := ensureEvidenceAbsent(evRoot, finalName); err != nil {
		return err
	}
	tmpName, err := tempFileName(finalName)
	if err != nil {
		return errors.New("unable to generate temporary receipt name")
	}
	if err := writeEvidenceTempFile(evRoot, tmpName, data); err != nil {
		return err
	}
	return publishEvidenceTempFile(evRoot, tmpName, finalName)
}

func ensureEvidenceAbsent(evRoot *os.Root, finalName string) error {
	_, err := evRoot.Lstat(finalName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: unable to inspect receipt path", ErrInvalidCheckReceipt)
	}
	return fmt.Errorf("%w: %w", ErrCheckReceiptExists, fs.ErrExist)
}

func writeEvidenceTempFile(evRoot *os.Root, tmpName string, data []byte) error {
	f, err := evRoot.OpenFile(tmpName, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return errors.New("unable to create temporary receipt file")
	}
	if err := writeAndSyncFile(f, data, "receipt"); err != nil {
		_ = evRoot.Remove(tmpName)
		return errors.New("unable to write temporary receipt file")
	}
	return nil
}

func publishEvidenceTempFile(evRoot *os.Root, tmpName, finalName string) error {
	linkErr := evRoot.Link(tmpName, finalName)
	rmErr := evRoot.Remove(tmpName)
	if linkErr != nil {
		if errors.Is(linkErr, fs.ErrExist) {
			return fmt.Errorf("%w: %w", ErrCheckReceiptExists, fs.ErrExist)
		}
		return errors.New("unable to publish check receipt")
	}
	if rmErr != nil {
		return errors.New("unable to clean up temporary receipt file")
	}
	if err := platform.SyncDir(evRoot, "."); err != nil {
		return errors.New("unable to sync evidence directory")
	}
	return nil
}

func readEvidenceFile(evRoot *os.Root, name string) ([]byte, error) {
	info, err := evRoot.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %w", ErrCheckReceiptNotFound, fs.ErrNotExist)
		}
		return nil, fmt.Errorf("%w: unable to inspect receipt file", ErrInvalidCheckReceipt)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: receipt file must not be a symlink", ErrInvalidCheckReceipt)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: receipt path is not a regular file", ErrInvalidCheckReceipt)
	}
	return readOpenedEvidenceFile(evRoot, name)
}

func readOpenedEvidenceFile(evRoot *os.Root, name string) ([]byte, error) {
	f, err := evRoot.Open(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %w", ErrCheckReceiptNotFound, fs.ErrNotExist)
		}
		return nil, fmt.Errorf("%w: unable to open receipt file", ErrInvalidCheckReceipt)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: unable to inspect opened receipt file", ErrInvalidCheckReceipt)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: receipt path is not a regular file", ErrInvalidCheckReceipt)
	}
	if info.Size() > maxEvidenceBytes {
		return nil, fmt.Errorf("%w: receipt exceeds maximum size", ErrInvalidCheckReceipt)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxEvidenceBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: unable to read receipt file", ErrInvalidCheckReceipt)
	}
	if len(data) > maxEvidenceBytes {
		return nil, fmt.Errorf("%w: receipt exceeds maximum size", ErrInvalidCheckReceipt)
	}
	return data, nil
}
