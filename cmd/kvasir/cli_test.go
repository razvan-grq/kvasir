package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/watch"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(t.Context(), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func setupGitRepo(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("uses Git")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		full := append([]string{"-C", dir}, args...)
		cmd := exec.CommandContext(t.Context(), "git", full...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-b", "main")
	git("config", "user.email", "test@kvasir.local")
	git("config", "user.name", "Kvasir CLI Test")

	// Use `true` for integration_cmd so land executes fast in unit tests.
	cfg := strings.Replace(worktree.DefaultStarterConfigTOML("main"), `["go", "test", "./..."]`, `["true"]`, 1)
	if err := os.WriteFile(filepath.Join(dir, "kvasir.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "initial")
	return dir
}

func assertJSONOK(t *testing.T, raw string) map[string]any {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("invalid JSON stdout %q: %v", raw, err)
	}
	if env["status"] != "ok" {
		t.Fatalf("expected status=ok, got %v", env)
	}
	return env
}

// approveSecondReview gives the second review of a complex change, which must come from
// another vendor than the author's.
func approveSecondReview(t *testing.T, repo, stm, parent, by string) {
	t.Helper()
	base, id := []string{"--repo", repo}, "T-"+parent
	mustRunOK(t, base, "delegate", "--stm", stm, "--id", id, "--dedupe", id, "--kind", "tiebreak", "--parent", parent, "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", by)
	head := gitOut(t, filepath.Join(repo, ".kvasir", "worktrees", "kvasir__"+stm+"__"+id+"__e1"), "rev-parse", "HEAD")
	mustRunOK(t, base, "deliver", "--id", id, "--actor", by, "--epoch", "1", "--commit", head,
		"--verdict", "approve", "--fidelity", "reproduced", "--permanence", "automated")
}

func mustRunOK(t *testing.T, base []string, args ...string) string {
	t.Helper()
	code, out, stderr := runCLI(t, append(append([]string{}, base...), args...)...)
	if code != bus.ExitOK {
		t.Fatalf("kvasir %v exit=%d stdout=%s stderr=%s", args, code, out, stderr)
	}
	return out
}

func TestCLIEndToEndLifecycleAndDoctor(t *testing.T) {
	t.Parallel()
	dir := setupGitRepo(t)
	base := []string{"--repo", dir, "--json"}

	mustRunOK(t, base, "init", "--branch", "main", "--dry-run")
	assertJSONOK(t, mustRunOK(t, base, "init", "--branch", "main"))
	mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "H-1", "--dedupe", "k1",
		"--kind", "implement", "--cap", "core", "--write", "hello.txt", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "gemini")
	mustRunOK(t, base, "renew", "--id", "H-1", "--actor", "gemini", "--epoch", "1")

	commit := commitInClaimWorktree(t, filepath.Join(dir, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1"))
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1",
		"--commit", commit, "--fidelity", "reproduced", "--permanence", "automated")
	// Leave target_branch detached/free before local landing so HEAD and index stay consistent.
	if out, err := exec.CommandContext(t.Context(), "git", "-C", dir, "checkout", "--detach", "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("detach HEAD before land: %v\n%s", err, out)
	}
	mustRunOK(t, base, "land", "--stm", "STM-1", "--actor", "claude")
	assertJSONOK(t, mustRunOK(t, base, "doctor"))
	mustRunOK(t, base, "status")
	assertJSONOK(t, mustRunOK(t, base, "prune", "--dry-run"))
}

func commitInClaimWorktree(t *testing.T, wtDir string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wtDir, "hello.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("write worktree file: %v", err)
	}
	cmd := exec.CommandContext(t.Context(), "git", "-C", wtDir, "commit", "-am", "update hello")
	if outB, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit worktree: %v\n%s", err, outB)
	}
	revOut, err := exec.CommandContext(t.Context(), "git", "-C", wtDir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	return strings.TrimSpace(string(revOut))
}

