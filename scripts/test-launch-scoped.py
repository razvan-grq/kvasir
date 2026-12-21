#!/usr/bin/env python3
"""Offline self-hosting rehearsal. Only temporary stand-ins receive provider arguments."""

import hashlib
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time

STM = "STM-1"
FAMILY = {"agy": "gemini", "claude": "claude", "codex": "codex"}


def call(*args, **kwargs):
    return subprocess.check_output(args, text=True, timeout=60, **kwargs).strip()


def kv(*args):
    return call("kvasir", *args)


def publish(doc, **fields):
    draft = Path(os.environ["KVASIR_REPO"]) / ".kvasir" / (doc + ".json")
    draft.write_text(json.dumps(dict(stm=STM, **fields)))
    kv("context", "publish-" + doc, "--file", draft)


def fake_provider(name):
    env, args = os.environ, sys.argv[1:]
    repo = Path(env["KVASIR_REPO"])
    assert env["KVASIR_FAMILY"] == FAMILY[name]
    assert Path(env["GOCACHE"]) == repo / ".kvasir/go-build" / FAMILY[name]
    assert Path(env["GOLANGCI_LINT_CACHE"]) == repo / ".kvasir/go-lint" / FAMILY[name]
    assert "--model" in args and not any("dangerously" in arg for arg in args[:-1])
    wake = env["KVASIR_WAKE_TYPE"]
    if name == "codex" and wake != "ready":
        assert args[:2] == ["exec", "--approve-for-me"]
        assert 'model_reasoning_effort="high"' in args
        assert ("resume" in args) == (wake != "delivered")
        if wake == "delivered":
            publish("brief", handoff_id="V-1", round=1, objective_revision=1,
                    kind="verify", assignment="Add a test for T1Ready.")
            kv("delegate", "--stm", STM, "--id", "V-1", "--dedupe", "review",
               "--kind", "verify", "--parent", "H-1", "--exclude", "gemini,codex",
               "--write", "foo_test.go", "--actor", "codex")
        elif wake == "review_settled" and env["KVASIR_HANDOFF_ID"] == "V-1" and env.get("TEST_TIE"):
            publish("brief", handoff_id="T-1", round=1, objective_revision=1,
                    kind="tiebreak", assignment="Independently test T1Ready.")
            kv("delegate", "--stm", STM, "--id", "T-1", "--dedupe", "tiebreak",
               "--kind", "tiebreak", "--parent", "H-1", "--exclude", "gemini,claude",
               "--write", "foo_test.go", "--actor", "codex")
        elif wake == "review_settled":
            # Simulate a login shell putting incompatible tools before RUN/bin.
            env["PATH"] = str(repo.parent / "shadow") + os.pathsep + env["PATH"]
            if env.get("TEST_RED"):
                result = subprocess.run(["kvasir", "settle", "--id", "H-1", "--actor", "codex"],
                                        text=True, capture_output=True, timeout=30)
                # Settle records a failed head as a successful bus transition.
                assert result.returncode == 0 and "review lint failure" in result.stderr, result
                (repo / ".kvasir/red-confirmed").touch()
            else:
                kv("settle", "--id", "H-1", "--actor", "codex")
        elif wake == "failed_settle" and env.get("TEST_RED"):
            # The injected review defect is outside the implementer's write scope.
            state = json.loads(kv("--json", "status"))["data"]
            assert any(h.get("failed_settle_head") for h in state["Handoffs"])
            kv("escalate", "--stm", STM, "--actor", "codex")
        elif wake == "land_ready":
            kv("land", "--stm", STM, "--actor", "codex")
        else:
            raise RuntimeError(wake)
        print(json.dumps({"thread_id": "offline-owner"}))
        return
    assert args[args.index("--add-dir") + 1] == str(repo)
    if name != "codex":
        assert args[args.index("--effort") + 1] == "high"
    if name == "agy":
        assert args[args.index("--model") + 1] == "gemini-helium-high"
        assert "--sandbox" in args and str(Path.cwd()) in args
        mode = "implement-deliver"
    elif name == "codex":
        assert 'model_reasoning_effort="xhigh"' in args
        assert "resume" not in args and "offline-owner" not in args
        mode = "verify"
    else:
        sandbox = json.loads(args[args.index("--settings") + 1])["sandbox"]
        assert sandbox["enabled"] and sandbox["failIfUnavailable"]
        assert sandbox["autoAllowBashIfSandboxed"] and not sandbox["allowUnsandboxedCommands"]
        assert "--session-id" in args and "--resume" not in args
        mode = "verify"
    env.update(KVASIR_T1_BIN=shutil.which("kvasir"), KVASIR_T1_STUB_MODE=mode,
               KVASIR_T1_DRAFT_FILE=str(repo / ".kvasir" / (name + ".json")))
    os.execlp("t1stub", "t1stub")


