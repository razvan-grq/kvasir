package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
)

// The watcher runs wake_cmd in the primary repository. The operator may run
// continue anywhere, so a relative path must not be read from their directory.
func TestContinueResolvesLauncherFromRepository(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "root", "primary")
	other := filepath.Join(base, "root", "other")
	caller := filepath.Join(other, "sub")
	// From caller ../../primary is the repository. From the repository it is
	// this unrelated directory.
	decoy := filepath.Join(base, "primary")
	for _, dir := range []string{repo, caller, decoy} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(caller)
	for _, tc := range []struct {
		name, target string
		ok           bool
	}{
		{"launcher directory", ".", true},
		{"relative to launcher", filepath.Join("..", "primary"), true},
		{"absolute", repo, true},
		{"relative to another repository", filepath.Join("..", "other"), false},
		{"absolute path to another repository", other, false},
		{"matches only from caller", filepath.Join("..", "..", "primary"), false},
		{"missing", "missing", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := continuationProvider(repo, "claude", []string{"kvasir", "--repo", tc.target, "wake-worker"})
			if (err == nil) != tc.ok {
				t.Fatalf("--repo %s: accepted=%t, want %t: %v", tc.target, err == nil, tc.ok, err)
			}
		})
	}
}

func TestContinueResolvesRelativeBinaryFromRepository(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	withBinary, without := t.TempDir(), t.TempDir()
	if err := os.Symlink(exe, filepath.Join(withBinary, filepath.Base(exe))); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	wake := []string{"." + string(filepath.Separator) + filepath.Base(exe), "wake-worker"}
	for _, tc := range []struct {
		name, repo, caller string
		ok                 bool
	}{
		{"in repository", withBinary, without, true},
		{"only in caller directory", without, withBinary, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.caller)
			if _, _, err := continuationProvider(tc.repo, "claude", wake); (err == nil) != tc.ok {
				t.Fatalf("accepted=%t, want %t: %v", err == nil, tc.ok, err)
			}
		})
	}
}

// The OS follows hop before "..", so hop/.. is not the directory holding hop.
// Windows removes hop/.. from the text first. Paths here must stay unclean.
func TestContinueKeepsLinksBeforeParent(t *testing.T) {
	t.Parallel()
	repo, other := t.TempDir(), t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := linkParentFixture(t, repo, other, exe, buildGoBinary(t, "t1stub", "./testdata/t1stub"))
	inside := filepath.Join(repo, "inside")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, filepath.Join(other, "back")); err != nil {
		t.Fatal(err)
	}
	lexical := runtime.GOOS == "windows"
	for _, tc := range []struct {
		name string
		wake []string
		ok   bool
	}{
		{"direct binary", []string{"./" + run, "wake-worker"}, true},
		{"parent of plain directory", []string{"kvasir", "--repo", "inside/..", "wake-worker"}, true},
		{"relative repository", []string{"kvasir", "--repo", "hop/..", "wake-worker"}, lexical},
		{"absolute repository", []string{"kvasir", "--repo", repo + "/hop/..", "wake-worker"}, lexical},
		{"only the link leads back", []string{"kvasir", "--repo", other + "/back/..", "wake-worker"}, false},
		{"relative binary", []string{"./hop/../" + run, "wake-worker"}, lexical},
		{"absolute binary", []string{repo + "/hop/../" + run, "wake-worker"}, lexical},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := continuationProvider(repo, "claude", tc.wake); (err == nil) != tc.ok {
				t.Fatalf("%v: accepted=%t, want %t: %v", tc.wake, err == nil, tc.ok, err)
			}
		})
	}
}

