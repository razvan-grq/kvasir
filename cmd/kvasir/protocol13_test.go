package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each stimulus works alone. The first one landing a change to hello.txt makes the
// copy in the second stale. The reworker must see that peer while retaining the first delivery.
func TestReworkOnMovedTarget(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	config := filepath.Join(repo, "kvasir.toml")
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(data), `["true"]`, `["sh","-c","test ! -f peer.txt || cmp -s hello.txt peer.txt"]`, 1)
	if err := os.WriteFile(config, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, repo, "kvasir.toml", "integration checks consistency")
	maintenanceClaim(t, repo)
	base := []string{"--repo", repo, "--json"}
	mustRunOK(t, base, "open", "--stm", "STM-2", "--actor", "claude")
	mustRunOK(t, base, "delegate", "--stm", "STM-2", "--id", "H-2", "--dedupe", "k2", "--write", "peer.txt", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "gemini")
	wt := filepath.Join(repo, ".kvasir", "worktrees")
	first := commitInClaimWorktree(t, filepath.Join(wt, "kvasir__STM-1__H-1__e1"))
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1", "--commit", first, "--fidelity", "reproduced", "--permanence", "automated")
	second := filepath.Join(wt, "kvasir__STM-2__H-2__e1")
	prior := commitPeerCopy(t, second)
	mustRunOK(t, base, "deliver", "--id", "H-2", "--actor", "gemini", "--epoch", "1", "--commit", prior, "--fidelity", "reproduced", "--permanence", "automated")
	gitOut(t, repo, "checkout", "-q", "--detach")
	mustRunOK(t, base, "land", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "land", "--stm", "STM-2", "--actor", "claude")
	pinned := gitOut(t, repo, "rev-parse", "refs/heads/main")
	rework := mustRunOK(t, base, "rework", "--id", "H-2", "--actor", "claude")
	if !strings.Contains(rework, `"base_commit":"`+pinned+`"`) {
		t.Fatal(rework)
	}
	mustRunOK(t, base, "claim", "--actor", "gemini")
	fix := filepath.Join(wt, "kvasir__STM-2__H-2__e2")
	if gitOut(t, fix, "rev-parse", "HEAD") != prior {
		t.Fatal("lost prior delivery")
	}
	gitOut(t, fix, "merge", "--no-edit", pinned)
	sha := commitPeerCopy(t, fix)
	got := mustRunOK(t, base, "deliver", "--id", "H-2", "--actor", "gemini", "--epoch", "2", "--commit", sha, "--fidelity", "reproduced", "--permanence", "automated")
	if !strings.Contains(got, `"touched_write":["peer.txt"]`) {
		t.Fatal(got)
	}
	mustRunOK(t, base, "doctor")
}

func commitPeerCopy(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "peer.txt"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, dir, "peer.txt", "copy current peer")
	return gitOut(t, dir, "rev-parse", "HEAD")
}
