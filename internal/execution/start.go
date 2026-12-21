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

// ErrStartNotFound is returned when the matching start record does not exist.
var ErrStartNotFound = errors.New("execution start not found")

var errExecutionsDirMissing = errors.New("executions directory not found")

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
	return writeStartBytes(repo, s, data)
}

// WriteStartWithIdentity durably publishes one immutable versioned
// (schema_version=2) start record carrying typed LaunchIdentity observations
// alongside the validated v1 Start base fields. Existing start records are
// never overwritten.
func WriteStartWithIdentity(repo string, s Start, id LaunchIdentity) error {
	if err := validateStart(repo, s); err != nil {
		return err
	}
	if err := validateLaunchIdentity(id); err != nil {
		return err
	}
	data, err := json.Marshal(startV2Record{
		SchemaVersion:  startSchemaVersionV2,
		Start:          s,
		LaunchIdentity: id,
	})
	if err != nil {
		return fmt.Errorf("marshal execution start v2: %w", err)
	}
	return writeStartBytes(repo, s, data)
}

func writeStartBytes(repo string, s Start, data []byte) error {
	if err := checkRecordSize(data, "start"); err != nil {
		return err
	}
	finalName := startFileName(s.InvocationID, s.Attempt)
	return withExecutionsRoot(repo, true, func(execRoot *os.Root) error {
		return writeImmutableLocked(execRoot, finalName, data, ErrStartExists, "start")
	})
}

func checkRecordSize(data []byte, kind string) error {
	if len(data) > maxRecordBytes {
		return fmt.Errorf("%s record exceeds max size %d bytes (%d)", kind, maxRecordBytes, len(data))
	}
	return nil
}

func validateStart(repo string, s Start) error {
	if err := validateKey(repo, s.InvocationID, s.Attempt); err != nil {
		return err
	}
	return validateStartFields(s)
}

func validateKey(repo, invocationID string, attempt int) error {
	if strings.TrimSpace(repo) == "" {
		return errors.New("repository path is required")
	}
	if !isValidUUIDv4(invocationID) {
		return fmt.Errorf("invalid invocation_id %q: must be canonical lowercase UUID v4", invocationID)
	}
	if attempt < 1 {
		return fmt.Errorf("invalid attempt %d: must be positive", attempt)
	}
	return nil
}

func validateStartFields(s Start) error {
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

func attemptFileName(invocationID string, attempt int, suffix string) string {
	var b strings.Builder
	b.Grow(len(invocationID) + len("-a") + 20 + len(suffix))
	b.WriteString(invocationID)
	b.WriteString("-a")
	b.WriteString(strconv.Itoa(attempt))
	b.WriteString(suffix)
	return b.String()
}

func startFileName(invocationID string, attempt int) string {
	return attemptFileName(invocationID, attempt, ".start.json")
}

func outcomeFileName(invocationID string, attempt int) string {
	return attemptFileName(invocationID, attempt, ".outcome.json")
}

func withExecutionsRoot(repo string, create bool, fn func(*os.Root) error) error {
	repoRoot, err := os.OpenRoot(repo)
	if err != nil {
		return fmt.Errorf("open repository root: %w", err)
	}
	defer func() { _ = repoRoot.Close() }()

	if err := rejectSymlink(repoRoot, kvasirDirName); err != nil {
		return err
	}
	kvasirRoot, err := repoRoot.OpenRoot(kvasirDirName)
	if err != nil {
		return fmt.Errorf("open %s root: %w", kvasirDirName, err)
	}
	defer func() { _ = kvasirRoot.Close() }()

	execRoot, err := openExecutionsRoot(kvasirRoot, create)
	if err != nil {
		return err
	}
	defer func() { _ = execRoot.Close() }()

	return fn(execRoot)
}

func rejectSymlink(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("open %s root: %w", name, err)
		}
		return fmt.Errorf("stat %s dir: %w", name, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s directory must not be a symlink", name)
	}
	return nil
}

func writeImmutableLocked(execRoot *os.Root, finalName string, data []byte, existsErr error, kind string) error {
	if err := ensureAbsent(execRoot, finalName, existsErr, kind); err != nil {
		return err
	}
	if err := tightenDirPerm(execRoot); err != nil {
		return err
	}
	tmpName, err := tempFileName(finalName)
	if err != nil {
		return fmt.Errorf("generate temp filename: %w", err)
	}
	if err := writeTempFile(execRoot, tmpName, data, kind); err != nil {
		return err
	}
	return publishTempFile(execRoot, tmpName, finalName, existsErr, kind)
}

func openExecutionsRoot(kvasirRoot *os.Root, create bool) (*os.Root, error) {
	info, err := statOrCreateExecutionsDir(kvasirRoot, create)
	if err != nil {
		return nil, err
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
	if create {
		if err := tightenDirPerm(execRoot); err != nil {
			_ = execRoot.Close()
			return nil, err
		}
	}
	return execRoot, nil
}

func statOrCreateExecutionsDir(kvasirRoot *os.Root, create bool) (fs.FileInfo, error) {
	info, err := kvasirRoot.Lstat(executionsDirName)
	if errors.Is(err, fs.ErrNotExist) {
		if !create {
			return nil, fmt.Errorf("%s dir: %w: %w", executionsDirName, errExecutionsDirMissing, err)
		}
		if mkErr := kvasirRoot.Mkdir(executionsDirName, 0o700); mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
			return nil, fmt.Errorf("create %s dir: %w", executionsDirName, mkErr)
		}
		info, err = kvasirRoot.Lstat(executionsDirName)
	}
	if err != nil {
		return nil, fmt.Errorf("stat %s dir: %w", executionsDirName, err)
	}
	return info, nil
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

func ensureAbsent(execRoot *os.Root, finalName string, existsErr error, kind string) error {
	_, err := execRoot.Lstat(finalName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat %s record %s: %w", kind, finalName, err)
	}
	return fmt.Errorf("%w: %s: %w", existsErr, finalName, fs.ErrExist)
}

func tempFileName(finalName string) (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return "." + finalName + "." + hex.EncodeToString(nonce[:]) + ".tmp", nil
}

func writeTempFile(execRoot *os.Root, tmpName string, data []byte, kind string) error {
	f, err := execRoot.OpenFile(tmpName, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create temp %s file: %w", kind, err)
	}
	if err := writeAndSyncFile(f, data, kind); err != nil {
		_ = execRoot.Remove(tmpName)
		return err
	}
	return nil
}

func writeAndSyncFile(f *os.File, data []byte, kind string) error {
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp %s file: %w", kind, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp %s file: %w", kind, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp %s file: %w", kind, err)
	}
	return nil
}

// publishTempFile uses hard-link creation rather than rename so an existing
// final path is never replaced. Requires a filesystem supporting hard links.
func publishTempFile(execRoot *os.Root, tmpName, finalName string, existsErr error, kind string) error {
	linkErr := execRoot.Link(tmpName, finalName)
	rmErr := execRoot.Remove(tmpName)
	if linkErr != nil {
		if errors.Is(linkErr, fs.ErrExist) {
			return fmt.Errorf("%w: %s: %w", existsErr, finalName, linkErr)
		}
		return errors.Join(fmt.Errorf("link %s record %s: %w", kind, finalName, linkErr), rmErr)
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
