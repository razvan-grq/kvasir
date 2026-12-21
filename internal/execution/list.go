package execution

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
)

const (
	dirReadBatchSize = 256
	nonceHexLen      = 32
	uuidV4Len        = 36
	minAttemptStem   = uuidV4Len + 3 // "<36-char-uuid>-a<digit>"
)

// ErrKvasirNotFound is returned when the repository does not contain a .kvasir directory.
var ErrKvasirNotFound = errors.New("repository .kvasir directory not found")

// ErrOrphanOutcome is returned when an outcome record exists without a matching start record.
var ErrOrphanOutcome = errors.New("orphan execution outcome record")

// ErrInvalidLedger is returned when the executions directory contains a symlink,
// unexpected entry, non-regular file, or malformed/unreadable record.
var ErrInvalidLedger = errors.New("invalid execution ledger")

type attemptKey struct {
	invocationID string
	attempt      int
}

type seenFlags struct {
	hasStart   bool
	hasOutcome bool
}

// ListAttempts returns all valid execution attempts stored under
// <repo>/.kvasir/executions/ in deterministic order (StartedAtNS, InvocationID,
// Attempt). It is strictly read-only: it never creates, modifies, chmods, or
// locks repository files.
//
// An initialized repository whose executions directory does not exist yet
// returns an empty slice and a nil error. A missing .kvasir directory returns
// an error wrapping ErrKvasirNotFound. Temporary publication files matching the
// package's atomic write format are ignored unless symlinked or non-regular.
// Symlinks, unexpected entries, orphan outcome records, and malformed records
// return safe errors without raw record values or arbitrary filenames.
func ListAttempts(repo string) ([]Attempt, error) {
	if strings.TrimSpace(repo) == "" {
		return nil, errors.New("repository path is required")
	}
	keys, missingDir, err := enumerateExecutionKeys(repo)
	if err != nil {
		return nil, err
	}
	if missingDir || len(keys) == 0 {
		return []Attempt{}, nil
	}
	return readEnumeratedAttempts(repo, keys)
}

func enumerateExecutionKeys(repo string) ([]attemptKey, bool, error) {
	execRoot, missingDir, err := openReadOnlyExecutionsRoot(repo)
	if err != nil || missingDir {
		return nil, missingDir, err
	}
	defer func() { _ = execRoot.Close() }()

	dir, err := execRoot.Open(".")
	if err != nil {
		return nil, false, fmt.Errorf("%w: unable to open executions directory", ErrInvalidLedger)
	}
	defer func() { _ = dir.Close() }()

	seen, err := scanExecutionsDir(execRoot, dir)
	if err != nil {
		return nil, false, err
	}
	return sortedAttemptKeys(seen), false, nil
}

func openReadOnlyExecutionsRoot(repo string) (*os.Root, bool, error) {
	repoRoot, err := os.OpenRoot(repo)
	if err != nil {
		return nil, false, errors.New("unable to open repository root")
	}
	defer func() { _ = repoRoot.Close() }()

	kvasirRoot, err := openReadOnlyKvasirRoot(repoRoot)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = kvasirRoot.Close() }()

	execRoot, err := openExecutionsRoot(kvasirRoot, false)
	if err != nil {
		if isExecDirNotFound(err) {
			return nil, true, nil
		}
		return nil, false, classifyExecDirError(err)
	}
	return execRoot, false, nil
}

func openReadOnlyKvasirRoot(repoRoot *os.Root) (*os.Root, error) {
	info, err := repoRoot.Lstat(kvasirDirName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrKvasirNotFound
		}
		return nil, fmt.Errorf("%w: unable to inspect %s directory", ErrInvalidLedger, kvasirDirName)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s directory must not be a symlink", ErrInvalidLedger, kvasirDirName)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s path is not a directory", ErrInvalidLedger, kvasirDirName)
	}
	kvasirRoot, err := repoRoot.OpenRoot(kvasirDirName)
	if err != nil {
		return nil, fmt.Errorf("%w: unable to open %s directory", ErrInvalidLedger, kvasirDirName)
	}
	return kvasirRoot, nil
}

func classifyExecDirError(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "must not be a symlink"):
		return fmt.Errorf("%w: %s directory must not be a symlink", ErrInvalidLedger, executionsDirName)
	case strings.Contains(msg, "not a directory"):
		return fmt.Errorf("%w: %s path is not a directory", ErrInvalidLedger, executionsDirName)
	default:
		return fmt.Errorf("%w: unable to open %s directory", ErrInvalidLedger, executionsDirName)
	}
}

func scanExecutionsDir(execRoot *os.Root, dir *os.File) (map[attemptKey]seenFlags, error) {
	seen := make(map[attemptKey]seenFlags)
	for {
		entries, err := dir.ReadDir(dirReadBatchSize)
		for _, entry := range entries {
			if procErr := recordDirEntry(execRoot, entry, seen); procErr != nil {
				return nil, procErr
			}
		}
		if errors.Is(err, io.EOF) {
			return seen, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: unable to read executions directory", ErrInvalidLedger)
		}
	}
}

