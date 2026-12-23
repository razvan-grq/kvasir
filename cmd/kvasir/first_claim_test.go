package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/worktree"
)

// Use the public files verbatim and play both roles without invoking providers.
func TestFirstClaimExample(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	example := filepath.Join("..", "..", "docs", "examples", "first-claim")
	cfg, err := os.ReadFile(filepath.Join(example, "kvasir.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(repo, "kvasir.toml"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	runGitOut(t, repo, "rm", "hello.txt")
	commitFixtureFile(t, repo, "kvasir.toml", "example")
	runGitOut(t, repo, "switch", "-c", "operator")
	base := []string{"--repo", repo}
	mustRunOK(t, base, "init", "--branch", "main")
	mustRunOK(t, base, "open", "--stm", "STM-0001", "--actor", "claude")
	for _, file := range []string{"source", "brief"} {
		mustRunOK(t, base, "context", "publish-"+file, "--file", filepath.Join(example, file+".json"))
	}
	mustRunOK(t, base, "context", "check", "--stm", "STM-0001", "--id", "H-0001", "--kind", "implement")
	mustRunOK(t, base, "delegate", "--stm", "STM-0001", "--id", "H-0001", "--dedupe", "first", "--cap", "core", "--write", "hello.txt", "--actor", "claude")
	if out := mustRunOK(t, base, "claim", "--actor", "codex"); !strings.Contains(out, "H-0001") {
		t.Fatal(out)
	}
	trees := filepath.Join(repo, ".kvasir", "worktrees")
	impl := filepath.Join(trees, "kvasir__STM-0001__H-0001__e1")
	if err := os.WriteFile(filepath.Join(impl, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, impl, "hello.txt", "add greeting")
	mustRunOK(t, base, "deliver", "--id", "H-0001", "--actor", "codex", "--epoch", "1",
		"--commit", gitOut(t, impl, "rev-parse", "HEAD"), "--fidelity", "reproduced", "--permanence", "automated")

	mustRunOK(t, base, "delegate", "--stm", "STM-0001", "--id", "H-0002", "--dedupe", "review",
		"--kind", "verify", "--parent", "H-0001", "--exclude", "codex", "--write", "tests/**", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "claude")
	review := filepath.Join(trees, "kvasir__STM-0001__H-0002__e1")
	mustRunOK(t, base, "deliver", "--id", "H-0002", "--actor", "claude", "--epoch", "1",
		"--commit", gitOut(t, review, "rev-parse", "HEAD"), "--verdict", "approve", "--fidelity", "read", "--permanence", "none")

	approveSecondReview(t, repo, "STM-0001", "H-0001", "claude")

	// A failed land also exits zero, leaving the handoff delivered.
	gitOut(t, repo, "checkout", "-q", "--detach")
	if out := mustRunOK(t, base, "land", "--stm", "STM-0001", "--actor", "claude"); !strings.Contains(out, "STM-0001 -> settled") {
		t.Fatal(out)
	}
	checkFirstClaimGreeting(t, cfg)
}

func checkFirstClaimGreeting(t *testing.T, data []byte) {
	t.Helper()
	cfg, err := worktree.DecodeConfig(string(data), "main")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	runner := worktree.NewExecRunner(func() string { return dir })
	for _, contents := range []string{"hello\n", "hello", "hello\nextra\n", "hello\n\n", "hello\r\n", "Hello\n"} {
		if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
		err := runner.Run(t.Context(), cfg.IntegrationCmd, 5*time.Second, true)
		if wantOK := contents == "hello\n"; (err == nil) != wantOK {
			t.Errorf("integration_cmd for %q returned %v, want success=%t", contents, err, wantOK)
		}
	}
}
