package execution_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/execution"
)

func TestReadAttemptMissingOutcomeIsUnknown(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)

	got, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
	if err != nil {
		t.Fatalf("ReadAttempt: %v", err)
	}
	if got.Start != s {
		t.Fatalf("Start = %+v, want %+v", got.Start, s)
	}
	if got.Outcome != nil || got.Complete() {
		t.Fatalf("expected nil Outcome (unknown completion), got %+v", got.Outcome)
	}
}

func TestReadAttemptReturnsStartAndOutcome(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)
	o := sampleOutcome()
	o.ExitCode = new(0)
	if err := execution.WriteOutcome(repo, o); err != nil {
		t.Fatalf("WriteOutcome: %v", err)
	}

	got, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
	if err != nil {
		t.Fatalf("ReadAttempt: %v", err)
	}
	if got.Start != s {
		t.Fatalf("Start = %+v, want %+v", got.Start, s)
	}
	if !got.Complete() || got.Outcome == nil {
		t.Fatalf("expected complete outcome, got %+v", got)
	}
	if got.Outcome.ExitCode == nil || *got.Outcome.ExitCode != 0 {
		t.Fatalf("ExitCode = %v, want 0", got.Outcome.ExitCode)
	}
	if got.Outcome.Result != o.Result || got.Outcome.FinishedAtNS != o.FinishedAtNS {
		t.Fatalf("Outcome = %+v, want %+v", *got.Outcome, o)
	}
}

func TestReadAttemptDistinctAttemptsAndNoPruning(t *testing.T) {
	repo := newRepoWithKvasir(t)
	seedDistinctAttempts(t, repo)
	for range 2 {
		assertDistinctAttempts(t, repo)
	}
}

func seedDistinctAttempts(t *testing.T, repo string) {
	t.Helper()
	for _, attempt := range []int{1, 2, 11} {
		s := sampleWorkerStart()
		s.Attempt = attempt
		s.StartedAtNS += int64(attempt)
		if err := execution.WriteStart(repo, s); err != nil {
			t.Fatalf("WriteStart attempt %d: %v", attempt, err)
		}
		if attempt == 2 {
			continue // leave attempt 2 interrupted (unknown completion)
		}
		o := sampleOutcome()
		o.Attempt = attempt
		o.ExitCode = new(attempt)
		if attempt == 11 {
			o.ExitCode = nil
		}
		if err := execution.WriteOutcome(repo, o); err != nil {
			t.Fatalf("WriteOutcome attempt %d: %v", attempt, err)
		}
	}
	// Exceed diagnostics retention cap (64) to verify attempts survive.
	for i := range 70 {
		s := sampleWorkerStart()
		s.InvocationID = fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+1)
		if err := execution.WriteStart(repo, s); err != nil {
			t.Fatal(err)
		}
	}
}

func assertDistinctAttempts(t *testing.T, repo string) {
	t.Helper()
	assertCompleteExit(t, repo, 1, new(1))
	a2, err := execution.ReadAttempt(repo, sampleUUID1, 2)
	if err != nil || a2.Complete() || a2.Outcome != nil {
		t.Fatalf("attempt 2 should be unknown: %+v err=%v", a2, err)
	}
	assertCompleteExit(t, repo, 11, nil)
}

func assertCompleteExit(t *testing.T, repo string, attempt int, want *int) {
	t.Helper()
	a, err := execution.ReadAttempt(repo, sampleUUID1, attempt)
	if err != nil || !a.Complete() {
		t.Fatalf("attempt %d = %+v err=%v", attempt, a, err)
	}
	if want == nil {
		if a.Outcome.ExitCode != nil {
			t.Fatalf("attempt %d exit_code = %v, want nil", attempt, a.Outcome.ExitCode)
		}
		return
	}
	if a.Outcome.ExitCode == nil || *a.Outcome.ExitCode != *want {
		t.Fatalf("attempt %d exit_code = %v, want %d", attempt, a.Outcome.ExitCode, *want)
	}
}

