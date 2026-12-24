#!/usr/bin/env python3
"""Offline self-hosting rehearsal. Only temporary stand-ins receive provider arguments."""

import hashlib
import json
import os
from pathlib import Path
import runpy
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from unittest.mock import patch

STM = "STM-1"
BATCH = ("STM-1", "STM-2", "STM-3", "STM-4")
FAMILY = {"agy": "gemini", "claude": "claude", "codex": "codex"}


def call(*args, **kwargs):
    return subprocess.check_output(args, text=True, timeout=60, **kwargs).strip()


def kv(*args):
    return call("kvasir", *args)


def publish(doc, stm, **fields):
    draft = Path(os.environ["KVASIR_REPO"]) / ".kvasir" / (stm + "-" + doc + ".json")
    draft.write_text(json.dumps(dict(stm=stm, **fields)))
    kv("context", "publish-" + doc, "--file", draft)


def check_claude_sessions():
    """Only returning implementers may resume a conversation."""
    launch = runpy.run_path(str(Path(__file__).with_name("launch-scoped")))
    base = ["--print", "--output-format", "json", "--model", "claude-sonnet-5-6", "--effort", "high"]
    repo = Path.cwd()
    count = 0
    for role in ["implement", "verify"]:
        for n, epoch in [(1, 1), (1, 2), (2, 2), (3, 3)]:
            for flag in ["--resume", "--session-id", "--dangerously-skip-permissions"]:
                for session in ["fixture", "--unexpected", ""]:
                    allowed = session == "fixture" and (flag == "--session-id" or
                        (role == "implement" and epoch > 1 and flag == "--resume"))
                    args = [*base, flag, session, "--", "synthetic input"]
                    with patch.dict(os.environ, KVASIR_HANDOFF_KIND=role, KVASIR_ROUND=str(n), KVASIR_EPOCH=str(epoch)):
                        try:
                            cmd = launch["provider_command"]("claude", repo, args)
                        except SystemExit as error:
                            assert "unexpected Claude session" in str(error) and not allowed
                        else:
                            assert allowed and cmd[-len(args):] == args
                            settings = json.loads(cmd[cmd.index("--settings") + 1])
                            rules = settings["sandbox"]
                            assert rules["enabled"] and rules["failIfUnavailable"]
                            assert not rules["allowUnsandboxedCommands"]
                            assert settings["permissions"]["blockReadsOutsideWorkingDirectories"]
                            # Without this, Claude cannot run the kvasir beside its launcher.
                            assert str(repo.parent / "bin") in rules["filesystem"]["allowRead"]
                    count += 1
    print("PASS", count, "Claude session and scope cases")


