package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRedIntegrationOutput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, field, result string
	}{
		{"settle", "delivered", "failed_settle_head", "H-1 was not settled"},
		{"land", "active", "failed_land_commit", "STM-1 was not landed"},
		{"land-limit", "escalated", "failed_land_commit", "STM-1 was not landed"},
	} {
		for _, mode := range []string{"human", "json"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				repo := setupGitRepo(t)
				prepareRedIntegration(t, repo, tc.name)
				base := []string{"--repo", repo}
				if mode == "json" {
					base = append(base, "--json")
				}
				args := []string{"settle", "--id", "H-1", "--actor", "claude"}
				if tc.name != "settle" {
					args = []string{"land", "--stm", "STM-1", "--actor", "claude"}
				}
				out := mustRunOK(t, base, args...)
				head := gitOut(t, repo, "rev-parse", "kvasir/STM-1/integration")
				if mode == "json" {
					checkRedEnvelope(t, out, tc.status, tc.field, head)
					return
				}
				if tc.name == "land-limit" {
					// The failed merge stays in the worktree without advancing the ref.
					head = gitOut(t, filepath.Join(repo, ".kvasir", "integration-worktree"), "rev-parse", "HEAD")
				}
				for _, want := range []string{"integration failed", head, tc.result, tc.status} {
					if !strings.Contains(out, want) {
						t.Errorf("missing %q in %s", want, out)
					}
				}
			})
		}
	}
}

func prepareRedIntegration(t *testing.T, repo, verb string) {
	t.Helper()
	path := filepath.Join(repo, "kvasir.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(raw), `["true"]`, `["test","!","-f","red.txt"]`, 1)
	if verb == "land-limit" {
		cfg = strings.Replace(cfg, "max_slices_per_stimulus = 32", "max_slices_per_stimulus = 1", 1)
	}
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, repo, "kvasir.toml", "fail integration when red.txt exists")
	if verb == "settle" {
		commitRedMarker(t, repo)
	}
	maintenanceClaim(t, repo)
	base := []string{"--repo", repo}
	commit := commitInClaimWorktree(t, filepath.Join(repo, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1"))
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1", "--commit", commit, "--fidelity", "reproduced", "--permanence", "automated")
	if verb != "settle" {
		mustRunOK(t, base, "settle", "--id", "H-1", "--actor", "claude")
		// Diverge the target so land must merge and re-run integration.
		commitRedMarker(t, repo)
		gitOut(t, repo, "checkout", "--detach")
	}
}

func commitRedMarker(t *testing.T, repo string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "red.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, repo, "red.txt", "break integration")
}

func checkRedEnvelope(t *testing.T, out, status, field, head string) {
	t.Helper()
	data, ok := assertJSONOK(t, out)["data"].(map[string]any)
	if !strings.Contains(out, "integration failed") || !strings.Contains(out, head) {
		t.Errorf("missing failure warning and attempted head in %s", out)
	}
	var recorded any = head
	if status == "escalated" {
		recorded = nil
	}
	if !ok || data[field] != recorded || data["status"] != status {
		t.Errorf("want %s with %s=%v, got %s", status, field, recorded, out)
	}
}
