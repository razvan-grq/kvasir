package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
)

func TestQuickCheckGuardsImplementationDeliveries(t *testing.T) {
	t.Parallel()
	dir := setupGitRepo(t)
	runs := filepath.Join(t.TempDir(), "runs")
	cfgPath := filepath.Join(dir, "kvasir.toml")
	cfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	quick := fmt.Sprintf("quick_cmd = [\"sh\", \"-c\", \"echo run >> '%s'; grep -q good hello.txt\"]\n", runs)
	if err := os.WriteFile(cfgPath, append([]byte(quick), cfg...), 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, dir, "kvasir.toml", "add quick check")
	maintenanceClaim(t, dir)
	wt := filepath.Join(dir, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(wt, "hello.txt"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(content string) string {
		t.Helper()
		write(content)
		commitFixtureFile(t, wt, "hello.txt", content)
		return strings.TrimSpace(runGitOut(t, wt, "rev-parse", "HEAD"))
	}
	deliver := func(id, actor, sha string, extra ...string) (int, string) {
		args := append([]string{
			"--repo", dir, "--json", "deliver", "--id", id, "--actor", actor, "--epoch", "1",
			"--commit", sha, "--fidelity", "reproduced", "--permanence", "automated",
		}, extra...)
		code, out, _ := runCLI(t, args...)
		return code, out
	}
	requireRefusal := func(sha, rule string) {
		t.Helper()
		if code, out := deliver("H-1", "gemini", sha); code != bus.ExitConflict || !strings.Contains(out, rule) {
			t.Fatalf("exit %d, want refusal %s: %s", code, rule, out)
		}
	}
	requireRuns := func(want int) {
		t.Helper()
		data, err := os.ReadFile(runs)
		if err != nil || strings.Count(string(data), "run") != want {
			t.Fatalf("quick check ran %q, %v; want %d runs", data, err, want)
		}
	}

	bad := commit("bad\n")
	requireRefusal(bad, "QUICK_CHECK_FAILED")
	good := commit("good\n")
	requireRefusal(bad, "not at the delivered commit")
	write("uncommitted\n")
	requireRefusal(good, "must be clean")
	requireRuns(1)
	write("good\n")
	if code, out := deliver("H-1", "gemini", good); code != bus.ExitOK {
		t.Fatalf("passing delivery refused: %d %s", code, out)
	}
	requireRuns(2)

	mustRunOK(t, []string{"--repo", dir}, "delegate", "--stm", "STM-1", "--id", "V-1", "--dedupe", "v1", "--kind", "verify",
		"--parent", "H-1", "--exclude", "gemini", "--write", "hello_test.go", "--actor", "claude")
	mustRunOK(t, []string{"--repo", dir}, "claim", "--actor", "claude")
	if code, out := deliver("V-1", "claude", good, "--verdict", "approve"); code != bus.ExitOK {
		t.Fatalf("review refused: %d %s", code, out)
	}
	requireRuns(2)
}
