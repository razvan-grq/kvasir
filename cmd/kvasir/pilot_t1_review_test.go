package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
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
