package worktree_test

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIntegrationWorktreeDropsIgnoredArtifacts(t *testing.T) {
	dir, g, base := initTestRepo(t)
	writeFile(t, filepath.Join(dir, ".git", "info", "exclude"), "artifact\n")
	if _, err := g.MergeInWorktree(t.Context(), base, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(g.IntegrationWorktreeDir(), "artifact")
	writeFile(t, path, "stale")
	if _, err := g.MergeInWorktree(t.Context(), base, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("ignored artifact survived reuse")
	}
	// A git command killed with its land leaves this behind.
	writeFile(t, filepath.Join(dir, ".git", "worktrees", filepath.Base(g.IntegrationWorktreeDir()), "index.lock"), "")
	if _, err := g.MergeInWorktree(t.Context(), base, nil); err != nil {
		t.Fatalf("stale index.lock blocks the next land: %v", err)
	}
}

func TestRemoveChecksBranchIdentity(t *testing.T) {
	dir, g, base := initTestRepo(t)
	ctx := t.Context()
	branch := "kvasir/A__B/C/e1"
	if err := g.CreateWorktree(ctx, branch, base); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, ".kvasir/worktrees/kvasir__A__B__C__e1/uncommitted")
	writeFile(t, marker, "preserve")
	if err := g.PruneWorktree(ctx, "kvasir/A/B__C/e1", true, false); err == nil {
		t.Error("allowed removal through ambiguous worktree name")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
}

func TestPruneKeepsIgnoredFiles(t *testing.T) {
	dir, g, base := initTestRepo(t)
	ctx := t.Context()
	branch := "kvasir/S/H/e1"
	if err := g.CreateWorktree(ctx, branch, base); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, ".git", "info", "exclude"), "build.log\n")
	marker := filepath.Join(dir, ".kvasir/worktrees/kvasir__S__H__e1/build.log")
	writeFile(t, marker, "preserve")
	if err := g.RemoveWorktree(ctx, branch); err == nil {
		t.Fatal("removed ignored file")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
}
