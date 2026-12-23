package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

// killedLand is a delivered slice whose land was killed while a command it started still runs.
type killedLand struct {
	ownerFixture
	env  []string
	hold string // the command waits until this directory has a "release" file
}

// startKilledLand puts stand-ins for go and git first in PATH. The one named by hold blocks: go
// is the check, and git blocks only when it is about to move the target branch.
func startKilledLand(t *testing.T, bin, hold string) killedLand {
	t.Helper()
	fx := killedLand{ownerFixture: setupOwnerFixture(t, bin, bin), hold: t.TempDir()}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wait := `touch "` + fx.hold + `/started"; while [ ! -e "` + fx.hold + `/release" ]; do sleep 0.02; done` + "\n"
	check, move := "", "case \"$*\" in *'update-ref -- refs/heads/main '*) "+strings.TrimSpace(wait)+";; esac\n"
	if hold == "go" {
		check, move = wait, ""
	}
	shims := t.TempDir()
	for name, script := range map[string]string{"go": check, "git": move + `exec "` + realGit + `" "$@"` + "\n"} {
		if err := os.WriteFile(filepath.Join(shims, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, kv := range fx.baseEnv {
		if path, ok := strings.CutPrefix(kv, "PATH="); ok {
			kv = "PATH=" + shims + string(os.PathListSeparator) + path
		}
		fx.env = append(fx.env, kv)
	}
	// Release a held command even if the test fails, so none is left behind.
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(fx.hold, "release"), nil, 0o600) })

	land := exec.CommandContext(t.Context(), fx.bin, append([]string{"--repo", fx.repo}, ownerLand...)...)
	land.Env = fx.env
	if err := land.Start(); err != nil {
		t.Fatal(err)
	}
	pollOwner(t, "the held "+hold, func() bool {
		_, err := os.Stat(filepath.Join(fx.hold, "started"))
		return err == nil
	}, func() string { return "" })
	if err := land.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = land.Wait()
	return fx
}

func (fx killedLand) release(t *testing.T) {
	t.Helper()
	writeT1File(t, filepath.Join(fx.hold, "release"), "")
}

func (fx killedLand) run(t *testing.T, args ...string) (int, string) {
	t.Helper()
	out, err := runCmdWithIsolatedEnv(t, ownerWait, fx.env, fx.bin, append([]string{"--repo", fx.repo}, args...)...)
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("kvasir %v: %v\n%s", args, err, out)
	}
	if exit != nil {
		return exit.ExitCode(), out
	}
	return bus.ExitOK, out
}

// A check that outlives its land can still write to the integration worktree, so no other
// land may start until it is done.
func TestKilledLandCheckBlocksNextLand(t *testing.T) {
	t.Parallel()
	fx := startKilledLand(t, buildGoBinary(t, "kvasir", "."), "go")
	if code, out := fx.run(t, append([]string{"--lock-wait", "200ms"}, ownerLand...)...); code != bus.ExitLockBusy || !strings.Contains(out, "run `kvasir land` again") {
		t.Fatalf("land beside a running check = %d, want %d:\n%s", code, bus.ExitLockBusy, out)
	}
	fx.release(t)
	if code, out := fx.run(t, ownerLand...); code != bus.ExitOK {
		t.Fatalf("land after the check ended = %d:\n%s", code, out)
	}
	assertLandedOnce(t, fx, false)
}

// A ref update that outlives its land must finish before recovery reads the target.
func TestKilledLandRefUpdateBlocksRecovery(t *testing.T) {
	t.Parallel()
	fx := startKilledLand(t, buildGoBinary(t, "kvasir", "."), "git")
	escalated := make(chan string, 1)
	go func() {
		cmd := exec.CommandContext(t.Context(), fx.bin, "--repo", fx.repo, "escalate", "--stm", t1StmID, "--actor", "claude")
		cmd.Env = fx.env
		out, _ := cmd.CombinedOutput()
		escalated <- string(out)
	}()
	select {
	case out := <-escalated:
		t.Fatalf("escalate did not wait for the ref update:\n%s", out)
	case <-time.After(300 * time.Millisecond):
	}
	fx.release(t)
	if out := <-escalated; !strings.Contains(out, "already settled") {
		t.Fatalf("escalate after the target moved:\n%s", out)
	}
	assertLandedOnce(t, fx, true)
}

func assertLandedOnce(t *testing.T, fx killedLand, recovered bool) {
	t.Helper()
	st := captureOwnerState(t, fx.ownerFixture)
	if st.Stimulus.Status != model.StimulusSettled || st.Stimulus.LandedCommit == nil || string(*st.Stimulus.LandedCommit) != st.Main || st.Main == fx.baseSHA {
		t.Fatalf("land and target disagree: %+v", st)
	}
	log, err := os.ReadFile(filepath.Join(fx.repo, ".kvasir", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(log), `"verb":"land"`) != 1 || strings.Contains(string(log), `"recovered":true`) != recovered ||
		!strings.Contains(string(log), `"land_base":"`+fx.baseSHA+`"`) {
		t.Fatalf("want one land from %s with recovered=%v:\n%s", fx.baseSHA, recovered, log)
	}
	assertJSONOK(t, t1MustRunOK(t, fx.t1Fixture, "--json", "doctor"))
}
