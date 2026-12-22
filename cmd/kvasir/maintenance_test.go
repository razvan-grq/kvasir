package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
)

func TestMaintenanceRejectsPositionals(t *testing.T) {
	t.Parallel()
	base := []string{"--repo", setupGitRepo(t), "--json"}
	mustRunOK(t, base, "init")
	for _, args := range [][]string{
		{"version", "extra"},
		{"help", "extra"},
		{"session", "list", "extra"},
		{"prune", "--dry-run", "extra"},
		{"doctor", "--", "extra"},
		{"open", "--stm", "STM-1", "--actor", "claude", "extra"},
	} {
		code, out, diag := runCLI(t, append(base, args...)...)
		if code != bus.ExitUsage || diag != "" {
			t.Errorf("%v exit %d: %s %s", args, code, out, diag)
			continue
		}
		assertJSONErrorCodeAndFix(t, out, "USAGE", "kvasir")
	}
}

func maintenanceClaim(t *testing.T, dir string) {
	t.Helper()
	base := []string{"--repo", dir}
	mustRunOK(t, base, "init")
	mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "H-1", "--dedupe", "k1",
		"--write", "hello.txt", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "gemini")
}

func TestMaintenancePrune(t *testing.T) {
	t.Parallel()
	dir := setupGitRepo(t)
	maintenanceClaim(t, dir)
	base := []string{"--repo", dir, "--json"}
	mustRunOK(t, base, "escalate", "--stm", "STM-1", "--actor", "human")
	wt := filepath.Join(dir, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1")
	runGitOut(t, dir, "worktree", "lock", wt)
	code, out, _ := runCLI(t, append(base, "prune")...)
	if code != bus.ExitConflict || !strings.Contains(out, "kvasir/STM-1/H-1/e1") {
		t.Errorf("locked worktree prune exit %d: %s", code, out)
	}
	runGitOut(t, dir, "worktree", "unlock", wt)
	for _, want := range []string{`"pruned":["kvasir/STM-1/H-1/e1"]`, `"pruned":[]`} {
		for _, args := range [][]string{{"prune", "--dry-run"}, {"prune"}} {
			if got := mustRunOK(t, base, args...); !strings.Contains(got, want) {
				t.Errorf("%v want %s, got %s", args, want, got)
			}
		}
	}
}

func TestMaintenanceReviewHints(t *testing.T) {
	t.Parallel()
	dir := setupGitRepo(t)
	maintenanceClaim(t, dir)
	base := []string{"--repo", dir}
	trees := filepath.Join(dir, ".kvasir", "worktrees")
	commit := commitInClaimWorktree(t, filepath.Join(trees, "kvasir__STM-1__H-1__e1"))
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1", "--commit", commit, "--fidelity", "reproduced", "--permanence", "automated")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "H-2", "--dedupe", "v1",
		"--kind", "verify", "--parent", "H-1", "--exclude", "gemini", "--write", "hello_test.go", "--actor", "claude")
	if got := mustRunOK(t, base, "claim", "--actor", "claude"); !strings.Contains(got, "--verdict") {
		t.Errorf("review delivery needs a verdict: %s", got)
	}
	wt := filepath.Join(trees, "kvasir__STM-1__H-2__e1")
	if err := os.WriteFile(filepath.Join(wt, "hello_test.go"), []byte("package hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, wt, "hello_test.go", "review")
	sha := strings.TrimSpace(runGitOut(t, wt, "rev-parse", "HEAD"))
	got := mustRunOK(t, base, "deliver", "--id", "H-2", "--actor", "claude", "--epoch", "1", "--commit", sha, "--verdict", "approve", "--fidelity", "reproduced", "--permanence", "automated")
	if strings.Contains(got, "land") || !strings.Contains(got, "kvasir status") {
		t.Errorf("review already settled: %s", got)
	}
}

func TestPruneDirtyTerminal(t *testing.T) {
	t.Parallel()
	dir := setupGitRepo(t)
	maintenanceClaim(t, dir)
	base := []string{"--repo", dir, "--json"}
	trees := filepath.Join(dir, ".kvasir", "worktrees")
	first := filepath.Join(trees, "kvasir__STM-1__H-1__e1")
	commit := commitInClaimWorktree(t, first)
	marker := filepath.Join(first, "build.log")
	if err := os.WriteFile(marker, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRunOK(t, base, "prune", "--force")
	requireFileContains(t, marker, "preserve")
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1", "--commit", commit, "--fidelity", "reproduced", "--permanence", "automated")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "V-1", "--dedupe", "verify", "--kind", "verify", "--parent", "H-1", "--exclude", "gemini", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "claude")
	review := filepath.Join(trees, "kvasir__STM-1__V-1__e1")
	if err := os.WriteFile(filepath.Join(review, "review.log"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRunOK(t, base, "deliver", "--id", "V-1", "--actor", "claude", "--epoch", "1", "--commit", commit, "--verdict", "approve", "--fidelity", "reproduced", "--permanence", "automated")
	requireRetained(t, base, "V-1")
	gitOut(t, dir, "checkout", "-q", "--detach")
	mustRunOK(t, base, "land", "--stm", "STM-1", "--actor", "claude")
	requireRetained(t, base, "H-1")
	if err := os.Remove(filepath.Join(review, "review.log")); err != nil {
		t.Fatal(err)
	}
	checkPartialPrune(t, base, review)
	mustRunOK(t, base, "prune", "--dry-run", "--force")
	requireFileContains(t, marker, "preserve")
	mustRunOK(t, base, "prune", "--force")
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatal("terminal tree remains")
	}
}

func requireRetained(t *testing.T, base []string, id string) {
	t.Helper()
	got := mustRunOK(t, base, "status")
	if !strings.Contains(got, "retained_worktrees") || !strings.Contains(got, "kvasir/STM-1/"+id+"/e1") {
		t.Errorf("no cleanup notice for %s", id)
	}
}

func checkPartialPrune(t *testing.T, base []string, review string) {
	t.Helper()
	for _, dry := range []bool{true, false} {
		args := append([]string{}, base...)
		args = append(args, "prune")
		if dry {
			args = append(args, "--dry-run")
		}
		code, out, _ := runCLI(t, args...)
		if code != bus.ExitConflict || !strings.Contains(out, "untracked") || !strings.Contains(out, "H-1/e1") || !strings.Contains(out, "V-1/e1") {
			t.Errorf("prune %d %s", code, out)
		}
		if _, err := os.Stat(review); os.IsNotExist(err) == dry {
			t.Fatalf("unexpected clean tree after dry-run=%v: %v", dry, err)
		}
	}
}