func TestReadAttemptRejectsInvalidKeysAndMissingStart(t *testing.T) {
	repo := newRepoWithKvasir(t)
	for _, tc := range []struct {
		name    string
		repo    string
		id      string
		attempt int
	}{
		{"empty repo", "", sampleUUID1, 1},
		{"whitespace repo", "  ", sampleUUID1, 1},
		{"uppercase uuid", repo, strings.ToUpper(sampleUUID1), 1},
		{"traversal uuid", repo, "../bad", 1},
		{"attempt zero", repo, sampleUUID1, 0},
		{"attempt negative", repo, sampleUUID1, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := execution.ReadAttempt(tc.repo, tc.id, tc.attempt); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}

	if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); !errors.Is(err, execution.ErrStartNotFound) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing executions dir err = %v, want ErrStartNotFound and os.ErrNotExist", err)
	}

	if err := os.Mkdir(filepath.Join(repo, ".kvasir", "executions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); !errors.Is(err, execution.ErrStartNotFound) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing start err = %v, want ErrStartNotFound and os.ErrNotExist", err)
	}

	// Outcome without start must still fail as missing start.
	if err := os.WriteFile(outcomePath(repo, sampleUUID1, 1), []byte(`{"schema_version":1,"invocation_id":"`+sampleUUID1+`","attempt":1,"finished_at_ns":10,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); !errors.Is(err, execution.ErrStartNotFound) {
		t.Fatalf("outcome without start err = %v, want ErrStartNotFound", err)
	}
}

func TestReadAttemptRejectsBrokenUnsupportedAndMismatchedRecords(t *testing.T) {
	validStart := `{"schema_version":1,"invocation_id":"` + sampleUUID1 + `","attempt":1,"started_at_ns":1000,"family":"gemini","role":"implement","stm":"STM-1","handoff_id":"H-1","round":1,"epoch":1,"requested_model":"m","effort":"e"}`
	validOutcome := `{"schema_version":1,"invocation_id":"` + sampleUUID1 + `","attempt":1,"finished_at_ns":2000,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition"}`

	startCases := map[string]string{
		"truncated json":      `{"schema_version":1`,
		"trailing garbage":    validStart + `{}`,
		"unsupported version": strings.Replace(validStart, `"schema_version":1`, `"schema_version":2`, 1),
		"duplicate key":       strings.Replace(validStart, `"schema_version":1`, `"schema_version":1,"schema_version":1`, 1),
		"extra field":         strings.TrimSuffix(validStart, "}") + `,"extra":"x"}`,
		"null round":          strings.Replace(validStart, `"round":1`, `"round":null`, 1),
		"negative round":      strings.Replace(validStart, `"round":1`, `"round":-1`, 1),
		"zero started_at_ns":  strings.Replace(validStart, `"started_at_ns":1000`, `"started_at_ns":0`, 1),
		"mismatched id":       strings.Replace(validStart, sampleUUID1, sampleUUID2, 1),
		"mismatched attempt":  strings.Replace(validStart, `"attempt":1`, `"attempt":2`, 1),
		"oversized":           `{"schema_version":1,"invocation_id":"` + sampleUUID1 + `","attempt":1,"started_at_ns":1000,"family":"` + strings.Repeat("a", 1<<20+10) + `","role":"implement","stm":"S","handoff_id":"H","round":1,"epoch":1,"requested_model":"m","effort":"e"}`,
	}
	for name, body := range startCases {
		t.Run("start/"+name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			if err := os.Mkdir(filepath.Join(repo, ".kvasir", "executions"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(startPath(repo, sampleUUID1, 1), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); err == nil {
				t.Fatalf("expected error for start/%s", name)
			}
		})
	}

	outcomeCases := map[string]string{
		"truncated json":         `{"schema_version":1`,
		"trailing garbage":       validOutcome + ` 1`,
		"unsupported version":    strings.Replace(validOutcome, `"schema_version":1`, `"schema_version":9`, 1),
		"extra field":            strings.TrimSuffix(validOutcome, "}") + `,"stderr":"boom"}`,
		"string exit_code":       strings.Replace(validOutcome, `"exit_code":0`, `"exit_code":"0"`, 1),
		"negative exit_code":     strings.Replace(validOutcome, `"exit_code":0`, `"exit_code":-1`, 1),
		"unstarted known exit":   strings.Replace(validOutcome, `"started":true`, `"started":false`, 1),
		"null started":           strings.Replace(validOutcome, `"started":true`, `"started":null`, 1),
		"unallowlisted result":   strings.Replace(validOutcome, `"completed_transition"`, `"free_text"`, 1),
		"mismatched id":          strings.Replace(validOutcome, sampleUUID1, sampleUUID2, 1),
		"mismatched attempt":     strings.Replace(validOutcome, `"attempt":1`, `"attempt":3`, 1),
		"fractional exit_code":   strings.Replace(validOutcome, `"exit_code":0`, `"exit_code":0.0`, 1),
		"zero finished_at_ns":    strings.Replace(validOutcome, `"finished_at_ns":2000`, `"finished_at_ns":0`, 1),
		"duplicate result field": strings.Replace(validOutcome, `"result":"completed_transition"`, `"result":"completed_transition","result":"owner_exit_ok"`, 1),
	}
	assertOutcomesRejected(t, outcomeCases)
}

func assertOutcomesRejected(t *testing.T, cases map[string]string) {
	t.Helper()
	for name, body := range cases {
		t.Run("outcome/"+name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			writeSampleStart(t, repo)
			if err := os.WriteFile(outcomePath(repo, sampleUUID1, 1), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); err == nil {
				t.Fatalf("expected error for outcome/%s", name)
			}
			assertSafeLedgerErrContainsNoSecret(t, repo, "outcome/"+name)
		})
	}
}

func TestReadAttemptRejectsSymlinksAndNonRegularFiles(t *testing.T) {
	t.Run("symlinked start file", testReadSymlinkedStart)
	t.Run("symlinked outcome file", testReadSymlinkedOutcome)
	t.Run("symlinked kvasir dir inside repo", testReadSymlinkedKvasirDir)
	t.Run("directory at outcome path", testReadDirAtOutcomePath)
	t.Run("fifo at outcome path", testReadFIFOAtOutcomePath)
}

func testReadFIFOAtOutcomePath(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)
	readFIFO(t, outcomePath(repo, s.InvocationID, s.Attempt), func() error {
		_, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
		return err
	})
}

// readFIFO puts a FIFO at path. Opening one without a writer blocks, so read must refuse it first.
func readFIFO(t *testing.T, path string, read func() error) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- read() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted a fifo")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("read blocked on a fifo")
	}
}

