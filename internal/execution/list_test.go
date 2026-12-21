package execution_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
)

const (
	listUUIDWithDashA = "550e8400-a29b-41d4-a716-446655440000"
	listUUID2         = "6ba7b810-9dad-41d1-80b4-00c04fd430c8"
	listUUID3         = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	listSecret        = "TOP_SECRET_SENTINEL_9f8a7b"
)

func i64p(v int64) *int64 { return &v }

func f64p(v float64) *float64 { return &v }

func listStart(id string, attempt int, ts int64) execution.Start {
	return execution.Start{
		InvocationID:   id,
		Attempt:        attempt,
		StartedAtNS:    ts,
		Family:         "gemini",
		Role:           "implement",
		Stm:            "STM-2005",
		HandoffID:      "H-2005",
		Round:          1,
		Epoch:          1,
		RequestedModel: "gemini-2.5-pro",
		Effort:         "high",
	}
}

func listOutcome(id string, attempt int, ts int64, exit *int, result string) execution.Outcome {
	return execution.Outcome{
		InvocationID: id,
		Attempt:      attempt,
		FinishedAtNS: ts,
		Started:      true,
		ExitCode:     exit,
		Result:       result,
	}
}

func listSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			snap[rel] = "link:" + target
		case d.IsDir():
			snap[rel] = "dir"
		default:
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			snap[rel] = fmt.Sprintf("file:%x", data)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

func TestUsageListEmpty(t *testing.T) {
	t.Run("absent_executions_dir_is_empty", func(t *testing.T) {
		repo := newRepoWithKvasir(t)
		before := listSnapshot(t, repo)
		got, err := execution.ListAttempts(repo)
		if err != nil || len(got) != 0 {
			t.Fatalf("ListAttempts = %v, %v; want empty nil", got, err)
		}
		if !maps.Equal(before, listSnapshot(t, repo)) {
			t.Fatal("ListAttempts modified repository state")
		}
	})

	t.Run("empty_executions_dir_is_empty", func(t *testing.T) {
		repo := newRepoWithKvasir(t)
		if err := os.Mkdir(filepath.Join(repo, ".kvasir", "executions"), 0o700); err != nil {
			t.Fatal(err)
		}
		got, err := execution.ListAttempts(repo)
		if err != nil || len(got) != 0 {
			t.Fatalf("ListAttempts = %v, %v; want empty nil", got, err)
		}
	})
}

func TestListAttemptsMissingKvasirAndRepo(t *testing.T) {
	repo := t.TempDir()
	if _, err := execution.ListAttempts(repo); !errors.Is(err, execution.ErrKvasirNotFound) {
		t.Fatalf("absent .kvasir err = %v, want ErrKvasirNotFound", err)
	}
	if _, statErr := os.Stat(filepath.Join(repo, ".kvasir")); !os.IsNotExist(statErr) {
		t.Fatal("ListAttempts created .kvasir")
	}
	if _, err := execution.ListAttempts(""); err == nil {
		t.Fatal("expected error for empty repo")
	}
	missing := filepath.Join(t.TempDir(), "absent")
	if isNotFound, err := listErrMissing(missing); err == nil || isNotFound {
		t.Fatalf("missing repo err = %v, want non-ErrKvasirNotFound error", err)
	}
}

func listErrMissing(repo string) (bool, error) {
	_, err := execution.ListAttempts(repo)
	return errors.Is(err, execution.ErrKvasirNotFound), err
}