func TestCLIExitCodesAndHaltResume(t *testing.T) {
	t.Parallel()
	dir := setupGitRepo(t)
	base := []string{"--repo", dir, "--json"}

	if code, _, _ := runCLI(t, "--json", "nope"); code != bus.ExitUsage {
		t.Fatalf("unknown cmd exit=%d, want %d", code, bus.ExitUsage)
	}
	if code, out, _ := runCLI(t, append(base, "init", "--branch", "main")...); code != bus.ExitOK {
		t.Fatalf("init exit=%d out=%s", code, out)
	}
	// Non-human resume returns ExitForbidden (4).
	if code, _, _ := runCLI(t, append(base, "resume", "--actor", "claude", "--mode", "cruise", "--reason", "x")...); code != bus.ExitForbidden {
		t.Fatalf("non-human resume exit=%d, want %d", code, bus.ExitForbidden)
	}
	// halt -> open refused while incident -> human resume -> watch --once.
	if code, out, _ := runCLI(t, append(base, "halt", "--actor", "gemini", "--reason", "check")...); code != bus.ExitOK {
		t.Fatalf("halt exit=%d out=%s", code, out)
	}
	if code, _, _ := runCLI(t, append(base, "open", "--stm", "STM-2", "--actor", "claude")...); code != bus.ExitConflict {
		t.Fatalf("open in incident exit=%d, want %d", code, bus.ExitConflict)
	}
	if code, out, _ := runCLI(t, append(base, "resume", "--actor", "human", "--mode", "cruise", "--confirm", "--reason", "fixed")...); code != bus.ExitOK {
		t.Fatalf("resume exit=%d out=%s", code, out)
	}
	// A second watcher would start the same turns and alerts again.
	release, err := watch.Lock(filepath.Join(dir, ".kvasir"))
	if err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runCLI(t, append(base, "watch", "--once")...); code != bus.ExitLockBusy || !strings.Contains(out, "WATCHER_RUNNING") {
		t.Fatalf("second watcher exit=%d out=%s, want %d", code, out, bus.ExitLockBusy)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runCLI(t, append(base, "watch", "--once")...); code != bus.ExitOK {
		t.Fatalf("watch --once exit=%d out=%s", code, out)
	}
	assertUsageErrors(t, base)
}

func assertUsageErrors(t *testing.T, base []string) {
	t.Helper()
	for _, sub := range []string{"halt", "land", "resume", "reset"} {
		if code, _, _ := runCLI(t, append(base, sub)...); code != bus.ExitUsage {
			t.Fatalf("%s missing flags exit=%d, want %d", sub, code, bus.ExitUsage)
		}
	}
	if code, out, _ := runCLI(t, append(base, "status", "--bogus")...); code != bus.ExitUsage || !strings.Contains(out, `"status":"error"`) {
		t.Fatalf("bad flag with --json exit=%d out=%q", code, out)
	}
}

func TestCLIContextSurvivesDoctorAndPrune(t *testing.T) {
	t.Parallel()
	dir := setupGitRepo(t)
	base := []string{"--repo", dir, "--json"}
	mustRunOK(t, base, "init", "--branch", "main")
	mustRunOK(t, base, "open", "--stm", "STM-CTX", "--actor", "claude")

	srcFile := filepath.Join(t.TempDir(), "source.json")
	srcJSON := `{"stm":"STM-CTX","provenance":"local://test","owner_objective":"obj","acceptance_cases":["pass"]}`
	if err := os.WriteFile(srcFile, []byte(srcJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	brFile := filepath.Join(t.TempDir(), "brief.json")
	brJSON := `{"stm":"STM-CTX","handoff_id":"H-CTX","round":1,"objective_revision":1,"kind":"implement","assignment":"do it"}`
	if err := os.WriteFile(brFile, []byte(brJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	assertJSONOK(t, mustRunOK(t, base, "context", "publish-source", "--file", srcFile))
	assertJSONOK(t, mustRunOK(t, base, "context", "publish-brief", "--file", brFile))
	assertJSONOK(t, mustRunOK(t, base, "context", "check", "--stm", "STM-CTX", "--id", "H-CTX", "--round", "1"))
	// The order of decisions and claims decides what a second reviewer may see.
	if out := mustRunOK(t, base, "context", "decision", "--stm", "STM-CTX", "--actor", "claude", "--summary", "keep it"); !strings.Contains(out, `"bus_seq":1`) {
		t.Fatalf("decision without the last bus event: %s", out)
	}
	assertJSONOK(t, mustRunOK(t, base, "doctor"))
	assertJSONOK(t, mustRunOK(t, base, "prune"))
	assertJSONOK(t, mustRunOK(t, base, "session", "list"))

	// Context survives both doctor and prune untouched.
	if _, err := os.Stat(filepath.Join(dir, ".kvasir", "context", "STM-CTX", "source.json")); err != nil {
		t.Fatalf("expected source.json to survive doctor/prune: %v", err)
	}
}

// Agents learn invocation syntax from `kvasir --help`, so every EXAMPLES line must at least
// parse: run in order against a fresh repo, none may end in a usage error.
func TestRootHelpExamplesAreNotUsageErrors(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	code, help, _ := runCLI(t, "help")
	if code != bus.ExitOK {
		t.Fatalf("kvasir help exit=%d", code)
	}
	examples := rootHelpExamples(help)
	if len(examples) < 3 {
		t.Fatalf("found %d EXAMPLES lines in root help, want at least 3:\n%s", len(examples), help)
	}
	for _, example := range examples {
		args := append([]string{"--repo", repo}, strings.Fields(example)[1:]...)
		if code, out, stderr := runCLI(t, args...); code == bus.ExitUsage {
			t.Errorf("help example %q is a usage error\nstdout=%s\nstderr=%s", example, out, stderr)
		}
	}
}

// rootHelpExamples returns the command column of each line in the EXAMPLES section.
func rootHelpExamples(help string) []string {
	_, section, _ := strings.Cut(help, "\nEXAMPLES\n")
	section, _, _ = strings.Cut(section, "\n\n")
	var out []string
	for line := range strings.Lines(section) {
		command, _, _ := strings.Cut(strings.TrimSpace(line), "  ")
		if strings.HasPrefix(command, "kvasir ") {
			out = append(out, command)
		}
	}
	return out
}

func TestExplicitHelpAndInvalidArgs(t *testing.T) {
	for _, name := range []string{"status", "demo"} {
		for _, arg := range []string{"-h", "--help", "--bogus", "extra"} {
			help := arg == "-h" || arg == "--help"
			code, out, diag := runCLI(t, name, arg)
			if code != bus.ExitUsage || out != "" || !strings.Contains(diag, "USAGE\n") || strings.HasPrefix(diag, "error") == help {
				t.Errorf("%s %s exit %d: %s %s", name, arg, code, out, diag)
			}
			if help {
				requireJSONHelp(t, name, arg)
			}
		}
	}
}

func requireJSONHelp(t *testing.T, name, arg string) {
	t.Helper()
	code, out, diag := runCLI(t, "--json", name, arg)
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(out), &env); err != nil || code != bus.ExitUsage || diag != "" {
		t.Fatalf("%s %s exit %d: %s %s", name, arg, code, out, diag)
	}
	if strings.Contains(env.Error.Message, "takes no arguments") || !strings.Contains(env.Error.Fix, "USAGE\n") {
		t.Errorf("%s %s JSON usage: %s", name, arg, out)
	}
}
