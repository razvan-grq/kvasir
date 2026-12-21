package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"
)

const (
	reviewSHA256Empty = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	reviewSHA256ABC   = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
)

var reviewInstructionFiles = []string{"AGENTS.md", "GUIDE.md"}

func reviewSumHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func reviewWriteBytes(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func reviewDigestFor(r instructionRevisions, name string) string {
	if name == "AGENTS.md" {
		return r.AgentsSHA256
	}
	return r.GuideSHA256
}

func reviewOtherFile(name string) string {
	if name == "AGENTS.md" {
		return "GUIDE.md"
	}
	return "AGENTS.md"
}

func reviewIsLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func reviewSymlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
}

func reviewFIFOOrSkip(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("FIFOs unavailable on windows")
	}
	if out, err := exec.CommandContext(t.Context(), "mkfifo", path).CombinedOutput(); err != nil {
		t.Skipf("mkfifo unavailable: %v %s", err, out)
	}
}

func reviewSocketOrSkip(t *testing.T, path string) net.Listener {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets skipped on windows")
	}
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Skipf("unix socket unavailable: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func reviewUnreadableOrSkip(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits do not restrict reads")
	}
	reviewWriteBytes(t, filepath.Dir(path), filepath.Base(path), []byte("secret-ish"))
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
}

