package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestPilotT1StatusUsageExit(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"--bad", "--help"}} {
		for _, prefix := range [][]string{{"status"}, {"--json", "status"}} {
			argv := slices.Concat(prefix, args)
			if code, _, _ := runCLI(t, argv...); code != bus.ExitUsage {
				t.Errorf("%v returned %d, baseline returned %d", argv, code, bus.ExitUsage)
			}
		}
	}
}

func TestPilotT1LandingSurvivesLaterMerge(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	head := func() model.CommitHash {
		return model.CommitHash(strings.TrimSpace(runGitOut(t, repo, "rev-parse", "HEAD")))
	}
	// A fast-forward land puts the tested commit directly on main.
	landed := head()
	runGitOut(t, repo, "checkout", "-b", "later")
	runGitOut(t, repo, "commit", "--allow-empty", "-m", "unrelated")
	runGitOut(t, repo, "checkout", "main")
	runGitOut(t, repo, "merge", "--no-ff", "-m", "later merge", "later")
	b, git, err := openBus(globalOpts{repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if got := resolveLandingCommit(t.Context(), git, repo, "main", head(), landed); got != landed {
		t.Fatalf("reported %s for earlier landing at %s", got, landed)
	}
}

func TestPilotT1InspectionPreservesTornTail(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	mustRunOK(t, []string{"--repo", repo, "--json"}, "init", "--branch", "main")
	events := filepath.Join(repo, ".kvasir", "events.jsonl")
	const partial = `{"seq":`
	for _, args := range [][]string{{"status"}, {"--json", "status"}} {
		if err := os.WriteFile(events, []byte(partial), 0o600); err != nil {
			t.Fatal(err)
		}
		mustRunOK(t, []string{"--repo", repo}, args...)
		got, err := os.ReadFile(events)
		if err != nil || string(got) != partial {
			t.Errorf("%v changed event tail to %q (read error %v)", args, got, err)
		}
	}
}

func TestStatusDoesNotReplayTransaction(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	mustRunOK(t, []string{"--repo", repo}, "init", "--branch", "main")
	txn := filepath.Join(repo, ".kvasir", "txn.json")
	if err := os.WriteFile(txn, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, diag := runCLI(t, "--repo", repo, "status")
	if code != bus.ExitConflict || !strings.Contains(diag, "recovery") {
		t.Fatalf("%d: %s", code, diag)
	}
	requireFileContains(t, txn, "{}")
}
