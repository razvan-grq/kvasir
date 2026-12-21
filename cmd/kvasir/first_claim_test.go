package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Use the public files verbatim. Stop before any provider invocation.
func TestFirstClaimExample(t *testing.T) {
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
}
