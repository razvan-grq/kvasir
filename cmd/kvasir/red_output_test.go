package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailedLandOutput(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	path := filepath.Join(repo, "kvasir.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(raw), `["true"]`, `["test","!","-f","red.txt"]`, 1)
	for name, data := range map[string]string{"kvasir.toml": cfg, "red.txt": ""} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		commitFixtureFile(t, repo, name, "fail the checks when red.txt exists")
	}
	maintenanceClaim(t, repo)
	base := []string{"--repo", repo, "--json"}
	commit := commitInClaimWorktree(t, filepath.Join(repo, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1"))
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1", "--commit", commit, "--fidelity", "reproduced", "--permanence", "automated")
	gitOut(t, repo, "checkout", "-q", "--detach")
	target := gitOut(t, repo, "rev-parse", "refs/heads/main")

	land := []string{"land", "--stm", "STM-1", "--actor", "claude"}
	out := mustRunOK(t, base, land...)
	data, ok := assertJSONOK(t, out)["data"].(map[string]any)
	if !ok || data["failed_land_base"] != target || data["status"] != "delivered" || !strings.Contains(out, "integration failed") {
		t.Fatalf("want a delivered handoff with failed_land_base=%s, got %s", target, out)
	}
	mustRunOK(t, base, "rework", "--id", "H-1", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "gemini")
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "2", "--commit",
		mergeInto(t, filepath.Join(repo, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e2"), target), "--fidelity", "reproduced", "--permanence", "automated")
	approveRework(t, base)
	out = mustRunOK(t, base[:2], land...)
	for _, want := range []string{"integration failed on target commit " + target, "STM-1 was not landed", "delivered"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func mergeInto(t *testing.T, dir, commit string) string {
	t.Helper()
	gitOut(t, dir, "merge", "-q", "--no-edit", commit)
	return gitOut(t, dir, "rev-parse", "HEAD")
}

// approveRework supplies both reviews that every reworked slice of STM-1 needs.
func approveRework(t *testing.T, base []string) {
	t.Helper()
	repo := base[1]
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "V-2", "--dedupe", "v2", "--kind", "verify", "--parent", "H-1", "--exclude", "gemini", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "claude")
	mustRunOK(t, base, "deliver", "--id", "V-2", "--actor", "claude", "--epoch", "1",
		"--commit", gitOut(t, repo, "rev-parse", "kvasir/STM-1/H-1/e2"), "--verdict", "approve", "--fidelity", "reproduced", "--permanence", "automated")
	approveSecondReview(t, repo, "STM-1", "H-1", "claude")
}
