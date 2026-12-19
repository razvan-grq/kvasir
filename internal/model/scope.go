package model

import (
	"errors"
	"strings"
)

var (
	// ErrEmptyScopePath indicates an empty scope or file path string.
	ErrEmptyScopePath = errors.New("scope path must not be empty")
	// ErrAbsoluteOrTrailingSlash indicates a leading or trailing '/' in a repo-relative path.
	ErrAbsoluteOrTrailingSlash = errors.New("scope path must not start or end with '/'")
	// ErrInvalidScopeSegment indicates an empty '//', '.', '..', wildcard, control char, or reserved device segment.
	ErrInvalidScopeSegment = errors.New("scope path contains an invalid segment")
	// ErrInvalidTestSuffix indicates an invalid **/*<suffix> pattern in verify.test_paths.
	ErrInvalidTestSuffix = errors.New("test path suffix must be non-empty without '/' or wildcards")
)

// ScopeEntry is a validated KV-10 normalized repo-relative file path ("a/b.go")
// or directory prefix ("dir/**"). Its fields are unexported so possessing a non-zero
// ScopeEntry (Valid() == true) guarantees lexical validation (Poka-Yoke Rung 1).
type ScopeEntry struct {
	raw         string
	isDirPrefix bool
}

// ParseScopeEntry parses and validates s under KV-10 with zero heap allocations.
func ParseScopeEntry(s string) (ScopeEntry, error) {
	if dir, ok := strings.CutSuffix(s, "/**"); ok {
		if err := ValidateRepoRelPath(dir); err != nil {
			return ScopeEntry{}, err
		}
		return ScopeEntry{raw: s, isDirPrefix: true}, nil
	}
	if err := ValidateRepoRelPath(s); err != nil {
		return ScopeEntry{}, err
	}
	return ScopeEntry{raw: s, isDirPrefix: false}, nil
}

// MustParseScopeEntry parses s or panics; intended only for compile-time / test constants.
func MustParseScopeEntry(s string) ScopeEntry {
	e, err := ParseScopeEntry(s)
	if err != nil {
		panic(err)
	}
	return e
}

// Valid reports whether e was constructed via ParseScopeEntry.
func (e ScopeEntry) Valid() bool {
	return e.raw != ""
}

// String returns the canonical KV-10 string representation.
func (e ScopeEntry) String() string {
	return e.raw
}

// IsDirPrefix reports whether e is a "dir/**" directory prefix rather than a single file path.
func (e ScopeEntry) IsDirPrefix() bool {
	return e.isDirPrefix
}

func (e ScopeEntry) dirPath() string {
	return e.raw[:len(e.raw)-3]
}

// AppendText implements encoding.TextAppender with zero extra allocations.
func (e ScopeEntry) AppendText(b []byte) ([]byte, error) {
	if !e.Valid() {
		return nil, ErrEmptyScopePath
	}
	return append(b, e.raw...), nil
}

// MarshalText implements encoding.TextMarshaler for JSON and TOML encoders.
func (e ScopeEntry) MarshalText() ([]byte, error) {
	return e.AppendText(nil)
}

// UnmarshalText implements encoding.TextUnmarshaler so invalid KV-10 paths fail at JSON/TOML decode.
func (e *ScopeEntry) UnmarshalText(text []byte) error {
	parsed, err := ParseScopeEntry(string(text))
	if err != nil {
		return err
	}
	*e = parsed
	return nil
}

// Overlaps reports whether e and other overlap under KV-10 (case-folded, zero allocations):
// "two entries overlap iff, after case folding, they are equal or one is d/** and the other equals d or begins with d/".
func (e ScopeEntry) Overlaps(other ScopeEntry) bool {
	if !e.Valid() || !other.Valid() {
		return false
	}
	if !e.isDirPrefix && !other.isDirPrefix {
		return strings.EqualFold(e.raw, other.raw)
	}
	if e.isDirPrefix && other.isDirPrefix {
		d1, d2 := e.dirPath(), other.dirPath()
		return hasDirOrEqualFold(d1, d2) || hasDirOrEqualFold(d2, d1)
	}
	if e.isDirPrefix {
		return hasDirOrEqualFold(other.raw, e.dirPath())
	}
	return hasDirOrEqualFold(e.raw, other.dirPath())
}

// OverlapsPath reports whether e overlaps a normalized repo-relative file path (zero allocations).
func (e ScopeEntry) OverlapsPath(repoRelPath string) bool {
	if !e.Valid() || ValidateRepoRelPath(repoRelPath) != nil {
		return false
	}
	if e.isDirPrefix {
		return hasDirOrEqualFold(repoRelPath, e.dirPath())
	}
	return strings.EqualFold(e.raw, repoRelPath)
}

