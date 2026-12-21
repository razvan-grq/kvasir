// Package execution persists durable, immutable provider attempt start records
// under <repo>/.kvasir/executions/ using *os.Root confinement.
package execution

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"strconv"
	"strings"
)

const (
	kvasirDirName     = ".kvasir"
	executionsDirName = "executions"
	schemaVersion     = 1
)

// ErrStartExists is returned when a start record for the same invocation and
// attempt already exists. Existing records are never overwritten.
var ErrStartExists = errors.New("execution start already exists")

// Start holds the typed metadata persisted before launching a provider attempt.
// Handoff fields (HandoffID, Round, Epoch) may be zero for owner invocations.
type Start struct {
	InvocationID   string `json:"invocation_id"`
	Attempt        int    `json:"attempt"`
	StartedAtNS    int64  `json:"started_at_ns"`
	Family         string `json:"family"`
	Role           string `json:"role"`
	Stm            string `json:"stm"`
	HandoffID      string `json:"handoff_id"`
	Round          int    `json:"round"`
	Epoch          uint64 `json:"epoch"`
	RequestedModel string `json:"requested_model"`
	Effort         string `json:"effort"`
}

type startRecord struct {
	SchemaVersion int `json:"schema_version"`
	Start
}

// WriteStart durably publishes one immutable JSON start record at
// <repo>/.kvasir/executions/<invocation_id>-a<attempt>.start.json.
// repo must be a trusted primary checkout with an existing .kvasir directory.
// It creates .kvasir/executions with mode 0700 (on Unix) as needed and writes
// the record file with mode 0600 (on Unix). Publication uses a flushed temp
// file and atomic hard link so readers never observe a partial final path and
// duplicate or concurrent writes never overwrite an existing record.
func WriteStart(repo string, s Start) error {
	if err := validateStart(repo, s); err != nil {
		return err
	}
	data, err := json.Marshal(startRecord{SchemaVersion: schemaVersion, Start: s})
	if err != nil {
		return fmt.Errorf("marshal execution start: %w", err)
	}
	finalName := startFileName(s.InvocationID, s.Attempt)
	return writeImmutable(repo, finalName, data)
}

func validateStart(repo string, s Start) error {
	if strings.TrimSpace(repo) == "" {
		return errors.New("repository path is required")
	}
	if !isValidUUIDv4(s.InvocationID) {
		return fmt.Errorf("invalid invocation_id %q: must be canonical lowercase UUID v4", s.InvocationID)
	}
	if s.Attempt < 1 {
		return fmt.Errorf("invalid attempt %d: must be positive", s.Attempt)
	}
	if s.StartedAtNS <= 0 {
		return fmt.Errorf("invalid started_at_ns %d: must be positive Unix nanoseconds", s.StartedAtNS)
	}
	if s.Round < 0 {
		return fmt.Errorf("invalid round %d: must not be negative", s.Round)
	}
	return nil
}

func isValidUUIDv4(id string) bool {
	if len(id) != 36 || id[14] != '4' || !isUUIDVariant(id[19]) {
		return false
	}
	for i := range len(id) {
		if isUUIDHyphenPos(i) {
			if id[i] != '-' {
				return false
			}
			continue
		}
		if !isLowerHex(id[i]) {
			return false
		}
	}
	return true
}

func isUUIDHyphenPos(i int) bool {
	return i == 8 || i == 13 || i == 18 || i == 23
}

func isUUIDVariant(c byte) bool {
	return c == '8' || c == '9' || c == 'a' || c == 'b'
}

func isLowerHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
}

func startFileName(invocationID string, attempt int) string {
	var b strings.Builder
	b.Grow(len(invocationID) + len("-a.start.json") + 20)
	b.WriteString(invocationID)
	b.WriteString("-a")
	b.WriteString(strconv.Itoa(attempt))
	b.WriteString(".start.json")
	return b.String()
}

