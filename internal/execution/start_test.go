package execution_test

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/execution"
)

const (
	sampleUUID1 = "550e8400-e29b-41d4-a716-446655440000"
	sampleUUID2 = "6ba7b810-9dad-41d1-80b4-00c04fd430c8"
)

var expectedJSONKeys = []string{
	"attempt",
	"effort",
	"epoch",
	"family",
	"handoff_id",
	"invocation_id",
	"requested_model",
	"role",
	"round",
	"schema_version",
	"started_at_ns",
	"stm",
}

func newRepoWithKvasir(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".kvasir"), 0o700); err != nil {
		t.Fatalf("create .kvasir: %v", err)
	}
	return repo
}

func sampleWorkerStart() execution.Start {
	return execution.Start{
		InvocationID:   sampleUUID1,
		Attempt:        1,
		StartedAtNS:    time.Date(2026, 12, 21, 17, 0, 0, 123456789, time.UTC).UnixNano(),
		Family:         "gemini",
		Role:           "implement",
		Stm:            "STM-2001",
		HandoffID:      "H-2001",
		Round:          1,
		Epoch:          1,
		RequestedModel: "gemini-2.5-pro",
		Effort:         "high",
	}
}

func startPath(repo, id string, attempt int) string {
	return filepath.Join(repo, ".kvasir", "executions", fmt.Sprintf("%s-a%d.start.json", id, attempt))
}

func assertExactJSONKeys(t *testing.T, data []byte, want []string) map[string]jsontext.Value {
	t.Helper()
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatalf("unmarshal JSON object: %v (raw=%q)", err, data)
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, want) {
		t.Fatalf("JSON keys = %v, want %v", keys, want)
	}
	return obj
}

func assertNoTempFiles(t *testing.T, repo string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(repo, ".kvasir", "executions"))
	if err != nil {
		t.Fatalf("ReadDir executions: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("leftover temp file %q", e.Name())
		}
	}
}

func TestRecordStructExactFields(t *testing.T) {
	for rt, want := range map[reflect.Type][]string{
		reflect.TypeFor[execution.Start](): {
			"InvocationID", "Attempt", "StartedAtNS", "Family", "Role", "Stm", "HandoffID", "Round", "Epoch", "RequestedModel", "Effort",
		},
		reflect.TypeFor[execution.Outcome](): {"InvocationID", "Attempt", "FinishedAtNS", "Started", "ExitCode", "SessionLost", "Result"},
	} {
		var got []string
		for field := range rt.Fields() {
			got = append(got, field.Name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s has fields %v, want %v", rt, got, want)
		}
	}
}

func TestWriteStartPersistsSchemaAndPermissions(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := sampleWorkerStart()
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatalf("WriteStart: %v", err)
	}

	path := startPath(repo, s.InvocationID, s.Attempt)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read start file: %v", err)
	}
	obj := assertExactJSONKeys(t, data, expectedJSONKeys)
	if string(obj["schema_version"]) != "1" {
		t.Fatalf("schema_version = %s, want 1", obj["schema_version"])
	}
	if string(obj["requested_model"]) != fmt.Sprintf("%q", s.RequestedModel) {
		t.Fatalf("requested_model = %s, want %q", obj["requested_model"], s.RequestedModel)
	}
	if string(obj["started_at_ns"]) != strconv.FormatInt(s.StartedAtNS, 10) {
		t.Fatalf("started_at_ns = %s, want %d", obj["started_at_ns"], s.StartedAtNS)
	}

	var decoded execution.Start
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal Start: %v", err)
	}
	if decoded != s {
		t.Fatalf("decoded Start = %+v, want %+v", decoded, s)
	}
	assertNoTempFiles(t, repo)
	assertPrivateModes(t, repo, path)
}

func assertPrivateModes(t *testing.T, repo, filePath string) {
	t.Helper()
	assertMode(t, filepath.Join(repo, ".kvasir", "executions"), 0o700)
	assertMode(t, filePath, 0o600)
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("mode(%s) = %o, want %o", path, got, want)
	}
}

func TestWriteStartAllowsZeroHandoffFieldsForOwner(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := execution.Start{
		InvocationID: sampleUUID1,
		Attempt:      1,
		StartedAtNS:  1000,
		Family:       "codex",
		Role:         "owner",
		Stm:          "STM-2001",
	}
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatalf("WriteStart owner: %v", err)
	}
	data, err := os.ReadFile(startPath(repo, s.InvocationID, s.Attempt))
	if err != nil {
		t.Fatalf("read owner start: %v", err)
	}
	obj := assertExactJSONKeys(t, data, expectedJSONKeys)
	if string(obj["schema_version"]) != "1" || string(obj["handoff_id"]) != `""` || string(obj["round"]) != "0" || string(obj["epoch"]) != "0" {
		t.Fatalf("unexpected owner record: %v", obj)
	}
	var decoded execution.Start
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal owner Start: %v", err)
	}
	if decoded != s {
		t.Fatalf("decoded = %+v, want %+v", decoded, s)
	}
}

