package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

func TestStatusSettledSummaryIgnoresCreationOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lands []int // stimulus numbers in landing order; creation is always ascending
	}{
		{"single", []int{1}},
		{"creation order", []int{1, 2}},
		{"reverse order", []int{2, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupGitRepo(t)
			mustRunOK(t, []string{"--repo", repo}, "init", "--branch", "main")
			for n := 1; n <= len(tc.lands); n++ {
				settleFixtureStimulus(t, repo, n)
			}
			runGitOut(t, repo, "checkout", "-q", "--detach", "HEAD")
			landed := make(map[model.StimulusID]string, len(tc.lands))
			for _, n := range tc.lands {
				id := fmt.Sprintf("STM-%d", n)
				mustRunOK(t, []string{"--repo", repo}, "land", "--stm", id, "--actor", "claude")
				landed[model.StimulusID(id)] = mainHead(t, repo)
			}
			requireSettledSummary(t, repo, landed)

			// An unrelated commit moves the target after every landing.
			runGitOut(t, repo, "checkout", "-q", "main")
			runGitOut(t, repo, "commit", "-q", "--allow-empty", "-m", "unrelated")
			runGitOut(t, repo, "checkout", "-q", "--detach", "HEAD")
			requireSettledSummary(t, repo, landed)
		})
	}
}

func TestSettledSummaryWithUnresolvedCommits(t *testing.T) {
	one := []stimulusProgress{{ID: "STM-1", LandingBranch: "main"}}
	two := []stimulusProgress{{ID: "STM-1", LandingBranch: "main"}, {ID: "STM-2", LandingBranch: "main", LandingCommit: "abc"}}
	for _, tc := range []struct {
		name    string
		stimuli []stimulusProgress
		head    model.CommitHash
		want    string
	}{
		{"single landing unknown", one, "def", "settled 1 stimuli on main (current target head def)"},
		{"single landing and head unknown", one, "", "settled 1 stimuli on main"},
		{"one of two landings unknown", two, "def", "settled 2 stimuli on main (current target head def)"},
		{"two stimuli and head unknown", two, "", "settled 2 stimuli on main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := &inspectEnv{targetCommit: tc.head}
			env.snap.Bus.TargetBranch = "main"
			resp, next, got := summarizeSettledProgress(env, tc.stimuli)
			if got != tc.want || resp != nil || next != "Check conformance with: kvasir doctor" {
				t.Fatalf("got %q (responsible=%+v next=%q), want %q", got, resp, next, tc.want)
			}
		})
	}
}

// settleFixtureStimulus leaves STM-<n> ready to land with its own file changed.
func settleFixtureStimulus(t *testing.T, repo string, n int) {
	t.Helper()
	base := []string{"--repo", repo}
	stm, id, file := fmt.Sprintf("STM-%d", n), fmt.Sprintf("H-%d", n), fmt.Sprintf("file%d.txt", n)
	mustRunOK(t, base, "open", "--stm", stm, "--actor", "claude")
	mustRunOK(t, base, "delegate", "--stm", stm, "--id", id, "--dedupe", "d1",
		"--kind", "implement", "--cap", "core", "--write", file, "--actor", "claude")
	mustRunOK(t, base, "claim", "--actor", "gemini")
	wt := filepath.Join(repo, ".kvasir", "worktrees", fmt.Sprintf("kvasir__%s__%s__e1", stm, id))
	if err := os.WriteFile(filepath.Join(wt, file), []byte("done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, wt, file, "add "+file)
	commit := strings.TrimSpace(runGitOut(t, wt, "rev-parse", "HEAD"))
	mustRunOK(t, base, "deliver", "--id", id, "--actor", "gemini", "--epoch", "1",
		"--commit", commit, "--fidelity", "reproduced", "--permanence", "automated")
	mustRunOK(t, base, "settle", "--id", id, "--actor", "claude")
}

func mainHead(t *testing.T, repo string) string {
	t.Helper()
	return strings.TrimSpace(runGitOut(t, repo, "rev-parse", "refs/heads/main"))
}

// requireSettledSummary checks both outputs against the recorded landing commits
// and confirms that inspection leaves the bus files alone.
func requireSettledSummary(t *testing.T, repo string, landed map[model.StimulusID]string) {
	t.Helper()
	want := fmt.Sprintf("settled %d stimuli on main (current target head %s)", len(landed), mainHead(t, repo))
	if len(landed) == 1 {
		want = "landed STM-1 on main at " + landed["STM-1"]
	}
	before := captureBusAndSessionFiles(t, repo)
	human := mustRunOK(t, []string{"--repo", repo}, "status")
	p := mustStatusViewJSON(t, repo).Progress
	if !reflect.DeepEqual(before, captureBusAndSessionFiles(t, repo)) {
		t.Error("status changed bus files")
	}
	if !strings.Contains(human, "\nstate: settled — "+want+"\n") {
		t.Errorf("human status lacks summary %q:\n%s", want, human)
	}
	if p.State != stateSettled || p.Summary != want || len(p.Stimuli) != len(landed) {
		t.Errorf("got state=%s stimuli=%d summary=%q, want %q", p.State, len(p.Stimuli), p.Summary, want)
	}
	for _, sp := range p.Stimuli {
		if string(sp.LandingCommit) != landed[sp.ID] {
			t.Errorf("%s landing commit = %q, want %q", sp.ID, sp.LandingCommit, landed[sp.ID])
		}
	}
}
