package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGR78AndGR80CLIIncompleteAndCompletedTurn(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "kvasir")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build kvasir: %v\n%s", err, out)
	}
	repo := initFixtureGitRepo(t)
	runLF003CLI(t, bin, repo, "init", "--branch", "main", "--write-config")
	commitFixtureFile(t, repo, "kvasir.toml", "config")
	runLF003CLI(t, bin, repo, "open", "--stm", "STM-0001", "--actor", "claude")
	writeFixtureContext(t, bin, repo)
	runLF003CLI(t, bin, repo, "delegate", "--stm", "STM-0001", "--id", "H-0001", "--dedupe", "d1",
		"--kind", "implement", "--cap", "core", "--write", "foo.go", "--actor", "claude")

	// Negative case: fake worker renews, edits foo.go, exits 0 without commit/report/deliver.
	incomplete := filepath.Join(t.TempDir(), "incomplete.sh")
	script := "#!/bin/sh\nset -eu\n" +
		bin + " renew --id \"$KVASIR_HANDOFF_ID\" --actor \"$KVASIR_FAMILY\" --epoch \"$KVASIR_EPOCH\" >/dev/null\n" +
		"echo 'partial edit' >> foo.go\n" +
		"echo '{\"conversation_id\":\"conv-inc-1\",\"status\":\"SUCCESS\"}'\n"
	if err := os.WriteFile(incomplete, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--repo", repo, "wake-worker", "--provider", "gemini", "--bin", incomplete)
	cmd.Env = append(os.Environ(), "KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=gemini", "KVASIR_STM=STM-0001",
		"KVASIR_HANDOFF_ID=H-0001", "KVASIR_HANDOFF_KIND=implement", "KVASIR_ROUND=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("GR-78: expected nonzero INCOMPLETE_TURN exit, got 0:\n%s", out)
	}
	if !strings.Contains(string(out), "INCOMPLETE_TURN") || !strings.Contains(string(out), "diagnostics") {
		t.Fatalf("GR-78: expected INCOMPLETE_TURN and diagnostic path, got:\n%s", out)
	}
	wtFoo := filepath.Join(repo, ".kvasir", "worktrees", "kvasir__STM-0001__H-0001__e1", "foo.go")
	data, err := os.ReadFile(wtFoo)
	if err != nil || !strings.Contains(string(data), "partial edit") {
		t.Fatalf("GR-78: dirty edit must be preserved, got %q err=%v", data, err)
	}
	diagFiles, err := os.ReadDir(filepath.Join(repo, ".kvasir", "sessions", "diagnostics"))
	if err != nil || len(diagFiles) != 1 {
		t.Fatalf("GR-79: expected 1 diagnostic record, got %v err=%v", diagFiles, err)
	}
}

func TestGR78CLICompletedDeliverReturnsZero(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "kvasir")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build kvasir: %v\n%s", err, out)
	}
	repo := initFixtureGitRepo(t)
	runLF003CLI(t, bin, repo, "init", "--branch", "main", "--write-config")
	commitFixtureFile(t, repo, "kvasir.toml", "config")
	runLF003CLI(t, bin, repo, "open", "--stm", "STM-0001", "--actor", "claude")
	writeFixtureContext(t, bin, repo)
	runLF003CLI(t, bin, repo, "delegate", "--stm", "STM-0001", "--id", "H-0001", "--dedupe", "d1",
		"--kind", "implement", "--cap", "core", "--write", "foo.go", "--actor", "claude")

	done := filepath.Join(t.TempDir(), "done.sh")
	script := "#!/bin/sh\nset -eu\n" +
		"echo 'complete' >> foo.go\n" +
		"git add -- foo.go && git commit -q -m 'done' -- foo.go\n" +
		"SHA=$(git rev-parse HEAD)\n" +
		"TMP=$(mktemp)\n" +
		"printf '{\"stm\":\"STM-0001\",\"handoff_id\":\"H-0001\",\"round\":1,\"epoch\":1,\"commit\":\"%s\",\"rationale\":\"done\",\"tests_run\":[\"none\"],\"results\":\"ok\",\"uncertainties\":[],\"findings\":[]}' \"$SHA\" > \"$TMP\"\n" +
		bin + " context publish-report --file \"$TMP\" >/dev/null\n" +
		"rm -f \"$TMP\"\n" +
		bin + " deliver --id \"$KVASIR_HANDOFF_ID\" --actor \"$KVASIR_FAMILY\" --epoch \"$KVASIR_EPOCH\" --commit \"$SHA\" --fidelity reproduced --permanence automated >/dev/null\n" +
		"echo '{\"conversation_id\":\"conv-ok-1\",\"status\":\"SUCCESS\"}'\n"
	if err := os.WriteFile(done, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--repo", repo, "wake-worker", "--provider", "gemini", "--bin", done)
	cmd.Env = append(os.Environ(), "KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=gemini", "KVASIR_STM=STM-0001",
		"KVASIR_HANDOFF_ID=H-0001", "KVASIR_HANDOFF_KIND=implement", "KVASIR_ROUND=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("GR-80 positive control failed: %v\n%s", err, out)
	}
}

func initFixtureGitRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "t@example.invalid"},
		{"config", "commit.gpgsign", "false"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "foo.go"), []byte("package p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "foo.go"}, {"commit", "-q", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return repo
}

func commitFixtureFile(t *testing.T, repo, rel, msg string) {
	t.Helper()
	for _, args := range [][]string{{"add", rel}, {"commit", "-q", "-m", msg}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func runLF003CLI(t *testing.T, bin, repo string, args ...string) {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"--repo", repo}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("kvasir %v: %v\n%s", args, err, out)
	}
}

func writeFixtureContext(t *testing.T, bin, repo string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "source.json")
	br := filepath.Join(t.TempDir(), "brief.json")
	if err := os.WriteFile(src, []byte(`{"stm":"STM-0001","provenance":"p","owner_objective":"o","acceptance_cases":["a"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(br, []byte(`{"stm":"STM-0001","handoff_id":"H-0001","round":1,"objective_revision":1,"kind":"implement","assignment":"do"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	runLF003CLI(t, bin, repo, "context", "publish-source", "--file", src)
	runLF003CLI(t, bin, repo, "context", "publish-brief", "--file", br)
}
