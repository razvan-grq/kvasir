package model_test

import (
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func TestParseScopeEntryValidation(t *testing.T) {
	t.Parallel()
	valid := []struct {
		in    string
		isDir bool
	}{
		{"a/b.go", false},
		{"kvasir.toml", false},
		{"internal/bus/**", true},
		{"tests/**", true},
		{"internal/aux.go", false},
		{"pkg/con.go", false},
		{"docs/a:b.md", false},
		{"x/nul", false},
		{"COM10/ok.go", false},
	}
	for _, tc := range valid {
		e, err := model.ParseScopeEntry(tc.in)
		if err != nil || !e.Valid() || e.IsDirPrefix() != tc.isDir || e.String() != tc.in {
			t.Errorf("ParseScopeEntry(%q) = (%+v, %v), want valid isDir=%v", tc.in, e, err, tc.isDir)
		}
	}

	invalid := []string{
		"",
		"/**",
		"**",
		"/a/b.go",
		"a/b.go/",
		"a//b.go",
		"./a.go",
		"a/./b.go",
		"a/../b.go",
		"..",
		"a/*.go",
		"a/?.go",
		"a/[x].go",
		"**/*_test.go",
	}
	for _, bad := range invalid {
		if _, err := model.ParseScopeEntry(bad); err == nil {
			t.Errorf("ParseScopeEntry(%q) succeeded; want error", bad)
		}
	}
}

func TestScopeOverlapContainmentAndTestPaths(t *testing.T) {
	t.Parallel()
	busDir := model.MustParseScopeEntry("internal/bus/**")
	busSub := model.MustParseScopeEntry("INTERNAL/BUS/lock.go")
	busExactFile := model.MustParseScopeEntry("internal/bus")
	sibling := model.MustParseScopeEntry("internal/busy/x.go")

	if !busDir.Overlaps(busSub) || !busSub.Overlaps(busDir) {
		t.Fatal("expected case-folded dir/** and child file to overlap")
	}
	if !busDir.Overlaps(busExactFile) {
		t.Fatal("KV-10: expected dir/** and file equal to dir to overlap")
	}
	if busDir.ContainsFile("internal/bus") {
		t.Fatal("KV-17: dir/** must only contain files strictly inside dir/, not a file named dir")
	}
	if !busDir.ContainsFile("INTERNAL/bus/sub/x.go") {
		t.Fatal("expected case-folded file inside dir/ to be contained")
	}
	if busDir.Overlaps(sibling) {
		t.Fatal("internal/bus/** must not overlap internal/busy/x.go")
	}
	// GR-04: fail closed on unparseable paths in OverlapsPath.
	if !busDir.OverlapsPath("../escape.go") {
		t.Fatal("GR-04: OverlapsPath must fail closed (true) on invalid path")
	}
	// GR-05: ASCII-only folding keeps file-vs-file and dir-prefix consistent on Unicode long s.
	longS := model.MustParseScopeEntry("ſrc")
	srcFile := model.MustParseScopeEntry("src")
	srcDir := model.MustParseScopeEntry("src/**")
	if srcFile.Overlaps(longS) != srcDir.Overlaps(longS) {
		t.Fatal("GR-05: file and dir/** must agree on non-ASCII case folding")
	}

	verifyTestPathRules(t)
}

func verifyTestPathRules(t *testing.T) {
	t.Helper()
	pSuf, err := model.ParseTestPathPattern("**/*_test.go")
	if err != nil {
		t.Fatalf("ParseTestPathPattern suffix: %v", err)
	}
	pDir, err := model.ParseTestPathPattern("tests/**")
	if err != nil {
		t.Fatalf("ParseTestPathPattern dir: %v", err)
	}
	if _, badErr := model.ParseTestPathPattern("**/*sub/foo_test.go"); badErr == nil {
		t.Fatal("expected suffix containing '/' to fail")
	}
	patterns := []model.TestPathPattern{pSuf, pDir}

	if !model.TestPathsMatchAllFiles(patterns, []string{"root_TEST.go", "internal/bus/bus_test.go", "tests/e2e/run.sh"}) {
		t.Fatal("expected all valid test files to match verify.test_paths")
	}
	if model.TestPathsMatchAllFiles(patterns, []string{"internal/bus/bus.go"}) {
		t.Fatal("non-test file must not match verify.test_paths")
	}

	// KV-10 / L7: tests/sub/** is wholly contained in tests/**, whereas internal/bus/** is NOT wholly contained in **/*_test.go!
	okReviewScope := []model.ScopeEntry{
		model.MustParseScopeEntry("tests/integration/**"),
		model.MustParseScopeEntry("internal/bus/fence_test.go"),
	}
	if !model.TestPathsContainScope(patterns, okReviewScope) {
		t.Fatal("expected review scope under tests/** + *_test.go file to be contained")
	}
	badReviewScope := []model.ScopeEntry{model.MustParseScopeEntry("internal/bus/**")}
	if model.TestPathsContainScope(patterns, badReviewScope) {
		t.Fatal("internal/bus/** must NOT be wholly contained in **/*_test.go")
	}
}

// TestZeroAllocsScopeHotPaths enforces 0 heap allocations per call on KV-10 hot paths in unit tests.
func TestZeroAllocsScopeHotPaths(t *testing.T) {
	a := model.MustParseScopeEntry("internal/bus/**")
	b := model.MustParseScopeEntry("INTERNAL/Model/Scope.go")
	s1 := []model.ScopeEntry{a, model.MustParseScopeEntry("cmd/kvasir/**")}
	s2 := []model.ScopeEntry{b, model.MustParseScopeEntry("internal/watch/**")}
	touched := []string{"internal/bus/store.go", "cmd/kvasir/main.go"}
	tp, err := model.ParseTestPathPattern("**/*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	tps := []model.TestPathPattern{tp}
	revScope := []model.ScopeEntry{model.MustParseScopeEntry("internal/bus/store_test.go")}

	assertZeroAllocs(t, "ParseScopeEntry(valid)", func() {
		_, _ = model.ParseScopeEntry("internal/bus/lock_unix.go")
	})
	assertZeroAllocs(t, "ParseScopeEntry(invalid)", func() {
		_, _ = model.ParseScopeEntry("internal/../escape.go")
	})
	assertZeroAllocs(t, "ScopeEntry.Overlaps", func() {
		_ = a.Overlaps(b)
	})
	assertZeroAllocs(t, "ScopesOverlap", func() {
		_ = model.ScopesOverlap(s1, s2)
	})
	assertZeroAllocs(t, "ScopeContainsAllFiles", func() {
		_ = model.ScopeContainsAllFiles(s1, touched)
	})
	assertZeroAllocs(t, "TestPathPattern.MatchesFile", func() {
		_ = tp.MatchesFile("internal/bus/store_TEST.go")
	})
	assertZeroAllocs(t, "TestPathsContainScope", func() {
		_ = model.TestPathsContainScope(tps, revScope)
	})
}

func assertZeroAllocs(t *testing.T, label string, fn func()) {
	t.Helper()
	allocs := testing.AllocsPerRun(100, fn)
	if allocs != 0 {
		t.Errorf("%s allocated %.2f allocs/op, want 0", label, allocs)
	}
}

// FuzzScopeOverlapAndContainment verifies symmetry, case-folding invariance, and containment->overlap soundness.
func FuzzScopeOverlapAndContainment(f *testing.F) {
	f.Add("internal/bus/**", "INTERNAL/bus/lock.go", "internal/bus/lock.go")
	f.Add("a/b", "a/b/**", "a/b")
	f.Add("cmd/kvasir/main.go", "internal/watch/**", "cmd/kvasir/main.go")
	f.Fuzz(func(t *testing.T, rawA, rawB, filePath string) {
		ea, errA := model.ParseScopeEntry(rawA)
		eb, errB := model.ParseScopeEntry(rawB)
		if errA != nil || errB != nil {
			return
		}
		if ea.Overlaps(eb) != eb.Overlaps(ea) {
			t.Fatalf("asymmetric Overlaps(%q, %q)", rawA, rawB)
		}
		upperA, errUA := model.ParseScopeEntry(refASCIIUpper(rawA))
		lowerB, errLB := model.ParseScopeEntry(refASCIIFold(rawB))
		if errUA == nil && errLB == nil && ea.Overlaps(eb) != upperA.Overlaps(lowerB) {
			t.Fatalf("case-folding drift on Overlaps(%q, %q)", rawA, rawB)
		}
		if ea.ContainsFile(filePath) && !ea.OverlapsPath(filePath) {
			t.Fatalf("ContainsFile(%q) true but OverlapsPath false on %q", filePath, rawA)
		}
		// GR-07: literal KV-10 reference oracle (ASCII-folded).
		want := refKV10Overlap(rawA, rawB)
		if ea.Overlaps(eb) != want {
			t.Fatalf("Overlaps(%q, %q) = %v, reference oracle = %v", rawA, rawB, ea.Overlaps(eb), want)
		}
	})
}

func refKV10Overlap(a, b string) bool {
	fa, fb := refASCIIFold(a), refASCIIFold(b)
	if fa == fb {
		return true
	}
	da, isDirA := strings.CutSuffix(fa, "/**")
	db, isDirB := strings.CutSuffix(fb, "/**")
	if isDirA && refDirCovers(da, fb) {
		return true
	}
	if isDirB && refDirCovers(db, fa) {
		return true
	}
	return isDirA && isDirB && (refDirCovers(da, db) || refDirCovers(db, da))
}

func refDirCovers(dir, other string) bool {
	return other == dir || strings.HasPrefix(other, dir+"/")
}

func refASCIIFold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

func refASCIIUpper(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := range len(s) {
		c := s[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

func BenchmarkParseScopeEntry(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_, _ = model.ParseScopeEntry("internal/worktree/git_adapter.go")
	}
}

func BenchmarkScopesOverlap4x4(b *testing.B) {
	s1 := []model.ScopeEntry{
		model.MustParseScopeEntry("internal/model/**"),
		model.MustParseScopeEntry("docs/PROTOCOL-NOTES.md"),
		model.MustParseScopeEntry("scripts/commit-msg"),
		model.MustParseScopeEntry("cmd/kvasir/status.go"),
	}
	s2 := []model.ScopeEntry{
		model.MustParseScopeEntry("internal/bus/**"),
		model.MustParseScopeEntry("internal/watch/**"),
		model.MustParseScopeEntry("INTERNAL/WORKTREE/**"),
		model.MustParseScopeEntry("cmd/kvasir/Watch.go"),
	}
	b.ReportAllocs()
	for b.Loop() {
		_ = model.ScopesOverlap(s1, s2)
	}
}

func BenchmarkTestPathMatchesFile(b *testing.B) {
	tp, _ := model.ParseTestPathPattern("**/*_test.go")
	b.ReportAllocs()
	for b.Loop() {
		_ = tp.MatchesFile("internal/bus/settle_two_phase_TEST.go")
	}
}

func TestUnsafeRepoPathFailsClosed(t *testing.T) {
	for _, p := range []string{"a\\b", "a\x00b", "./kvasir.toml", "a/../kvasir.toml"} {
		if err := model.ValidateRepoRelPath(p); err == nil {
			t.Errorf("accepted path %q", p)
		}
		if !model.TouchesKvasirConfig(nil, []string{p}) {
			t.Errorf("unsafe path %q bypassed config guard", p)
		}
	}
}
