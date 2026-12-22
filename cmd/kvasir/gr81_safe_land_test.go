package main

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestLandRefusesCheckedOutTargetUntilFreed(t *testing.T) {
	t.Parallel()
	dir := setupGitRepo(t)
	base := []string{"--repo", dir, "--json"}
	mustRunOK(t, base, "init", "--branch", "main")
	mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "H-1", "--dedupe", "d1",
		"--kind", "implement", "--cap", "core", "--write", "hello.txt,hello_test.go", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "gemini")

	wt := filepath.Join(dir, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1")
	commit := commitHelloFix(t, wt)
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

func commitHelloFix(t *testing.T, wt string) string {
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

func TestLandRefusesOnSecondWorktreeInspection(t *testing.T) {
	dir := setupGitRepo(t)
	base := []string{"--repo", dir, "--json"}
	mustRunOK(t, base, "init", "--branch", "main")
	mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "H-1", "--dedupe", "d1",
		"--kind", "implement", "--cap", "core", "--write", "hello.txt,hello_test.go", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "gemini")
	wt := filepath.Join(dir, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1")
	commit := commitHelloFix(t, wt)
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1",
		"--commit", commit, "--fidelity", "reproduced", "--permanence", "automated")
	mustRunOK(t, base, "settle", "--id", "H-1", "--actor", "claude")
	oldMain := gitOut(t, dir, "rev-parse", "refs/heads/main")
	wantLanded := gitOut(t, dir, "rev-parse", "refs/heads/kvasir/STM-1/integration")
	gitOut(t, dir, "checkout", "-q", "--detach", oldMain)

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"second", "attach", "late"} {
		t.Run(mode, func(t *testing.T) {
			runLandWithGitWrapper(t, dir, base, realGit, mode, oldMain)
		})
		if mode != "second" {
			gitOut(t, dir, "checkout", "-q", "--detach", oldMain)
		}
	}
	mustRunOK(t, base, "land", "--stm", "STM-1", "--actor", "claude")
	if got := gitOut(t, dir, "rev-parse", "refs/heads/main"); got != wantLanded {
		t.Fatalf("expected landed main=%s, got %s", wantLanded, got)
	}
	assertJSONOK(t, mustRunOK(t, base, "doctor"))
}

func runLandWithGitWrapper(t *testing.T, dir string, base []string, realGit, mode, oldMain string) {
	t.Helper()
	stub := t.TempDir()
	wrapper := filepath.Join(stub, "git")
	script := `#!/bin/sh
previous=
for arg in "$@"; do
  case "$previous $arg" in
    "worktree list")
      echo list >> "$REC/list"
      n=$(wc -l < "$REC/list" | tr -d ' ')
      case "$MODE:$n" in
        second:2) echo 'injected second failure' >&2; exit 1;;
        attach:2) "$REAL" -C "$REPO" switch -q main || exit 99;;
        late:2)
          if grep -q '"pending_head":{' "$REPO/.kvasir/stimuli/STM-1.json"; then
            "$REAL" -C "$REPO" switch -q main || exit 99
          fi;;
      esac;;
    *" update-ref") updating=yes;;
    *" refs/heads/main") if [ "$updating" = yes ]; then echo cas >> "$REC/cas"; fi;;
  esac
  previous=$arg
done
exec "$REAL" "$@"
`
	t.Setenv("REPO", dir)
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REAL", realGit)
	t.Setenv("MODE", mode)
	t.Setenv("REC", stub)
	wantDetail := "KV-19"
	if mode != "second" {
		wantDetail = filepath.Base(dir)
	}
	assertLandRefused(t, base, "refs/heads/main", wantDetail)
	if _, err := os.Stat(filepath.Join(stub, "cas")); err == nil {
		t.Fatalf("%s: git update-ref must not be launched on refusal", mode)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".kvasir", "stimuli", "STM-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stm model.Stimulus
	if err := json.Unmarshal(raw, &stm); err != nil {
		t.Fatal(err)
	}
	if stm.PendingHead != nil || stm.Status != model.StimulusActive {
		t.Fatalf("%s: expected cleared pending_head and active status on disk before status, got %+v", mode, stm)
	}
	if got := gitOut(t, dir, "rev-parse", "refs/heads/main"); got != oldMain {
		t.Fatalf("%s: main moved unexpectedly: %s -> %s", mode, oldMain, got)
	}
}
