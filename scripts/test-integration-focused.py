#!/usr/bin/env python3
"""Offline checks for integration-focused.sh with real Go, the real wrapper and a stand-in linter."""

import os
from pathlib import Path
import shutil
import subprocess
import tempfile

SCRIPTS = Path(__file__).resolve().parent
LINT = """#!/bin/sh
set -eu
test "$*" = "run ./cmd/... ./internal/..."
echo lint >> "$TEST_CALLS"
if test -n "${TEST_RED:-}"; then
    echo 'stand-in lint failure' >&2
    exit 1
fi
"""
HEADER = """package p

import (
	"os"
	"testing"
)

func record(t *testing.T) {
	f, err := os.OpenFile(os.Getenv("TEST_CALLS"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(t.Name() + "\\n"); err != nil {
		t.Fatal(err)
	}
}

"""
CMD_TESTS = HEADER + """
func TestOwner(t *testing.T) { record(t) }
func TestOwnerExtra(t *testing.T) { record(t) }
func TestSkippedOnce(t *testing.T) { record(t) }
func TestSkipped(t *testing.T) { record(t); t.Skip("deliberate skip") }
func TestRed(t *testing.T) { record(t); t.Fatal("deliberate failure") }
"""
INTERNAL_TESTS = HEADER + """
func TestWake(t *testing.T) { record(t) }
func TestSkippedOnce(t *testing.T) { record(t); t.Skip("deliberate skip") }
"""


def prepare(run):
    bindir, tree = run / "bin", run / "repo/.kvasir/integration-worktree"
    shadow, tools = run / "shadow", run / "repo/.kvasir/go-env"
    for path in (bindir, shadow, tools, tree / "cmd/a", tree / "internal/b"):
        path.mkdir(parents=True)
    (tree / "cmd/a/a_test.go").write_text(CMD_TESTS)
    (tree / "internal/b/b_test.go").write_text(INTERNAL_TESTS)
    (tree / "go.mod").write_text("module example.invalid/fixture\n\ngo 1.27.5\n")
    goroot = subprocess.check_output(["go", "env", "GOROOT"], text=True, timeout=60).strip()
    (tools / "go").symlink_to(goroot, target_is_directory=True)
    shutil.copy(SCRIPTS / "integration-focused.sh", bindir / "integration-focused")
    (bindir / "golangci-lint.real").write_text(LINT)
    for tool in ("go", "golangci-lint"):
        shutil.copy(SCRIPTS / "scoped-lint", bindir / tool)
        # A login shell can put other tools first on PATH.
        (shadow / tool).write_text("#!/bin/sh\necho unexpected system tool >&2\nexit 99\n")
        (shadow / tool).chmod(0o700)
    for path in bindir.iterdir():
        path.chmod(0o700)
    return tree


def main(run):
    tree, calls, count = prepare(run), run / "calls", 0
    # Drop the caller's round so the wrapper uses only the fixture.
    base = {k: v for k, v in os.environ.items() if not k.startswith(("KVASIR_", "TEST_")) and k != "GOFLAGS"}
    base.update(KVASIR_REPO=str(run / "repo"), TEST_CALLS=str(calls), GOCACHE=str(run / "cache"),
                PATH=str(run / "shadow") + os.pathsep + base["PATH"])

    def check(names, want, ran=(), cwd=tree, **override):
        """Expect success when want is None, otherwise a failure that mentions want."""
        nonlocal count
        calls.write_text("")
        result = subprocess.run([str(run / "bin/integration-focused"), *names], cwd=cwd,
                                env=dict(base, **override), text=True, capture_output=True, timeout=300)
        output = result.stdout + result.stderr
        assert (result.returncode == 0) == (want is None), (names, output)
        # Kvasir echoes at most 20 lines and 2048 bytes of integration output.
        assert want is None or want in "\n".join(output[:2048].splitlines()[:20]), (names, output)
        assert sorted(calls.read_text().split()) == sorted(ran), (names, calls.read_text(), output)
        count += 1

    # The repeat shows that no verdict is cached.
    for _ in range(2):
        check(["TestOwner", "TestWake"], None, ["lint", "TestOwner", "TestWake"])

    check([], "name at least one test")
    for name in ("", "Owner", "Test.*", "TestOwner|TestWake", "TestOwner/case", "-run=TestOwner",
                 "TestOwner TestWake", "TestOwner\n", "TestOwner$(touch injected)", "TestOwner;touch injected"):
        check(["TestWake", name], "not an exact test name")
    assert not (tree / "injected").exists()

    check(["TestOwner", "TestMissing"], "did not run and pass: TestMissing", ["lint", "TestOwner"])
    check(["TestOwn"], "did not run and pass: TestOwn", ["lint"])
    check(["TestSkipped"], "did not run and pass: TestSkipped", ["lint", "TestSkipped"])
    check(["TestSkippedOnce"], "was skipped: TestSkippedOnce", ["lint", "TestSkippedOnce", "TestSkippedOnce"])
    check(["TestOwner", "TestRed"], "deliberate failure", ["lint", "TestOwner", "TestRed"])
    check(["TestOwner"], "stand-in lint failure", ["lint"], TEST_RED="1")

    # Tests in a package without a selected test must still compile.
    broken = tree / "internal/b/broken_test.go"
    broken.write_text("package p\n\nvar _ = undefinedName\n")
    check(["TestOwner"], "undefinedName", ["lint", "TestOwner"])
    broken.unlink()

    check(["TestOwner"], "run from the integration worktree", cwd=run / "repo")
    check(["TestOwner"], "KVASIR_REPO", KVASIR_REPO="")
    moved = run / "moved"
    tree.rename(moved)
    tree.symlink_to(moved, target_is_directory=True)
    check(["TestOwner"], "run from the integration worktree")
    tree.unlink()
    moved.rename(tree)
    for tool in ("go", "golangci-lint"):
        pinned = run / "bin" / tool
        pinned.rename(moved)
        check(["TestOwner"], "missing pinned " + tool)
        moved.rename(pinned)
    print("PASS", count, "focused integration cases")


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("test requires assertions")
    with tempfile.TemporaryDirectory(prefix="kvasir focused ") as tmp:
        main(Path(tmp).resolve())
