package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func TestPruneLaunchEvidence(t *testing.T) {
	t.Parallel()
	dir := setupGitRepo(t)
	maintenanceClaim(t, dir)
	base := []string{"--repo", dir}
	commit := commitInClaimWorktree(t, filepath.Join(dir, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1"))
	mustRunOK(t, base, "deliver", "--id", "H-1", "--actor", "gemini", "--epoch", "1", "--commit", commit, "--fidelity", "reproduced", "--permanence", "automated")
	mustRunOK(t, base, "settle", "--id", "H-1", "--actor", "claude")
	gitOut(t, dir, "switch", "-c", "operator")
	mustRunOK(t, base, "land", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "open", "--stm", "STM-2", "--actor", "claude")
	old := failedLaunch(t, dir, "STM-1")
	active := failedLaunch(t, dir, "STM-2")
	extra := filepath.Join(dir, ".kvasir", "launch-notes.json")
	if err := os.WriteFile(extra, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRunOK(t, base, "prune", "--dry-run")
	if old.Failure(dir) == "" {
		t.Fatal("dry run deleted evidence")
	}
	mustRunOK(t, base, "prune")
	if old.Failure(dir) != "" || active.Failure(dir) == "" {
		t.Fatal("prune should retain only current launch evidence")
	}
	requireFileContains(t, extra, "preserve")
}

func failedLaunch(t *testing.T, dir string, stm model.StimulusID) watch.LaunchTarget {
	t.Helper()
	n := watch.ExecNotifier{Dir: dir}
	ev := watch.WakeEvent{Stm: stm, Family: "claude", Type: watch.WakeLandReady}
	target := watch.LaunchTarget{Stm: stm, Family: ev.Family, Type: ev.Type}
	err := n.WakeEvent(t.Context(), ev, []string{filepath.Join(dir, "absent")})
	if err == nil || target.Failure(dir) == "" {
		t.Fatalf("expected launch evidence: %v", err)
	}
	return target
}