// linkParentFixture puts hop, a link into other's .git, in repo. It also links
// one name to exe in repo and to otherExe in other, and returns that name.
func linkParentFixture(t *testing.T, repo, other, exe, otherExe string) string {
	t.Helper()
	gitDir := filepath.Join(other, ".git")
	if err := os.MkdirAll(gitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	run := "run" + filepath.Ext(exe)
	for _, l := range [][2]string{
		{gitDir, filepath.Join(repo, "hop")},
		{exe, filepath.Join(repo, run)},
		{otherExe, filepath.Join(other, run)},
	} {
		if err := os.Symlink(l[0], l[1]); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
	}
	return run
}

// Continue an interrupted review through a link to the repository, from another
// directory and with a relative wake_cmd. Refusals must leave the claim usable.
func TestContinueThroughRepositoryLink(t *testing.T) {
	t.Parallel()
	bin := buildGoBinary(t, "kvasir", ".")
	stub := buildGoBinary(t, "t1stub", "./testdata/t1stub")
	ir := setupT1InterruptedReview(t, bin, stub, "implement-deliver")
	physical, err := filepath.EvalSymlinks(ir.fx.repo)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(physical, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	other := t.TempDir()
	t1Git(t, ir.fx, other, "init", "-q", "--template=")
	c := linkedContinuation{
		ir: ir, repo: physical, launcher: buildPathRecorder(t), seen: filepath.Join(t.TempDir(), "seen"),
		digest: fmt.Sprintf("%x", sha256.Sum256(ir.reportRaw)),
	}
	run := linkParentFixture(t, physical, other, bin, stub)
	elsewhere := t.TempDir()

	// This path names the repository only from its parent.
	c.setWake(t, bin, filepath.Base(physical))
	c.refuse(t, link, filepath.Dir(physical), badLauncher)
	if runtime.GOOS != "windows" { // Windows reads hop/.. as the repository itself.
		c.refuseLinksBeforeParent(t, link, elsewhere, run)
	}
	c.setWake(t, "./"+run, ".")
	wrong := c
	wrong.digest = strings.Repeat("0", 64)
	wrong.refuse(t, link, elsewhere, "continuation refused")

	if out, err := c.run(t, link, elsewhere); err != nil {
		t.Fatalf("continue through link: %v %s", err, out)
	}
	assertWorkerPaths(t, physical, c.seen)
	if out, err := c.run(t, link, elsewhere); err == nil || !strings.Contains(out, "continuation refused") {
		t.Fatalf("second continuation: want refusal, got %v %s", err, out)
	}
	assertT1Approved(t, physical)
	assertT1SingleClaimAndDeliver(t, ir)
	assertContinuationLedger(t, ir)
}

const badLauncher = "requires a direct kvasir wake-worker launcher"

// linkedContinuation runs the real CLI on one interrupted review.
type linkedContinuation struct {
	ir                           t1InterruptedReview
	repo, launcher, seen, digest string
}

func (c linkedContinuation) run(t *testing.T, repo, dir string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.ir.fx.bin, "--repo", repo, "--json", "continue",
		"--id", t1RevID, "--actor", "codex", "--epoch", "1", "--stm", t1StmID, "--round", "1",
		"--from", c.ir.verifyAtt.Start.InvocationID, "--commit", c.ir.marker.Commit, "--report-sha256", c.digest)
	cmd.Dir = dir
	cmd.Env = append(t1RecoveryContinueEnv(c.ir, nil), "KVASIR_TEST_STUB="+c.ir.fx.stub, "KVASIR_TEST_SEEN="+c.seen)
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// refuse requires a refusal that starts no worker and leaves the claim, the
// attempts and the one-shot record as they were.
func (c linkedContinuation) refuse(t *testing.T, repo, dir, reason string) {
	t.Helper()
	before, err := execution.ListAttempts(c.repo)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := c.run(t, repo, dir); err == nil || !strings.Contains(out, reason) {
		t.Fatalf("--repo %s: want refusal %q, got %v %s", repo, reason, err, out)
	}
	assertT1StillClaimedNoDelivery(t, c.ir)
	assertNotContinued(t, c.repo, c.seen)
	after, err := execution.ListAttempts(c.repo)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("refusal changed the attempts: %v", err)
	}
}

func (c linkedContinuation) refuseLinksBeforeParent(t *testing.T, link, elsewhere, run string) {
	t.Helper()
	c.setWake(t, c.ir.fx.bin, "hop/..")
	c.refuse(t, link, elsewhere, badLauncher)
	c.setWake(t, "./hop/../"+run, ".")
	c.refuse(t, link, elsewhere, badLauncher)
	c.setWake(t, c.ir.fx.bin, c.repo)
	for _, repo := range []string{c.repo + "/hop/..", link + "/hop/..", "hop/.."} {
		c.refuse(t, repo, c.repo, "missing or ambiguous")
	}
}

func assertT1Approved(t *testing.T, repo string) {
	t.Helper()
	rev := indexT1Handoffs(inspectT1BusReadOnly(t, repo).Handoffs)[t1RevID]
	if rev.Verdict == nil || *rev.Verdict != model.VerdictApprove {
		t.Fatalf("expected approval, got %+v", rev)
	}
}

func assertWorkerPaths(t *testing.T, repo, seen string) {
	t.Helper()
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	want := repo + "\n" + filepath.Join(repo, ".kvasir", "context", t1StmID)
	if string(raw) != want {
		t.Fatalf("worker paths:\n%s\nwant:\n%s", raw, want)
	}
}

func assertNotContinued(t *testing.T, repo, seen string) {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(repo, ".kvasir", "continuations"))
	if (err != nil && !errors.Is(err, fs.ErrNotExist)) || len(files) != 0 {
		t.Fatalf("refusal consumed the continuation: %v %v", files, err)
	}
	if _, err := os.Stat(seen); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("refusal started the worker: %v", err)
	}
}

// setWake commits a codex wake_cmd that runs bin with repo exactly as written.
func (c linkedContinuation) setWake(t *testing.T, bin, repo string) {
	t.Helper()
	fx := c.ir.fx
	path := filepath.Join(fx.repo, "kvasir.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	head, _, ok := strings.Cut(string(raw), "\n[families.codex]\n")
	if !ok {
		t.Fatal("missing codex family")
	}
	wake := t1WakeCmdLine(t1Fixture{bin: bin, repo: repo, stub: c.launcher}, "codex")
	writeT1File(t, path, head+"\n[families.codex]\nmax_wip = 1\n"+wake+"\n")
	t1Git(t, fx, fx.repo, "commit", "-q", "-m", "change codex launcher", "--", "kvasir.toml")
}

// buildPathRecorder builds a launcher that saves the exact paths given to the
// worker, then runs the normal stub, which compares only resolved paths.
func buildPathRecorder(t *testing.T) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "main.go")
	writeT1File(t, src, `package main

import (
	"os"
	"os/exec"
)

func main() {
	paths := os.Getenv("KVASIR_REPO") + "\n" + os.Getenv("KVASIR_CONTEXT_DIR")
	if err := os.WriteFile(os.Getenv("KVASIR_TEST_SEEN"), []byte(paths), 0o600); err != nil {
		panic(err)
	}
	cmd := exec.Command(os.Getenv("KVASIR_TEST_STUB"), os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		panic(err)
	}
}
`)
	return buildGoBinary(t, "recorder", src)
}
