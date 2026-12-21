package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
)

func TestOfflineSetup(t *testing.T) {
	repo := setupGitRepo(t)
	base := []string{"--repo", repo}
	mustRunOK(t, base, "init")
	marker := filepath.Join(t.TempDir(), "invoked")
	stub := writeExecutableStub(t, "launcher", "#!/bin/sh\ntouch '"+marker+"'\n")
	missing := filepath.Join(t.TempDir(), "absent")
	configureFamilyWakeCmds(t, repo, stub, stub, missing)
	requireSetupProblems(t, repo, missing, "families.gemini.wake_cmd", "target branch main checked out", "switch", "permissions=unknown", "quota=unknown")
	if err := os.WriteFile(missing, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	runGitOut(t, repo, "switch", "--detach")
	out := mustRunOK(t, []string{"--repo", repo, "--json"}, "doctor", "--setup")
	assertJSONOK(t, out)
	if !strings.Contains(out, `"provider_permissions":"unknown"`) || !strings.Contains(out, `"quota":"unknown"`) {
		t.Fatal(out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("setup ran launcher")
	}
	if err := os.Rename(filepath.Join(repo, ".kvasir", "worktrees"), filepath.Join(repo, "saved")); err != nil {
		t.Fatal(err)
	}
	requireSetupProblems(t, repo, "worktree access", "init")
}

func requireSetupProblems(t *testing.T, repo string, want ...string) {
	t.Helper()
	code, out, diag := runCLI(t, "--repo", repo, "doctor", "--setup")
	if code != bus.ExitConfig || out != "" {
		t.Fatalf("%d: %s %s", code, out, diag)
	}
	for _, part := range want {
		if !strings.Contains(diag, part) {
			t.Errorf("missing %q in %s", part, diag)
		}
	}
}
