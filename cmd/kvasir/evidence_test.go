package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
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
	t.Parallel()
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
	t.Parallel()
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

const evidenceMarkerEnv = "KVASIR_EVIDENCE_MARKER"

// TestEvidenceMark is the child process for TestEvidenceRunNeedsRecordableIDs.
// It appends one byte per run.
func TestEvidenceMark(t *testing.T) {
	marker := os.Getenv(evidenceMarkerEnv)
	if marker == "" {
		t.Skip("child process only")
	}
	f, err := os.OpenFile(marker, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("x")
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
}

// The bus accepts IDs that the receipt format refuses. Refuse such a claim
// before its command has any effect.
func TestEvidenceRunNeedsRecordableIDs(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, stm, id string
		recordable    bool
	}{
		{"plain", "STM-1", "H-1", true},
		{"64 chars", "STM-1", strings.Repeat("h", 64), true},
		{"65 chars", "STM-1", strings.Repeat("h", 65), false},
		{"handoff", "STM-1", "H+1", false},
		{"stimulus", "STM+1", "H-1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := setupGitRepo(t)
			base := []string{"--repo", dir, "--json"}
			mustRunOK(t, base, "init")
			mustRunOK(t, base, "open", "--stm", tc.stm, "--actor", "claude")
			mustRunOK(t, base, "delegate", "--stm", tc.stm, "--id", tc.id, "--dedupe", "k1", "--write", "hello.txt", "--actor", "claude")
			mustRunOK(t, base, "claim", "--actor", "gemini")
			head := commitInClaimWorktree(t, filepath.Join(dir, ".kvasir", "worktrees", "kvasir__"+tc.stm+"__"+tc.id+"__e1"))

			marker := filepath.Join(t.TempDir(), "marker")
			t.Setenv(evidenceMarkerEnv, marker)
			claim := []string{"--id", tc.id, "--actor", "gemini", "--epoch", "1"}
			run := append(append([]string{"evidence", "run"}, claim...), "--", exe, "-test.run=^TestEvidenceMark$")
			if !tc.recordable {
				if out := requireCheckConflict(t, base, run); !strings.Contains(out, `"CHECK_UNRECORDABLE"`) {
					t.Errorf("refusal: %s", out)
				}
				requireAbsent(t, marker)
				requireAbsent(t, filepath.Join(dir, ".kvasir", "evidence"))
				return
			}
			r := decodeCheck(t, mustRunOK(t, base, run...))
			if got, err := os.ReadFile(marker); err != nil || string(got) != "x" {
				t.Fatalf("marker = %q %v, want one run", got, err)
			}
			mustRunOK(t, base, append(append([]string{"deliver"}, claim...), "--commit", head,
				"--fidelity", "reproduced", "--permanence", "automated", "--check", r.ID)...)
		})
	}
}

func requireAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s: err = %v, want not exist", filepath.Base(path), err)
	}
}

func TestEvidenceShowDistinguishesAbsentReceipt(t *testing.T) {
	t.Parallel()
	const corruptID, dirID = "550e8400-a29b-41d4-a716-446655440002", "550e8400-a29b-41d4-a716-446655440003"
	dir := setupGitRepo(t)
	base := []string{"--repo", dir, "--json"}
	mustRunOK(t, base, "init")
	show := func(label, id string, wantCode int, want string) {
		t.Helper()
		code, out, _ := runCLI(t, append(base, "evidence", "show", "--check", id)...)
		if code != wantCode || !strings.Contains(out, want) {
			t.Errorf("%s: exit %d, want %d with %s: %s", label, code, wantCode, want, out)
		}
	}
	show("no store", usageTestUUID1, bus.ExitNotFound, `"CHECK_NOT_FOUND"`)

	store := filepath.Join(dir, ".kvasir", "evidence")
	if err := os.MkdirAll(filepath.Join(store, dirID+".json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, corruptID+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	show("no receipt", usageTestUUID1, bus.ExitNotFound, `"CHECK_NOT_FOUND"`)
	show("invalid ID", "H-1", bus.ExitInternal, "id must be a canonical lowercase uuid v4")
	show("corrupt", corruptID, bus.ExitInternal, "expected single json object")
	show("unreadable", dirID, bus.ExitInternal, "receipt path is not a regular file")

	if err := os.RemoveAll(store); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	show("broken store", usageTestUUID1, bus.ExitInternal, "evidence path is not a directory")
}

func TestEvidenceRefusesWorktreeDrift(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
