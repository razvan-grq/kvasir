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
}
