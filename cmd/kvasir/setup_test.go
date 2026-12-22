package main

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
)

func TestOfflineSetup(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	base := []string{"--repo", repo}
	mustRunOK(t, base, "init")
	marker := filepath.Join(t.TempDir(), "invoked")
	stub := writeExecutableStub(t, "launcher", "#!/bin/sh\ntouch '"+marker+"'\n")
	missing := filepath.Join(t.TempDir(), "absent")
	configureFamilyWakeCmds(t, repo, stub, stub, missing)
	requireSetupChecks(t, repo, bus.ExitConfig, map[string]string{"configuration": "ok", "executables": "failed", "families.gemini.wake_cmd": "failed", "families.claude.wake_cmd": "ok", "target_free": "failed", "worktree_access": "ok"})
	requireSetupProblems(t, repo, missing, "families.gemini.wake_cmd", "target branch main checked out", "switch", "permissions=unknown", "quota=unknown")
	if err := os.WriteFile(missing, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	runGitOut(t, repo, "switch", "--detach")
	out := mustRunOK(t, []string{"--repo", repo, "--json"}, "doctor", "--setup")
	assertJSONOK(t, out)
	requireSetupChecks(t, repo, bus.ExitOK, map[string]string{"configuration": "ok", "executables": "ok", "target_free": "ok", "worktree_access": "ok"})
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
	if strings.Contains(diag, "[SETUP]: SETUP:") {
		t.Error(diag)
	}
	for _, part := range want {
		if !strings.Contains(diag, part) {
			t.Errorf("missing %q in %s", part, diag)
		}
	}
}

func TestSetupChecksUnavailable(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	requireSetupChecks(t, repo, bus.ExitConfig, map[string]string{"inspection": "failed", "configuration": "unknown", "executables": "unknown", "worktree_access": "unknown", "target_free": "unknown"})
	mustRunOK(t, []string{"--repo", repo}, "init")
	runGitOut(t, repo, "rm", "kvasir.toml")
	runGitOut(t, repo, "commit", "-m", "missing config")
	requireSetupChecks(t, repo, bus.ExitConfig, map[string]string{"inspection": "ok", "configuration": "failed", "executables": "unknown", "worktree_access": "ok", "target_free": "failed"})
}

func requireSetupChecks(t *testing.T, repo string, exit int, want map[string]string) {
	t.Helper()
	code, out, diag := runCLI(t, "--repo", repo, "--json", "doctor", "--setup")
	var env struct {
		Data struct {
			OK     bool `json:"ok"`
			Checks map[string]struct {
				Status string `json:"status"`
				Remedy string `json:"remedy"`
			} `json:"checks"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || diag != "" || code != exit || env.Data.OK != (exit == 0) {
		t.Fatalf("%d: %s %s", code, out, diag)
	}
	want["quota"] = "unknown"
	want["provider_permissions"] = "unknown"
	for name, status := range want {
		check := env.Data.Checks[name]
		if check.Status != status || status == "failed" && check.Remedy == "" {
			t.Errorf("%s want %s, got %+v", name, status, check)
		}
	}
}