def fake_provider(name):
    env, args = os.environ, sys.argv[1:]
    repo = Path(env["KVASIR_REPO"])
    assert env["KVASIR_FAMILY"] == FAMILY[name]
    assert Path(env["GOCACHE"]) == repo / ".kvasir/go-build" / FAMILY[name]
    assert Path(env["GOLANGCI_LINT_CACHE"]) == repo / ".kvasir/go-lint" / FAMILY[name]
    assert "--model" in args and not any("dangerously" in arg for arg in args[:-1])
    stm = env["KVASIR_STM"]
    assert stm in BATCH and "KVASIR_ACTIVE_STM" not in env
    parent, review = "H-" + stm[4:], "V-" + stm[4:]
    wake = env["KVASIR_WAKE_TYPE"]
    if name == "codex" and wake != "ready":
        assert args[:2] == ["exec", "--approve-for-me"]
        assert 'model_reasoning_effort="high"' in args
        assert ("resume" in args) == (wake != "delivered")
        if wake == "delivered":
            publish("brief", stm, handoff_id=review, round=1, objective_revision=1,
                    kind="verify", assignment="Add a test for T1Ready.")
            kv("delegate", "--stm", stm, "--id", review, "--dedupe", review,
               "--kind", "verify", "--parent", parent,
               "--write", f"{stm}/foo_test.go", "--actor", "codex")
        elif wake == "review_settled" and env["KVASIR_HANDOFF_ID"] == review:
            second = "T-" + stm[4:]
            publish("brief", stm, handoff_id=second, round=1, objective_revision=1,
                    kind="tiebreak", assignment="Independently test T1Ready, then reconcile.")
            kv("delegate", "--stm", stm, "--id", second, "--dedupe", second,
               "--kind", "tiebreak", "--parent", parent,
               "--write", f"{stm}/foo_test.go", "--actor", "codex")
        elif wake == "review_settled":
            # Simulate a login shell putting incompatible tools before RUN/bin.
            env["PATH"] = str(repo.parent / "shadow") + os.pathsep + env["PATH"]
            if env.get("TEST_RED"):
                result = subprocess.run(["kvasir", "land", "--stm", stm, "--actor", "codex"],
                                        text=True, capture_output=True, timeout=30)
                # A failed land is still a successful bus transition.
                assert result.returncode == 0 and "review lint failure" in result.stderr, result
                (repo / ".kvasir/red-confirmed").touch()
            else:
                kv("land", "--stm", stm, "--actor", "codex")
        elif wake == "failed_land" and env.get("TEST_RED"):
            # The injected review defect is outside the implementer's write scope.
            state = json.loads(kv("--json", "status"))["data"]
            assert any(h.get("failed_land_base") for h in state["Handoffs"])
            kv("escalate", "--stm", stm, "--actor", "codex")
        else:
            raise RuntimeError(wake)
        print(json.dumps({"thread_id": "offline-owner-" + stm}))
        return
    assert args[args.index("--add-dir") + 1] == str(repo)
    if name != "codex":
        assert args[args.index("--effort") + 1] == "high"
    if name == "agy":
        assert args[args.index("--model") + 1] == "gemini-helium-high"
        assert "--sandbox" in args and str(Path.cwd()) in args
        mode = "implement-deliver"
        if env["KVASIR_HANDOFF_KIND"] == "verify":
            assert "--conversation" not in args
            mode = "verify"
    elif name == "codex":
        assert 'model_reasoning_effort="xhigh"' in args
        assert "resume" not in args and "offline-owner-" + stm not in args
        mode = "verify"
    else:
        implementing = env["KVASIR_HANDOFF_KIND"] == "implement"
        expected = "claude-sonnet-5-6" if implementing else "claude-opus-5-6"
        assert args[args.index("--model") + 1] == expected
        sandbox = json.loads(args[args.index("--settings") + 1])["sandbox"]
        assert sandbox["enabled"] and sandbox["failIfUnavailable"]
        assert sandbox["autoAllowBashIfSandboxed"] and not sandbox["allowUnsandboxedCommands"]
        if env.get("TEST_INTERRUPT") and implementing:
            assert "--session-id" in args and "--resume" not in args
            raise SystemExit(1)
        if env.get("TEST_ASK") and implementing:
            if env["KVASIR_EPOCH"] == "1":
                kv("ask", "--id", parent, "--actor", "claude", "--epoch", "1", "--text", "true or false?")
                print(json.dumps({"session_id": "asked-conv"}))
                return
            assert args[args.index("--resume") + 1] == "asked-conv" and env["KVASIR_ROUND"] == "1"
            assert "true or false? Answer: true" in args[-1]
            args = ["--session-id"]
            env["KVASIR_ROUND"] = "2"  # the stub delivers a correct change
        if "--resume" in args:
            assert implementing and env["KVASIR_ROUND"] == "2"
            assert args[args.index("--resume") + 1] == "t1-implement-conv"
            print("Error: No conversation found with session ID: t1-implement-conv", file=sys.stderr)
            raise SystemExit(1)
        assert "--session-id" in args
        mode = "verify"
        if implementing:
            mode = "implement-broken" if env["KVASIR_ROUND"] == "1" else "implement-deliver"
    env.update(KVASIR_T1_BIN=shutil.which("kvasir"), KVASIR_T1_STUB_MODE=mode,
               KVASIR_T1_DRAFT_FILE=str(repo / ".kvasir" / (stm + "-" + name + ".json")))
    os.chdir(stm)
    os.execlp("t1stub", "t1stub")


