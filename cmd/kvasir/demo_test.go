package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDemoIsolation(t *testing.T) {
	t.Parallel()
	bin := buildTestBinary(t)
	for _, mode := range []string{"success", "failure", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			repo := setupGitRepo(t)
			before := runGitOut(t, repo, "rev-parse", "HEAD")
			temp := t.TempDir()
			cmd := exec.CommandContext(t.Context(), bin, "--repo", repo, "--json", "demo")
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "TMPDIR="+temp, "TEMP="+temp, "KVASIR_REPO="+repo, "GIT_DIR="+filepath.Join(repo, ".git"), "GIT_WORK_TREE="+repo)
			if mode == "failure" {
				cmd.Env = append(cmd.Env, "PATH="+temp)
			}
			var out, diag bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &diag
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if mode == "cancel" {
				interruptDemo(t, cmd, temp)
			}
			err := cmd.Wait()
			if mode == "cancel" {
				requireDemoCancelled(t, cmd.ProcessState.ExitCode(), out.Bytes())
			}
			if (mode == "success") != (err == nil) || diag.Len() != 0 {
				t.Fatalf("%v: %s %s", err, out.String(), diag.String())
			}
			checkDemoOutput(t, out.Bytes(), mode)
			if got := runGitOut(t, repo, "rev-parse", "HEAD"); got != before {
				t.Fatalf("caller HEAD changed: %s", got)
			}
			if got := runGitOut(t, repo, "status", "--porcelain", "--ignored"); strings.TrimSpace(got) != "" {
				t.Fatalf("caller changed: %s", got)
			}
		})
	}
}

func interruptDemo(t *testing.T, cmd *exec.Cmd, temp string) {
	t.Helper()
	for range 500 {
		if matches, _ := filepath.Glob(filepath.Join(temp, "kvasir-demo-*", "repo", ".kvasir", "events.jsonl")); len(matches) > 0 {
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Error(err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("no demo event to interrupt")
}

func checkDemoOutput(t *testing.T, out []byte, mode string) {
	t.Helper()
	if mode != "success" {
		var failure jsonErrorEnvelope
		if err := json.Unmarshal(out, &failure); err != nil || failure.Status != "error" || !strings.Contains(failure.Error.Fix, "kvasir-demo-") {
			t.Fatalf("error envelope: %s", out)
		}
		return
	}
	env := assertJSONOK(t, string(out))
	data := env["data"].(map[string]any)
	for _, want := range []string{"Patch", "Review test FAIL", "reject", "rework", "Fresh review test PASS", "approve", "Local diff", "Tests PASS", "doctor: OK"} {
		if !strings.Contains(data["transcript"].(string), want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if data["simulated"] != true {
		t.Error("missing simulated label")
	}
	requireDemoEvidence(t, filepath.Dir(data["trace"].(string)))
	requireFileContains(t, data["trace"].(string), `"verb":"claim"`, `"verdict":"reject"`, `"verb":"rework"`, `"verdict":"approve"`, `"verb":"land"`)
}

func TestDemoRejectsTemporaryDirectoryInCheckout(t *testing.T) {
	repo := setupGitRepo(t)
	t.Setenv("TMPDIR", repo)
	t.Setenv("TEMP", repo)
	if dir, err := demoDirectory(); err == nil {
		t.Fatalf("created %s in caller", dir)
	}
}

func requireDemoCancelled(t *testing.T, code int, out []byte) {
	t.Helper()
	var env jsonErrorEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatal(err)
	}
	if code != 130 || env.Error.Code != "CANCELLED" || env.Error.Message != "demo cancelled" || !strings.Contains(env.Error.Fix, "kvasir-demo-") {
		t.Errorf("interrupt exit %d: %s", code, out)
	}
}

// The trace records verdicts. The handoffs identify the commits backing them.
func requireDemoEvidence(t *testing.T, dir string) {
	t.Helper()
	for _, id := range []string{"H-1", "verify-1", "tiebreak-1", "verify-2", "tiebreak-2"} {
		data, err := os.ReadFile(filepath.Join(dir, "handoffs", id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var h struct {
			Commit string `json:"delivered_commit"`
		}
		if err := json.Unmarshal(data, &h); err != nil {
			t.Fatal(err)
		}
		if h.Commit == "" || gitOut(t, filepath.Dir(dir), "for-each-ref", "--contains="+h.Commit, "--format=%(refname)") == "" {
			t.Errorf("%s delivery %q has no retaining ref", id, h.Commit)
		}
	}
}
