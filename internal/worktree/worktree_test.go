package worktree_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

func initTestRepo(t *testing.T) (string, *worktree.GitAdapter, model.CommitHash) {
	t.Helper()
	dir := t.TempDir()
	runGitCmd(t, dir, "init", "-b", "main")
	runGitCmd(t, dir, "config", "user.email", "test@kvasir.local")
	runGitCmd(t, dir, "config", "user.name", "Kvasir Test")

	writeFile(t, filepath.Join(dir, "kvasir.toml"), worktree.DefaultStarterConfigTOML("main"))
	writeFile(t, filepath.Join(dir, "a.txt"), "hello\n")
	runGitCmd(t, dir, "add", ".")
	runGitCmd(t, dir, "commit", "-m", "initial")

	ga := worktree.NewGitAdapter(dir, "main")
	head, err := ga.Head(t.Context(), "refs/heads/main")
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	return dir, ga, head
}

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	if testing.Short() {
		t.Skip("uses Git")
	}
	full := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(t.Context(), "git", full...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestInitRepoIdempotent(t *testing.T) {
	dir, _, _ := initTestRepo(t)
	res1, err := worktree.InitRepo(dir, "main", true)
	if err != nil {
		t.Fatalf("InitRepo 1: %v", err)
	}
	if !res1.ExcludeUpdated || res1.ConfigCreated {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	res2, err := worktree.InitRepo(dir, "main", true)
	if err != nil {
		t.Fatalf("InitRepo 2: %v", err)
	}
	if res2.ExcludeUpdated || res2.ConfigCreated {
		t.Fatalf("second InitRepo must be idempotent, got %+v", res2)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
	if err != nil {
		t.Fatalf("read exclude: %v", err)
	}
	if strings.Count(string(raw), ".kvasir/") != 1 {
		t.Fatalf("expected exactly one .kvasir/ entry, got:\n%s", raw)
	}
}

func TestDecodeConfigGuards(t *testing.T) {
	base := worktree.DefaultStarterConfigTOML("main")
	cfg, err := worktree.DecodeConfig(base, "main")
	if err != nil {
		t.Fatalf("valid starter config rejected: %v", err)
	}
	if cfg.TargetBranch != "main" {
		t.Fatalf("target_branch = %q, want main", cfg.TargetBranch)
	}

	// CS-08 unknown-key tolerance.
	if _, err := worktree.DecodeConfig("future_flag = true\n"+base, "main"); err != nil {
		t.Fatalf("unknown key should be tolerated: %v", err)
	}

	// KV-06: holdout_cmd MUST NOT appear at top level of kvasir.toml.
	if _, err := worktree.DecodeConfig("holdout_cmd = [\"true\"]\n"+base, "main"); err == nil {
		t.Fatal("expected holdout_cmd in kvasir.toml to be rejected")
	}

	// An old threshold = 0 required a review for every delivery, so it must not be ignored.
	old := strings.Replace(base, "[gate]\n", "[gate]\nthreshold = 0\n", 1)
	if _, err := worktree.DecodeConfig(old, "main"); err == nil || !strings.Contains(err.Error(), "max_unverified_files = 0") {
		t.Fatalf("gate.threshold: got %v, want an error naming its replacement", err)
	}

	if _, err := worktree.DecodeConfig("quick_cmd = [\"\"]\n"+base, "main"); err == nil {
		t.Fatal("expected a quick_cmd without a program to be rejected")
	}

	// KV-06: explicitly empty capability role override MUST be rejected.
	emptyOv := base + "\n[capabilities.core]\nverify = []\n"
	if _, err := worktree.DecodeConfig(emptyOv, "main"); err == nil {
		t.Fatal("expected explicitly empty capabilities.core.verify to be rejected")
	}
}

func TestTOMLConfigLoaderReadsTargetHeadNotWorkingTree(t *testing.T) {
	dir, ga, _ := initTestRepo(t)
	// Corrupt working-tree kvasir.toml without committing it.
	writeFile(t, filepath.Join(dir, "kvasir.toml"), "invalid = [[\n")
	loader := worktree.NewTOMLConfigLoader(ga)
	cfg, err := loader.Load(t.Context(), "main")
	if err != nil {
		t.Fatalf("Loader should read committed refs/heads/main, not dirty worktree: %v", err)
	}
	if cfg.TargetBranch != "main" {
		t.Fatalf("target_branch = %q", cfg.TargetBranch)
	}
}

func TestHoldoutFileProvider(t *testing.T) {
	dir, _, _ := initTestRepo(t)
	canon, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	hPath := filepath.Join(t.TempDir(), "holdouts.toml")
	content := "[repos." + `"` + canon + `"` + "]\nholdout_cmd = [\"go\", \"test\", \"-tags=holdout\"]\n"
	writeFile(t, hPath, content)

	prov, err := worktree.LoadHoldoutProviderFromFile(hPath, dir)
	if err != nil {
		t.Fatalf("LoadHoldoutProviderFromFile: %v", err)
	}
	cmd, ok := prov.HoldoutCmd()
	if !ok || !slices.Equal(cmd, []string{"go", "test", "-tags=holdout"}) {
		t.Fatalf("unexpected holdout cmd: %v, ok=%v", cmd, ok)
	}

	missing, err := worktree.LoadHoldoutProviderFromFile(filepath.Join(t.TempDir(), "missing.toml"), dir)
	if err != nil {
		t.Fatalf("missing file should not error: %v", err)
	}
	if _, ok := missing.HoldoutCmd(); ok {
		t.Fatal("missing holdout file should report ok=false")
	}
}

func TestGitAdapterDiffRenameAndMerge(t *testing.T) {
	dir, ga, base := initTestRepo(t)
	tip1 := commitRenameAndAdd(t, dir, ga)
	assertRenameDiff(t, ga, base, tip1)
	assertMergeCASAndRunner(t, dir, ga, base, tip1)
}

func commitRenameAndAdd(t *testing.T, dir string, ga *worktree.GitAdapter) model.CommitHash {
	t.Helper()
	runGitCmd(t, dir, "checkout", "-b", "kvasir/STM-1/H-1/e1")
	runGitCmd(t, dir, "mv", "a.txt", "b.txt")
	writeFile(t, filepath.Join(dir, "new file.txt"), "line1\nline2\n")
	runGitCmd(t, dir, "add", ".")
	runGitCmd(t, dir, "commit", "-m", "rename and add")
	tip1, err := ga.Head(t.Context(), "HEAD")
	if err != nil {
		t.Fatalf("Head tip1: %v", err)
	}
	return tip1
}

func assertRenameDiff(t *testing.T, ga *worktree.GitAdapter, base, tip1 model.CommitHash) {
	t.Helper()
	diff, err := ga.Diff(t.Context(), base, tip1)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if diff.AddedOnly {
		t.Fatal("rename must make AddedOnly=false")
	}
	if !slices.Contains(diff.TouchedWrite, "a.txt") || !slices.Contains(diff.TouchedWrite, "b.txt") {
		t.Fatalf("rename must report both old and new paths, got %v", diff.TouchedWrite)
	}
	if !slices.Contains(diff.TouchedWrite, "new file.txt") || diff.SliceLOC < 2 {
		t.Fatalf("unexpected diff summary: %+v", diff)
	}
}

func assertMergeCASAndRunner(t *testing.T, dir string, ga *worktree.GitAdapter, base, tip1 model.CommitHash) {
	t.Helper()
	runGitCmd(t, dir, "checkout", "main")
	anc, err := ga.IsAncestor(t.Context(), base, tip1)
	if err != nil || !anc {
		t.Fatalf("IsAncestor = %v, %v; want true", anc, err)
	}
	res, err := ga.MergeInWorktree(t.Context(), base, []model.CommitHash{tip1})
	if err != nil || res.Conflict || res.Commit == "" {
		t.Fatalf("MergeInWorktree = %+v, %v", res, err)
	}
	const ref = "refs/heads/kvasir/STM-1/H-1/e1"
	runGitCmd(t, dir, "update-ref", ref, string(base))
	if err := ga.CASUpdateRef(t.Context(), ref, base, res.Commit); err != nil {
		t.Fatalf("CASUpdateRef: %v", err)
	}
	if err := ga.CASUpdateRef(t.Context(), ref, base, res.Commit); err == nil {
		t.Fatal("expected stale CASUpdateRef to fail")
	}
	runner := worktree.NewExecRunner(ga.IntegrationWorktreeDir)
	if err := runner.Run(t.Context(), []string{"test", "-f", "b.txt"}, 5*time.Second, true); err != nil {
		t.Fatalf("ExecRunner failed inside integration worktree: %v", err)
	}
}

func TestGitAdapterMergeConflictDetection(t *testing.T) {
	dir, ga, base := initTestRepo(t)
	runGitCmd(t, dir, "checkout", "-b", "kvasir/STM-C/A/e1")
	writeFile(t, filepath.Join(dir, "a.txt"), "branch-a\n")
	runGitCmd(t, dir, "commit", "-am", "a")
	tipA, err := ga.Head(t.Context(), "HEAD")
	if err != nil {
		t.Fatalf("Head A: %v", err)
	}
	runGitCmd(t, dir, "checkout", "-b", "kvasir/STM-C/B/e1", string(base))
	writeFile(t, filepath.Join(dir, "a.txt"), "branch-b\n")
	runGitCmd(t, dir, "commit", "-am", "b")
	tipB, err := ga.Head(t.Context(), "HEAD")
	if err != nil {
		t.Fatalf("Head B: %v", err)
	}
	runGitCmd(t, dir, "checkout", "main")
	shown := captureStderr(t, func() {
		res, err := ga.MergeInWorktree(t.Context(), tipA, []model.CommitHash{tipB})
		if err != nil || !res.Conflict {
			t.Fatalf("want a conflict without an error, got %+v, %v", res, err)
		}
	})
	if want := "merging " + string(tipB) + " conflicts in:\na.txt\n"; shown != want {
		t.Errorf("shown %q, want %q", shown, want)
	}
	// ResolveCommit accepts HEAD -> 40/64 hex and rejects option-like input.
	resolved, err := ga.ResolveCommit(t.Context(), "HEAD")
	if err != nil || (len(resolved) != 40 && len(resolved) != 64) {
		t.Fatalf("ResolveCommit(HEAD) = %q, %v", resolved, err)
	}
	if _, err := ga.ResolveCommit(t.Context(), "--all"); err == nil {
		t.Fatal("expected option-like revision to be rejected")
	}
}

func TestClaimSetupRejectsExistingWorktree(t *testing.T) {
	dir, ga, base := initTestRepo(t)
	const branch = "kvasir/STM-1/H-1/e1"
	if err := ga.CreateWorktree(t.Context(), branch, base); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, ".kvasir", "worktrees", "kvasir__STM-1__H-1__e1", "untracked"), "unique work")
	if err := ga.CreateWorktree(t.Context(), branch, base); err == nil {
		t.Fatal("accepted stale claim directory")
	}
}

func TestDiffSpecialEntries(t *testing.T) {
	for _, mode := range []string{"120000", "160000"} {
		t.Run(mode, func(t *testing.T) {
			dir, g, base := initTestRepo(t)
			switch mode {
			case "120000":
				blob, err := g.Head(t.Context(), "HEAD:a.txt")
				if err != nil {
					t.Fatal(err)
				}
				runGitCmd(t, dir, "update-index", "--add", "--cacheinfo", mode, string(blob), "link")
			case "160000":
				runGitCmd(t, dir, "update-index", "--add", "--cacheinfo", mode, string(base), "module")
			}
			runGitCmd(t, dir, "commit", "-m", "special entry")
			_, err := g.Diff(t.Context(), base, "HEAD")
			if !bus.IsKind(err, bus.KindConflict) {
				t.Errorf("wrong refusal for %s: %v", mode, err)
			}
		})
	}
}

func TestClaimSkipsHooks(t *testing.T) {
	dir, g, base := initTestRepo(t)
	hook := filepath.Join(dir, ".git", "hooks", "post-checkout")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := g.CreateWorktree(t.Context(), "kvasir/STM/H/e1", base); err != nil {
		t.Fatal(err)
	}
}

func TestRetryCleanInterruptedSetup(t *testing.T) {
	_, g, base := initTestRepo(t)
	const branch = "kvasir/STM/H/e1"
	ctx := t.Context()
	if err := g.CreateWorktree(ctx, branch, base); err != nil {
		t.Fatal(err)
	}
	if err := g.CreateWorktree(ctx, branch, base); err != nil {
		t.Errorf("retry after add: %v", err)
	}
	if err := g.RemoveWorktree(ctx, branch); err != nil {
		t.Fatal(err)
	}
	if err := g.CreateWorktree(ctx, branch, base); err != nil {
		t.Errorf("retry after removal: %v", err)
	}
}

func TestMixedBinaryDiff(t *testing.T) {
	dir, g, base := initTestRepo(t)
	writeFile(t, filepath.Join(dir, "blob"), "\x00data")
	writeFile(t, filepath.Join(dir, "text"), "a\nb\n")
	runGitCmd(t, dir, "add", "blob", "text")
	runGitCmd(t, dir, "commit", "-m", "mixed changes")
	diff, err := g.Diff(t.Context(), base, "HEAD")
	if err != nil || diff.SliceLOC != 2 || !diff.HasBinary {
		t.Errorf("wrong binary or line count: %+v %v", diff, err)
	}
}

func TestExistingTestChanges(t *testing.T) {
	dir, g, _ := initTestRepo(t)
	for _, name := range []string{"changed_test.go", "deleted_test.go", "moved_test.go", "main_test.go", "tests/same.txt"} {
		writeFile(t, filepath.Join(dir, name), "one\ntwo\nthree of "+name+"\n")
	}
	runGitCmd(t, dir, "add", ".")
	runGitCmd(t, dir, "commit", "-m", "tests")
	runGitCmd(t, dir, "checkout", "-b", "work")
	writeFile(t, filepath.Join(dir, "changed_test.go"), "one\n")
	writeFile(t, filepath.Join(dir, "added_test.go"), "new\n")
	writeFile(t, filepath.Join(dir, "a.txt"), "not a test\n")
	runGitCmd(t, dir, "rm", "deleted_test.go")
	runGitCmd(t, dir, "mv", "moved_test.go", "renamed_test.go")
	runGitCmd(t, dir, "add", ".")
	runGitCmd(t, dir, "commit", "-m", "work")
	tip, err := g.Head(t.Context(), "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	// A test that changed on the target meanwhile is not part of the delivery.
	runGitCmd(t, dir, "checkout", "main")
	writeFile(t, filepath.Join(dir, "main_test.go"), "changed on main\n")
	runGitCmd(t, dir, "commit", "-am", "main moves")

	cfg, err := worktree.DecodeConfig(worktree.DefaultStarterConfigTOML("main"), "main")
	if err != nil {
		t.Fatal(err)
	}
	got, err := g.ExistingTestChanges(t.Context(), tip, cfg.Verify.TestPaths)
	want := []string{"changed changed_test.go", "deleted deleted_test.go", "deleted moved_test.go"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}