def prepare(run, src, stimuli, *, rework=False, linked=False):
    bindir, repo = run / "bin", run / "repo"
    checkout, layout = repo, []
    if linked:
        # Like a worktree of a submodule, whose Git directory is outside the checkout too.
        checkout, layout = run / "checkout", ["--separate-git-dir", run / "modules"]
        checkout.mkdir()
    bindir.mkdir()
    repo.mkdir()
    goroot = Path(call("go", "env", "GOROOT", cwd=src))
    for binary, package in (("kvasir", "./cmd/kvasir"), ("t1stub", "./cmd/kvasir/testdata/t1stub")):
        call("go", "build", "-buildvcs=false", "-o", bindir / binary, package, cwd=src)
    shutil.copy(src / "scripts/launch-scoped", bindir)
    if rework:
        launcher = bindir / "launch-scoped"
        routes = {STM: ("claude", "gemini")}
        launcher.write_text(launcher.read_text().replace("ROUTES = {}", "ROUTES = " + repr(routes)))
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
test -f "$KVASIR_STM/foo_test.go"
echo "$KVASIR_WAKE_TYPE" >> "$KVASIR_REPO/.kvasir/gates"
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
                      KVASIR_ACTIVE_STM=",".join(stimuli), KVASIR_REPO=str(repo),
                      KVASIR_RUNNER_SHA256=hashlib.sha256((bindir / "kvasir").read_bytes()).hexdigest(),
                      GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM="1", GOPROXY="off")
    for name in (*FAMILY, "kvasir", "t1stub", "launch-scoped", "golangci-lint"):
        if shutil.which(name) != str(bindir / name):
            raise RuntimeError("unexpected binary " + name)
    os.chdir(checkout)
    call("git", "init", "-q", "--template=", "-b", "candidate", *layout)
    call("git", "config", "user.name", "Offline")
    call("git", "config", "user.email", "fixture@example.invalid")
    Path("go.mod").write_text("module example.invalid/fixture\n\ngo 1.27.5\n")
    for stm in stimuli:
        Path(stm).mkdir()
        (Path(stm) / "foo.go").write_text("package p\nfunc T1Ready() bool { return false }\n")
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
    if len(stimuli) > 1:
        cfg = cfg.replace("max_active_stimuli = 1", "max_active_stimuli = 4")
    # The rehearsal covers the review route, so every slice needs one.
    assert "max_unverified_files = 8" in cfg
    cfg = cfg.replace("max_unverified_files = 8", "max_unverified_files = 0")
    if rework:
        cfg = cfg.replace('implement = ["gemini"]', 'implement = ["claude"]')
        cfg = cfg.replace('verify = ["claude"]', 'verify = ["gemini"]')
        cfg = cfg.replace('claude-opus-5-6', 'claude-sonnet-5-6')
    Path("kvasir.toml").write_text(cfg.replace("./cmd/... ./internal/...", "./..."))
    call("git", "add", *stimuli, "temp_test.go", "go.mod", "kvasir.toml")
    call("git", "commit", "-qm", "test(cli): set up offline rehearsal")
    call("git", "switch", "-q", "--detach")
    if linked:
        call("git", "worktree", "add", "-q", "--detach", repo, "candidate")
        os.chdir(repo)
    kv("init", "--branch", "candidate")
    tools = repo / ".kvasir/go-env"
    tools.mkdir()
    (tools / "go").symlink_to(goroot, target_is_directory=True)
    for stm in stimuli:
        parent = "H-" + stm[4:]
        kv("open", "--stm", stm, "--actor", "codex")
        publish("source", stm, provenance="local fixture", owner_objective="Implement T1Ready.",
                acceptance_cases=["T1Ready returns true"])
        publish("brief", stm, handoff_id=parent, round=1, objective_revision=1,
                kind="implement", assignment="Make T1Ready return true.")
        kv("delegate", "--stm", stm, "--actor", "codex", "--id", parent, "--dedupe", parent,
           "--kind", "implement", "--write", f"{stm}/foo.go")
    extra = subprocess.run(["kvasir", "open", "--stm", "STM-5", "--actor", "codex"],
                           text=True, capture_output=True, timeout=5)
    assert extra.returncode and "active stimuli limit" in extra.stderr, extra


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
        ({"KVASIR_ACTIVE_STM": "STM-10,STM-2"}, "inactive stimulus"),
        ({"KVASIR_ACTIVE_STM": "STM-1,*"}, "invalid stimulus list"),
        ({"KVASIR_ACTIVE_STM": "STM-1,STM-1"}, "invalid stimulus list"),
        ({"KVASIR_ACTIVE_STM": "STM-1,"}, "invalid stimulus list"),
        ({"KVASIR_ACTIVE_STM": ",".join(BATCH + ("STM-5",))}, "invalid stimulus list"),
        ({"KVASIR_REPO": str(repo.parent)}, "project mismatch"),
        ({"KVASIR_RUNNER_SHA256": "bad"}, "runner drift"),
        ({"KVASIR_FAMILY": "gemini"}, "wrong owner"),
        ({"GIT_DIR": call("git", "rev-parse", "--absolute-git-dir")}, "Git override"),
        ({"KVASIR_WAKE_TYPE": "ready", "KVASIR_HANDOFF_KIND": "implement",
          "KVASIR_FAMILY": "gemini", "KVASIR_HANDOFF_ID": "H-1",
          "KVASIR_ROUND": "1", "KVASIR_EPOCH": "1"}, "wrong worktree"),
        ({}, "Codex arguments"),
    ]:
        result = subprocess.run(["launch-scoped", "exec", "--json", "--add-dir", "/"],
                                text=True, env=env | override, capture_output=True, timeout=5)
        assert result.returncode and reason in result.stderr, result
    foreign = repo / ".kvasir/worktrees/kvasir__STM-1__H-1__e9"
    call("git", "init", "-q", "--template=", foreign)
    env.update(KVASIR_WAKE_TYPE="ready", KVASIR_HANDOFF_KIND="implement", KVASIR_FAMILY="gemini",
               KVASIR_HANDOFF_ID="H-1", KVASIR_ROUND="1", KVASIR_EPOCH="9")
    result = subprocess.run(["launch-scoped"], cwd=foreign, text=True, env=env, capture_output=True, timeout=5)
    assert result.returncode and "unrelated checkout" in result.stderr, result
    shutil.rmtree(foreign)