func recordDirEntry(execRoot *os.Root, entry fs.DirEntry, seen map[attemptKey]seenFlags) error {
	typ := entry.Type()
	if typ&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: symlink entry refused in executions directory", ErrInvalidLedger)
	}
	if typ != 0 && !typ.IsRegular() {
		return fmt.Errorf("%w: non-regular entry refused in executions directory", ErrInvalidLedger)
	}
	name := entry.Name()
	if isTempPublicationFile(name) {
		return checkTempEntry(execRoot, name, typ)
	}
	key, isStart, ok := parseAttemptFileName(name)
	if !ok {
		return fmt.Errorf("%w: unexpected entry in executions directory", ErrInvalidLedger)
	}
	flags := seen[key]
	if isStart {
		flags.hasStart = true
	} else {
		flags.hasOutcome = true
	}
	seen[key] = flags
	return nil
}

// checkTempEntry verifies a temporary publication file when ReadDir did not
// report a file type (DT_UNKNOWN). Vanished temp files are ignored because
// concurrent publication removes them after hard-linking the final path.
func checkTempEntry(execRoot *os.Root, name string, typ fs.FileMode) error {
	if typ != 0 {
		return nil
	}
	info, err := execRoot.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: unable to inspect temporary entry in executions directory", ErrInvalidLedger)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: symlink entry refused in executions directory", ErrInvalidLedger)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: non-regular entry refused in executions directory", ErrInvalidLedger)
	}
	return nil
}

func isTempPublicationFile(name string) bool {
	rest, ok := strings.CutPrefix(name, ".")
	if !ok {
		return false
	}
	rest, ok = strings.CutSuffix(rest, ".tmp")
	if !ok {
		return false
	}
	idx := strings.LastIndexByte(rest, '.')
	if idx <= 0 {
		return false
	}
	finalName, nonceHex := rest[:idx], rest[idx+1:]
	if len(nonceHex) != nonceHexLen || !allLowerHex(nonceHex) {
		return false
	}
	_, _, ok = parseAttemptFileName(finalName)
	return ok
}

func allLowerHex(s string) bool {
	for i := range len(s) {
		if !isLowerHex(s[i]) {
			return false
		}
	}
	return true
}

func parseAttemptFileName(name string) (attemptKey, bool, bool) {
	var stem string
	var isStart bool
	if s, ok := strings.CutSuffix(name, ".start.json"); ok {
		stem, isStart = s, true
	} else if s, ok := strings.CutSuffix(name, ".outcome.json"); ok {
		stem = s
	} else {
		return attemptKey{}, false, false
	}
	if len(stem) < minAttemptStem || stem[uuidV4Len] != '-' || stem[uuidV4Len+1] != 'a' {
		return attemptKey{}, false, false
	}
	id := stem[:uuidV4Len]
	if !isValidUUIDv4(id) {
		return attemptKey{}, false, false
	}
	attempt, ok := parseCanonicalPositiveInt(stem[uuidV4Len+2:])
	if !ok {
		return attemptKey{}, false, false
	}
	return attemptKey{invocationID: id, attempt: attempt}, isStart, true
}

func parseCanonicalPositiveInt(s string) (int, bool) {
	if len(s) == 0 || s[0] < '1' || s[0] > '9' {
		return 0, false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

func sortedAttemptKeys(seen map[attemptKey]seenFlags) []attemptKey {
	keys := make([]attemptKey, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b attemptKey) int {
		if c := cmp.Compare(a.invocationID, b.invocationID); c != 0 {
			return c
		}
		return cmp.Compare(a.attempt, b.attempt)
	})
	return keys
}

func readEnumeratedAttempts(repo string, keys []attemptKey) ([]Attempt, error) {
	attempts := make([]Attempt, 0, len(keys))
	for _, key := range keys {
		att, err := ReadAttempt(repo, key.invocationID, key.attempt)
		if err != nil {
			return nil, sanitizeReadError(key, err)
		}
		attempts = append(attempts, att)
	}
	slices.SortFunc(attempts, compareAttempts)
	return attempts, nil
}

func compareAttempts(a, b Attempt) int {
	if c := cmp.Compare(a.Start.StartedAtNS, b.Start.StartedAtNS); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Start.InvocationID, b.Start.InvocationID); c != 0 {
		return c
	}
	return cmp.Compare(a.Start.Attempt, b.Start.Attempt)
}

func sanitizeReadError(key attemptKey, err error) error {
	if errors.Is(err, ErrStartNotFound) {
		return fmt.Errorf("%w for invocation %s attempt %d: inspect .kvasir/executions for missing start record",
			ErrOrphanOutcome, key.invocationID, key.attempt)
	}
	reason := classifyReadError(err.Error())
	return fmt.Errorf("%w for invocation %s attempt %d (%s): inspect or quarantine the corrupt record under .kvasir/executions",
		ErrInvalidLedger, key.invocationID, key.attempt, reason)
}

func classifyReadError(msg string) string {
	switch {
	case strings.Contains(msg, "must not be a symlink"):
		return "symlink refused"
	case strings.Contains(msg, "not a regular file"):
		return "non-regular file refused"
	case strings.Contains(msg, "exceeds max size"):
		return "record exceeds max size"
	case strings.Contains(msg, "unsupported start schema_version"),
		strings.Contains(msg, "unsupported outcome schema_version"):
		return "unsupported schema version"
	case strings.Contains(msg, "key mismatch"):
		return "record key mismatch"
	case strings.Contains(msg, "invalid outcome usage"),
		strings.Contains(msg, "malformed outcome usage"):
		return "invalid usage metadata"
	case strings.Contains(msg, "malformed "):
		return "malformed JSON record"
	default:
		return "invalid or unreadable record"
	}
}