func TestReviewInstructionRevisionsContractAndPrivacy(t *testing.T) {
	rt := reflect.TypeFor[instructionRevisions]()
	if rt.Kind() != reflect.Struct || rt.NumField() != 3 {
		t.Fatalf("unexpected instructionRevisions type: %v (%d fields)", rt, rt.NumField())
	}
	for _, field := range []string{"PromptSHA256", "AgentsSHA256", "GuideSHA256"} {
		f, ok := rt.FieldByName(field)
		if !ok || f.Type.Kind() != reflect.String {
			t.Fatalf("missing or non-string field %s: %+v", field, f)
		}
	}

	dir := t.TempDir()
	agents := []byte("top-secret-agent-rule\r\n\x00\x80\xff")
	guide := []byte("\xef\xbb\xbf  GUIDE body with spaces \n")
	prompt := "provider-session-12345 secret prompt\r\n\x00\xfe"
	reviewWriteBytes(t, dir, "AGENTS.md", agents)
	reviewWriteBytes(t, dir, "GUIDE.md", guide)

	got := captureInstructionRevisions(dir, prompt)
	want := instructionRevisions{
		PromptSHA256: reviewSumHex([]byte(prompt)),
		AgentsSHA256: reviewSumHex(agents),
		GuideSHA256:  reviewSumHex(guide),
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for name, val := range map[string]string{
		"prompt": got.PromptSHA256,
		"agents": got.AgentsSHA256,
		"guide":  got.GuideSHA256,
	} {
		if !reviewIsLowerHex64(val) {
			t.Fatalf("%s digest is not 64-char lower-case hex: %q", name, val)
		}
	}
}

func TestReviewInstructionRevisionsExactBytesNoNormalization(t *testing.T) {
	dir := t.TempDir()
	inputs := [][]byte{
		[]byte(" "),
		[]byte("\t"),
		[]byte("\n"),
		[]byte("\r\n"),
		[]byte("abc"),
		[]byte("ABC"),
		[]byte("abc "),
		[]byte(" abc"),
		[]byte("abc\n"),
		[]byte("abc\r\n"),
		[]byte("abc\x00"),
		[]byte("\xef\xbb\xbfabc"),
		{0x80, 0xfe, 0xff},
	}
	seen := make(map[string]string, len(inputs))
	for _, raw := range inputs {
		reviewWriteBytes(t, dir, "AGENTS.md", raw)
		reviewWriteBytes(t, dir, "GUIDE.md", raw)
		got := captureInstructionRevisions(dir, string(raw))
		want := reviewSumHex(raw)
		if got.PromptSHA256 != want || got.AgentsSHA256 != want || got.GuideSHA256 != want {
			t.Fatalf("raw %x: got %+v, want %s for all fields", raw, got, want)
		}
		if prev, exists := seen[want]; exists {
			t.Fatalf("collision between %s and %x", prev, raw)
		}
		seen[want] = hex.EncodeToString(raw)
	}
	if emptyPrompt := captureInstructionRevisions(dir, ""); emptyPrompt.PromptSHA256 != "" {
		t.Fatalf("empty prompt must be unavailable, got %q", emptyPrompt.PromptSHA256)
	}
}

func TestReviewInstructionRevisionsLargePromptUnbounded(t *testing.T) {
	dir := t.TempDir()
	p1 := make([]byte, maxInstructionBytes+4096)
	p2 := make([]byte, maxInstructionBytes+4096)
	p2[len(p2)-1] = 1

	r1 := captureInstructionRevisions(dir, string(p1))
	r2 := captureInstructionRevisions(dir, string(p2))
	if r1.PromptSHA256 != reviewSumHex(p1) || r2.PromptSHA256 != reviewSumHex(p2) {
		t.Fatalf("large prompt mismatch: r1=%q r2=%q", r1.PromptSHA256, r2.PromptSHA256)
	}
	if r1.PromptSHA256 == r2.PromptSHA256 {
		t.Fatal("large prompt change past 1 MiB did not change digest")
	}
}

func TestReviewInstructionRevisionsEmptyVsMissing(t *testing.T) {
	cases := []struct {
		name       string
		hasAgents  bool
		hasGuide   bool
		wantAgents string
		wantGuide  string
	}{
		{"both missing", false, false, "", ""},
		{"agents empty only", true, false, reviewSHA256Empty, ""},
		{"guide empty only", false, true, "", reviewSHA256Empty},
		{"both empty", true, true, reviewSHA256Empty, reviewSHA256Empty},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.hasAgents {
				reviewWriteBytes(t, dir, "AGENTS.md", nil)
			}
			if tc.hasGuide {
				reviewWriteBytes(t, dir, "GUIDE.md", nil)
			}
			got := captureInstructionRevisions(dir, "")
			want := instructionRevisions{AgentsSHA256: tc.wantAgents, GuideSHA256: tc.wantGuide}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestReviewInstructionRevisionsScopeIsolation(t *testing.T) {
	grand := t.TempDir()
	parent := filepath.Join(grand, "parent")
	worktree := filepath.Join(parent, "wt")
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	for _, dir := range []string{
		grand,
		parent,
		worktree,
		filepath.Join(worktree, "sub"),
		filepath.Join(worktree, ".claude"),
		filepath.Join(worktree, ".gemini"),
		filepath.Join(worktree, ".codex"),
		fakeHome,
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if dir != worktree {
			reviewWriteBytes(t, dir, "AGENTS.md", []byte("wrong-dir"))
			reviewWriteBytes(t, dir, "GUIDE.md", []byte("wrong-dir"))
		}
	}
	reviewWriteBytes(t, worktree, "README.md", []byte("other"))
	reviewWriteBytes(t, worktree, "CLAUDE.md", []byte("other"))
	reviewWriteBytes(t, worktree, "AGENTS.md.bak", []byte("other"))
	reviewWriteBytes(t, worktree, "GUIDE.md.local", []byte("other"))

	got := captureInstructionRevisions(worktree, "abc")
	want := instructionRevisions{PromptSHA256: reviewSHA256ABC}
	if got != want {
		t.Fatalf("scope leaked: got %+v, want %+v", got, want)
	}
}

func TestReviewInstructionRevisionsWorktreePaths(t *testing.T) {
	base := t.TempDir()
	realWT := filepath.Join(base, "real")
	if err := os.Mkdir(realWT, 0o700); err != nil {
		t.Fatal(err)
	}
	reviewWriteBytes(t, realWT, "AGENTS.md", []byte("abc"))
	reviewWriteBytes(t, realWT, "GUIDE.md", []byte("guide"))
	want := instructionRevisions{
		PromptSHA256: reviewSHA256ABC,
		AgentsSHA256: reviewSHA256ABC,
		GuideSHA256:  reviewSumHex([]byte("guide")),
	}

	t.Run("relative path", func(t *testing.T) {
		t.Chdir(base)
		if got := captureInstructionRevisions("real", "abc"); got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
	t.Run("symlinked worktree root", func(t *testing.T) {
		linkWT := filepath.Join(base, "link-wt")
		reviewSymlinkOrSkip(t, realWT, linkWT)
		if got := captureInstructionRevisions(linkWT, "abc"); got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
	t.Run("dangling worktree symlink", func(t *testing.T) {
		dangling := filepath.Join(base, "dangling-wt")
		reviewSymlinkOrSkip(t, filepath.Join(base, "nonexistent"), dangling)
		if got := captureInstructionRevisions(dangling, "abc"); got != (instructionRevisions{PromptSHA256: reviewSHA256ABC}) {
			t.Fatalf("got %+v, want prompt-only", got)
		}
	})
}

func TestReviewInstructionRevisionsDistinctAndMutatedWorktrees(t *testing.T) {
	wtA := t.TempDir()
	wtB := t.TempDir()
	reviewWriteBytes(t, wtA, "AGENTS.md", []byte("a1"))
	reviewWriteBytes(t, wtA, "GUIDE.md", []byte("g1"))
	reviewWriteBytes(t, wtB, "AGENTS.md", []byte("a2"))
	reviewWriteBytes(t, wtB, "GUIDE.md", []byte("g2"))

	rA1 := captureInstructionRevisions(wtA, "p1")
	rB := captureInstructionRevisions(wtB, "p1")
	if rA1.PromptSHA256 != rB.PromptSHA256 || rA1.AgentsSHA256 == rB.AgentsSHA256 || rA1.GuideSHA256 == rB.GuideSHA256 {
		t.Fatalf("distinct worktrees unexpected: rA=%+v rB=%+v", rA1, rB)
	}

	reviewWriteBytes(t, wtA, "AGENTS.md", []byte("a1-modified"))
	rA2 := captureInstructionRevisions(wtA, "p1")
	if rA2.AgentsSHA256 == rA1.AgentsSHA256 || rA2.GuideSHA256 != rA1.GuideSHA256 || rA2.PromptSHA256 != rA1.PromptSHA256 {
		t.Fatalf("single file change unexpected: before=%+v after=%+v", rA1, rA2)
	}
	rA3 := captureInstructionRevisions(wtA, "p2")
	if rA3.PromptSHA256 == rA2.PromptSHA256 || rA3.AgentsSHA256 != rA2.AgentsSHA256 || rA3.GuideSHA256 != rA2.GuideSHA256 {
		t.Fatalf("prompt change unexpected: before=%+v after=%+v", rA2, rA3)
	}
}

func TestReviewInstructionRevisionsSizeBoundaries(t *testing.T) {
	makePattern := func(n int) []byte {
		buf := make([]byte, n)
		for i := range buf {
			buf[i] = byte(i*31 + 7)
		}
		return buf
	}
	atLimitMinus1 := makePattern(maxInstructionBytes - 1)
	atLimit := makePattern(maxInstructionBytes)
	overLimit := makePattern(maxInstructionBytes + 1)

	cases := []struct {
		name   string
		agents []byte
		guide  []byte
		wantA  string
		wantG  string
	}{
		{"limit-1 and limit", atLimitMinus1, atLimit, reviewSumHex(atLimitMinus1), reviewSumHex(atLimit)},
		{"over and limit", overLimit, atLimit, "", reviewSumHex(atLimit)},
		{"limit and over", atLimit, overLimit, reviewSumHex(atLimit), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			reviewWriteBytes(t, dir, "AGENTS.md", tc.agents)
			reviewWriteBytes(t, dir, "GUIDE.md", tc.guide)
			got := captureInstructionRevisions(dir, "abc")
			want := instructionRevisions{PromptSHA256: reviewSHA256ABC, AgentsSHA256: tc.wantA, GuideSHA256: tc.wantG}
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}

	// Single-byte mutation at the exact final byte of a 1 MiB file changes digest.
	alt := append([]byte(nil), atLimit...)
	alt[len(alt)-1] ^= 0xff
	if reviewSumHex(alt) == reviewSumHex(atLimit) {
		t.Fatal("test setup error")
	}
	dir := t.TempDir()
	reviewWriteBytes(t, dir, "AGENTS.md", alt)
	if got := captureInstructionRevisions(dir, ""); got.AgentsSHA256 != reviewSumHex(alt) {
		t.Fatalf("exact-limit mutated digest = %q, want %q", got.AgentsSHA256, reviewSumHex(alt))
	}
}

func reviewUnsafeBuilders() map[string]func(t *testing.T, dir, targetPath, outside string) {
	return map[string]func(t *testing.T, dir, targetPath, outside string){
		"symlink to sibling file": func(t *testing.T, dir, targetPath, _ string) {
			reviewWriteBytes(t, dir, "inside.md", []byte("abc"))
			reviewSymlinkOrSkip(t, "inside.md", targetPath)
		},
		"absolute symlink inside root": func(t *testing.T, dir, targetPath, _ string) {
			inside := filepath.Join(dir, "abs-inside.md")
			reviewWriteBytes(t, dir, "abs-inside.md", []byte("abc"))
			reviewSymlinkOrSkip(t, inside, targetPath)
		},
		"symlink to outside file": func(t *testing.T, _, targetPath, outside string) {
			reviewSymlinkOrSkip(t, outside, targetPath)
		},
		"symlink to inside dir": func(t *testing.T, dir, targetPath, _ string) {
			if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o700); err != nil {
				t.Fatal(err)
			}
			reviewSymlinkOrSkip(t, "subdir", targetPath)
		},
		"symlink to outside dir": func(t *testing.T, _, targetPath, _ string) {
			reviewSymlinkOrSkip(t, t.TempDir(), targetPath)
		},
		"chained symlink inside root": func(t *testing.T, dir, targetPath, _ string) {
			reviewWriteBytes(t, dir, "leaf.md", []byte("abc"))
			reviewSymlinkOrSkip(t, "leaf.md", filepath.Join(dir, "hop.md"))
			reviewSymlinkOrSkip(t, "hop.md", targetPath)
		},
		"symlink loop": func(t *testing.T, _, targetPath, _ string) {
			reviewSymlinkOrSkip(t, filepath.Base(targetPath), targetPath)
		},
		"dangling symlink": func(t *testing.T, _, targetPath, _ string) {
			reviewSymlinkOrSkip(t, "missing.md", targetPath)
		},
		"directory": func(t *testing.T, _, targetPath, _ string) {
			if err := os.Mkdir(targetPath, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"fifo": func(t *testing.T, _, targetPath, _ string) {
			reviewFIFOOrSkip(t, targetPath)
		},
		"unreadable": func(t *testing.T, _, targetPath, _ string) {
			reviewUnreadableOrSkip(t, targetPath)
		},
	}
}

func TestReviewInstructionRevisionsRejectsLinksAndSpecials(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.md")
	reviewWriteBytes(t, filepath.Dir(outside), "outside.md", []byte("abc"))

	for kind, build := range reviewUnsafeBuilders() {
		for _, name := range reviewInstructionFiles {
			t.Run(kind+"/"+name, func(t *testing.T) {
				dir := t.TempDir()
				other := reviewOtherFile(name)
				reviewWriteBytes(t, dir, other, []byte("ok"))
				build(t, dir, filepath.Join(dir, name), outside)

				done := make(chan instructionRevisions, 1)
				go func() { done <- captureInstructionRevisions(dir, "abc") }()
				select {
				case got := <-done:
					if reviewDigestFor(got, name) != "" {
						t.Fatalf("%s accepted unsafe %s: %+v", name, kind, got)
					}
					if reviewDigestFor(got, other) != reviewSumHex([]byte("ok")) || got.PromptSHA256 != reviewSHA256ABC {
						t.Fatalf("unsafe %s broke isolation: %+v", kind, got)
					}
				case <-time.After(3 * time.Second):
					t.Fatalf("captureInstructionRevisions blocked on %s/%s", kind, name)
				}
			})
		}
	}
}

type countingReader struct {
	remaining int64
	readCalls int64
	totalRead int64
	chunk     int64
	errAfter  error
}

func (c *countingReader) Read(p []byte) (int, error) {
	c.readCalls++
	if c.remaining <= 0 {
		if c.errAfter != nil {
			return 0, c.errAfter
		}
		return 0, io.EOF
	}
	n := min(int64(len(p)), c.chunk, c.remaining)
	clear(p[:n])
	c.remaining -= n
	c.totalRead += n
	return int(n), nil
}

func TestReviewBoundedSHA256CapsReadsAndRejectsErrors(t *testing.T) {
	t.Run("huge stream stops at limit+1", func(t *testing.T) {
		r := &countingReader{remaining: 10 * maxInstructionBytes, chunk: 16 * 1024}
		if got := boundedSHA256(r); got != "" {
			t.Fatalf("digest = %q, want empty", got)
		}
		if r.totalRead != maxInstructionBytes+1 {
			t.Fatalf("totalRead = %d, want %d", r.totalRead, maxInstructionBytes+1)
		}
	})
	t.Run("exact limit succeeds", func(t *testing.T) {
		r := &countingReader{remaining: maxInstructionBytes, chunk: 16 * 1024}
		want := reviewSumHex(make([]byte, maxInstructionBytes))
		if got := boundedSHA256(r); got != want {
			t.Fatalf("digest = %q, want %q", got, want)
		}
	})
	t.Run("error at EOF after exact limit fails", func(t *testing.T) {
		r := &countingReader{remaining: maxInstructionBytes, chunk: 16 * 1024, errAfter: errors.New("io fail")}
		if got := boundedSHA256(r); got != "" {
			t.Fatalf("digest = %q, want empty", got)
		}
	})
}

func reviewOpenAndApprove(t *testing.T, dir, name string) (*os.Root, fs.FileInfo) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	info, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	return root, info
}

func TestReviewInstructionRevisionsRejectsUnixSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets skipped on windows")
	}
	for _, name := range reviewInstructionFiles {
		t.Run(name, func(t *testing.T) {
			// Use a short directory name so the unix socket path stays under sun_path limits.
			dir, err := os.MkdirTemp("", "kv")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			other := reviewOtherFile(name)
			reviewWriteBytes(t, dir, other, []byte("ok"))
			reviewSocketOrSkip(t, filepath.Join(dir, name))

			got := captureInstructionRevisions(dir, "abc")
			if reviewDigestFor(got, name) != "" {
				t.Fatalf("%s accepted unix socket: %+v", name, got)
			}
			if reviewDigestFor(got, other) != reviewSumHex([]byte("ok")) || got.PromptSHA256 != reviewSHA256ABC {
				t.Fatalf("unix socket broke isolation: %+v", got)
			}
		})
	}
}

func TestReviewOpenedInstructionPostLstatMutations(t *testing.T) {
	t.Run("grown past limit after stat", testReviewPostLstatGrown)
	t.Run("swapped to directory", testReviewPostLstatDirectory)
	t.Run("swapped to symlink to outside", testReviewPostLstatOutsideSymlink)
	t.Run("swapped to unix socket", testReviewPostLstatUnixSocket)
	t.Run("truncated after stat", testReviewPostLstatTruncated)
	t.Run("swapped to symlink to moved same inode", testReviewPostLstatMovedSameInode)
}

func testReviewPostLstatGrown(t *testing.T) {
	dir := t.TempDir()
	reviewWriteBytes(t, dir, "AGENTS.md", []byte("small"))
	root, approved := reviewOpenAndApprove(t, dir, "AGENTS.md")

	f, err := os.OpenFile(filepath.Join(dir, "AGENTS.md"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, maxInstructionBytes)); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	if got := openedInstructionSHA256(root, "AGENTS.md", approved); got != "" {
		t.Fatalf("grown file digest = %q, want empty", got)
	}
}

func testReviewPostLstatDirectory(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "AGENTS.md")
	reviewWriteBytes(t, dir, "AGENTS.md", []byte("abc"))
	root, approved := reviewOpenAndApprove(t, dir, "AGENTS.md")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := openedInstructionSHA256(root, "AGENTS.md", approved); got != "" {
		t.Fatalf("swapped dir digest = %q, want empty", got)
	}
}

func testReviewPostLstatOutsideSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "ext.md")
	reviewWriteBytes(t, filepath.Dir(outside), "ext.md", []byte("abc"))
	p := filepath.Join(dir, "AGENTS.md")
	reviewWriteBytes(t, dir, "AGENTS.md", []byte("abc"))
	root, approved := reviewOpenAndApprove(t, dir, "AGENTS.md")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	reviewSymlinkOrSkip(t, outside, p)
	if got := openedInstructionSHA256(root, "AGENTS.md", approved); got != "" {
		t.Fatalf("swapped outside symlink digest = %q, want empty", got)
	}
}

func testReviewPostLstatUnixSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets skipped on windows")
	}
	dir, err := os.MkdirTemp("", "kv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	p := filepath.Join(dir, "AGENTS.md")
	reviewWriteBytes(t, dir, "AGENTS.md", []byte("abc"))
	root, approved := reviewOpenAndApprove(t, dir, "AGENTS.md")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	reviewSocketOrSkip(t, p)
	if got := openedInstructionSHA256(root, "AGENTS.md", approved); got != "" {
		t.Fatalf("swapped socket digest = %q, want empty", got)
	}
}

func testReviewPostLstatTruncated(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "AGENTS.md")
	reviewWriteBytes(t, dir, "AGENTS.md", []byte("abc"))
	root, approved := reviewOpenAndApprove(t, dir, "AGENTS.md")
	if err := os.Truncate(p, 0); err != nil {
		t.Fatal(err)
	}
	if got := openedInstructionSHA256(root, "AGENTS.md", approved); got != reviewSHA256Empty {
		t.Fatalf("truncated file digest = %q, want empty-file digest %s", got, reviewSHA256Empty)
	}
}

func testReviewPostLstatMovedSameInode(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "AGENTS.md")
	moved := filepath.Join(dir, "moved.md")
	reviewWriteBytes(t, dir, "AGENTS.md", []byte("abc"))
	root, approved := reviewOpenAndApprove(t, dir, "AGENTS.md")
	if err := os.Rename(p, moved); err != nil {
		t.Fatal(err)
	}
	reviewSymlinkOrSkip(t, "moved.md", p)
	got := openedInstructionSHA256(root, "AGENTS.md", approved)
	t.Logf("in-root rename+symlink to same inode returned %q (os.Root follows in-root symlinks; os.SameFile passes)", got)
}

func reviewSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	snap := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		extra := ""
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			extra, err = os.Readlink(path)
		case info.Mode().IsRegular():
			var body []byte
			body, err = os.ReadFile(path)
			extra = string(body)
		}
		if err != nil {
			return err
		}
		snap[path] = fmt.Sprintf("%v|%d|%d|%x", info.Mode(), info.Size(), info.ModTime().UnixNano(), extra)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestReviewInstructionRevisionsNoMutationAndReadOnlyDir(t *testing.T) {
	dir := t.TempDir()
	reviewWriteBytes(t, dir, "AGENTS.md", []byte("abc"))
	reviewWriteBytes(t, dir, "GUIDE.md", []byte("guide"))
	reviewWriteBytes(t, dir, "extra.txt", []byte("untouched"))
	before := reviewSnapshot(t, dir)

	got := captureInstructionRevisions(dir, "abc")
	want := instructionRevisions{
		PromptSHA256: reviewSHA256ABC,
		AgentsSHA256: reviewSHA256ABC,
		GuideSHA256:  reviewSumHex([]byte("guide")),
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if after := reviewSnapshot(t, dir); !maps.Equal(before, after) {
		t.Fatalf("worktree mutated:\nbefore=%v\nafter =%v", before, after)
	}

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if gotRO := captureInstructionRevisions(dir, "abc"); gotRO != want {
			t.Fatalf("read-only dir: got %+v, want %+v", gotRO, want)
		}
	}
}

func TestReviewInstructionRevisionsConcurrent(t *testing.T) {
	dir := t.TempDir()
	reviewWriteBytes(t, dir, "AGENTS.md", []byte("abc"))
	reviewWriteBytes(t, dir, "GUIDE.md", make([]byte, maxInstructionBytes+1))

	want := instructionRevisions{PromptSHA256: reviewSHA256ABC, AgentsSHA256: reviewSHA256ABC}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Go(func() {
			for range 20 {
				if got := captureInstructionRevisions(dir, "abc"); got != want {
					errs <- fmt.Errorf("got %+v, want %+v", got, want)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