def check_batch(state):
    assert len(state["Stimuli"]) == 4 and len(state["Handoffs"]) == 12
    for stim in state["Stimuli"]:
        assert stim["owner"] == "codex" and stim["status"] == "settled"
        call("git", "merge-base", "--is-ancestor", stim["landed_commit"], "candidate")
    for h in state["Handoffs"]:
        if h["kind"] == "implement":
            assert h["claimed_by"] == "gemini" and h["requires_verify"] and h["complex"]
        else:
            assert h["claimed_by"] == {"verify": "claude", "tiebreak": "codex"}[h["kind"]] and h["verdict"] == "approve"
    for stm in BATCH:
        assert "return true" in call("git", "show", f"candidate:{stm}/foo.go")
        assert "TestT1Control" in call("git", "show", f"candidate:{stm}/foo_test.go")
    # Nobody pushes from outside, so each task runs the checks exactly once.
    gates = Path(".kvasir/gates").read_text().splitlines()
    assert gates == ["review_settled"] * 4, gates
    events = [json.loads(line) for line in Path(".kvasir/events.jsonl").read_text().splitlines()]
    for family, limit in (("gemini", 2), ("claude", 1)):
        active = peak = 0
        for event in events:
            if event["actor"] == family:
                active += {"claim": 1, "deliver": -1}.get(event["verb"], 0)
                peak = max(active, peak)
        assert peak == limit and active == 0, (family, peak, active)
    print(kv("doctor"))
    print("PASS: four stimuli, two concurrent implementations, two reviews and one check run each")