func TestWriteStartDistinguishesAttemptsAndNeverPrunes(t *testing.T) {
	repo := newRepoWithKvasir(t)
	for _, attempt := range []int{1, 2, 10} {
		s := sampleWorkerStart()
		s.Attempt = attempt
		s.StartedAtNS += int64(attempt)
		if err := execution.WriteStart(repo, s); err != nil {
			t.Fatalf("WriteStart attempt %d: %v", attempt, err)
		}
	}
	// Write more than the diagnostics retention limit (64) to verify no pruning.
	for i := range 70 {
		s := sampleWorkerStart()
		s.InvocationID = fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+1)
		s.Attempt = 1
		if err := execution.WriteStart(repo, s); err != nil {
			t.Fatalf("WriteStart %d: %v", i, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(repo, ".kvasir", "executions"))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 73 {
		t.Fatalf("got %d files, want 73 (no pruning)", len(entries))
	}
}

func TestWriteStartRejectsDuplicateWithoutOverwrite(t *testing.T) {
	repo := newRepoWithKvasir(t)
	first := sampleWorkerStart()
	if err := execution.WriteStart(repo, first); err != nil {
		t.Fatalf("first WriteStart: %v", err)
	}
	path := startPath(repo, first.InvocationID, first.Attempt)
	wantBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read first: %v", err)
	}

	second := first
	second.Family = "claude"
	second.RequestedModel = "opus"
	second.StartedAtNS += 999
	err = execution.WriteStart(repo, second)
	if !errors.Is(err, execution.ErrStartExists) || !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate WriteStart err = %v, want ErrStartExists and os.ErrExist", err)
	}
	gotBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after duplicate: %v", err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("existing record changed:\ngot:  %s\nwant: %s", gotBytes, wantBytes)
	}
	assertNoTempFiles(t, repo)
}

func TestWriteStartConcurrentWritersSingleWinner(t *testing.T) {
	repo := newRepoWithKvasir(t)
	const writers = 24
	gate := make(chan struct{})
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			s := sampleWorkerStart()
			s.Family = fmt.Sprintf("family-%02d", idx)
			s.StartedAtNS += int64(idx)
			<-gate
			errs[idx] = execution.WriteStart(repo, s)
		}(i)
	}
	close(gate)
	wg.Wait()

	winnerIdx := assertSingleWinner(t, errs, execution.ErrStartExists)
	data, err := os.ReadFile(startPath(repo, sampleUUID1, 1))
	if err != nil {
		t.Fatalf("read winning file: %v", err)
	}
	assertExactJSONKeys(t, data, expectedJSONKeys)
	var got execution.Start
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal winning file: %v", err)
	}
	wantFamily := fmt.Sprintf("family-%02d", winnerIdx)
	if got.Family != wantFamily {
		t.Fatalf("winning family = %q, want %q", got.Family, wantFamily)
	}
	assertNoTempFiles(t, repo)
}

// assertSingleWinner wants one nil error and returns its index. Every other error must match exists.
func assertSingleWinner(t *testing.T, errs []error, exists error) int {
	t.Helper()
	winner := slices.Index(errs, nil)
	for i, err := range errs {
		if i != winner && (!errors.Is(err, exists) || !errors.Is(err, os.ErrExist)) {
			t.Errorf("writer %d err = %v, want one winner and otherwise %v", i, err, exists)
		}
	}
	if winner < 0 {
		t.Fatal("no writer won")
	}
	return winner
}

func assertUnchanged(t *testing.T, label string, before, after map[string]string) {
	t.Helper()
	if !maps.Equal(before, after) {
		t.Fatalf("%s changed:\nbefore=%v\nafter=%v", label, before, after)
	}
}

func TestWriteStartConcurrentReaderNeverSeesPartial(t *testing.T) {
	repo := newRepoWithKvasir(t)
	const count = 20
	done := make(chan struct{})
	readerErrs := make(chan error, 1)

	var rwg sync.WaitGroup
	rwg.Add(1)
	go func() {
		defer rwg.Done()
		pollStartFiles(repo, count, done, readerErrs)
	}()

	var wwg sync.WaitGroup
	for i := range count {
		wwg.Add(1)
		go func(idx int) {
			defer wwg.Done()
			s := sampleWorkerStart()
			s.InvocationID = fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", idx+1)
			if err := execution.WriteStart(repo, s); err != nil {
				t.Errorf("WriteStart %d: %v", idx, err)
			}
		}(i)
	}
	wwg.Wait()
	close(done)
	rwg.Wait()

	select {
	case err := <-readerErrs:
		t.Fatal(err)
	default:
	}
}

