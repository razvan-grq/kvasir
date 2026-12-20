package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
)

func TestGR81CLISafeLandEndToEnd(t *testing.T) {
	dir := setupGitRepo(t)
	base := []string{"--repo", dir, "--json"}
	mustRunOK(t, base, "init", "--branch", "main")
	mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "H-1", "--dedupe", "d1",
		"--kind", "implement", "--cap", "core", "--write", "hello.txt,hello_test.go", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "gemini")

	wt := filepath.Join(dir, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1")
	commit := commitGR81Fix(t, wt)
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1",
		"--commit", commit, "--fidelity", "reproduced", "--permanence", "automated")
	mustRunOK(t, base, "settle", "--id", "H-1", "--actor", "claude")
	wantLanded := gitOut(t, dir, "rev-parse", "refs/heads/kvasir/STM-1/integration")
	_ = commit

	// 1. Clean primary checkout holding main -> refused, unchanged.
	oldMain := gitOut(t, dir, "rev-parse", "refs/heads/main")
	assertLandRefused(t, base, "refs/heads/main", filepath.Base(dir))
	if got := gitOut(t, dir, "rev-parse", "refs/heads/main"); got != oldMain {
		t.Fatalf("main moved on clean primary refusal: %s -> %s", oldMain, got)
	}

	// 2. Dirty primary checkout (staged + unstaged + untracked) -> refused, all user state intact.
	seedDirtyState(t, dir)
	beforeStatus, beforeCached, beforeUnstaged := captureDirtyState(t, dir)
	assertLandRefused(t, base, "refs/heads/main", filepath.Base(dir))
	assertDirtyStateUnchanged(t, dir, beforeStatus, beforeCached, beforeUnstaged)

	// Clean up primary dirty state and detach primary HEAD; attach main in spaced linked worktree.
	gitOut(t, dir, "reset", "-q", "--hard", oldMain)
	_ = os.Remove(filepath.Join(dir, "untracked.txt"))
	gitOut(t, dir, "checkout", "-q", "--detach", oldMain)

	linked := filepath.Join(t.TempDir(), "wt with spaces")
	gitOut(t, dir, "worktree", "add", "-q", linked, "main")
	assertLandRefused(t, base, "refs/heads/main", "wt with spaces")
	seedDirtyState(t, linked)
	lStatus, lCached, lUnstaged := captureDirtyState(t, linked)
	assertLandRefused(t, base, "refs/heads/main", "wt with spaces")
	assertDirtyStateUnchanged(t, linked, lStatus, lCached, lUnstaged)

	// 3. Free main in linked worktree (switch to unrelated branch), retry same land -> succeeds!
	gitOut(t, linked, "checkout", "-q", "-b", "work/unrelated")
	mustRunOK(t, base, "land", "--stm", "STM-1", "--actor", "claude")
	if got := gitOut(t, dir, "rev-parse", "refs/heads/main"); got != wantLanded {
		t.Fatalf("expected landed main=%s, got %s", wantLanded, got)
	}
	if got := gitOut(t, dir, "show", "refs/heads/main:hello.txt"); got != "v2" {
		t.Fatalf("expected landed hello.txt=v2, got %q", got)
	}
	if got := gitOut(t, dir, "show", "refs/heads/main:hello_test.go"); got != "package p" {
		t.Fatalf("expected landed hello_test.go present, got %q", got)
	}
	assertDirtyStateUnchanged(t, linked, lStatus, lCached, lUnstaged)
	assertJSONOK(t, mustRunOK(t, base, "doctor"))
	if got := gitOut(t, dir, "status", "--porcelain"); got != "" {
		t.Fatalf("detached primary should remain clean with no staged rollback, got %q", got)
	}
}

func commitGR81Fix(t *testing.T, wt string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wt, "hello.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "hello_test.go"), []byte("package p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, wt, "add", "hello.txt", "hello_test.go")
	gitOut(t, wt, "commit", "-qm", "gr81 fix")
	return gitOut(t, wt, "rev-parse", "HEAD")
}

func assertLandRefused(t *testing.T, base []string, wantRef, wantPathSubstr string) {
	t.Helper()
	code, out, stderr := runCLI(t, append(append([]string{}, base...), "land", "--stm", "STM-1", "--actor", "claude")...)
	combined := out + stderr
	if code != bus.ExitConflict || !strings.Contains(combined, wantRef) || !strings.Contains(combined, wantPathSubstr) {
		t.Fatalf("expected exit %d naming %q and %q, got code=%d out=%s err=%s", bus.ExitConflict, wantRef, wantPathSubstr, code, out, stderr)
	}
}

func seedDirtyState(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, dir, "add", "hello.txt")
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("unstaged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("keep-me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func captureDirtyState(t *testing.T, dir string) (string, string, string) {
	t.Helper()
	return gitOut(t, dir, "status", "--porcelain"), gitOut(t, dir, "diff", "--cached"), gitOut(t, dir, "diff")
}

func assertDirtyStateUnchanged(t *testing.T, dir, wantStatus, wantCached, wantUnstaged string) {
	t.Helper()
	st, cached, unstaged := captureDirtyState(t, dir)
	if st != wantStatus || cached != wantCached || unstaged != wantUnstaged {
		t.Fatalf("dirty state mutated:\nstatus: %q vs %q\ncached: %q vs %q\nunstaged: %q vs %q", st, wantStatus, cached, wantCached, unstaged, wantUnstaged)
	}
	data, err := os.ReadFile(filepath.Join(dir, "untracked.txt"))
	if err != nil || string(data) != "keep-me\n" {
		t.Fatalf("untracked file mutated: %q err=%v", data, err)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