def rehearse_interruption(run):
    """The same implementation claim can be continued explicitly once."""
    prepare(run, Path(__file__).resolve().parents[1], (STM,), rework=True)
    env = dict(os.environ, KVASIR_FAMILY="claude", KVASIR_STM=STM, KVASIR_WAKE_TYPE="ready",
               KVASIR_HANDOFF_ID="H-1", KVASIR_HANDOFF_KIND="implement", KVASIR_ROUND="1",
               TEST_INTERRUPT="1")
    failed = subprocess.run(["kvasir", "wake-worker", "--bin", "launch-scoped"],
                            env=env, capture_output=True, timeout=30)
    assert failed.returncode
    usage = json.loads(kv("--json", "usage", "--identity"))["data"]
    prior, = usage["groups"][0]["attempts"]
    assert prior["outcome"]["bus_outcome"] == "provider_error"
    head = call("git", "rev-parse", "kvasir/STM-1/H-1/e1")
    args = ["continue", "--stm", STM, "--id", "H-1", "--actor", "claude",
            "--round", "1", "--epoch", "1", "--from", prior["invocation_id"],
            "--commit", head, "--no-report"]
    kv(*args)
    assert subprocess.run(["kvasir", *args], capture_output=True, timeout=30).returncode
    first, second = json.loads(kv("--json", "usage", "--identity"))["data"]["groups"][0]["attempts"]
    assert first == prior and second["invocation_id"] != prior["invocation_id"]
    assert second["identity"]["launch"]["session_mode"] == "fresh"
    assert second["outcome"]["bus_outcome"] == "completed_transition"
    h, = json.loads(kv("--json", "status"))["data"]["Handoffs"]
    assert (h["status"], h["claim_epoch"]) == ("delivered", 1)
    print(kv("doctor"))
    print("PASS: held implementation continued once through the configured sandbox")


def rehearse_question(run):
    """A Claude implementer that asked resumes its conversation in round one."""
    prepare(run, Path(__file__).resolve().parents[1], (STM,), rework=True)
    env = dict(os.environ, KVASIR_FAMILY="claude", KVASIR_STM=STM, KVASIR_WAKE_TYPE="ready",
               KVASIR_HANDOFF_ID="H-1", KVASIR_HANDOFF_KIND="implement", KVASIR_ROUND="1", TEST_ASK="1")
    call("kvasir", "wake-worker", "--bin", "launch-scoped", env=env)
    kv("answer", "--id", "H-1", "--actor", "human", "--epoch", "1", "--text", "true")
    call("kvasir", "wake-worker", "--bin", "launch-scoped", env=env)
    h, = json.loads(kv("--json", "status"))["data"]["Handoffs"]
    assert (h["status"], h["round"], h["claim_epoch"]) == ("delivered", 1, 2)
    usage = json.loads(kv("--json", "usage", "--identity"))["data"]
    turns = [a for g in usage["groups"] for a in g["attempts"]]
    assert [a["identity"]["launch"]["session_mode"] for a in turns] == ["fresh", "resumed"]
    print(kv("doctor"))
    print("PASS: Claude implementer asked, got an answer and resumed in round one")


def rehearse_rework(run):
    """Drive a rejected Sonnet turn through one lost resume and a fresh rebuild."""
    prepare(run, Path(__file__).resolve().parents[1], (STM,), rework=True)

    def wake(family, handoff, kind, number):
        env = dict(os.environ, KVASIR_FAMILY=family, KVASIR_STM=STM, KVASIR_WAKE_TYPE="ready",
                   KVASIR_HANDOFF_ID=handoff, KVASIR_HANDOFF_KIND=kind, KVASIR_ROUND=str(number))
        call("kvasir", "wake-worker", "--bin", "launch-scoped", env=env)

    wake("claude", "H-1", "implement", 1)
    publish("brief", STM, handoff_id="V-1", round=1, objective_revision=1,
            kind="verify", assignment="Check T1Ready.")
    kv("delegate", "--stm", STM, "--id", "V-1", "--dedupe", "review", "--kind", "verify",
       "--parent", "H-1", "--exclude", "claude,codex", "--write", f"{STM}/foo_test.go", "--actor", "codex")
    wake("gemini", "V-1", "verify", 1)
    publish("brief", STM, handoff_id="H-1", round=2, objective_revision=1,
            kind="implement", assignment="Correct T1Ready.")
    kv("rework", "--id", "H-1", "--actor", "codex")
    wake("claude", "H-1", "implement", 2)
    state = json.loads(kv("--json", "status"))["data"]
    by_id = {h["id"]: h for h in state["Handoffs"]}
    assert by_id["V-1"]["verdict"] == "reject"
    parent = by_id["H-1"]
    assert (parent["status"], parent["round"], parent["claim_epoch"]) == ("delivered", 2, 2)
    assert "return true" in call("git", "show", f"{parent['delivered_commit']}:{STM}/foo.go")
    usage = json.loads(kv("--json", "usage", "--identity"))["data"]
    turns = [a for g in usage["groups"] for a in g["attempts"] if a["provider"] == "claude"]
    assert [a["identity"]["launch"]["session_mode"] for a in turns] == ["fresh", "resumed", "rebuilt"]
    assert turns[1]["invocation_id"] == turns[2]["invocation_id"]
    assert turns[1]["outcome"]["bus_outcome"] == "session_lost_rebuilding"
    assert turns[2]["outcome"]["bus_outcome"] == "completed_transition"
    print(kv("doctor"))
    print("PASS: returning Claude implementer rebuilt once and delivered on epoch two")


