package execution_test

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
)

var expectedOutcomeJSONKeys = []string{
	"attempt",
	"exit_code",
	"finished_at_ns",
	"invocation_id",
	"result",
	"schema_version",
	"session_lost",
	"started",
}

func intPtr(v int) *int { return &v }

func outcomePath(repo, id string, attempt int) string {
	return filepath.Join(repo, ".kvasir", "executions", fmt.Sprintf("%s-a%d.outcome.json", id, attempt))
}

func sampleOutcome() execution.Outcome {
	return execution.Outcome{
		InvocationID: sampleUUID1,
		Attempt:      1,
		FinishedAtNS: sampleWorkerStart().StartedAtNS + 5000,
		Started:      true,
		ExitCode:     intPtr(0),
		SessionLost:  false,
		Result:       execution.ResultCompletedTransition,
	}
}

func writeSampleStart(t *testing.T, repo string) execution.Start {
	t.Helper()
	s := sampleWorkerStart()
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatalf("WriteStart: %v", err)
	}
	return s
}

func assertExactOutcomeJSONKeys(t *testing.T, data []byte) map[string]jsontext.Value {
	t.Helper()
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatalf("unmarshal outcome JSON: %v (raw=%q)", err, data)
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, expectedOutcomeJSONKeys) {
		t.Fatalf("outcome JSON keys = %v, want %v", keys, expectedOutcomeJSONKeys)
	}
	return obj
}

func TestOutcomeStructExactFields(t *testing.T) {
	want := []string{
		"InvocationID",
		"Attempt",
		"FinishedAtNS",
		"Started",
		"ExitCode",
		"SessionLost",
		"Result",
	}
	rt := reflect.TypeFor[execution.Outcome]()
	if rt.NumField() != len(want) {
		t.Fatalf("Outcome has %d fields, want %d", rt.NumField(), len(want))
	}
	for i, name := range want {
		if rt.Field(i).Name != name {
			t.Errorf("field[%d] = %q, want %q", i, rt.Field(i).Name, name)
		}
	}
}

func TestWriteOutcomeSchemaNullExitAndPermissions(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := writeSampleStart(t, repo)

	o := sampleOutcome()
	o.ExitCode = nil
	if err := execution.WriteOutcome(repo, o); err != nil {
		t.Fatalf("WriteOutcome: %v", err)
	}

	path := outcomePath(repo, s.InvocationID, s.Attempt)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read outcome file: %v", err)
	}
	obj := assertExactOutcomeJSONKeys(t, data)
	if string(obj["schema_version"]) != "1" {
		t.Fatalf("schema_version = %s, want 1", obj["schema_version"])
	}
	if string(obj["exit_code"]) != "null" {
		t.Fatalf("exit_code = %s, want null for unknown", obj["exit_code"])
	}
	var decoded execution.Outcome
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal Outcome: %v", err)
	}
	if decoded.ExitCode != nil || decoded.Result != o.Result || decoded.Started != o.Started {
		t.Fatalf("decoded Outcome = %+v, want %+v", decoded, o)
	}
	assertNoTempFiles(t, repo)
	assertPrivateModes(t, repo, path)
}

func TestWriteOutcomePreservesExplicitZeroAndNonZeroExit(t *testing.T) {
	repo := newRepoWithKvasir(t)
	for i, code := range []int{0, 1, 7, 137} {
		s := sampleWorkerStart()
		s.InvocationID = fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+1)
		if err := execution.WriteStart(repo, s); err != nil {
			t.Fatalf("WriteStart %d: %v", code, err)
		}
		o := sampleOutcome()
		o.InvocationID = s.InvocationID
		o.ExitCode = intPtr(code)
		if err := execution.WriteOutcome(repo, o); err != nil {
			t.Fatalf("WriteOutcome %d: %v", code, err)
		}
		data, err := os.ReadFile(outcomePath(repo, s.InvocationID, s.Attempt))
		if err != nil {
			t.Fatalf("read outcome %d: %v", code, err)
		}
		obj := assertExactOutcomeJSONKeys(t, data)
		if string(obj["exit_code"]) != strconv.Itoa(code) {
			t.Fatalf("exit_code = %s, want %d", obj["exit_code"], code)
		}
	}
}

