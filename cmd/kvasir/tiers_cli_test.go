package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
)

// [roles.tiers] for the claimed kind beats the family's wake_tier; the chosen tier's model
// reaches the provider CLI with KVASIR_TIER, --effort overrides one value, the attempt
// diagnostic records all three, and an invalid --tier is a usage error.
func TestWakeWorkerPassesFamilyTierToProvider(t *testing.T) {
	bin, repo := setupTierFixture(t)
	argsFile := filepath.Join(t.TempDir(), "args")
	record := filepath.Join(t.TempDir(), "record.sh")
	script := "#!/bin/sh\n{ for a in \"$@\"; do printf '%s\\n' \"$a\"; done; echo \"tier=$KVASIR_TIER\"; } > " + argsFile + "\n" +
		"echo '{\"conversation_id\":\"conv-tier-1\",\"status\":\"SUCCESS\"}'\n"
	if err := os.WriteFile(record, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "KVASIR_WAKE_TYPE=ready", "KVASIR_FAMILY=gemini", "KVASIR_STM=STM-0001",
		"KVASIR_HANDOFF_ID=H-0001", "KVASIR_HANDOFF_KIND=implement", "KVASIR_ROUND=1")

	requireInvalidTierRejected(t, bin, repo, record, argsFile, env)

	requireInvalidLaunchLeavesReady(t, bin, repo, record, env, argsFile)

	cmd := exec.Command(bin, "--repo", repo, "wake-worker", "--provider", "gemini", "--bin", record, "--effort", "max")
	cmd.Env = env
	_, _ = cmd.CombinedOutput() // the recorder does not deliver, so INCOMPLETE_TURN is expected
	requireFileContains(t, argsFile, "--model\ng-small\n--effort\nmax\n", "tier=1\n")
	diags, err := filepath.Glob(filepath.Join(repo, ".kvasir", "sessions", "diagnostics", "*"))
	if err != nil || len(diags) != 1 {
		t.Fatalf("expected one diagnostic, got %v err=%v", diags, err)
	}
	requireFileContains(t, diags[0], `"tier":1`, `"model":"g-small"`, `"effort":"max"`)
}

// requireInvalidLaunchLeavesReady checks that an effort agy would refuse fails the wake
// with INVALID_LAUNCH before the claim: no provider run, H-0001 still ready.
func requireInvalidLaunchLeavesReady(t *testing.T, bin, repo, record string, env []string, argsFile string) {
	t.Helper()
	cmd := exec.Command(bin, "--repo", repo, "wake-worker", "--provider", "gemini", "--bin", record, "--effort", "minimal")
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "INVALID_LAUNCH") {
		t.Fatalf("expected INVALID_LAUNCH for agy effort minimal, got err=%v\n%s", err, out)
	}
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("provider must not run when the launch is invalid")
	}
	status, err := exec.Command(bin, "--repo", repo, "--json", "status").CombinedOutput()
	if err != nil || !strings.Contains(string(status), `"status":"ready"`) {
		t.Fatalf("H-0001 must stay ready after INVALID_LAUNCH: err=%v\n%s", err, status)
	}
}

func TestDoctorFamilyLaunchRemedy(t *testing.T) {
	fam := func(wake []string, tiers map[string]model.TierConfig) model.FamilyConfig {
		return model.FamilyConfig{MaxWIP: 1, WakeCmd: wake, Tiers: tiers}
	}
	conflict := map[string]model.TierConfig{"1": {Model: "gemini-4-neon-low", Effort: "high"}}
	if got := familyLaunchRemedy("gemini", fam([]string{"kvasir", "wake-worker"}, conflict)); !strings.Contains(got, "conflicts") {
		t.Fatalf("agy variant conflict not reported: %q", got)
	}
	ok := map[string]model.TierConfig{"1": {Model: "gemini-4-neon-low"}}
	if got := familyLaunchRemedy("gemini", fam([]string{"kvasir", "wake-worker"}, ok)); got != "" {
		t.Fatalf("valid tiers reported: %q", got)
	}
	if got := familyLaunchRemedy("gemini", fam([]string{"kvasir", "wake-worker", "--effort", "high"}, ok)); !strings.Contains(got, "conflicts") {
		t.Fatalf("wake_cmd --effort conflict not reported: %q", got)
	}
	if got := familyLaunchRemedy("gemini", fam([]string{"gemini-wake"}, conflict)); got != "" {
		t.Fatalf("custom launcher must not be checked: %q", got)
	}
}

// setupTierFixture builds kvasir and a repo whose gemini family has wake_tier 3, tiers 1 and 3,
// [roles.tiers] implement = 1, and one ready implement handoff H-0001.
func setupTierFixture(t *testing.T) (bin, repo string) {
	t.Helper()
	bin = filepath.Join(t.TempDir(), "kvasir")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build kvasir: %v\n%s", err, out)
	}
	repo = initFixtureGitRepo(t)
	runLF003CLI(t, bin, repo, "init", "--branch", "main", "--write-config")
	cfgPath := filepath.Join(repo, "kvasir.toml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(raw), "[families.gemini]\n", "[families.gemini]\nwake_tier = 3\n", 1) +
		"\n[families.gemini.tiers]\n1 = { model = \"g-small\" }\n3 = { model = \"g-large\", effort = \"high\" }\n" +
		"\n[roles.tiers]\nimplement = 1\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	commitFixtureFile(t, repo, "kvasir.toml", "config")
	runLF003CLI(t, bin, repo, "open", "--stm", "STM-0001", "--actor", "claude")
	writeFixtureContext(t, bin, repo)
	runLF003CLI(t, bin, repo, "delegate", "--stm", "STM-0001", "--id", "H-0001", "--dedupe", "d1",
		"--kind", "implement", "--cap", "core", "--write", "foo.go", "--actor", "claude")
	return bin, repo
}

func requireFileContains(t *testing.T, path string, wants ...string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	for _, want := range wants {
		if !strings.Contains(string(got), want) {
			t.Fatalf("%s lacks %q:\n%s", filepath.Base(path), want, got)
		}
	}
}

func requireInvalidTierRejected(t *testing.T, bin, repo, record, argsFile string, env []string) {
	t.Helper()
	bad := exec.Command(bin, "--repo", repo, "wake-worker", "--provider", "gemini", "--bin", record, "--tier", "5")
	bad.Env = env
	if out, err := bad.CombinedOutput(); err == nil || !strings.Contains(string(out), "--tier must be 1, 2 or 3") {
		t.Fatalf("expected --tier 5 usage error, got err=%v\n%s", err, out)
	}
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("provider must not run when --tier is invalid")
	}
}
