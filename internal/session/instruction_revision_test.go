package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
)

// Published SHA-256 test vectors (FIPS 180-2) plus the empty input.
const (
	sha256Empty    = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	sha256ABC      = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	sha256TwoBlock = "248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1"
	twoBlockInput  = "abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq"
	sha256HelloLF  = "5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03"
)

var instructionNames = []string{"AGENTS.md", "GUIDE.md"}

func writeInstruction(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func instructionDigest(r instructionRevisions, name string) string {
	if name == "AGENTS.md" {
		return r.AgentsSHA256
	}
	return r.GuideSHA256
}

func otherInstruction(name string) string {
	if name == "AGENTS.md" {
		return "GUIDE.md"
	}
	return "AGENTS.md"
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
}

func fifoOrSkip(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no FIFOs on windows")
	}
	if out, err := exec.CommandContext(t.Context(), "mkfifo", path).CombinedOutput(); err != nil {
		t.Skipf("mkfifo unavailable: %v %s", err, out)
	}
}

func TestCaptureInstructionRevisionsKnownHashes(t *testing.T) {
	dir := t.TempDir()
	writeInstruction(t, dir, "AGENTS.md", twoBlockInput)
	writeInstruction(t, dir, "GUIDE.md", "hello\n")

	got := captureInstructionRevisions(dir, "abc")
	want := instructionRevisions{PromptSHA256: sha256ABC, AgentsSHA256: sha256TwoBlock, GuideSHA256: sha256HelloLF}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestCaptureInstructionRevisionsHashesExactBytes(t *testing.T) {
	dir := t.TempDir()
	seen := make(map[string]string)
	for _, body := range []string{"abc", "abc\n", "abc\r\n", " abc", "ABC", "abc\x00", "\ufeffabc", " ", "\n"} {
		writeInstruction(t, dir, "AGENTS.md", body)
		got := captureInstructionRevisions(dir, body)
		if len(got.PromptSHA256) != 64 || got.AgentsSHA256 != got.PromptSHA256 {
			t.Fatalf("body %q: got %+v, want one digest for prompt and file", body, got)
		}
		if prev, dup := seen[got.PromptSHA256]; dup {
			t.Fatalf("bodies %q and %q share a digest", prev, body)
		}
		seen[got.PromptSHA256] = body
	}
}

func TestCaptureInstructionRevisionsChangedAndDistinctWorktrees(t *testing.T) {
	parent := t.TempDir()
	writeInstruction(t, parent, "AGENTS.md", "parent")
	writeInstruction(t, parent, "GUIDE.md", "parent")
	first := filepath.Join(parent, "first")
	second := filepath.Join(parent, "second")
	for _, dir := range []string{first, second, filepath.Join(second, "nested")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeInstruction(t, first, "AGENTS.md", "abc")
	writeInstruction(t, first, "GUIDE.md", "hello\n")
	writeInstruction(t, filepath.Join(second, "nested"), "AGENTS.md", "nested")

	before := captureInstructionRevisions(first, "prompt")
	// Neither the parent nor a subdirectory supplies a missing file.
	bare := captureInstructionRevisions(second, "prompt")
	if bare != (instructionRevisions{PromptSHA256: before.PromptSHA256}) {
		t.Fatalf("bare worktree = %+v, want only the prompt digest", bare)
	}

	writeInstruction(t, first, "AGENTS.md", twoBlockInput)
	after := captureInstructionRevisions(first, "abc")
	want := instructionRevisions{PromptSHA256: sha256ABC, AgentsSHA256: sha256TwoBlock, GuideSHA256: sha256HelloLF}
	if before.AgentsSHA256 != sha256ABC || before.PromptSHA256 == sha256ABC || after != want {
		t.Fatalf("before = %+v, after = %+v, want after %+v", before, after, want)
	}
}

func TestCaptureInstructionRevisionsAbsentAndEmpty(t *testing.T) {
	dir := t.TempDir()
	if got := captureInstructionRevisions(dir, ""); got != (instructionRevisions{}) {
		t.Fatalf("absent = %+v, want zero", got)
	}
	writeInstruction(t, dir, "AGENTS.md", "")
	writeInstruction(t, dir, "GUIDE.md", "")
	want := instructionRevisions{AgentsSHA256: sha256Empty, GuideSHA256: sha256Empty}
	if got := captureInstructionRevisions(dir, ""); got != want {
		t.Fatalf("empty = %+v, want %+v", got, want)
	}
}

func TestCaptureInstructionRevisionsUnusableWorktreeKeepsPrompt(t *testing.T) {
	dir := t.TempDir()
	writeInstruction(t, dir, "file", "x")
	for name, worktree := range map[string]string{
		"empty":   "",
		"missing": filepath.Join(dir, "missing"),
		"file":    filepath.Join(dir, "file"),
	} {
		t.Run(name, func(t *testing.T) {
			got := captureInstructionRevisions(worktree, "abc")
			if got != (instructionRevisions{PromptSHA256: sha256ABC}) {
				t.Fatalf("got %+v, want only the prompt digest", got)
			}
		})
	}
}

// unsafeInstructions builds, at path, each kind of entry that must stay unknown.
// outside is a readable regular file beyond the worktree.
var unsafeInstructions = map[string]func(t *testing.T, path, outside string){
	"directory": func(t *testing.T, path, _ string) {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	},
	"link inside root": func(t *testing.T, path, _ string) {
		writeInstruction(t, filepath.Dir(path), "real.md", "abc")
		symlinkOrSkip(t, "real.md", path)
	},
	"link outside root": func(t *testing.T, path, outside string) {
		symlinkOrSkip(t, outside, path)
	},
	"dangling link": func(t *testing.T, path, _ string) {
		symlinkOrSkip(t, "nowhere.md", path)
	},
	"fifo": func(t *testing.T, path, _ string) {
		fifoOrSkip(t, path)
	},
	"oversized": func(t *testing.T, path, _ string) {
		writeInstruction(t, filepath.Dir(path), filepath.Base(path), strings.Repeat("a", maxInstructionBytes+1))
	},
	"unreadable": func(t *testing.T, path, _ string) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("permission bits do not block reads")
		}
		writeInstruction(t, filepath.Dir(path), filepath.Base(path), "abc")
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
	},
}