func TestWriteOutcomeAllowsAllBoundedResults(t *testing.T) {
	repo := newRepoWithKvasir(t)
	results := []string{
		execution.ResultCompletedTransition,
		execution.ResultIncompleteClaimed,
		execution.ResultIncompleteOwnerDecision,
		execution.ResultOwnerError,
		execution.ResultOwnerExitOK,
		execution.ResultOwnerPostCheckFailed,
		execution.ResultPostCheckFailed,
		execution.ResultProviderError,
		execution.ResultRunnerError,
		execution.ResultSessionLostRebuilding,
	}
	for i, res := range results {
		s := sampleWorkerStart()
		s.InvocationID = fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+100)
		if err := execution.WriteStart(repo, s); err != nil {
			t.Fatalf("WriteStart %s: %v", res, err)
		}
		o := sampleOutcome()
		o.InvocationID = s.InvocationID
		o.Result = res
		o.SessionLost = res == execution.ResultSessionLostRebuilding
		if err := execution.WriteOutcome(repo, o); err != nil {
			t.Fatalf("WriteOutcome %s: %v", res, err)
		}
	}
}

func TestWriteOutcomeRequiresValidMatchingStart(t *testing.T) {
	t.Run("missing executions dir", testOutcomeMissingExecutionsDir)
	t.Run("missing start file", testOutcomeMissingStartFile)
	t.Run("corrupt start file", testOutcomeCorruptStartFile)
	t.Run("mismatched start key", testOutcomeMismatchedStartKey)
}

func testOutcomeMissingExecutionsDir(t *testing.T) {
	repo := newRepoWithKvasir(t)
	err := execution.WriteOutcome(repo, sampleOutcome())
	if !errors.Is(err, execution.ErrStartNotFound) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want ErrStartNotFound and os.ErrNotExist", err)
	}
	if _, statErr := os.Stat(filepath.Join(repo, ".kvasir", "executions")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("executions dir unexpectedly created: %v", statErr)
	}
}

func testOutcomeMissingStartFile(t *testing.T) {
	repo := newRepoWithKvasir(t)
	if err := os.Mkdir(filepath.Join(repo, ".kvasir", "executions"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := execution.WriteOutcome(repo, sampleOutcome())
	if !errors.Is(err, execution.ErrStartNotFound) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want ErrStartNotFound and os.ErrNotExist", err)
	}
}

func testOutcomeCorruptStartFile(t *testing.T) {
	repo := newRepoWithKvasir(t)
	if err := os.Mkdir(filepath.Join(repo, ".kvasir", "executions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(startPath(repo, sampleUUID1, 1), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := execution.WriteOutcome(repo, sampleOutcome()); err == nil {
		t.Fatal("expected error for corrupt start")
	}
	if _, statErr := os.Stat(outcomePath(repo, sampleUUID1, 1)); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("outcome file unexpectedly written: %v", statErr)
	}
}

func testOutcomeMismatchedStartKey(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := sampleWorkerStart()
	s.InvocationID = sampleUUID2
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(startPath(repo, s.InvocationID, s.Attempt))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(startPath(repo, sampleUUID1, 1), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := execution.WriteOutcome(repo, sampleOutcome()); err == nil {
		t.Fatal("expected error for mismatched start key")
	}
}

func TestWriteOutcomeRejectsDuplicateWithoutOverwrite(t *testing.T) {
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)
	first := sampleOutcome()
	if err := execution.WriteOutcome(repo, first); err != nil {
		t.Fatalf("first WriteOutcome: %v", err)
	}
	path := outcomePath(repo, first.InvocationID, first.Attempt)
	wantBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	second := first
	second.Result = execution.ResultProviderError
	second.ExitCode = intPtr(2)
	second.FinishedAtNS += 999
	err = execution.WriteOutcome(repo, second)
	if !errors.Is(err, execution.ErrOutcomeExists) || !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate err = %v, want ErrOutcomeExists and os.ErrExist", err)
	}
	gotBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("outcome overwritten:\ngot:  %s\nwant: %s", gotBytes, wantBytes)
	}
	assertNoTempFiles(t, repo)
}

func TestWriteOutcomeConcurrentWritersSingleWinner(t *testing.T) {
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)
	const writers = 24
	gate := make(chan struct{})
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			o := sampleOutcome()
			o.ExitCode = intPtr(i)
			o.FinishedAtNS += int64(i)
			<-gate
			errs[i] = execution.WriteOutcome(repo, o)
		})
	}
	close(gate)
	wg.Wait()

	winner := assertSingleOutcomeWinner(t, errs)
	data, err := os.ReadFile(outcomePath(repo, sampleUUID1, 1))
	if err != nil {
		t.Fatal(err)
	}
	assertExactOutcomeJSONKeys(t, data)
	var got execution.Outcome
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.ExitCode == nil || *got.ExitCode != winner {
		t.Fatalf("winning exit_code = %v, want %d", got.ExitCode, winner)
	}
	assertNoTempFiles(t, repo)
}

