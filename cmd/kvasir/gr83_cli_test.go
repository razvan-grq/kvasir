package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func setupRejectedReviewFixture(t *testing.T) (bin, repo string) {
	t.Helper()
	bin = filepath.Join(t.TempDir(), "kvasir")
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build kvasir: %v\n%s", err, out)
	}
	repo = initFixtureGitRepo(t)
	runLF003CLI(t, bin, repo, "init", "--branch", "main", "--write-config")
	cfgPath := filepath.Join(repo, "kvasir.toml")
	cfgBytes, _ := os.ReadFile(cfgPath)
	updated := strings.Replace(string(cfgBytes), "threshold = 100", "threshold = 0", 1)
	if !strings.Contains(updated, "threshold = 0") {
		updated = strings.Replace(string(cfgBytes), "threshold = 40", "threshold = 0", 1)
	}
	if !strings.Contains(updated, "threshold = 0") {
		updated = strings.Replace(string(cfgBytes), "threshold = 50", "threshold = 0", 1)
	}
	_ = os.WriteFile(cfgPath, []byte(updated), 0o644)
	commitFixtureFile(t, repo, "kvasir.toml", "config")
	runLF003CLI(t, bin, repo, "open", "--stm", "STM-0776", "--actor", "gemini")

	src := filepath.Join(t.TempDir(), "src.json")
	_ = os.WriteFile(src, []byte(`{"stm":"STM-0776","revision":1,"provenance":"issue-776","owner_objective":"fix 776","acceptance_cases":["case1"]}`), 0o600)
	runLF003CLI(t, bin, repo, "context", "publish-source", "--file", src)

	runLF003CLI(t, bin, repo, "delegate", "--stm", "STM-0776", "--id", "H-0001", "--dedupe", "d1",
		"--kind", "implement", "--cap", "core", "--write", "foo.go", "--actor", "gemini")
	runLF003CLI(t, bin, repo, "claim", "--actor", "gemini")
	wt1 := filepath.Join(repo, ".kvasir", "worktrees", "kvasir__STM-0776__H-0001__e1")
	_ = os.WriteFile(filepath.Join(wt1, "foo.go"), []byte("package x\n"), 0o644)
	commitFixtureFile(t, wt1, "foo.go", "impl")
	sha1 := strings.TrimSpace(runGitOut(t, wt1, "rev-parse", "HEAD"))
	runLF003CLI(t, bin, repo, "deliver", "--id", "H-0001", "--actor", "gemini", "--epoch", "1",
		"--commit", sha1, "--fidelity", "reproduced", "--permanence", "automated")

	runLF003CLI(t, bin, repo, "delegate", "--stm", "STM-0776", "--id", "H-0002", "--dedupe", "v1",
		"--kind", "verify", "--cap", "core", "--parent", "H-0001", "--exclude", "gemini", "--write", "foo_test.go", "--actor", "gemini")
	runLF003CLI(t, bin, repo, "claim", "--actor", "claude")
	wt2 := filepath.Join(repo, ".kvasir", "worktrees", "kvasir__STM-0776__H-0002__e1")
	_ = os.WriteFile(filepath.Join(wt2, "foo_test.go"), []byte("package x\n"), 0o644)
	commitFixtureFile(t, wt2, "foo_test.go", "repro")
	sha2 := strings.TrimSpace(runGitOut(t, wt2, "rev-parse", "HEAD"))
	runLF003CLI(t, bin, repo, "deliver", "--id", "H-0002", "--actor", "claude", "--epoch", "1",
		"--commit", sha2, "--verdict", "reject", "--fidelity", "reproduced", "--permanence", "automated",
		"--findings", `[{"id":"R776-01","path":"foo.go","severity":"medium","confirmed":true}]`)
	return bin, repo
}

func runGitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestWatchStopsOnIncompleteOwnerDecisionAndReworkSucceeds(t *testing.T) {
	bin, repo := setupRejectedReviewFixture(t)
	noop := filepath.Join(t.TempDir(), "owner-noop.sh")
	script := "#!/bin/sh\nset -eu\n" +
		bin + " context decision --stm STM-0776 --actor gemini --summary 'triggering rework' >/dev/null\n" +
		"echo '{\"conversation_id\":\"conv-owner-noop\",\"status\":\"SUCCESS\"}'\n"
	if err := os.WriteFile(noop, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	b, err := bus.Open(filepath.Join(repo, ".kvasir"), bus.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	snap, err := b.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("H-0001: status=%s requires_verify=%v round=%d commit=%v", snap.Handoffs[0].Status, snap.Handoffs[0].RequiresVerify, snap.Handoffs[0].Round, snap.Handoffs[0].DeliveredCommit)
	cfg := model.Config{
		Families: map[model.FamilyID]model.FamilyConfig{
			"gemini": {MaxWIP: 1, WakeCmd: []string{bin, "--repo", repo, "wake-worker", "--provider", "gemini", "--bin", noop}},
		},
	}
	// Tick 1 while H-0002 is still claimed: mirrors R1 turn #1 (legitimate idle delivered wake -> exit 0).
	snapClaimed := snap
	snapClaimed.Handoffs = append([]model.Handoff(nil), snap.Handoffs...)
	snapClaimed.Handoffs[1].Status = model.HandoffClaimed
	store := &boundaryStore{snap: snapClaimed, cfg: cfg}
	rec := &recordingNotifier{}
	var logBuf bytes.Buffer
	w := watch.New(store, rec, time.Second, watch.WithMaxRetries(3), watch.WithLogger(&logBuf))

	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Tick 2 & 3 after H-0002 settles reject: mirrors R1 turn #2 (silent no-op -> INCOMPLETE_OWNER_DECISION, no loop).
	store.mu.Lock()
	store.snap = snap
	store.mu.Unlock()
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertOwnerBoundaryEvents(t, rec, logBuf.String())
	assertReworkExitsZero(t, bin, repo)
}

func assertOwnerBoundaryEvents(t *testing.T, rec *recordingNotifier, logOut string) {
	t.Helper()
	if len(rec.events) != 2 || rec.events[0].Type != watch.WakeDelivered || rec.errs[0] != nil {
		t.Fatalf("GR-83 CLI boundary: expected idle delivered wake ok first, events=%+v errs=%v", rec.events, rec.errs)
	}
	if rec.events[1].Type != watch.WakeReviewSettled || rec.errs[1] == nil {
		t.Fatalf("GR-83 CLI boundary: expected single failed review_settled wake, events=%+v errs=%v", rec.events, rec.errs)
	}
	if !strings.Contains(rec.errs[1].Error(), "INCOMPLETE_OWNER_DECISION") || !strings.Contains(logOut, "incomplete owner decision") {
		t.Fatalf("GR-83 CLI boundary: missing actionable error/log: err=%v log=%q", rec.errs[1], logOut)
	}
}

func assertReworkExitsZero(t *testing.T, bin, repo string) {
	t.Helper()
	rework := filepath.Join(t.TempDir(), "owner-rework.sh")
	reworkScript := "#!/bin/sh\nset -eu\n" +
		bin + " rework --id H-0001 --actor gemini >/dev/null\n" +
		"echo '{\"conversation_id\":\"conv-owner-ok\",\"status\":\"SUCCESS\"}'\n"
	if err := os.WriteFile(rework, []byte(reworkScript), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--repo", repo, "wake-worker", "--provider", "gemini", "--bin", rework)
	cmd.Env = append(os.Environ(), "KVASIR_WAKE_TYPE=review_settled", "KVASIR_FAMILY=gemini", "KVASIR_STM=STM-0776",
		"KVASIR_HANDOFF_ID=H-0002", "KVASIR_HANDOFF_KIND=verify", "KVASIR_ROUND=1", "KVASIR_EPOCH=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("GR-83: owner performing rework must exit 0, got %v:\n%s", err, out)
	}
}