func testReadSymlinkedStart(t *testing.T) {
	repo := newRepoWithKvasir(t)
	outside := t.TempDir()
	s := sampleWorkerStart()
	realFile := filepath.Join(outside, "real.start.json")
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(startPath(repo, s.InvocationID, s.Attempt))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(startPath(repo, s.InvocationID, s.Attempt)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realFile, startPath(repo, s.InvocationID, s.Attempt)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt); err == nil {
		t.Fatal("expected error for symlinked start file")
	}
}

func testReadSymlinkedOutcome(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)
	outside := filepath.Join(t.TempDir(), "real.outcome.json")
	body := `{"schema_version":1,"invocation_id":"` + sampleUUID1 + `","attempt":1,"finished_at_ns":2000,"started":true,"exit_code":0,"session_lost":false,"result":"completed_transition"}`
	if err := os.WriteFile(outside, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, outcomePath(repo, s.InvocationID, s.Attempt)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt); err == nil {
		t.Fatal("expected error for symlinked outcome file")
	}
}

func testReadSymlinkedKvasirDir(t *testing.T) {
	repo := t.TempDir()
	realDir := filepath.Join(repo, "real_kvasir")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real_kvasir", filepath.Join(repo, ".kvasir")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := execution.ReadAttempt(repo, sampleUUID1, 1); err == nil {
		t.Fatal("expected error for symlinked .kvasir dir")
	}
}

func testReadDirAtOutcomePath(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)
	if err := os.Mkdir(outcomePath(repo, s.InvocationID, s.Attempt), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt); err == nil {
		t.Fatal("expected error for directory at outcome path")
	}
}

func TestReadAttemptConcurrentWritesNeverSeePartial(t *testing.T) {
	repo := newRepoWithKvasir(t)
	const count = 20
	done := make(chan struct{})
	readerErr := make(chan error, 1)

	var rwg sync.WaitGroup
	rwg.Go(func() { pollAttempts(repo, count, done, readerErr) })

	var wwg sync.WaitGroup
	for i := range count {
		wwg.Go(func() { writeAttemptPair(t, repo, i) })
	}
	wwg.Wait()
	close(done)
	rwg.Wait()

	select {
	case err := <-readerErr:
		t.Fatal(err)
	default:
	}
}