func assertSingleOutcomeWinner(t *testing.T, errs []error) int {
	t.Helper()
	winners := 0
	winnerIdx := -1
	for i, err := range errs {
		if err == nil {
			winners++
			winnerIdx = i
			continue
		}
		if !errors.Is(err, execution.ErrOutcomeExists) || !errors.Is(err, os.ErrExist) {
			t.Errorf("loser[%d] err = %v, want ErrOutcomeExists and os.ErrExist", i, err)
		}
	}
	if winners != 1 {
		t.Fatalf("winners = %d, want 1", winners)
	}
	return winnerIdx
}

func TestWriteOutcomeRejectsInvalidInputs(t *testing.T) {
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)

	cases := []struct {
		name   string
		repo   string
		mutate func(*execution.Outcome)
	}{
		{"empty repo", "", nil},
		{"whitespace repo", "  ", nil},
		{"empty uuid", repo, func(o *execution.Outcome) { o.InvocationID = "" }},
		{"uppercase uuid", repo, func(o *execution.Outcome) { o.InvocationID = strings.ToUpper(sampleUUID1) }},
		{"traversal uuid", repo, func(o *execution.Outcome) { o.InvocationID = "../escape" }},
		{"attempt zero", repo, func(o *execution.Outcome) { o.Attempt = 0 }},
		{"attempt negative", repo, func(o *execution.Outcome) { o.Attempt = -1 }},
		{"finished_at_ns zero", repo, func(o *execution.Outcome) { o.FinishedAtNS = 0 }},
		{"finished_at_ns negative", repo, func(o *execution.Outcome) { o.FinishedAtNS = -10 }},
		{"unstarted with zero exit", repo, func(o *execution.Outcome) { o.Started = false; o.ExitCode = intPtr(0) }},
		{"unstarted with nonzero exit", repo, func(o *execution.Outcome) { o.Started = false; o.ExitCode = intPtr(1) }},
		{"negative exit code", repo, func(o *execution.Outcome) { o.ExitCode = intPtr(-1) }},
		{"empty result", repo, func(o *execution.Outcome) { o.Result = "" }},
		{"free text result", repo, func(o *execution.Outcome) { o.Result = "exit status 1" }},
		{"secret result", repo, func(o *execution.Outcome) { o.Result = "sk-secret123456" }},
		{"unknown code", repo, func(o *execution.Outcome) { o.Result = "arbitrary_status" }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := sampleOutcome()
			if tc.mutate != nil {
				tc.mutate(&o)
			}
			if err := execution.WriteOutcome(tc.repo, o); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
	if _, err := os.Stat(outcomePath(repo, sampleUUID1, 1)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("outcome file unexpectedly created on invalid input: %v", err)
	}
}

func TestWriteOutcomeRejectsSymlinkAndReadOnly(t *testing.T) {
	t.Run("symlink at final path", testOutcomeSymlinkFinalPath)
	t.Run("read-only executions dir", testOutcomeReadOnlyExecDir)
	t.Run("tightens loose preexisting dir", testOutcomeTightensLooseDir)
}

func testOutcomeSymlinkFinalPath(t *testing.T) {
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)
	outside := filepath.Join(t.TempDir(), "keep.json")
	if err := os.WriteFile(outside, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, outcomePath(repo, sampleUUID1, 1)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	err := execution.WriteOutcome(repo, sampleOutcome())
	if !errors.Is(err, execution.ErrOutcomeExists) || !errors.Is(err, os.ErrExist) {
		t.Fatalf("err = %v, want ErrOutcomeExists and os.ErrExist", err)
	}
	got, _ := os.ReadFile(outside)
	if string(got) != "original" {
		t.Fatalf("outside file changed: %q", got)
	}
}

func testOutcomeReadOnlyExecDir(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("POSIX non-root permission enforcement required")
	}
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)
	execDir := filepath.Join(repo, ".kvasir", "executions")
	if err := os.Chmod(execDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(execDir, 0o700) })
	if err := execution.WriteOutcome(repo, sampleOutcome()); err == nil {
		t.Fatal("expected error in read-only executions dir")
	}
	assertNoTempFiles(t, repo)
}

func testOutcomeTightensLooseDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not meaningful on Windows")
	}
	repo := newRepoWithKvasir(t)
	writeSampleStart(t, repo)
	execDir := filepath.Join(repo, ".kvasir", "executions")
	if err := os.Chmod(execDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := execution.WriteOutcome(repo, sampleOutcome()); err != nil {
		t.Fatalf("WriteOutcome: %v", err)
	}
	assertMode(t, execDir, 0o700)
}
