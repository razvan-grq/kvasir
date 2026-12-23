package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
)

func TestBinaryDelivery(t *testing.T) {
	t.Parallel()
	dir := setupGitRepo(t)
	maintenanceClaim(t, dir)
	wt := filepath.Join(dir, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1")
	if err := os.WriteFile(filepath.Join(wt, "hello.txt"), []byte("\x00data"), 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, wt, "hello.txt", "add binary")
	base := []string{"--repo", dir, "--json"}
	got := mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1", "--commit", gitOut(t, wt, "rev-parse", "HEAD"), "--fidelity", "reproduced", "--permanence", "automated")
	if !strings.Contains(got, `"requires_verify":true`) || !strings.Contains(got, `"slice_loc":0`) || !strings.Contains(got, `"has_binary":true`) {
		t.Errorf("binary delivery: %s", got)
	}
	requireFileContains(t, filepath.Join(dir, ".kvasir", "events.jsonl"), `"has_binary":true`, `"slice_loc":0`)
	mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "V-1", "--dedupe", "verify", "--kind", "verify", "--parent", "H-1", "--exclude", "gemini", "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "claude")
	mustRunOK(t, base, "deliver", "--id", "V-1", "--actor", "claude", "--epoch", "1", "--commit", gitOut(t, wt, "rev-parse", "HEAD"), "--verdict", "approve", "--fidelity", "reproduced", "--permanence", "automated")
	approveSecondReview(t, dir, "STM-1", "H-1", "claude")
	gitOut(t, dir, "checkout", "-q", "--detach")
	mustRunOK(t, base, "land", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "doctor")
	checkBinaryTrace(t, filepath.Join(dir, ".kvasir", "events.jsonl"))
}

func checkBinaryTrace(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	flag := []byte(`"has_binary":true`)
	if bytes.Count(data, flag) != 2 {
		t.Fatal("expected binary flag on both deliver and land")
	}
	legacy := bytes.ReplaceAll(data, append(flag, ','), nil)
	if err := bus.ValidateTrace(bytes.NewReader(legacy)); err != nil {
		t.Fatal(err)
	}
	invalid := bytes.ReplaceAll(data, flag, []byte(`"has_binary":null`))
	if bus.ValidateTrace(bytes.NewReader(invalid)) == nil {
		t.Error("accepted null binary flag")
	}
}