func pollStartFiles(repo string, count int, done <-chan struct{}, errs chan<- error) {
	for {
		select {
		case <-done:
			return
		default:
		}
		if err := checkVisibleStartFiles(repo, count); err != nil {
			errs <- err
			return
		}
	}
}

func checkVisibleStartFiles(repo string, count int) error {
	for i := range count {
		id := fmt.Sprintf("550e8400-e29b-41d4-a716-%012x", i+1)
		data, err := os.ReadFile(startPath(repo, id, 1))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", id, err)
		}
		var got execution.Start
		if err := json.Unmarshal(data, &got); err != nil {
			return fmt.Errorf("partial or corrupt %s: %q: %w", id, data, err)
		}
		if got.InvocationID != id || got.Attempt != 1 {
			return fmt.Errorf("mismatched %s: got id=%q attempt=%d in %q", id, got.InvocationID, got.Attempt, data)
		}
	}
	return nil
}

func TestWriteStartTightensLoosePreexistingDirPerm(t *testing.T) {
	repo := newRepoWithKvasir(t)
	execDir := filepath.Join(repo, ".kvasir", "executions")
	if err := os.Mkdir(execDir, 0o755); err != nil {
		t.Fatalf("pre-create executions dir: %v", err)
	}
	if err := execution.WriteStart(repo, sampleWorkerStart()); err != nil {
		t.Fatalf("WriteStart: %v", err)
	}
	info, err := os.Stat(execDir)
	if err != nil {
		t.Fatalf("stat executions dir: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("executions dir mode = %o, want 700", got)
	}
}

func TestWriteStartRejectsInvalidInputs(t *testing.T) {
	repo := newRepoWithKvasir(t)
	missingKvasirRepo := t.TempDir()
	fileKvasirRepo := t.TempDir()
	if err := os.WriteFile(filepath.Join(fileKvasirRepo, ".kvasir"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write .kvasir file: %v", err)
	}

	cases := []struct {
		name   string
		repo   string
		mutate func(*execution.Start)
	}{
		{"empty repo", "", nil},
		{"whitespace repo", "   ", nil},
		{"missing .kvasir", missingKvasirRepo, nil},
		{".kvasir is file", fileKvasirRepo, nil},
		{"empty uuid", repo, func(s *execution.Start) { s.InvocationID = "" }},
		{"uppercase uuid", repo, func(s *execution.Start) { s.InvocationID = strings.ToUpper(sampleUUID1) }},
		{"uuid v1", repo, func(s *execution.Start) { s.InvocationID = "550e8400-e29b-11d4-a716-446655440000" }},
		{"uuid v3", repo, func(s *execution.Start) { s.InvocationID = "550e8400-e29b-31d4-a716-446655440000" }},
		{"uuid v5", repo, func(s *execution.Start) { s.InvocationID = "550e8400-e29b-51d4-a716-446655440000" }},
		{"bad variant 7", repo, func(s *execution.Start) { s.InvocationID = "550e8400-e29b-41d4-7716-446655440000" }},
		{"bad variant c", repo, func(s *execution.Start) { s.InvocationID = "550e8400-e29b-41d4-c716-446655440000" }},
		{"bad variant 0", repo, func(s *execution.Start) { s.InvocationID = "550e8400-e29b-41d4-0716-446655440000" }},
		{"missing hyphen", repo, func(s *execution.Start) { s.InvocationID = "550e8400e29b-41d4-a716-4466554400000" }},
		{"short uuid", repo, func(s *execution.Start) { s.InvocationID = sampleUUID1[:35] }},
		{"trailing newline", repo, func(s *execution.Start) { s.InvocationID = sampleUUID1 + "\n" }},
		{"path traversal", repo, func(s *execution.Start) { s.InvocationID = "../escape" }},
		{"slash in uuid", repo, func(s *execution.Start) { s.InvocationID = "550e8400/e29b-41d4-a716-446655440000" }},
		{"backslash in uuid", repo, func(s *execution.Start) { s.InvocationID = "550e8400\\e29b-41d4-a716-446655440000" }},
		{"nul in uuid", repo, func(s *execution.Start) { s.InvocationID = "550e8400\x00e29b-41d4-a716-446655440000" }},
		{"non-hex char", repo, func(s *execution.Start) { s.InvocationID = "550e8400-e29b-41d4-a716-44665544000g" }},
		{"attempt zero", repo, func(s *execution.Start) { s.Attempt = 0 }},
		{"attempt negative", repo, func(s *execution.Start) { s.Attempt = -1 }},
		{"started_at_ns zero", repo, func(s *execution.Start) { s.StartedAtNS = 0 }},
		{"started_at_ns negative", repo, func(s *execution.Start) { s.StartedAtNS = -5 }},
		{"round negative", repo, func(s *execution.Start) { s.Round = -1 }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := sampleWorkerStart()
			if tc.mutate != nil {
				tc.mutate(&s)
			}
			if err := execution.WriteStart(tc.repo, s); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}

	if _, err := os.Stat(filepath.Join(missingKvasirRepo, ".kvasir")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf(".kvasir was unexpectedly created in missingKvasirRepo: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".kvasir", "executions")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("executions dir was unexpectedly created on invalid inputs: err=%v", err)
	}
}

func TestWriteStartRejectsSymlinkedExecutionsDirOutside(t *testing.T) {
	repo := newRepoWithKvasir(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(repo, ".kvasir", "executions")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := execution.WriteStart(repo, sampleWorkerStart()); err == nil {
		t.Fatal("expected error for symlinked executions dir pointing outside")
	}
	assertEmptyDir(t, outside)
}

func TestWriteStartRejectsDanglingSymlinkedExecutionsDir(t *testing.T) {
	repo := newRepoWithKvasir(t)
	outsideTarget := filepath.Join(t.TempDir(), "missing-target")
	if err := os.Symlink(outsideTarget, filepath.Join(repo, ".kvasir", "executions")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := execution.WriteStart(repo, sampleWorkerStart()); err == nil {
		t.Fatal("expected error for dangling symlinked executions dir")
	}
	if _, err := os.Stat(outsideTarget); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("dangling target unexpectedly created: err=%v", err)
	}
}

func TestWriteStartRejectsSymlinkedExecutionsDirInside(t *testing.T) {
	repo := newRepoWithKvasir(t)
	inside := filepath.Join(repo, ".kvasir", "other")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatalf("mkdir inside: %v", err)
	}
	if err := os.Symlink("other", filepath.Join(repo, ".kvasir", "executions")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := execution.WriteStart(repo, sampleWorkerStart()); err == nil {
		t.Fatal("expected error for symlinked executions dir pointing inside")
	}
	assertEmptyDir(t, inside)
}

func TestWriteStartRejectsSymlinkedKvasirOutside(t *testing.T) {
	repo := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(repo, ".kvasir")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := execution.WriteStart(repo, sampleWorkerStart()); err == nil {
		t.Fatal("expected error for symlinked .kvasir pointing outside")
	}
	assertEmptyDir(t, outside)
}

func TestWriteStartRejectsNonDirExecutions(t *testing.T) {
	repo := newRepoWithKvasir(t)
	if err := os.WriteFile(filepath.Join(repo, ".kvasir", "executions"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write executions file: %v", err)
	}
	if err := execution.WriteStart(repo, sampleWorkerStart()); err == nil {
		t.Fatal("expected error when executions is a regular file")
	}
}

func TestWriteStartRejectsExistingSymlinkAtFinalPath(t *testing.T) {
	repo := newRepoWithKvasir(t)
	if err := os.Mkdir(filepath.Join(repo, ".kvasir", "executions"), 0o700); err != nil {
		t.Fatalf("mkdir executions: %v", err)
	}
	outsideFile := filepath.Join(t.TempDir(), "keep.json")
	if err := os.WriteFile(outsideFile, []byte("original"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	s := sampleWorkerStart()
	s.InvocationID = sampleUUID2
	if err := os.Symlink(outsideFile, startPath(repo, s.InvocationID, s.Attempt)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	err := execution.WriteStart(repo, s)
	if !errors.Is(err, execution.ErrStartExists) || !errors.Is(err, os.ErrExist) {
		t.Fatalf("symlink collision err = %v, want ErrStartExists and os.ErrExist", err)
	}
	if got, readErr := os.ReadFile(outsideFile); readErr != nil || string(got) != "original" {
		t.Fatalf("outside target modified: %q err=%v", got, readErr)
	}
	assertNoTempFiles(t, repo)
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir %s: %v", dir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("unexpected writes in %s: %v", dir, entries)
	}
}

func TestWriteStartReadOnlyExecutionsDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("POSIX non-root permission enforcement required")
	}
	repo := newRepoWithKvasir(t)
	execDir := filepath.Join(repo, ".kvasir", "executions")
	if err := os.Mkdir(execDir, 0o555); err != nil {
		t.Fatalf("mkdir read-only executions: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(execDir, 0o700) })

	if err := execution.WriteStart(repo, sampleWorkerStart()); err == nil {
		t.Fatal("expected error writing into read-only executions dir")
	}
}