// ContainsFile reports whether a normalized repo-relative file path falls within e for KV-17 containment
// (exact case-folded match for a file entry, or strictly inside "dir/" for a "dir/**" entry).
func (e ScopeEntry) ContainsFile(repoRelPath string) bool {
	if !e.Valid() || ValidateRepoRelPath(repoRelPath) != nil {
		return false
	}
	if e.isDirPrefix {
		return hasStrictDirPrefixFold(repoRelPath, e.dirPath())
	}
	return strings.EqualFold(e.raw, repoRelPath)
}

// ScopesOverlap reports whether any entry of a overlaps any entry of b (KV-10 independence negation).
func ScopesOverlap(a, b []ScopeEntry) bool {
	for i := range a {
		for j := range b {
			if a[i].Overlaps(b[j]) {
				return true
			}
		}
	}
	return false
}

// ScopeOverlapsAnyPath reports whether any path in paths overlaps any entry in scope (KV-07 risk_paths, KV-09 evidence_stale).
func ScopeOverlapsAnyPath(scope []ScopeEntry, paths []string) bool {
	for i := range paths {
		for j := range scope {
			if scope[j].OverlapsPath(paths[i]) {
				return true
			}
		}
	}
	return false
}

// ScopeContainsAllFiles reports whether every file path in touchedPaths is valid and contained in scope (KV-17).
func ScopeContainsAllFiles(scope []ScopeEntry, touchedPaths []string) bool {
	for i := range touchedPaths {
		if !scopeContainsOne(scope, touchedPaths[i]) {
			return false
		}
	}
	return true
}

func scopeContainsOne(scope []ScopeEntry, path string) bool {
	if ValidateRepoRelPath(path) != nil {
		return false
	}
	for i := range scope {
		if scope[i].ContainsFile(path) {
			return true
		}
	}
	return false
}

// TouchesKvasirConfig reports whether writeScope or touchedWrite matches root "kvasir.toml" (KV-07).
func TouchesKvasirConfig(writeScope []ScopeEntry, touchedWrite []string) bool {
	for i := range writeScope {
		if writeScope[i].OverlapsPath("kvasir.toml") {
			return true
		}
	}
	for i := range touchedWrite {
		if strings.EqualFold(touchedWrite[i], "kvasir.toml") {
			return true
		}
	}
	return false
}

// TestPathPattern represents a validated KV-10 verify.test_paths entry:
// a file ("a/b_test.go"), a directory prefix ("tests/**"), or a filename suffix ("**/*_test.go").
type TestPathPattern struct {
	raw      string
	entry    ScopeEntry
	isSuffix bool
}

// ParseTestPathPattern parses and validates s under KV-10 verify.test_paths rules with zero allocations.
func ParseTestPathPattern(s string) (TestPathPattern, error) {
	if suf, ok := strings.CutPrefix(s, "**/*"); ok {
		if !isValidSuffix(suf) {
			return TestPathPattern{}, ErrInvalidTestSuffix
		}
		return TestPathPattern{raw: s, isSuffix: true}, nil
	}
	entry, err := ParseScopeEntry(s)
	if err != nil {
		return TestPathPattern{}, err
	}
	return TestPathPattern{raw: s, entry: entry}, nil
}

// Valid reports whether p was constructed via ParseTestPathPattern.
func (p TestPathPattern) Valid() bool {
	return p.raw != ""
}

// String returns the canonical pattern string.
func (p TestPathPattern) String() string {
	return p.raw
}

func (p TestPathPattern) suffix() string {
	return p.raw[4:]
}

// AppendText implements encoding.TextAppender.
func (p TestPathPattern) AppendText(b []byte) ([]byte, error) {
	if !p.Valid() {
		return nil, ErrEmptyScopePath
	}
	return append(b, p.raw...), nil
}