func TestListAttemptsMixedVersionsOrderingAndTempFiles(t *testing.T) {
	repo := newRepoWithKvasir(t)
	seedMixedLedger(t, repo)

	// Valid temp publication files must be ignored without opening them.
	execDir := filepath.Join(repo, ".kvasir", "executions")
	tmpStart := "." + listUUIDWithDashA + "-a9.start.json.0123456789abcdef0123456789abcdef.tmp"
	tmpOut := "." + listUUIDWithDashA + "-a9.outcome.json.fedcba9876543210fedcba9876543210.tmp"
	for _, name := range []string{tmpStart, tmpOut} {
		if err := os.WriteFile(filepath.Join(execDir, name), []byte("{partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	before := listSnapshot(t, repo)
	got, err := execution.ListAttempts(repo)
	if err != nil {
		t.Fatalf("ListAttempts: %v", err)
	}
	if !maps.Equal(before, listSnapshot(t, repo)) {
		t.Fatal("ListAttempts mutated executions directory")
	}
	assertMixedLedgerResult(t, got)
}

func seedMixedLedger(t *testing.T, repo string) {
	t.Helper()
	// Attempt 1 (v1 outcome, unknown exit, UUID containing "-a").
	s1 := listStart(listUUIDWithDashA, 1, 200)
	if err := execution.WriteStart(repo, s1); err != nil {
		t.Fatal(err)
	}
	o1 := listOutcome(listUUIDWithDashA, 1, 210, nil, execution.ResultSessionLostRebuilding)
	o1.SessionLost = true
	if err := execution.WriteOutcome(repo, o1); err != nil {
		t.Fatal(err)
	}
	// Attempt 2 (rebuild, v2 outcome with explicit zero counters).
	s2 := listStart(listUUIDWithDashA, 2, 300)
	if err := execution.WriteStart(repo, s2); err != nil {
		t.Fatal(err)
	}
	u2 := execution.Usage{
		Provider:                 execution.UsageProviderClaude,
		Coverage:                 execution.CoverageComplete,
		Attribution:              execution.AttributionTurn,
		InputTokens:              i64p(0),
		OutputTokens:             i64p(10),
		CachedInputTokens:        i64p(0),
		CacheCreationInputTokens: i64p(0),
		ReportedCostUSD:          f64p(0),
		ObservedEvents:           1,
	}
	if err := execution.WriteOutcomeWithUsage(repo, listOutcome(listUUIDWithDashA, 2, 310, intPtr(0), execution.ResultCompletedTransition), u2); err != nil {
		t.Fatal(err)
	}
	// Earlier start with unknown completion (no outcome).
	if err := execution.WriteStart(repo, listStart(listUUID2, 1, 100)); err != nil {
		t.Fatal(err)
	}
	// High attempt number (Math.MaxInt) with v2 unknown usage.
	s3 := listStart(listUUID3, math.MaxInt, 400)
	if err := execution.WriteStart(repo, s3); err != nil {
		t.Fatal(err)
	}
	u3 := execution.Usage{
		Provider:       execution.UsageProviderCodex,
		Coverage:       execution.CoverageUnknown,
		Attribution:    execution.AttributionUnknown,
		ObservedEvents: 0,
	}
	if err := execution.WriteOutcomeWithUsage(repo, listOutcome(listUUID3, math.MaxInt, 410, intPtr(0), execution.ResultCompletedTransition), u3); err != nil {
		t.Fatal(err)
	}
}

func assertMixedLedgerResult(t *testing.T, got []execution.Attempt) {
	t.Helper()
	if len(got) != 4 {
		t.Fatalf("len = %d, want 4", len(got))
	}
	assertAttemptKeyAndState(t, got[0], listUUID2, 1, false, false)
	assertAttemptKeyAndState(t, got[1], listUUIDWithDashA, 1, true, false)
	assertAttemptKeyAndState(t, got[2], listUUIDWithDashA, 2, true, true)
	assertAttemptKeyAndState(t, got[3], listUUID3, math.MaxInt, true, true)
	if got[2].Usage.ReportedCostUSD == nil || *got[2].Usage.ReportedCostUSD != 0 {
		t.Fatalf("got[2] cost = %v, want explicit 0", got[2].Usage.ReportedCostUSD)
	}
	if got[3].Usage.Coverage != execution.CoverageUnknown {
		t.Fatalf("got[3] coverage = %q, want unknown", got[3].Usage.Coverage)
	}
}

func assertAttemptKeyAndState(t *testing.T, a execution.Attempt, id string, attempt int, complete, hasUsage bool) {
	t.Helper()
	if a.Start.InvocationID != id || a.Start.Attempt != attempt {
		t.Fatalf("got (%s, %d), want (%s, %d)", a.Start.InvocationID, a.Start.Attempt, id, attempt)
	}
	if a.Complete() != complete || (a.Usage != nil) != hasUsage {
		t.Fatalf("(%s, %d): complete=%v hasUsage=%v, want %v %v", id, attempt, a.Complete(), a.Usage != nil, complete, hasUsage)
	}
}

func TestListAttemptsRejectsDirSymlinksAndNonRegular(t *testing.T) {
	target := newRepoWithKvasir(t)
	symlinkRepo := t.TempDir()
	if err := os.Symlink(filepath.Join(target, ".kvasir"), filepath.Join(symlinkRepo, ".kvasir")); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ListAttempts(symlinkRepo); !errors.Is(err, execution.ErrInvalidLedger) {
		t.Fatalf("kvasir symlink err = %v, want ErrInvalidLedger", err)
	}
	execSymRepo := newRepoWithKvasir(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(execSymRepo, ".kvasir", "executions")); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ListAttempts(execSymRepo); !errors.Is(err, execution.ErrInvalidLedger) {
		t.Fatalf("executions symlink err = %v, want ErrInvalidLedger", err)
	}
	subDirRepo := newRepoWithKvasir(t)
	if err := os.MkdirAll(filepath.Join(subDirRepo, ".kvasir", "executions", "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ListAttempts(subDirRepo); !errors.Is(err, execution.ErrInvalidLedger) {
		t.Fatalf("subdir err = %v, want ErrInvalidLedger", err)
	}
	fileDirRepo := newRepoWithKvasir(t)
	if err := os.WriteFile(filepath.Join(fileDirRepo, ".kvasir", "executions"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ListAttempts(fileDirRepo); !errors.Is(err, execution.ErrInvalidLedger) {
		t.Fatalf("non-dir err = %v, want ErrInvalidLedger", err)
	}
}

func TestListAttemptsRejectsRecordAndTempSymlinks(t *testing.T) {
	for _, name := range []string{
		listUUID2 + "-a1.start.json",
		"." + listUUID2 + "-a1.start.json.0123456789abcdef0123456789abcdef.tmp",
	} {
		repo := newRepoWithKvasir(t)
		execDir := filepath.Join(repo, ".kvasir", "executions")
		if err := os.Mkdir(execDir, 0o700); err != nil {
			t.Fatal(err)
		}
		ext := filepath.Join(t.TempDir(), listSecret)
		if err := os.WriteFile(ext, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(ext, filepath.Join(execDir, name)); err != nil {
			t.Fatal(err)
		}
		_, err := execution.ListAttempts(repo)
		if !errors.Is(err, execution.ErrInvalidLedger) || strings.Contains(err.Error(), listSecret) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

func TestListAttemptsRejectsUnexpectedNamesSafely(t *testing.T) {
	// Win32 rejects ESC in filenames. Use the single-code-point CSI there.
	csi := "\x1b["
	if runtime.GOOS == "windows" {
		csi = "\u009b"
	}
	badNames := []string{
		"evil" + csi + "31m" + listSecret + ".txt",
		listUUID2 + "-a0.start.json",
		listUUID2 + "-a01.start.json",
		".arbitrary-" + listSecret + ".tmp",
		"." + listUUID2 + "-a1.start.json.SHORT.tmp",
	}
	for _, name := range badNames {
		repo := newRepoWithKvasir(t)
		execDir := filepath.Join(repo, ".kvasir", "executions")
		if err := os.Mkdir(execDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(execDir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		assertSafeLedgerErr(t, repo, name, execution.ErrInvalidLedger)
	}
}

func TestListAttemptsRejectsOrphanOutcome(t *testing.T) {
	repo := newRepoWithKvasir(t)
	execDir := filepath.Join(repo, ".kvasir", "executions")
	if err := os.Mkdir(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(execDir, listUUID2+"-a1.outcome.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertSafeLedgerErr(t, repo, "orphan", execution.ErrOrphanOutcome)
}

func TestListAttemptsRejectsCorruptAndOversizedSafely(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"bad_json", `{"bad":"` + listSecret + `"`},
		{"bad_provider", `{"schema_version":2,"invocation_id":"` + listUUID2 + `","attempt":1,"finished_at_ns":2,"started":true,"exit_code":0,"session_lost":false,"result":"` + listSecret + `","usage":{"provider":"` + listSecret + `","coverage":"unknown","attribution":"unknown","input_tokens":null,"output_tokens":null,"cached_input_tokens":null,"cache_creation_input_tokens":null,"reasoning_tokens":null,"total_tokens":null,"reported_cost_usd":null,"observed_events":0,"rejected_events":0}}`},
		{"oversized", strings.Repeat(" ", (1<<20)+16)},
	}
	for _, tc := range cases {
		repo := newRepoWithKvasir(t)
		if err := execution.WriteStart(repo, listStart(listUUID2, 1, 1)); err != nil {
			t.Fatal(err)
		}
		outPath := filepath.Join(repo, ".kvasir", "executions", listUUID2+"-a1.outcome.json")
		if err := os.WriteFile(outPath, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		assertSafeLedgerErr(t, repo, tc.name, execution.ErrInvalidLedger)
	}
}

func assertSafeLedgerErr(t *testing.T, repo, label string, want error) {
	t.Helper()
	_, err := execution.ListAttempts(repo)
	if !errors.Is(err, want) {
		t.Fatalf("%s: err = %v, want %v", label, err, want)
	}
	if strings.Contains(err.Error(), listSecret) || strings.ContainsAny(err.Error(), "\x1b\u009b") {
		t.Fatalf("%s: unsafe error leaked raw data: %q", label, err.Error())
	}
}

func TestListAttemptsKeyMismatchDoesNotLeak(t *testing.T) {
	repo := newRepoWithKvasir(t)
	execDir := filepath.Join(repo, ".kvasir", "executions")
	if err := os.Mkdir(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"schema_version":1,"invocation_id":%q,"attempt":1,"started_at_ns":1,"family":"codex","role":"owner","stm":"STM-1","handoff_id":"","round":0,"epoch":0,"requested_model":"","effort":""}`, listUUID3)
	if err := os.WriteFile(filepath.Join(execDir, listUUID2+"-a1.start.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := execution.ListAttempts(repo)
	if !errors.Is(err, execution.ErrInvalidLedger) {
		t.Fatalf("err = %v, want ErrInvalidLedger", err)
	}
	if strings.Contains(err.Error(), listUUID3) {
		t.Fatalf("error leaked mismatched invocation_id %s: %q", listUUID3, err.Error())
	}
}

func TestListAttemptsConcurrentPublication(t *testing.T) {
	repo := newRepoWithKvasir(t)
	const count = 24
	var wg sync.WaitGroup
	errCh := make(chan error, count*2)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range count {
			id := fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+1)
			if err := execution.WriteStart(repo, listStart(id, 1, int64(i+1))); err != nil {
				errCh <- err
				return
			}
			if i%2 == 0 {
				if err := execution.WriteOutcome(repo, listOutcome(id, 1, int64(i+100), intPtr(0), execution.ResultCompletedTransition)); err != nil {
					errCh <- err
					return
				}
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for range count {
			if _, err := execution.ListAttempts(repo); err != nil {
				errCh <- err
				return
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent error: %v", err)
	}
	got, err := execution.ListAttempts(repo)
	if err != nil || len(got) != count {
		t.Fatalf("final ListAttempts len=%d err=%v, want %d nil", len(got), err, count)
	}
}
