package worktree

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestParseWorktreesWithRef(t *testing.T) {
	raw := []byte(strings.Join([]string{
		"worktree /tmp/repo main", "HEAD 1111", "branch refs/heads/main", "",
		"worktree /tmp/repo-main2", "HEAD 2222", "branch refs/heads/main2", "",
		"worktree /tmp/repo-feat", "HEAD 3333", "branch refs/heads/feature/main", "",
		"worktree /tmp/repo-detached", "HEAD 4444", "detached", "",
		"worktree /tmp/repo-bare", "bare", "",
	}, "\x00") + "\x00")

	got, err := parseWorktreesWithRef(raw, "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/tmp/repo main"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if _, err := parseWorktreesWithRef(nil, "refs/heads/main"); err == nil {
		t.Fatal("expected error on empty worktree list")
	}
	if _, err := parseWorktreesWithRef([]byte("HEAD 123\x00\x00"), "refs/heads/main"); err == nil {
		t.Fatal("expected error on unparseable worktree list")
	}
}

func TestWorktreesWithRefAndCASGuard(t *testing.T) {
	repo, base, next := initTwoCommitRepo(t)
	ga := NewGitAdapter(repo, "main")

	// Primary checkout holds refs/heads/main -> WorktreesWithRef reports it and CASUpdateRef refuses.
	holders, err := ga.WorktreesWithRef(t.Context(), "refs/heads/main")
	if err != nil || len(holders) != 1 {
		t.Fatalf("expected 1 holder for main, got %v err=%v", holders, err)
	}
	err = ga.CASUpdateRef(t.Context(), "refs/heads/main", base, next)
	var refused *bus.RefUpdateRefusedError
	if !errors.As(err, &refused) || refused.Ref != "refs/heads/main" || len(refused.Holders) != 1 {
		t.Fatalf("expected *bus.RefUpdateRefusedError on checked-out main, got %v", err)
	}

	// Kvasir refs remain unaffected by target checkout guard.
	kRef := "refs/heads/kvasir/STM-1/integration"
	if err := ga.UpdateRef(t.Context(), kRef, base); err != nil {
		t.Fatal(err)
	}
	if err := ga.CASUpdateRef(t.Context(), kRef, base, next); err != nil {
		t.Fatalf("kvasir ref CAS must stay allowed: %v", err)
	}

	assertLinkedSpacedWorktreeGuard(t, ga, repo, base, next)
}

func assertLinkedSpacedWorktreeGuard(t *testing.T, ga *GitAdapter, repo string, base, next model.CommitHash) {
	t.Helper()
	// Detach primary, attach main in a linked worktree whose path contains spaces.
	runGitOK(t, repo, "checkout", "--detach", string(base))
	linked := filepath.Join(t.TempDir(), "linked wt with spaces")
	runGitOK(t, repo, "worktree", "add", linked, "main")

	holders, err := ga.WorktreesWithRef(t.Context(), "refs/heads/main")
	if err != nil || len(holders) != 1 || !strings.HasSuffix(holders[0], "linked wt with spaces") {
		t.Fatalf("expected spaced linked holder, got %v err=%v", holders, err)
	}
	err = ga.CASUpdateRef(t.Context(), "refs/heads/main", base, next)
	var refused *bus.RefUpdateRefusedError
	if !errors.As(err, &refused) || len(refused.Holders) != 1 || !strings.HasSuffix(refused.Holders[0], "linked wt with spaces") {
		t.Fatalf("expected *bus.RefUpdateRefusedError naming linked worktree, got %v", err)
	}

	// Free main by switching linked worktree to another branch -> CASUpdateRef succeeds.
	runGitOK(t, linked, "checkout", "-b", "work/other")
	if err := ga.CASUpdateRef(t.Context(), "refs/heads/main", base, next); err != nil {
		t.Fatalf("expected CASUpdateRef to succeed once main is free, got %v", err)
	}
}

func initTwoCommitRepo(t *testing.T) (string, model.CommitHash, model.CommitHash) {
	t.Helper()
	repo := t.TempDir()
	runGitOK(t, repo, "init", "-q", "-b", "main")
	runGitOK(t, repo, "config", "user.name", "GR-81 Test")
	runGitOK(t, repo, "config", "user.email", "gr81@example.invalid")
	runGitOK(t, repo, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitOK(t, repo, "add", "f.txt")
	runGitOK(t, repo, "commit", "-qm", "base")
	base := model.CommitHash(strings.TrimSpace(runGitOK(t, repo, "rev-parse", "HEAD")))

	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitOK(t, repo, "commit", "-qam", "next")
	next := model.CommitHash(strings.TrimSpace(runGitOK(t, repo, "rev-parse", "HEAD")))
	runGitOK(t, repo, "reset", "-q", "--hard", string(base))
	return repo, base, next
}

func runGitOK(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("uses Git")
	}
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