func TestWriteStartEncodedSizeBoundariesRoundTripOrUnpublished(t *testing.T) {
	const limit = 1 << 20
	// Measure overhead once using an empty Family string so we can hit
	// limit-1, limit, and limit+1 exact encoded byte lengths for every case.
	baseStart := sampleWorkerStart()
	baseStart.Family = ""
	baseRaw, err := json.Marshal(struct {
		SchemaVersion int `json:"schema_version"`
		execution.Start
	}{SchemaVersion: 1, Start: baseStart})
	if err != nil {
		t.Fatalf("marshal base start: %v", err)
	}
	baseLen := len(baseRaw)

	cases := []struct {
		name  string
		unit  string
		width int // JSON-encoded byte width per unit
	}{
		{"plain", "a", 1},
		{"quote", `"`, 2},
		{"backslash", `\`, 2},
		{"control", "\x01", 6},
		{"nul", "\x00", 6},
	}
	for _, tc := range cases {
		for _, target := range []int{limit - 1, limit, limit + 1} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, target), func(t *testing.T) {
				s := buildSizedStart(baseStart, baseLen, tc.unit, tc.width, target)
				assertStartSizeBoundary(t, s, target <= limit)
			})
		}
	}
}

func buildSizedStart(base execution.Start, baseLen int, unit string, width, targetLen int) execution.Start {
	rem := targetLen - baseLen
	count := rem / width
	pad := rem % width
	s := base
	s.Family = strings.Repeat(unit, count) + strings.Repeat("p", pad)
	return s
}

func assertStartSizeBoundary(t *testing.T, s execution.Start, wantOK bool) {
	t.Helper()
	repo := newRepoWithKvasir(t)
	err := execution.WriteStart(repo, s)
	if !wantOK {
		if err == nil {
			t.Fatal("expected oversized WriteStart to be rejected")
		}
		if _, statErr := os.Lstat(startPath(repo, s.InvocationID, s.Attempt)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("oversized WriteStart left final file behind: stat err=%v", statErr)
		}
		if _, statErr := os.Lstat(filepath.Join(repo, ".kvasir", "executions")); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("oversized WriteStart unexpectedly created executions dir: stat err=%v", statErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("expected WriteStart within limit to succeed, got %v", err)
	}
	assertStartRoundTripAndOutcome(t, repo, s)
}

func assertStartRoundTripAndOutcome(t *testing.T, repo string, s execution.Start) {
	t.Helper()
	got, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
	if err != nil {
		t.Fatalf("ReadAttempt failed for accepted WriteStart: %v", err)
	}
	if got.Start != s || got.Outcome != nil {
		t.Fatalf("round-trip mismatch (start equal=%v, outcome=%v)", got.Start == s, got.Outcome)
	}
	o := sampleOutcome()
	o.InvocationID = s.InvocationID
	o.Attempt = s.Attempt
	if err := execution.WriteOutcome(repo, o); err != nil {
		t.Fatalf("WriteOutcome failed for accepted WriteStart: %v", err)
	}
	final, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
	if err != nil || !final.Complete() {
		t.Fatalf("completed attempt unreadable: complete=%v err=%v", final.Complete(), err)
	}
}

func pollAttempts(repo string, count int, done <-chan struct{}, errs chan<- error) {
	for {
		select {
		case <-done:
			return
		default:
		}
		if err := checkAttemptBatch(repo, count); err != nil {
			errs <- err
			return
		}
	}
}

func checkAttemptBatch(repo string, count int) error {
	for i := range count {
		id := fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+1)
		a, err := execution.ReadAttempt(repo, id, 1)
		if errors.Is(err, execution.ErrStartNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("ReadAttempt %s: %w", id, err)
		}
		if a.Start.InvocationID != id || a.Start.Attempt != 1 {
			return fmt.Errorf("mismatched start for %s: %+v", id, a.Start)
		}
		if a.Outcome != nil && (a.Outcome.InvocationID != id || a.Outcome.Attempt != 1) {
			return fmt.Errorf("mismatched outcome for %s: %+v", id, a.Outcome)
		}
	}
	return nil
}

func writeAttemptPair(t *testing.T, repo string, i int) {
	t.Helper()
	s := sampleWorkerStart()
	s.InvocationID = fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+1)
	s.RequestedModel = string(bytes.Repeat([]byte("m"), 2048))
	if err := execution.WriteStart(repo, s); err != nil {
		t.Errorf("WriteStart %d: %v", i, err)
		return
	}
	o := sampleOutcome()
	o.InvocationID = s.InvocationID
	o.ExitCode = new(i)
	if err := execution.WriteOutcome(repo, o); err != nil {
		t.Errorf("WriteOutcome %d: %v", i, err)
	}
}