def rehearse(run, stimuli, linked):
    prepare(run, Path(__file__).resolve().parents[1], stimuli, linked=linked)
    check_refusals(run / "repo")
    base = call("git", "rev-parse", "candidate")
    # Keep one watcher alive to preserve its wake deduplication between sweeps.
    log = run / "watcher.log"
    final_wake = "failed_land" if os.environ.get("TEST_RED") else "review_settled"
    final_count = 1 if os.environ.get("TEST_RED") else 2 * len(stimuli)
    with log.open("wb") as stream:
        watcher = subprocess.Popen(["kvasir", "watch", "--interval", "250ms", "--max-retries", "1",
                                    "--wake-timeout", "45s"], stderr=stream)
    try:
        deadline = time.monotonic() + 55 + 25 * len(stimuli)
        while time.monotonic() < deadline:
            time.sleep(0.25)
            assert watcher.poll() is None
            state = json.loads(kv("--json", "status"))["data"]
            # A diagnostic can appear while wake-worker is still finishing.
            output = log.read_text()
            if "exhausted" in output:
                raise RuntimeError(output)
            if output.count(f"handled wake {final_wake} for codex") < final_count:
                continue
            records = list((run / "repo/.kvasir/sessions/diagnostics").glob("*.json"))
            # Three workers and three owner turns, plus one more owner turn after a failed land.
            assert len(records) == 6 * len(stimuli) + bool(os.environ.get("TEST_RED"))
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
    assert (review / STM / "foo_test.go").is_file()
    assert "locked Kvasir scoped review" in call("git", "worktree", "list", "--porcelain")
    if os.environ.get("TEST_RED"):
        assert (run / "repo/.kvasir/red-confirmed").is_file()
        assert stimulus["status"] == "escalated"
        assert call("git", "rev-parse", "candidate") == base and stimulus["landed_commit"] is None
        print(kv("doctor"))
        print("PASS: review lint failure blocks landing and wakes the owner to escalate")
        return
    if len(stimuli) > 1:
        check_batch(state)
        return
    assert stimulus["owner"] == "codex" and stimulus["status"] == "settled", stimulus
    assert stimulus["landed_commit"] == call("git", "rev-parse", "candidate")
    by_kind = {h["kind"]: h for h in state["Handoffs"]}
    assert by_kind["implement"]["claimed_by"] == "gemini" and by_kind["implement"]["requires_verify"]
    assert by_kind["verify"]["claimed_by"] == "claude" and by_kind["verify"]["verdict"] == "approve"
    assert by_kind["tiebreak"]["claimed_by"] == "codex" and by_kind["tiebreak"]["verdict"] == "approve"
    print(kv("doctor"))
    print("PASS: launcher refusals, reviews and local landing", sorted(by_kind))


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("test requires assertions")
    if Path(__file__).name in FAMILY:
        fake_provider(Path(__file__).name)
    else:
        check_claude_sessions()
        start = Path.cwd()
        original_env = os.environ.copy()
        original_env.pop("TEST_INTERRUPT", None)
        for stimuli, red, linked in ((BATCH, "", False), ((STM,), "", True), ((STM,), "yes", False)):
            os.environ.clear()
            os.environ.update(original_env, TEST_RED=red)
            with tempfile.TemporaryDirectory(prefix="kvasir scoped ") as tmp:
                try:
                    rehearse(Path(tmp).resolve(), stimuli, linked)
                finally:
                    os.chdir(start)
        os.environ.clear()
        for scenario in (rehearse_rework, rehearse_question, rehearse_interruption):
            os.environ.clear()
            os.environ.update(original_env)
            with tempfile.TemporaryDirectory(prefix="kvasir rework ") as tmp:
                try:
                    scenario(Path(tmp).resolve())
                finally:
                    os.chdir(start)
