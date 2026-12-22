package main

import (
	"encoding/json/v2"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
)

// Independent V-2041 review: hostile .kvasir/executions content must fail the
// whole CLI view with INVALID_LEDGER (exit 5) in both human and JSON modes,
// never print partial totals, planted names, raw values, control characters
// or private paths, and never modify the repository.

const (
	reviewR1UUIDValid  = "11111111-2222-4333-8444-555555555555"
	reviewR1UUIDHostil = "66666666-7777-4888-9999-aaaaaaaaaaaa"
	reviewR1Secret     = "R1_REVIEW_SECRET_5f2e"
	reviewR1Nonce      = "0123456789abcdef0123456789abcdef"
)

type reviewR1Case struct {
	name  string
	plant func(t *testing.T, repo, execDir, outside string)
}

func reviewR1Write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func reviewR1Symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func reviewR1RawOutcome(id string, started bool, exitCode, extra string) string {
	startedText := "false"
	if started {
		startedText = "true"
	}
	return `{"schema_version":1,"invocation_id":"` + id + `","attempt":1,"finished_at_ns":9,"started":` +
		startedText + `,"exit_code":` + exitCode + `,"session_lost":false,"result":"completed_transition"` + extra + `}`
}

func reviewR1Cases() []reviewR1Case {
	hostileStart := reviewR1UUIDHostil + "-a1.start.json"
	validOutcome := reviewR1UUIDValid + "-a1.outcome.json"
	return []reviewR1Case{
		{"record_symlink_outside_repo", func(t *testing.T, _, execDir, outside string) {
			reviewR1Symlink(t, outside, filepath.Join(execDir, hostileStart))
		}},
		{"temp_publication_symlink", func(t *testing.T, _, execDir, outside string) {
			reviewR1Symlink(t, outside, filepath.Join(execDir, "."+validOutcome+"."+strings.Repeat("f", len(reviewR1Nonce))+".tmp"))
		}},
		{"orphan_outcome", func(t *testing.T, _, execDir, _ string) {
			reviewR1Write(t, filepath.Join(execDir, reviewR1UUIDHostil+"-a1.outcome.json"), reviewR1RawOutcome(reviewR1UUIDHostil, true, "0", ""))
		}},
		{"unexpected_name_with_escape", func(t *testing.T, _, execDir, _ string) {
			// Win32 rejects ESC in filenames. Use the single-code-point CSI there.
			csi := "\x1b["
			if runtime.GOOS == "windows" {
				csi = "\u009b"
			}
			reviewR1Write(t, filepath.Join(execDir, "notes-"+csi+"31m"+reviewR1Secret+".json"), reviewR1Secret)
		}},
		{"uppercase_uuid_name", func(t *testing.T, _, execDir, _ string) {
			reviewR1Write(t, filepath.Join(execDir, strings.ToUpper(reviewR1UUIDHostil)+"-a1.start.json"), "{}")
		}},
		{"noncanonical_attempt_name", func(t *testing.T, _, execDir, _ string) {
			reviewR1Write(t, filepath.Join(execDir, reviewR1UUIDValid+"-a01.outcome.json"), "{}")
		}},
		{"directory_named_as_record", func(t *testing.T, _, execDir, _ string) {
			if err := os.Mkdir(filepath.Join(execDir, hostileStart), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"outcome_with_extra_model_member", func(t *testing.T, _, execDir, _ string) {
			reviewR1Write(t, filepath.Join(execDir, validOutcome),
				reviewR1RawOutcome(reviewR1UUIDValid, true, "0", `,"model":"`+reviewR1Secret+`"`))
		}},
		{"outcome_exit_without_launch", func(t *testing.T, _, execDir, _ string) {
			reviewR1Write(t, filepath.Join(execDir, validOutcome), reviewR1RawOutcome(reviewR1UUIDValid, false, "0", ""))
		}},
		{"start_handoff_with_control_chars", func(t *testing.T, repo, _, _ string) {
			s := execution.Start{
				InvocationID: reviewR1UUIDHostil, Attempt: 1, StartedAtNS: 2,
				Family: "claude", Role: "verify", Stm: "STM-1",
				HandoffID: "V-1\r\x1b[2K" + reviewR1Secret, Round: 1, Epoch: 1,
			}
			if err := execution.WriteStart(repo, s); err != nil {
				t.Fatal(err)
			}
		}},
	}
}

// seedReviewR1Baseline creates an initialized repository holding one valid
// interrupted attempt plus a stray temporary publication file, and an outside
// file whose name and contents must never surface.
func seedReviewR1Baseline(t *testing.T) (repo, execDir, outside string) {
	t.Helper()
	repo = setupGitRepo(t)
	mustRunOK(t, []string{"--repo", repo}, "init", "--branch", "main")
	s := execution.Start{
		InvocationID: reviewR1UUIDValid, Attempt: 1, StartedAtNS: 1,
		Family: "gemini", Role: "implement", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1,
		RequestedModel: "MODEL_" + reviewR1Secret,
	}
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatal(err)
	}
	execDir = filepath.Join(repo, ".kvasir", "executions")
	reviewR1Write(t, filepath.Join(execDir, "."+reviewR1UUIDValid+"-a1.outcome.json."+reviewR1Nonce+".tmp"), "{partial")
	outside = filepath.Join(t.TempDir(), "outside-"+reviewR1Secret+".json")
	reviewR1Write(t, outside, `{"secret":"`+reviewR1Secret+`"}`)
	return repo, execDir, outside
}

func TestReviewUsageR1BaselineIgnoresTempAndKeepsParity(t *testing.T) {
	t.Parallel()
	repo, _, _ := seedReviewR1Baseline(t)
	code, human, diag := runCLI(t, "--repo", repo, "usage")
	if code != bus.ExitOK || diag != "" {
		t.Fatalf("human exit=%d diag=%q out=%q", code, diag, human)
	}
	assertReviewR1BaselineHuman(t, human)
	code, raw, diag := runCLI(t, "--repo", repo, "--json", "usage")
	if code != bus.ExitOK || diag != "" {
		t.Fatalf("json exit=%d diag=%q out=%q", code, diag, raw)
	}
	assertReviewR1BaselineJSON(t, decodeUsageJSON(t, raw))
	for _, out := range []string{human, raw} {
		if strings.Contains(out, reviewR1Secret) || strings.Contains(out, ".tmp") || strings.Contains(out, repo) {
			t.Fatalf("output exposed model guess, temp file or private path:\n%s", out)
		}
	}
}

func assertReviewR1BaselineHuman(t *testing.T, human string) {
	t.Helper()
	for _, want := range []string{
		"usage: 1 attempt across 1 stimulus", "recorded=0 unknown_completion=1",
		"attempt " + reviewR1UUIDValid + "#1 provider=gemini role=implement handoff=H-1 r1 e1",
		"outcome: unknown (no outcome recorded)", "usage: unknown (completion unknown)",
	} {
		if !strings.Contains(human, want) {
			t.Errorf("human missing %q:\n%s", want, human)
		}
	}
}

func assertReviewR1BaselineJSON(t *testing.T, view usageView) {
	t.Helper()
	want := usageTotals{Attempts: 1, UnknownCompletion: 1, LaunchUnknown: 1, WithoutUsage: 1}
	if view.Totals != want || len(view.Groups) != 1 || len(view.Groups[0].Attempts) != 1 {
		t.Fatalf("json view = %+v", view)
	}
	av := view.Groups[0].Attempts[0]
	if av.Completion != "unknown" || av.Outcome != nil || av.Usage != nil || av.UsageStatus != "unknown_completion" {
		t.Fatalf("json attempt = %+v", av)
	}
}

func TestReviewUsageR1HostileLedgerFailsSafelyReadOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range reviewR1Cases() {
		t.Run(tc.name, func(t *testing.T) {
			repo, execDir, outside := seedReviewR1Baseline(t)
			tc.plant(t, repo, execDir, outside)
			kvasirDir := filepath.Join(repo, ".kvasir")
			before := snapshotDirTree(t, kvasirDir)

			code, out, diag := runCLI(t, "--repo", repo, "usage")
			if code != bus.ExitConflict || out != "" || !strings.HasPrefix(diag, "error [INVALID_LEDGER]: ") {
				t.Fatalf("human exit=%d out=%q diag=%q", code, out, diag)
			}
			assertReviewR1Safe(t, "human", diag, repo, outside)

			code, raw, jdiag := runCLI(t, "--repo", repo, "--json", "usage")
			if code != bus.ExitConflict || jdiag != "" {
				t.Fatalf("json exit=%d out=%q diag=%q", code, raw, jdiag)
			}
			assertReviewR1ErrorEnvelope(t, raw)
			assertReviewR1Safe(t, "json", raw, repo, outside)

			if !maps.Equal(before, snapshotDirTree(t, kvasirDir)) {
				t.Fatal("kvasir usage modified .kvasir while refusing a hostile ledger")
			}
		})
	}
}

func assertReviewR1ErrorEnvelope(t *testing.T, raw string) {
	t.Helper()
	var env jsonErrorEnvelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("decode JSON error: %v\n%s", err, raw)
	}
	if env.Status != "error" || env.Error.Code != "INVALID_LEDGER" || env.Error.Fix == "" {
		t.Fatalf("json envelope = %+v", env)
	}
	if strings.Contains(raw, `"totals"`) || strings.Contains(raw, `"attempts"`) {
		t.Fatalf("json error presented partial totals: %s", raw)
	}
}

func assertReviewR1Safe(t *testing.T, mode, out, repo, outside string) {
	t.Helper()
	for _, banned := range []string{reviewR1Secret, "\x1b", "\u009b", "\r", repo, outside, "notes-", "MODEL_"} {
		if strings.Contains(out, banned) {
			t.Fatalf("%s error leaked %q: %q", mode, banned, out)
		}
	}
}
