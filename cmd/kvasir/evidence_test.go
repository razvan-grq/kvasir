package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

func evidenceFixture(t *testing.T) ([]string, string, string) {
	t.Helper()
	dir := setupGitRepo(t)
	maintenanceClaim(t, dir)
	wt := filepath.Join(dir, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1")
	return []string{"--repo", dir, "--json"}, wt, commitInClaimWorktree(t, wt)
}

func captureArgs(epoch string, argv ...string) []string {
	return append([]string{"evidence", "run", "--id", "H-1", "--actor", "gemini", "--epoch", epoch, "--"}, argv...)
}

func checkedDelivery(commit, id string) []string {
	return []string{
		"deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1", "--commit", commit,
		"--fidelity", "reproduced", "--permanence", "automated", "--check", id,
	}
}

func decodeCheck(t *testing.T, raw string) execution.CheckReceipt {
	t.Helper()
	var env struct {
		Data execution.CheckReceipt `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil || env.Data.ID == "" {
		t.Fatalf("receipt: %v %s", err, raw)
	}
	return env.Data
}

func TestEvidenceChecksTheDeliveredCommit(t *testing.T) {
	base, _, head := evidenceFixture(t)
	argv := []string{"git", "show", "HEAD:hello.txt"}
	raw := mustRunOK(t, base, captureArgs("1", argv...)...)
	r := decodeCheck(t, raw)
	assertPassedReceipt(t, raw, r, head, argv)
	mustRunOK(t, base, checkedDelivery(head, r.ID)...)
	got := decodeCheck(t, mustRunOK(t, base, "evidence", "show", "--check", r.ID))
	if got.ID != r.ID || got.StdoutSHA256 != r.StdoutSHA256 || got.Commit != head {
		t.Fatal("receipt changed after delivery")
	}
	mustRunOK(t, base, "usage")
}

func assertPassedReceipt(t *testing.T, raw string, r execution.CheckReceipt, head string, argv []string) {
	t.Helper()
	if r.Result != "passed" || r.Commit != head || r.ExitCode == nil || *r.ExitCode != 0 || r.StdoutBytes == 0 || r.CommandSHA256 != worktree.CheckCommandSHA256(argv) {
		t.Fatalf("unbound check: %s", raw)
	}
	if strings.Contains(raw, "hello.txt") || strings.Contains(raw, "v2\\n") {
		t.Fatal("command or output leaked")
	}
}

func requireCheckConflict(t *testing.T, base, args []string) string {
	t.Helper()
	code, out, diag := runCLI(t, append(base, args...)...)
	if code != bus.ExitConflict || diag != "" {
		t.Fatalf("exit %d %s %s", code, out, diag)
	}
	return out
}

func TestEvidenceFailureCannotSupportDelivery(t *testing.T) {
	base, _, head := evidenceFixture(t)
	const canary = "secret-command-canary"
	raw := requireCheckConflict(t, base, captureArgs("1", "git", "show", "HEAD:"+canary))
	r := decodeCheck(t, raw)
	if r.Result != "failed" || r.StderrBytes == 0 || strings.Contains(raw, canary) {
		t.Fatalf("failed check: %s", raw)
	}
	requireCheckConflict(t, base, checkedDelivery(head, r.ID))
	requireCheckConflict(t, base, captureArgs("2", "git", "version"))
	requireCheckConflict(t, base, checkedDelivery(head, usageTestUUID1))
	for _, args := range [][]string{checkedDelivery(head, ""), append(checkedDelivery(head, r.ID), "--check", r.ID), captureArgs("1")} {
		if code, _, _ := runCLI(t, append(base, args...)...); code != bus.ExitUsage {
			t.Errorf("usage exit=%d", code)
		}
	}
}

const evidenceHoldEnv = "KVASIR_EVIDENCE_HOLD"

// TestEvidenceHold is the child process for TestEvidenceRecordsCancellation.
func TestEvidenceHold(t *testing.T) {
	ready := os.Getenv(evidenceHoldEnv)
	if ready == "" {
		t.Skip("child process only")
	}
	if err := os.WriteFile(ready, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
}

func TestEvidenceRecordsCancellation(t *testing.T) {
	base, _, head := evidenceFixture(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	t.Setenv(evidenceHoldEnv, ready)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(ready); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	var out, diag bytes.Buffer
	code := Run(ctx, append(base, captureArgs("1", exe, "-test.run=^TestEvidenceHold$")...), &out, &diag)
	if code != bus.ExitConflict {
		t.Fatalf("exit %d %s %s", code, out.String(), diag.String())
	}
	r := decodeCheck(t, out.String())
	if r.Result != "canceled" || r.ExitCode != nil || r.Commit != head {
		t.Fatalf("canceled check: %+v", r)
	}
	mustRunOK(t, base, "evidence", "show", "--check", r.ID)
	requireCheckConflict(t, base, checkedDelivery(head, r.ID))
}

func TestEvidenceRefusesWorktreeDrift(t *testing.T) {
	base, wt, head := evidenceFixture(t)
	r := decodeCheck(t, mustRunOK(t, base, captureArgs("1", "git", "version")...))
	// The command succeeds but leaves a modified index. Refuse to certify it.
	requireCheckConflict(t, base, captureArgs("1", "git", "rm", "--cached", "hello.txt"))
	requireCheckConflict(t, base, checkedDelivery(head, r.ID))
	requireCheckConflict(t, base, captureArgs("1", "git", "version"))
	if err := os.WriteFile(filepath.Join(wt, "hello.txt"), []byte("revision three\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, wt, "hello.txt", "revise after check")
	next := gitOut(t, wt, "rev-parse", "HEAD")
	requireCheckConflict(t, base, checkedDelivery(next, r.ID))
	requireCheckConflict(t, base, checkedDelivery(head, r.ID))
	entries, err := os.ReadDir(filepath.Join(base[1], ".kvasir", "evidence"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("%v %v", entries, err)
	}
}

func TestEvidenceRefusesInheritedGitOverride(t *testing.T) {
	base, _, _ := evidenceFixture(t)
	t.Setenv("GIT_WORK_TREE", t.TempDir())
	requireCheckConflict(t, base, captureArgs("1", "git", "version"))
}

func TestEvidenceRefusesHiddenChanges(t *testing.T) {
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			base, wt, head := evidenceFixture(t)
			r := decodeCheck(t, mustRunOK(t, base, captureArgs("1", "git", "version")...))
			gitOut(t, wt, "update-index", flag, "hello.txt")
			if err := os.WriteFile(filepath.Join(wt, "hello.txt"), []byte("hidden change\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if gitOut(t, wt, "status", "--porcelain") != "" {
				t.Fatal("expected porcelain to omit the change")
			}
			requireCheckConflict(t, base, captureArgs("1", "git", "version"))
			requireCheckConflict(t, base, checkedDelivery(head, r.ID))
		})
	}
}