// MarshalText implements encoding.TextMarshaler.
func (p TestPathPattern) MarshalText() ([]byte, error) {
	return p.AppendText(nil)
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (p *TestPathPattern) UnmarshalText(text []byte) error {
	parsed, err := ParseTestPathPattern(string(text))
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}

// MatchesFile reports whether a normalized repo-relative file path matches p case-folded (KV-10, KV-17).
func (p TestPathPattern) MatchesFile(repoRelPath string) bool {
	if !p.Valid() || ValidateRepoRelPath(repoRelPath) != nil {
		return false
	}
	if !p.isSuffix {
		return p.entry.ContainsFile(repoRelPath)
	}
	base := lastPathSegment(repoRelPath)
	suf := p.suffix()
	return len(base) >= len(suf) && strings.EqualFold(base[len(base)-len(suf):], suf)
}

// ContainsScopeEntry reports whether every possible file in e is matched by p (KV-10 review write_scope).
func (p TestPathPattern) ContainsScopeEntry(e ScopeEntry) bool {
	if !p.Valid() || !e.Valid() {
		return false
	}
	if !e.isDirPrefix {
		return p.MatchesFile(e.raw)
	}
	if p.isSuffix || !p.entry.isDirPrefix {
		return false
	}
	return hasDirOrEqualFold(e.dirPath(), p.entry.dirPath())
}

// TestPathsContainScope reports whether every entry of reviewWriteScope is wholly contained in testPaths (KV-10).
func TestPathsContainScope(testPaths []TestPathPattern, reviewWriteScope []ScopeEntry) bool {
	for i := range reviewWriteScope {
		if !testPathsContainOne(testPaths, reviewWriteScope[i]) {
			return false
		}
	}
	return true
}

func testPathsContainOne(testPaths []TestPathPattern, entry ScopeEntry) bool {
	for i := range testPaths {
		if testPaths[i].ContainsScopeEntry(entry) {
			return true
		}
	}
	return false
}

// TestPathsMatchAllFiles reports whether every file in changedFiles matches at least one pattern in testPaths (KV-17).
func TestPathsMatchAllFiles(testPaths []TestPathPattern, changedFiles []string) bool {
	for i := range changedFiles {
		if !testPathsMatchOneFile(testPaths, changedFiles[i]) {
			return false
		}
	}
	return true
}

func testPathsMatchOneFile(testPaths []TestPathPattern, path string) bool {
	if ValidateRepoRelPath(path) != nil {
		return false
	}
	for i := range testPaths {
		if testPaths[i].MatchesFile(path) {
			return true
		}
	}
	return false
}

// ValidateRepoRelPath checks that p is a normalized repo-relative slash path without wildcards,
// empty segments, '.' or '..', backslashes, control characters, or Windows reserved device names (0 allocs).
func ValidateRepoRelPath(p string) error {
	if p == "" {
		return ErrEmptyScopePath
	}
	if p[0] == '/' || p[len(p)-1] == '/' {
		return ErrAbsoluteOrTrailingSlash
	}
	for seg := range strings.SplitSeq(p, "/") {
		if !isValidSegment(seg) {
			return ErrInvalidScopeSegment
		}
	}
	return nil
}

func isValidSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	if hasForbiddenByte(seg) {
		return false
	}
	return !isWindowsReservedDevice(seg)
}

func isValidSuffix(suf string) bool {
	if suf == "" || strings.IndexByte(suf, '/') >= 0 {
		return false
	}
	return !hasForbiddenByte(suf)
}

func hasForbiddenByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if isForbiddenPathByte(s[i]) {
			return true
		}
	}
	return false
}

func isForbiddenPathByte(b byte) bool {
	if b <= 0x1f || b == 0x7f {
		return true
	}
	switch b {
	case '\\', '*', '?', '[', ']', ':', '<', '>', '"', '|':
		return true
	default:
		return false
	}
}

func isWindowsReservedDevice(seg string) bool {
	stem, _, _ := strings.Cut(seg, ".")
	switch len(stem) {
	case 3:
		return isReservedDevice3(stem)
	case 4:
		return isReservedDevice4(stem)
	default:
		return false
	}
}

func isReservedDevice3(stem string) bool {
	return strings.EqualFold(stem, "CON") ||
		strings.EqualFold(stem, "PRN") ||
		strings.EqualFold(stem, "AUX") ||
		strings.EqualFold(stem, "NUL")
}

func isReservedDevice4(stem string) bool {
	digit := stem[3]
	if digit < '1' || digit > '9' {
		return false
	}
	prefix := stem[:3]
	return strings.EqualFold(prefix, "COM") || strings.EqualFold(prefix, "LPT")
}

func hasDirOrEqualFold(path, dir string) bool {
	if len(path) == len(dir) {
		return strings.EqualFold(path, dir)
	}
	return hasStrictDirPrefixFold(path, dir)
}

func hasStrictDirPrefixFold(path, dir string) bool {
	return len(path) > len(dir) &&
		path[len(dir)] == '/' &&
		strings.EqualFold(path[:len(dir)], dir)
}

func lastPathSegment(path string) string {
	if _, after, ok := strings.CutLast(path, "/"); ok {
		return after
	}
	return path
}
