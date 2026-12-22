package main

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestInspectionBeforeInit(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	requireInspectionFailure(t, repo, bus.ExitConfig, "not initialized", "kvasir init --branch main", strconv.Quote(repo))
	if _, err := os.Stat(filepath.Join(repo, ".kvasir")); !os.IsNotExist(err) {
		t.Fatal("inspection initialized repo")
	}
}

func TestInspectionPendingRecovery(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"txn", "pending_head"} {
		t.Run(kind, func(t *testing.T) {
			repo := setupGitRepo(t)
			base := []string{"--repo", repo}
			mustRunOK(t, base, "init")
			mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
			file := seedPendingRecovery(t, repo, kind)
			before := captureBusAndSessionFiles(t, repo)
			requireInspectionFailure(t, repo, bus.ExitConflict, "Run kvasir doctor", "unconfirmed", "STM-1", strconv.Quote(repo))
			if !maps.Equal(before, captureBusAndSessionFiles(t, repo)) {
				t.Fatal("inspection changed stored state")
			}
			if kind == "txn" {
				requireFileContains(t, file, "{}")
			}
			mustRunOK(t, base, "doctor")
			mustRunOK(t, base, "status")
		})
	}
}

func seedPendingRecovery(t *testing.T, repo, kind string) string {
	t.Helper()
	file := filepath.Join(repo, ".kvasir", "txn.json")
	data := []byte("{}\n")
	if kind == "pending_head" {
		stm := readRawBusSnapshot(t, repo).Stimuli[0]
		stm.PendingHead = &model.PendingHead{Ref: "refs/heads/main", Commit: model.CommitHash(gitOut(t, repo, "commit-tree", "HEAD^{tree}", "-m", "unapplied land"))}
		file = filepath.Join(repo, ".kvasir", "stimuli", "STM-1.json")
		var err error
		data, err = json.Marshal(stm)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func requireInspectionFailure(t *testing.T, repo string, want int, parts ...string) {
	t.Helper()
	for _, args := range [][]string{{"status"}, {"doctor", "--setup"}, {"--json", "status"}, {"--json", "doctor", "--setup"}} {
		code, out, diag := runCLI(t, append([]string{"--repo", repo}, args...)...)
		if code != want {
			t.Errorf("%v: exit %d, want %d", args, code, want)
		}
		if args[0] == "--json" {
			var env jsonErrorEnvelope
			if err := json.Unmarshal([]byte(out), &env); err != nil || diag != "" || env.Status != "error" {
				t.Errorf("bad envelope %s %s", out, diag)
			}
			out = env.Error.Message + " " + env.Error.Fix + " " + fmt.Sprint(env.Data)
		} else if out != "" {
			t.Errorf("unexpected stdout %q", out)
		}
		for _, part := range parts {
			if !strings.Contains(diag+out, part) {
				t.Errorf("%v: missing %q in %s%s", args, part, diag, out)
			}
		}
	}
}

func TestInspectionMissingRepo(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "absent")
	requireInspectionFailure(t, repo, bus.ExitInternal, "--repo", repo)
}