def prepare(run, src):
    bindir, repo = run / "bin", run / "repo"
    bindir.mkdir()
    repo.mkdir()
    goroot = Path(call("go", "env", "GOROOT", cwd=src))
    for binary, package in (("kvasir", "./cmd/kvasir"), ("t1stub", "./cmd/kvasir/testdata/t1stub")):
        call("go", "build", "-buildvcs=false", "-o", bindir / binary, package, cwd=src)
    shutil.copy(src / "scripts/launch-scoped", bindir)
    shadow = run / "shadow"
    shadow.mkdir()
    for tool in ("go", "golangci-lint"):
        shutil.copy(src / "scripts/scoped-lint", bindir / tool)
        (bindir / tool).chmod(0o700)
        (shadow / tool).write_text("#!/bin/sh\necho unexpected system tool >&2\nexit 99\n")
        (shadow / tool).chmod(0o700)
    lint = bindir / "golangci-lint.real"
    lint.write_text("""#!/bin/sh
set -eu
test "$1" = run
test -f foo_test.go
test "$HOME" = "$TMPDIR"
test "$GOPATH" = "$HOME/go"
test "$GOPROXY" = off
test "$GOROOT" = "$KVASIR_REPO/.kvasir/go-env/go"
if test -n "$TEST_RED"; then
    echo 'review lint failure' >&2
    exit 1
fi
""")
    lint.chmod(0o700)
    for name in FAMILY:
        shutil.copy(__file__, bindir / name)
        (bindir / name).chmod(0o700)
    for key in list(os.environ):
        if key.startswith(("KVASIR_", "GIT_")):
            del os.environ[key]
    os.environ.update(PATH=str(bindir) + os.pathsep + os.environ["PATH"],
                      KVASIR_ACTIVE_STM=STM, KVASIR_REPO=str(repo),
                      KVASIR_RUNNER_SHA256=hashlib.sha256((bindir / "kvasir").read_bytes()).hexdigest(),
                      GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1", GOPROXY="off")
    for name in (*FAMILY, "kvasir", "t1stub", "launch-scoped", "golangci-lint"):
        if shutil.which(name) != str(bindir / name):
            raise RuntimeError("unexpected binary " + name)
    os.chdir(repo)
    call("git", "init", "-q", "--template=", "-b", "candidate")
    call("git", "config", "user.name", "Offline")
    call("git", "config", "user.email", "fixture@example.invalid")
    Path("go.mod").write_text("module example.invalid/fixture\n\ngo 1.27.5\n")
    Path("foo.go").write_text("package p\nfunc T1Ready() bool { return false }\n")
    Path("temp_test.go").write_text("""package p

import (
    "os"
    "testing"
)

func TestSandboxTemp(t *testing.T) {
    if os.TempDir() != os.Getenv("EXPECTED_TMP") {
        t.Fatal("Go tests must inherit the sandbox temp directory for demo isolation")
    }
}
""")
    os.environ.update(TMPDIR=str(run), EXPECTED_TMP=str(run))
    cfg = (src / "docs/examples/self-hosted/kvasir.toml").read_text()
    Path("kvasir.toml").write_text(cfg.replace("./cmd/... ./internal/...", "./..."))
    call("git", "add", "foo.go", "temp_test.go", "go.mod", "kvasir.toml")
    call("git", "commit", "-qm", "test(cli): set up offline rehearsal")
    call("git", "switch", "-q", "--detach")
    kv("init", "--branch", "candidate")
    tools = repo / ".kvasir/go-env"
    tools.mkdir()
    (tools / "go").symlink_to(goroot, target_is_directory=True)
    kv("open", "--stm", STM, "--actor", "codex")
    publish("source", provenance="local fixture", owner_objective="Implement T1Ready.",
            acceptance_cases=["T1Ready returns true"])
    publish("brief", handoff_id="H-1", round=1, objective_revision=1,
            kind="implement", assignment="Make T1Ready return true.")
    kv("delegate", "--stm", STM, "--actor", "codex", "--id", "H-1", "--dedupe", "impl",
       "--kind", "implement", "--write", "foo.go")


def check_refusals(repo):
    env = dict(os.environ, KVASIR_FAMILY="codex", KVASIR_STM=STM, KVASIR_WAKE_TYPE="delivered",
               KVASIR_CONTEXT_DIR=str(repo / ".kvasir/context" / STM))
    for directory in ("go-build", "go-lint"):
        link = repo / ".kvasir" / directory / "codex"
        link.parent.mkdir(exist_ok=True)
        link.symlink_to(repo.parent, target_is_directory=True)
        try:
            result = subprocess.run(["launch-scoped", "exec", "--json", "--", "fixture"],
                                    text=True, env=env, capture_output=True, timeout=5)
            assert result.returncode and f"linked {directory} cache" in result.stderr, result
        finally:
            link.unlink()
    for override, reason in [
        ({"KVASIR_ACTIVE_STM": "STM-2"}, "inactive stimulus"),
        ({"KVASIR_REPO": str(repo.parent)}, "project mismatch"),
        ({"KVASIR_RUNNER_SHA256": "bad"}, "runner drift"),
        ({"KVASIR_FAMILY": "gemini"}, "wrong owner"),
        ({"KVASIR_WAKE_TYPE": "ready", "KVASIR_HANDOFF_KIND": "implement",
          "KVASIR_FAMILY": "gemini", "KVASIR_HANDOFF_ID": "H-1",
          "KVASIR_ROUND": "1", "KVASIR_EPOCH": "1"}, "wrong worktree"),
        ({}, "Codex arguments"),
    ]:
        result = subprocess.run(["launch-scoped", "exec", "--json", "--add-dir", "/"],
                                text=True, env=env | override, capture_output=True, timeout=5)
        assert result.returncode and reason in result.stderr, result


def rehearse(run):
    prepare(run, Path(__file__).resolve().parents[1])
    check_refusals(run / "repo")
    base = call("git", "rev-parse", "candidate")
    # Keep one watcher alive to preserve its wake deduplication between sweeps.
    log = run / "watcher.log"
    final_wake = "failed_settle" if os.environ.get("TEST_RED") else "land_ready"
    with log.open("wb") as stream:
        watcher = subprocess.Popen(["kvasir", "watch", "--interval", "250ms", "--max-retries", "1",
                                    "--wake-timeout", "45s"], stderr=stream)
    try:
        deadline = time.monotonic() + 55
        while time.monotonic() < deadline:
            time.sleep(0.25)
            assert watcher.poll() is None
            state = json.loads(kv("--json", "status"))["data"]
            # A diagnostic can appear while wake-worker is still finishing.
            output = log.read_text()
            if "exhausted" in output:
                raise RuntimeError(output)
            if f"handled wake {final_wake} for codex" not in output:
                continue
            records = list((run / "repo/.kvasir/sessions/diagnostics").glob("*.json"))
            expected = 7 if os.environ.get("TEST_TIE") else 5
            assert len(records) == expected
            assert all(json.loads(p.read_text())["exit_code"] == 0 for p in records)
            break
        else:
            raise RuntimeError("watcher did not complete all expected turns")
    finally:
        watcher.send_signal(signal.SIGINT)
        watcher.wait(timeout=15)
        sys.stderr.write(log.read_text())
    stimulus = state["Stimuli"][0]
    review = run / "repo/.kvasir/worktrees/kvasir__STM-1__V-1__e1"
    assert not list((run / "repo/.kvasir").glob("tool.*"))
    if not os.environ.get("TEST_RED"):
        assert (run / "repo/.kvasir/go-build/codex/home").is_dir()
    assert (review / "foo_test.go").is_file()
    assert "locked Kvasir scoped review" in call("git", "worktree", "list", "--porcelain")
    if os.environ.get("TEST_RED"):
        assert (run / "repo/.kvasir/red-confirmed").is_file()
        assert stimulus["status"] == "escalated"
        assert call("git", "rev-parse", "candidate") == base == stimulus["tested_commit"]
        print(kv("doctor"))
        print("PASS: review lint failure blocks landing and wakes the owner to escalate")
        return
    assert stimulus["owner"] == "codex" and stimulus["status"] == "settled", stimulus
    assert stimulus["tested_commit"] == call("git", "rev-parse", "candidate")
    by_kind = {h["kind"]: h for h in state["Handoffs"]}
    assert by_kind["implement"]["claimed_by"] == "gemini" and by_kind["implement"]["requires_verify"]
    assert by_kind["verify"]["claimed_by"] == "claude" and by_kind["verify"]["verdict"] == "approve"
    if os.environ.get("TEST_TIE"):
        assert by_kind["tiebreak"]["claimed_by"] == "codex" and by_kind["tiebreak"]["verdict"] == "approve"
    else:
        assert "tiebreak" not in by_kind
    print(kv("doctor"))
    print("PASS: launcher refusals, reviews and local landing", sorted(by_kind))


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("test requires assertions")
    if Path(__file__).name in FAMILY:
        fake_provider(Path(__file__).name)
    else:
        start = Path.cwd()
        original_env = os.environ.copy()
        for tie, red in (("", ""), ("yes", ""), ("", "yes")):
            os.environ.clear()
            os.environ.update(original_env, TEST_TIE=tie, TEST_RED=red)
            with tempfile.TemporaryDirectory(prefix="kvasir scoped ") as tmp:
                try:
                    rehearse(Path(tmp).resolve())
                finally:
                    os.chdir(start)
