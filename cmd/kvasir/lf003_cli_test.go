package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func TestWakeWorkerIncompleteTurnFailsAndPreservesEdits(t *testing.T) {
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
		"test -z \"${KVASIR_WAKE_RESULT_FILE:-}\"\n" +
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

func TestWakeWorkerCompletedDeliveryExitsZero(t *testing.T) {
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
		"TMP=$(mktemp \"$KVASIR_REPO/.kvasir/report.XXXXXXXX\")\n" +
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

type boundaryStore struct {
	mu   sync.Mutex
	snap bus.Snapshot
	cfg  model.Config
}

func (s *boundaryStore) SweepExpired(context.Context) error { return nil }

func (s *boundaryStore) Status(context.Context) (bus.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap, nil
}

func (s *boundaryStore) LoadConfig(context.Context) (model.Config, error) { return s.cfg, nil }

type recordingNotifier struct {
	mu     sync.Mutex
	inner  watch.ExecNotifier
	events []watch.WakeEvent
	errs   []error
}

func (n *recordingNotifier) Wake(ctx context.Context, f model.FamilyID, cmd []string, reason string) error {
	return n.inner.Wake(ctx, f, cmd, reason)
}

func (n *recordingNotifier) Notify(ctx context.Context, cmd []string, reason string) error {
	return n.inner.Notify(ctx, cmd, reason)
}

func (n *recordingNotifier) WakeEvent(ctx context.Context, ev watch.WakeEvent, cmd []string) error {
	err := n.inner.WakeEvent(ctx, ev, cmd)
	n.mu.Lock()
	n.events = append(n.events, ev)
	n.errs = append(n.errs, err)
	n.mu.Unlock()
	return err
}

func (n *recordingNotifier) NotifyAlert(ctx context.Context, ev watch.WakeEvent, cmd []string) error {
	return n.inner.NotifyAlert(ctx, ev, cmd)
}

func TestWatchRetriesOwnerFailureButNotIncompleteWorker(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "kvasir")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build kvasir: %v\n%s", err, out)
	}
	t.Run("owner_wake_retries_with_marker", func(t *testing.T) {
		assertBoundaryOwnerRetry(t, bin)
	})
	t.Run("worker_incomplete_stops_at_one", func(t *testing.T) {
		assertBoundaryWorkerIncomplete(t, bin)
	})
}

func setupBoundaryRepo(t *testing.T, bin string) string {
	t.Helper()
	repo := initFixtureGitRepo(t)
	runLF003CLI(t, bin, repo, "init", "--branch", "main", "--write-config")
	commitFixtureFile(t, repo, "kvasir.toml", "config")
	runLF003CLI(t, bin, repo, "open", "--stm", "STM-0001", "--actor", "claude")
	writeFixtureContext(t, bin, repo)
	runLF003CLI(t, bin, repo, "delegate", "--stm", "STM-0001", "--id", "H-0001", "--dedupe", "d1",
		"--kind", "implement", "--cap", "core", "--write", "foo.go", "--actor", "claude")
	return repo
}

func seedDeliveredRepo(t *testing.T, bin string) string {
	t.Helper()
	repo := setupBoundaryRepo(t, bin)
	done := filepath.Join(t.TempDir(), "done.sh")
	doneScript := "#!/bin/sh\nset -eu\necho 'ok' >> foo.go\ngit add -- foo.go && git commit -q -m 'done' -- foo.go\n" +
		"SHA=$(git rev-parse HEAD)\n" +
		bin + " deliver --id \"$KVASIR_HANDOFF_ID\" --actor \"$KVASIR_FAMILY\" --epoch \"$KVASIR_EPOCH\" --commit \"$SHA\" --fidelity reproduced --permanence automated >/dev/null\n" +
		"echo '{\"conversation_id\":\"w-ok\",\"status\":\"SUCCESS\"}'\n"
	if err := os.WriteFile(done, []byte(doneScript), 0o700); err != nil {
		t.Fatal(err)
	}
	wCmd := exec.Command(bin, "--repo", repo, "wake-worker", "--provider", "gemini", "--bin", done)
	wCmd.Env = append(os.Environ(), "KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=gemini", "KVASIR_STM=STM-0001",
		"KVASIR_HANDOFF_ID=H-0001", "KVASIR_HANDOFF_KIND=implement", "KVASIR_ROUND=1")
	if out, err := wCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed delivery: %v\n%s", err, out)
	}
	return repo
}