func TestCaptureInstructionRevisionsUnsafeFileIsIsolated(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.md")
	writeInstruction(t, filepath.Dir(outside), "outside.md", "abc")
	for kind, build := range unsafeInstructions {
		for _, name := range instructionNames {
			t.Run(kind+"/"+name, func(t *testing.T) {
				dir := t.TempDir()
				writeInstruction(t, dir, otherInstruction(name), "hello\n")
				build(t, filepath.Join(dir, name), outside)

				got := captureInstructionRevisions(dir, "abc")
				if digest := instructionDigest(got, name); digest != "" {
					t.Fatalf("%s digest = %s, want unknown", name, digest)
				}
				if instructionDigest(got, otherInstruction(name)) != sha256HelloLF || got.PromptSHA256 != sha256ABC {
					t.Fatalf("failure was not isolated: %+v", got)
				}
			})
		}
	}
}

func TestCaptureInstructionRevisionsExactLimit(t *testing.T) {
	// SHA-256 of 1<<20 zero bytes.
	const want = "30e14955ebf1352266dc2ff8067e68104607e750abb9d3b36582b8af909fcb58"
	dir := t.TempDir()
	for _, name := range instructionNames {
		writeInstruction(t, dir, name, string(make([]byte, 1<<20)))
	}
	got := captureInstructionRevisions(dir, "")
	if got != (instructionRevisions{AgentsSHA256: want, GuideSHA256: want}) {
		t.Fatalf("got %+v, want %s for both files", got, want)
	}
}

func TestBoundedSHA256RefusesOverflowAndReadErrors(t *testing.T) {
	for name, r := range map[string]io.Reader{
		"grown past limit": bytes.NewReader(make([]byte, maxInstructionBytes+1)),
		"read error":       iotest.ErrReader(errors.New("boom")),
		"partial read":     io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(errors.New("boom"))),
	} {
		if got := boundedSHA256(r); got != "" {
			t.Errorf("%s: digest = %s, want unknown", name, got)
		}
	}
}

func TestOpenedInstructionRefusesSwapAfterLstat(t *testing.T) {
	for name, swap := range map[string]func(t *testing.T, dir, path string){
		"other file": func(t *testing.T, dir, path string) {
			if err := os.Rename(filepath.Join(dir, "other.md"), path); err != nil {
				t.Fatal(err)
			}
		},
		"link to other file": func(t *testing.T, _, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			symlinkOrSkip(t, "other.md", path)
		},
		"fifo": func(t *testing.T, _, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			fifoOrSkip(t, path)
		},
		"removed": func(t *testing.T, _, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeInstruction(t, dir, "AGENTS.md", "abc")
			writeInstruction(t, dir, "other.md", "other")
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			approved, err := root.Lstat("AGENTS.md")
			if err != nil {
				t.Fatal(err)
			}
			if got := openedInstructionSHA256(root, "AGENTS.md", approved); got != sha256ABC {
				t.Fatalf("before swap = %q, want %s", got, sha256ABC)
			}
			swap(t, dir, filepath.Join(dir, "AGENTS.md"))
			if got := openedInstructionSHA256(root, "AGENTS.md", approved); got != "" {
				t.Fatalf("after swap = %s, want unknown", got)
			}
		})
	}
}

// snapshotTree records every entry's mode, size, mtime and regular content.
func snapshotTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		var body []byte
		if info.Mode().IsRegular() {
			if body, err = os.ReadFile(path); err != nil {
				return err
			}
		}
		out[path] = fmt.Sprintf("%v %d %d %q", info.Mode(), info.Size(), info.ModTime().UnixNano(), body)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCaptureInstructionRevisionsDoesNotMutate(t *testing.T) {
	dir := t.TempDir()
	writeInstruction(t, dir, "AGENTS.md", "abc")
	writeInstruction(t, dir, "unrelated.md", "unrelated")
	if err := os.Mkdir(filepath.Join(dir, "GUIDE.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, dir)
	captureInstructionRevisions(dir, "abc")
	if after := snapshotTree(t, dir); !maps.Equal(before, after) {
		t.Fatalf("worktree changed:\nbefore %v\nafter  %v", before, after)
	}
}
