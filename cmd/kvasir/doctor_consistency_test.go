package main

import (
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestDoctorAcceptsModeChanges(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	base := []string{"--repo", repo}
	mustRunOK(t, base, "init")
	mustRunOK(t, base, "doctor")
	mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
	mustRunOK(t, base, "open", "--stm", "STM-2", "--actor", "claude")
	mustRunOK(t, base, "halt", "--actor", "claude", "--reason", "check")
	if out := mustRunOK(t, base, "doctor"); !strings.Contains(out, "mode=incident") || !strings.Contains(out, "events_checked=3") {
		t.Errorf("doctor during incident: %s", out)
	}
	mustRunOK(t, base, "resume", "--actor", "human", "--mode", "strict", "--confirm", "--reason", "fixed")
	if out := mustRunOK(t, base, "doctor"); !strings.Contains(out, "mode=strict") || !strings.Contains(out, "events_checked=4") {
		t.Errorf("doctor after resume: %s", out)
	}
}

func TestDoctorRefusesHandEditedBus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*model.Bus)
		want string
	}{
		{"seq", func(b *model.Bus) { b.Seq = 40 }, "bus.json seq is 40, last event is 3"},
		{"mode", func(b *model.Bus) { b.Mode = model.ModeStrict }, `bus.json mode is "strict", events give "cruise"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupGitRepo(t)
			maintenanceClaim(t, repo)
			mustRunOK(t, []string{"--repo", repo}, "doctor")
			state := readRawBusSnapshot(t, repo).Bus
			tc.edit(&state)
			data, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo, ".kvasir", "bus.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			before := captureBusAndSessionFiles(t, repo)
			requireDoctorDrift(t, repo, tc.want)
			if !maps.Equal(before, captureBusAndSessionFiles(t, repo)) {
				t.Error("doctor changed stored state")
			}
		})
	}
}

func TestDoctorRefusesMisplacedReadyHandoff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		shadow bool
		want   string
	}{
		{"moved to dlq", false, `handoff "H-1" is in dlq/, events place it in handoffs/`},
		{"shadowed by dlq", true, `handoff "H-1" is "settled", events give "ready"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupGitRepo(t)
			base := []string{"--repo", repo}
			mustRunOK(t, base, "init")
			mustRunOK(t, base, "open", "--stm", "STM-1", "--actor", "claude")
			mustRunOK(t, base, "delegate", "--stm", "STM-1", "--id", "H-1", "--dedupe", "k1",
				"--write", "hello.txt", "--actor", "claude")
			mustRunOK(t, base, "doctor")
			h := readRawBusSnapshot(t, repo).Handoffs[0]
			live := filepath.Join(repo, ".kvasir", "handoffs", "H-1.json")
			if err := os.Rename(live, filepath.Join(repo, ".kvasir", "dlq", "H-1.json")); err != nil {
				t.Fatal(err)
			}
			if tc.shadow {
				h.Status = model.HandoffSettled
				writeHandoff(t, live, h)
			}
			before := captureBusAndSessionFiles(t, repo)
			requireDoctorDrift(t, repo, tc.want)
			if !maps.Equal(before, captureBusAndSessionFiles(t, repo)) {
				t.Error("doctor changed stored state")
			}
		})
	}
}

func TestDoctorRefusesMixedCaseShadow(t *testing.T) {
	t.Parallel()
	repo := setupGitRepo(t)
	maintenanceClaim(t, repo)
	base := []string{"--repo", repo}
	mustRunOK(t, base, "open", "--stm", "STM-2", "--actor", "claude")
	mustRunOK(t, base, "doctor")
	h := readRawBusSnapshot(t, repo).Handoffs[0]
	h.Status = model.HandoffDLQ
	dlq := filepath.Join(repo, ".kvasir", "dlq")
	writeHandoff(t, filepath.Join(dlq, "H-1.JSON"), h)
	_, err := os.Stat(filepath.Join(dlq, "H-1.json"))
	if os.IsNotExist(err) {
		mustRunOK(t, base, "doctor") // This volume never opens the copy as H-1.json.
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	before := captureBusAndSessionFiles(t, repo)
	if _, ok := before[filepath.Join("dlq", "H-1.JSON")]; !ok {
		t.Fatal("the capture does not cover the mixed-case copy")
	}
	requireDoctorDrift(t, repo, `handoff "H-1" is "dlq", events give "claimed"`)
	if !maps.Equal(before, captureBusAndSessionFiles(t, repo)) {
		t.Error("doctor changed stored state")
	}
}

func writeHandoff(t *testing.T, file string, h model.Handoff) {
	t.Helper()
	data, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireDoctorDrift(t *testing.T, repo, want string) {
	t.Helper()
	code, out, diag := runCLI(t, "--repo", repo, "doctor")
	if code != bus.ExitConflict || out != "" || !strings.Contains(diag, want) || !strings.Contains(diag, "does not repair") {
		t.Errorf("exit %d: %s%s", code, out, diag)
	}
	code, out, diag = runCLI(t, "--repo", repo, "--json", "doctor")
	if code != bus.ExitConflict || diag != "" {
		t.Errorf("JSON exit %d: %s", code, diag)
	}
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("bad envelope %s: %v", out, err)
	}
	if env.Error.Code != "KV-25" || !strings.Contains(env.Error.Message, want) {
		t.Errorf("exit %d: %s%s", code, out, diag)
	}
}