func assertBoundaryOwnerRetry(t *testing.T, bin string) {
	t.Helper()
	repo := seedDeliveredRepo(t, bin)

	mark := filepath.Join(t.TempDir(), "once")
	ownerFake := filepath.Join(t.TempDir(), "owner.sh")
	script := "#!/bin/sh\nset -eu\nif [ ! -f " + mark + " ]; then\n  touch " + mark + "\n  echo 'transient error reading prior INCOMPLETE_TURN notice' >&2\n  exit 1\nfi\necho '{\"session_id\":\"owner-ok\"}'\n"
	if err := os.WriteFile(ownerFake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	fam := model.FamilyID("claude")
	st := &boundaryStore{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{
			fam: {MaxWIP: 1, WakeCmd: []string{bin, "--repo", repo, "wake-worker", "--provider", "claude", "--bin", ownerFake}},
		}},
		snap: bus.Snapshot{
			Bus:      model.Bus{Mode: model.ModeCruise},
			Stimuli:  []model.Stimulus{{ID: "STM-0001", Owner: fam, Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-0001", Stm: "STM-0001", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffDelivered}},
		},
	}
	rec := &recordingNotifier{inner: watch.ExecNotifier{Dir: repo}}
	var logBuf bytes.Buffer
	w := watch.New(st, rec, time.Second, watch.WithRetryBackoff(time.Millisecond), watch.WithLogger(&logBuf))
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(rec.events) != 2 || rec.events[0].Type != watch.WakeDelivered {
		t.Fatalf("GR-78 boundary owner: want 2 delivered attempts, got %+v (log=%s)", rec.events, logBuf.String())
	}
	if rec.errs[0] == nil || !strings.Contains(rec.errs[0].Error(), "error [INTERNAL]:") || rec.errs[1] == nil || !strings.Contains(rec.errs[1].Error(), "INCOMPLETE_OWNER_DECISION") {
		t.Fatalf("GR-78 boundary owner: want INTERNAL then incomplete owner decision, got %v / %v", rec.errs[0], rec.errs[1])
	}
}

func assertBoundaryWorkerIncomplete(t *testing.T, bin string) {
	t.Helper()
	repo := setupBoundaryRepo(t, bin)
	workerFake := filepath.Join(t.TempDir(), "worker.sh")
	script := "#!/bin/sh\nset -eu\n" +
		"test -z \"${KVASIR_WAKE_RESULT_FILE:-}\"\n" +
		bin + " renew --id \"$KVASIR_HANDOFF_ID\" --actor \"$KVASIR_FAMILY\" --epoch \"$KVASIR_EPOCH\" >/dev/null\n" +
		"echo 'partial' >> foo.go\n" +
		"echo '{\"conversation_id\":\"conv-b1\",\"status\":\"SUCCESS\"}'\n"
	if err := os.WriteFile(workerFake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	fam := model.FamilyID("gemini")
	st := &boundaryStore{
		cfg: model.Config{
			Families: map[model.FamilyID]model.FamilyConfig{
				fam: {MaxWIP: 1, WakeCmd: []string{bin, "--repo", repo, "--json", "wake-worker", "--provider", "gemini", "--bin", workerFake}},
			},
			Roles: model.RolesConfig{Implement: []model.FamilyID{fam}},
		},
		snap: bus.Snapshot{
			Bus:      model.Bus{Mode: model.ModeCruise},
			Stimuli:  []model.Stimulus{{ID: "STM-0001", Owner: "claude", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-0001", Stm: "STM-0001", Kind: model.KindImplement, Capability: "core", Round: 1, ClaimEpoch: 1, Status: model.HandoffReady}},
		},
	}
	rec := &recordingNotifier{inner: watch.ExecNotifier{Dir: repo}}
	var logBuf bytes.Buffer
	w := watch.New(st, rec, time.Second, watch.WithRetryBackoff(time.Millisecond), watch.WithLogger(&logBuf))
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := w.TickOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(rec.events) != 1 || rec.events[0].Type != watch.WakeReady {
		t.Fatalf("GR-78 boundary worker: want 1 ready attempt, got %+v", rec.events)
	}
	if rec.errs[0] == nil || !strings.Contains(rec.errs[0].Error(), "error [INCOMPLETE_TURN]:") || !strings.Contains(logBuf.String(), "incomplete turn") {
		t.Fatalf("GR-78 boundary worker: expected INCOMPLETE_TURN and log, got err=%v log=%s", rec.errs[0], logBuf.String())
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