func writeImmutable(repo, finalName string, data []byte) error {
	repoRoot, err := os.OpenRoot(repo)
	if err != nil {
		return fmt.Errorf("open repository root: %w", err)
	}
	defer func() { _ = repoRoot.Close() }()

	kvasirRoot, err := repoRoot.OpenRoot(kvasirDirName)
	if err != nil {
		return fmt.Errorf("open %s root: %w", kvasirDirName, err)
	}
	defer func() { _ = kvasirRoot.Close() }()

	execRoot, err := openExecutionsRoot(kvasirRoot)
	if err != nil {
		return err
	}
	defer func() { _ = execRoot.Close() }()

	if err := ensureAbsent(execRoot, finalName); err != nil {
		return err
	}
	tmpName, err := tempFileName(finalName)
	if err != nil {
		return fmt.Errorf("generate temp filename: %w", err)
	}
	if err := writeTempFile(execRoot, tmpName, data); err != nil {
		return err
	}
	return publishTempFile(execRoot, tmpName, finalName)
}

func openExecutionsRoot(kvasirRoot *os.Root) (*os.Root, error) {
	info, err := kvasirRoot.Lstat(executionsDirName)
	if errors.Is(err, fs.ErrNotExist) {
		if mkErr := kvasirRoot.Mkdir(executionsDirName, 0o700); mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
			return nil, fmt.Errorf("create %s dir: %w", executionsDirName, mkErr)
		}
		info, err = kvasirRoot.Lstat(executionsDirName)
	}
	if err != nil {
		return nil, fmt.Errorf("stat %s dir: %w", executionsDirName, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s directory must not be a symlink", executionsDirName)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s path is not a directory", executionsDirName)
	}
	execRoot, err := kvasirRoot.OpenRoot(executionsDirName)
	if err != nil {
		return nil, fmt.Errorf("open %s root: %w", executionsDirName, err)
	}
	if err := tightenDirPerm(execRoot); err != nil {
		_ = execRoot.Close()
		return nil, err
	}
	return execRoot, nil
}

// tightenDirPerm clears group and other permission bits on a pre-existing
// executions directory without adding owner bits (so read-only directories
// stay read-only). Operating on the open directory fd avoids symlink races.
func tightenDirPerm(execRoot *os.Root) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := execRoot.Open(".")
	if err != nil {
		return fmt.Errorf("open %s dir: %w", executionsDirName, err)
	}
	defer func() { _ = d.Close() }()
	info, err := d.Stat()
	if err != nil {
		return fmt.Errorf("stat %s dir: %w", executionsDirName, err)
	}
	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	return d.Chmod(info.Mode().Perm() &^ 0o077)
}

func ensureAbsent(execRoot *os.Root, finalName string) error {
	_, err := execRoot.Lstat(finalName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat start record %s: %w", finalName, err)
	}
	return fmt.Errorf("%w: %s: %w", ErrStartExists, finalName, fs.ErrExist)
}

func tempFileName(finalName string) (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return "." + finalName + "." + hex.EncodeToString(nonce[:]) + ".tmp", nil
}

func writeTempFile(execRoot *os.Root, tmpName string, data []byte) error {
	f, err := execRoot.OpenFile(tmpName, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create temp start file: %w", err)
	}
	if err := writeAndSyncFile(f, data); err != nil {
		_ = execRoot.Remove(tmpName)
		return err
	}
	return nil
}

func writeAndSyncFile(f *os.File, data []byte) error {
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp start file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp start file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp start file: %w", err)
	}
	return nil
}

// publishTempFile uses hard-link creation rather than rename so an existing
// final path is never replaced. Requires a filesystem supporting hard links.
func publishTempFile(execRoot *os.Root, tmpName, finalName string) error {
	linkErr := execRoot.Link(tmpName, finalName)
	rmErr := execRoot.Remove(tmpName)
	if linkErr != nil {
		if errors.Is(linkErr, fs.ErrExist) {
			return fmt.Errorf("%w: %s: %w", ErrStartExists, finalName, linkErr)
		}
		return errors.Join(fmt.Errorf("link start record %s: %w", finalName, linkErr), rmErr)
	}
	return errors.Join(rmErr, syncDir(execRoot))
}

func syncDir(root *os.Root) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("open dir for sync: %w", err)
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	return errors.Join(syncErr, closeErr)
}
