package session

// Independent V-2013 review of the H-2002 round 3 execution ledger.
// Fixtures follow internal/session/execution_test.go (newWorkerFixture,
// hookRunner, listExecutionIDs) and gr83_regressions_test.go (seqBus,
// ownerWakeFixture, readLatestDiag). Write failures are induced only by stable
// conflicts (a file or directory occupying a path), never by mode bits, so the
// cases behave the same for ordinary users and UID 0.

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func r3ID(n int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", n, n) }

func r3Repo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".kvasir"), 0o700); err != nil {
		t.Fatal(err)
	}
	return repo
}

func r3ExecDir(repo string) string { return filepath.Join(repo, ".kvasir", "executions") }

func r3StartPath(repo, id string, attempt int) string {
	return filepath.Join(r3ExecDir(repo), fmt.Sprintf("%s-a%d.start.json", id, attempt))
}

func r3OutcomePath(repo, id string, attempt int) string {
	return filepath.Join(r3ExecDir(repo), fmt.Sprintf("%s-a%d.outcome.json", id, attempt))
}

func r3Start(id string, attempt int) execution.Start {
	return execution.Start{
		InvocationID: id, Attempt: attempt, StartedAtNS: 1_790_000_000_000_000_000,
		Family: "claude", Role: "verify", Stm: "STM-9", HandoffID: "V-9", Round: 3, Epoch: 1,
		RequestedModel: "opus", Effort: "high",
	}
}

func r3Outcome(id string, attempt int, exit *int, result string) execution.Outcome {
	return execution.Outcome{
		InvocationID: id, Attempt: attempt, FinishedAtNS: 1_790_000_000_000_000_001,
		Started: true, ExitCode: exit, Result: result,
	}
}

func r3Int(v int) *int { return &v }

func r3AssertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %s to be absent, lstat err=%v", filepath.Base(path), err)
	}
}

// r3AssertNoStrays fails when a temp or unexpected file is left in the ledger.
func r3AssertNoStrays(t *testing.T, repo string) {
	t.Helper()
	entries, err := os.ReadDir(r3ExecDir(repo))
	if err != nil {
		t.Fatalf("read executions dir: %v", err)
	}
	for _, e := range entries {
		n := e.Name()
		published := strings.HasSuffix(n, ".start.json") || strings.HasSuffix(n, ".outcome.json")
		if strings.HasPrefix(n, ".") || !published {
			t.Fatalf("unexpected ledger entry %q", n)
		}
	}
}

type r3Probe struct {
	repo   string
	family string
	next   int
}

// write publishes a start whose Effort carries n plain bytes and reports success.
func (p *r3Probe) write(t *testing.T, n int) (execution.Start, bool) {
	t.Helper()
	p.next++
	s := r3Start(r3ID(p.next), 1)
	s.Family = p.family
	s.Effort = strings.Repeat("x", n)
	if err := execution.WriteStart(p.repo, s); err != nil {
		r3AssertAbsent(t, r3StartPath(p.repo, s.InvocationID, 1))
		return s, false
	}
	return s, true
}

func r3AssertRoundTripAndOutcome(t *testing.T, repo string, s execution.Start) {
	t.Helper()
	got, err := execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
	if err != nil || got.Outcome != nil || got.Complete() || !reflect.DeepEqual(got.Start, s) {
		t.Fatalf("successful WriteStart must round-trip with unknown completion: err=%v equal=%v outcome=%v",
			err, reflect.DeepEqual(got.Start, s), got.Outcome)
	}
	o := r3Outcome(s.InvocationID, s.Attempt, nil, execution.ResultRunnerError)
	o.Started = false
	if err := execution.WriteOutcome(repo, o); err != nil {
		t.Fatalf("successful WriteStart must permit matching WriteOutcome: %v", err)
	}
	got, err = execution.ReadAttempt(repo, s.InvocationID, s.Attempt)
	if err != nil || got.Outcome == nil || !reflect.DeepEqual(*got.Outcome, o) || !reflect.DeepEqual(got.Start, s) {
		t.Fatalf("outcome round-trip failed: err=%v attempt=%+v", err, got)
	}
}

// TestR3EncodedSizeBoundaryRoundTrip finds the largest publishable start
// record (escaped metadata included) and checks it round-trips and accepts an
// outcome, that one more encoded byte is refused before publication, and that
// raw-small but escape-expanded metadata is bounded by its encoded size.
func TestR3EncodedSizeBoundaryRoundTrip(t *testing.T) {
	repo := r3Repo(t)
	escaped := strings.Repeat("\x01\"\\\n\t", 64) + "<>&\u2028é\x7f"
	p := &r3Probe{repo: repo, family: escaped}
	lo, hi := 0, 4<<20
	if _, ok := p.write(t, lo); !ok {
		t.Fatal("ordinary escaped start must be publishable")
	}
	top, ok := p.write(t, hi)
	if ok {
		r3AssertRoundTripAndOutcome(t, repo, top)
		t.Skip("no record size bound up to 4 MiB; round-trip verified")
	}
	for hi-lo > 1 {
		if _, ok := p.write(t, lo+(hi-lo)/2); ok {
			lo += (hi - lo) / 2
		} else {
			hi = lo + (hi-lo)/2
		}
	}
	atLimit, ok := p.write(t, lo)
	if !ok {
		t.Fatalf("largest accepted size %d not reproducible", lo)
	}
	raw, err := os.ReadFile(r3StartPath(repo, atLimit.InvocationID, 1))
	if err != nil || !bytes.Contains(raw, []byte(`\u0001`)) {
		t.Fatalf("published record must hold escaped metadata: err=%v", err)
	}
	t.Logf("largest published start record: %d bytes", len(raw))
	r3AssertRoundTripAndOutcome(t, repo, atLimit)
	if _, ok := p.write(t, lo+1); ok {
		t.Fatalf("one encoded byte over the bound (%d) must be refused", len(raw)+1)
	}
	expanded := r3Start(r3ID(9_999_001), 1)
	expanded.Family = strings.Repeat("\x01", len(raw)/6+1)
	if err := execution.WriteStart(repo, expanded); err == nil {
		t.Fatalf("raw %d bytes expanding past %d encoded bytes must be refused", len(expanded.Family), len(raw))
	}
	r3AssertAbsent(t, r3StartPath(repo, expanded.InvocationID, 1))
	r3AssertNoStrays(t, repo)
}

// TestR3ExtremeValuesAndInvalidUTF8RoundTrip checks numeric extremes, owner
// starts with empty handoff fields, and that every accepted write round-trips.
func TestR3ExtremeValuesAndInvalidUTF8RoundTrip(t *testing.T) {
	repo := r3Repo(t)
	extreme := execution.Start{
		InvocationID: r3ID(1), Attempt: math.MaxInt, StartedAtNS: math.MaxInt64,
		Family: "codex", Role: "owner", Stm: "STM-1", Round: math.MaxInt, Epoch: math.MaxUint64,
	}
	owner := execution.Start{InvocationID: r3ID(2), Attempt: 1, StartedAtNS: 1, Family: "codex", Role: "owner", Stm: "STM-1"}
	badUTF8 := r3Start(r3ID(3), 1)
	badUTF8.RequestedModel = "m\xff\xfe"
	for _, s := range []execution.Start{extreme, owner} {
		if err := execution.WriteStart(repo, s); err != nil {
			t.Fatalf("valid start %s refused: %v", s.InvocationID, err)
		}
		r3AssertRoundTripAndOutcome(t, repo, s)
	}
	// Invalid UTF-8 may be refused, but only before publication.
	if err := execution.WriteStart(repo, badUTF8); err != nil {
		r3AssertAbsent(t, r3StartPath(repo, badUTF8.InvocationID, 1))
	} else {
		r3AssertRoundTripAndOutcome(t, repo, badUTF8)
	}
	exit := r3Int(math.MaxInt32)
	s := r3Start(r3ID(4), 2)
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatal(err)
	}
	o := r3Outcome(s.InvocationID, 2, exit, execution.ResultProviderError)
	o.FinishedAtNS, o.SessionLost = math.MaxInt64, true
	if err := execution.WriteOutcome(repo, o); err != nil {
		t.Fatal(err)
	}
	if got, err := execution.ReadAttempt(repo, s.InvocationID, 2); err != nil || !reflect.DeepEqual(*got.Outcome, o) {
		t.Fatalf("extreme outcome round-trip: err=%v got=%+v", err, got.Outcome)
	}
	r3AssertNoStrays(t, repo)
}

func r3RawObject(t *testing.T, path string) map[string]jsontext.Value {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatalf("record is not a JSON object: %v", err)
	}
	return obj
}

// TestR3OrdinaryV1RecordsAndUnknownExit checks the on-disk v1 shape, that an
// unknown exit is null (never 0), that exit 0 stays distinct, and file modes.
func TestR3OrdinaryV1RecordsAndUnknownExit(t *testing.T) {
	repo := r3Repo(t)
	unknown, zero := r3Start(r3ID(10), 1), r3Start(r3ID(11), 1)
	r3Publish(t, repo, unknown, r3Outcome(unknown.InvocationID, 1, nil, execution.ResultProviderError))
	r3Publish(t, repo, zero, r3Outcome(zero.InvocationID, 1, r3Int(0), execution.ResultIncompleteClaimed))
	so := r3RawObject(t, r3StartPath(repo, unknown.InvocationID, 1))
	oo := r3RawObject(t, r3OutcomePath(repo, unknown.InvocationID, 1))
	if len(so) != 12 || string(so["schema_version"]) != "1" || len(oo) != 8 || string(oo["schema_version"]) != "1" {
		t.Fatalf("unexpected v1 record shape: start=%d fields outcome=%d fields", len(so), len(oo))
	}
	if string(oo["exit_code"]) != "null" {
		t.Fatalf("unknown exit must persist as null, got %s", oo["exit_code"])
	}
	if got := mustReadAttempt(t, repo, unknown.InvocationID, 1); got.Outcome.ExitCode != nil {
		t.Fatalf("unknown exit read back as %d", *got.Outcome.ExitCode)
	}
	if got := mustReadAttempt(t, repo, zero.InvocationID, 1); got.Outcome.ExitCode == nil || *got.Outcome.ExitCode != 0 {
		t.Fatalf("known zero exit must stay 0, got %v", got.Outcome.ExitCode)
	}
	r3AssertModes(t, repo, unknown.InvocationID)
}

func r3Publish(t *testing.T, repo string, s execution.Start, o execution.Outcome) {
	t.Helper()
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatal(err)
	}
	if err := execution.WriteOutcome(repo, o); err != nil {
		t.Fatal(err)
	}
}

func r3AssertModes(t *testing.T, repo, id string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	for path, want := range map[string]fs.FileMode{
		r3ExecDir(repo): 0o700, r3StartPath(repo, id, 1): 0o600, r3OutcomePath(repo, id, 1): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Fatalf("%s mode=%v want %v", filepath.Base(path), info.Mode().Perm(), want)
		}
	}
}

// TestR3OutcomeRequiresMatchingValidStartAndAllowlist covers invalid outcome
// input; none may publish a file.
func TestR3OutcomeRequiresMatchingValidStartAndAllowlist(t *testing.T) {
	repo := r3Repo(t)
	id := r3ID(0xa20)
	if err := execution.WriteOutcome(repo, r3Outcome(id, 1, nil, execution.ResultProviderError)); !errors.Is(err, execution.ErrStartNotFound) {
		t.Fatalf("outcome without executions dir: want ErrStartNotFound, got %v", err)
	}
	if err := execution.WriteStart(repo, r3Start(id, 1)); err != nil {
		t.Fatal(err)
	}
	unstartedExit := r3Outcome(id, 1, r3Int(0), execution.ResultRunnerError)
	unstartedExit.Started = false
	zeroFinish := r3Outcome(id, 1, nil, execution.ResultRunnerError)
	zeroFinish.FinishedAtNS = 0
	cases := map[string]execution.Outcome{
		"other attempt":         r3Outcome(id, 2, nil, execution.ResultProviderError),
		"other invocation":      r3Outcome(r3ID(21), 1, nil, execution.ResultProviderError),
		"exit without start":    unstartedExit,
		"negative exit":         r3Outcome(id, 1, r3Int(-1), execution.ResultProviderError),
		"free text result":      r3Outcome(id, 1, nil, "provider said: token sk-123"),
		"empty result":          r3Outcome(id, 1, nil, ""),
		"case variant result":   r3Outcome(id, 1, nil, "Completed_Transition"),
		"zero finish":           zeroFinish,
		"uppercase invocation":  r3Outcome(strings.ToUpper(id), 1, nil, execution.ResultProviderError),
		"zero attempt":          r3Outcome(id, 0, nil, execution.ResultProviderError),
		"traversal invocation":  r3Outcome("../"+id, 1, nil, execution.ResultProviderError),
		"diagnostic-only label": r3Outcome(id, 1, nil, "session_lost_match"),
	}
	for name, o := range cases {
		if err := execution.WriteOutcome(repo, o); err == nil {
			t.Errorf("%s: WriteOutcome must fail", name)
		}
	}
	r3AssertAbsent(t, r3OutcomePath(repo, id, 1))
	r3AssertAbsent(t, r3OutcomePath(repo, id, 2))
	first := r3Outcome(id, 1, nil, execution.ResultProviderError)
	if err := execution.WriteOutcome(repo, first); err != nil {
		t.Fatal(err)
	}
	if err := execution.WriteOutcome(repo, r3Outcome(id, 1, r3Int(0), execution.ResultCompletedTransition)); !errors.Is(err, execution.ErrOutcomeExists) {
		t.Fatalf("duplicate outcome: want ErrOutcomeExists, got %v", err)
	}
	if got := mustReadAttempt(t, repo, id, 1); !reflect.DeepEqual(*got.Outcome, first) {
		t.Fatalf("first outcome must win, got %+v", got.Outcome)
	}
	r3AssertNoStrays(t, repo)
}

type r3Candidates struct {
	starts   []execution.Start
	outcomes []execution.Outcome
}

func (c r3Candidates) check(a execution.Attempt) error {
	if !containsStart(c.starts, a.Start) {
		return fmt.Errorf("reader saw unpublished start %+v", a.Start)
	}
	if a.Outcome != nil && !containsOutcome(c.outcomes, *a.Outcome) {
		return fmt.Errorf("reader saw unpublished outcome %+v", *a.Outcome)
	}
	return nil
}

func containsStart(list []execution.Start, s execution.Start) bool {
	for _, c := range list {
		if c == s {
			return true
		}
	}
	return false
}

func containsOutcome(list []execution.Outcome, o execution.Outcome) bool {
	for _, c := range list {
		if reflect.DeepEqual(c, o) {
			return true
		}
	}
	return false
}

func r3PollReads(repo, id string, cands r3Candidates, stop <-chan struct{}, errs chan<- error) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		a, err := execution.ReadAttempt(repo, id, 1)
		if errors.Is(err, execution.ErrStartNotFound) {
			continue
		}
		if err == nil {
			err = cands.check(a)
		}
		if err != nil {
			errs <- err
			return
		}
	}
}

func r3RaceWriters(n int, write func(i int) error) []error {
	errs := make([]error, n)
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-gate
			errs[i] = write(i)
		})
	}
	close(gate)
	wg.Wait()
	return errs
}

func r3SingleWinner(t *testing.T, errs []error, lost error) int {
	t.Helper()
	winner := -1
	for i, err := range errs {
		switch {
		case err == nil && winner < 0:
			winner = i
		case err == nil:
			t.Fatalf("two concurrent writers both published (%d and %d)", winner, i)
		case !errors.Is(err, lost):
			t.Fatalf("writer %d: want %v, got %v", i, lost, err)
		}
	}
	if winner < 0 {
		t.Fatal("no concurrent writer published")
	}
	return winner
}

// TestR3ConcurrentDuplicatesAndPartialReads races duplicate writers of each
// record kind against readers that must only ever see complete published data.
func TestR3ConcurrentDuplicatesAndPartialReads(t *testing.T) {
	repo := r3Repo(t)
	id := r3ID(30)
	const writers = 12
	var cands r3Candidates
	for i := range writers {
		s := r3Start(id, 1)
		s.Effort = fmt.Sprintf("e%02d", i) + strings.Repeat("p", 64<<10)
		cands.starts = append(cands.starts, s)
		cands.outcomes = append(cands.outcomes, r3Outcome(id, 1, r3Int(i), execution.ResultProviderError))
	}
	stop := make(chan struct{})
	readErrs := make(chan error, 8)
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() { r3PollReads(repo, id, cands, stop, readErrs) })
	}
	sw := r3SingleWinner(t, r3RaceWriters(writers, func(i int) error { return execution.WriteStart(repo, cands.starts[i]) }), execution.ErrStartExists)
	ow := r3SingleWinner(t, r3RaceWriters(writers, func(i int) error { return execution.WriteOutcome(repo, cands.outcomes[i]) }), execution.ErrOutcomeExists)
	close(stop)
	readers.Wait()
	close(readErrs)
	for err := range readErrs {
		t.Fatalf("concurrent reader: %v", err)
	}
	got := mustReadAttempt(t, repo, id, 1)
	if got.Start != cands.starts[sw] || !reflect.DeepEqual(*got.Outcome, cands.outcomes[ow]) {
		t.Fatal("final records must equal the single winning writers")
	}
	r3AssertNoStrays(t, repo)
}

type r3Valid struct {
	id      string
	start   []byte
	outcome []byte
}

func r3ValidRecords(t *testing.T) r3Valid {
	t.Helper()
	repo := r3Repo(t)
	id := r3ID(40)
	if err := execution.WriteStart(repo, r3Start(id, 1)); err != nil {
		t.Fatal(err)
	}
	if err := execution.WriteOutcome(repo, r3Outcome(id, 1, r3Int(0), execution.ResultCompletedTransition)); err != nil {
		t.Fatal(err)
	}
	v := r3Valid{id: id}
	var err error
	if v.start, err = os.ReadFile(r3StartPath(repo, id, 1)); err != nil {
		t.Fatal(err)
	}
	if v.outcome, err = os.ReadFile(r3OutcomePath(repo, id, 1)); err != nil {
		t.Fatal(err)
	}
	return v
}

// r3Mutate returns data with key set to raw JSON (or removed when raw == "").
func r3Mutate(t *testing.T, data []byte, key, raw string) []byte {
	t.Helper()
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatal(err)
	}
	if _, ok := obj[key]; !ok && raw == "" {
		return nil // deleting an absent member is not a mutation
	}
	if raw == "" {
		delete(obj, key)
	} else {
		obj[key] = jsontext.Value(raw)
	}
	out, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func r3ByteCases(t *testing.T, valid []byte, otherID string) map[string][]byte {
	t.Helper()
	return map[string][]byte{
		"empty":           {},
		"truncated":       valid[:len(valid)/2],
		"trailing object": append(bytes.Clone(valid), "{}"...),
		"trailing junk":   append(bytes.Clone(valid), 'x'),
		"array":           append(append([]byte("["), valid...), ']'),
		"duplicate key":   bytes.Replace(valid, []byte("{"), []byte(`{"attempt":1,`), 1),
		"null":            []byte("null"),
		"extra field":     r3Mutate(t, valid, "note", `"free text"`),
		"missing result":  r3Mutate(t, valid, "result", ""),
		"missing effort":  r3Mutate(t, valid, "effort", ""),
		"schema 2":        r3Mutate(t, valid, "schema_version", "2"),
		"schema 0":        r3Mutate(t, valid, "schema_version", "0"),
		"attempt string":  r3Mutate(t, valid, "attempt", `"1"`),
		"attempt float":   r3Mutate(t, valid, "attempt", "1.5"),
		"attempt key":     r3Mutate(t, valid, "attempt", "2"),
		"invocation key":  r3Mutate(t, valid, "invocation_id", `"`+otherID+`"`),
		"exit string":     r3Mutate(t, valid, "exit_code", `"0"`),
		"exit negative":   r3Mutate(t, valid, "exit_code", "-1"),
		"started string":  r3Mutate(t, valid, "started", `"true"`),
		"unstarted exit":  r3Mutate(t, valid, "started", "false"),
		"bad result":      r3Mutate(t, valid, "result", `"ok"`),
		"zero timestamp":  r3Mutate(t, valid, "started_at_ns", "0"),
		"negative round":  r3Mutate(t, valid, "round", "-1"),
		"negative epoch":  r3Mutate(t, valid, "epoch", "-1"),
		"family null":     r3Mutate(t, valid, "family", "null"),
		"zero finish":     r3Mutate(t, valid, "finished_at_ns", "0"),
		"lone surrogate":  r3RawReplace(valid, `"STM-9"`, `"\ud800"`),
		"oversized":       append(bytes.Clone(valid), bytes.Repeat([]byte(" "), 2<<20)...),
		"schema as float": r3Mutate(t, valid, "schema_version", "1.0"),
	}
}

// r3RawReplace edits encoded bytes directly for values json.Marshal refuses.
func r3RawReplace(data []byte, old, repl string) []byte {
	if !bytes.Contains(data, []byte(old)) {
		return nil
	}
	return bytes.Replace(data, []byte(old), []byte(repl), 1)
}

func r3SeedLedger(t *testing.T, id string, start, outcome []byte) string {
	t.Helper()
	repo := r3Repo(t)
	if err := os.Mkdir(r3ExecDir(repo), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r3StartPath(repo, id, 1), start, 0o600); err != nil {
		t.Fatal(err)
	}
	if outcome != nil {
		if err := os.WriteFile(r3OutcomePath(repo, id, 1), outcome, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

// TestR3ReaderRejectsMalformedStartRecords: every malformed or mismatched start
// must fail ReadAttempt and block a matching WriteOutcome. Mutations that do
// not touch a start member (for example "result") still change field count.
func TestR3ReaderRejectsMalformedStartRecords(t *testing.T) {
	v := r3ValidRecords(t)
	for name, data := range r3ByteCases(t, v.start, r3ID(41)) {
		t.Run(name, func(t *testing.T) {
			if data == nil {
				t.Skip("mutation does not apply to start records")
			}
			repo := r3SeedLedger(t, v.id, data, nil)
			if _, err := execution.ReadAttempt(repo, v.id, 1); err == nil {
				t.Fatal("ReadAttempt accepted a malformed start record")
			}
			if err := execution.WriteOutcome(repo, r3Outcome(v.id, 1, nil, execution.ResultProviderError)); err == nil {
				t.Fatal("WriteOutcome accepted a malformed start record")
			}
			r3AssertAbsent(t, r3OutcomePath(repo, v.id, 1))
		})
	}
}

// TestR3ReaderRejectsMalformedOutcomeRecords: a broken outcome is an error,
// never silently treated as unknown completion.
func TestR3ReaderRejectsMalformedOutcomeRecords(t *testing.T) {
	v := r3ValidRecords(t)
	for name, data := range r3ByteCases(t, v.outcome, r3ID(41)) {
		t.Run(name, func(t *testing.T) {
			if data == nil {
				t.Skip("mutation does not apply to outcome records")
			}
			repo := r3SeedLedger(t, v.id, v.start, data)
			if a, err := execution.ReadAttempt(repo, v.id, 1); err == nil {
				t.Fatalf("ReadAttempt accepted a malformed outcome record: %+v", a.Outcome)
			}
		})
	}
	if _, err := execution.ReadAttempt(r3SeedLedger(t, v.id, v.start, v.outcome), v.id, 1); err != nil {
		t.Fatalf("control: valid records must read: %v", err)
	}
}

func r3Symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
}

// TestR3ReaderRejectsNonRegularAndSymlinkEscapes uses only path conflicts and
// symlinks; each case first holds valid records reachable through the link.
func TestR3ReaderRejectsNonRegularAndSymlinkEscapes(t *testing.T) {
	v := r3ValidRecords(t)
	cases := map[string]func(t *testing.T, repo string){
		"start is directory": func(t *testing.T, repo string) {
			r3Replace(t, r3StartPath(repo, v.id, 1), func(p string) error { return os.Mkdir(p, 0o700) })
		},
		"outcome is directory": func(t *testing.T, repo string) {
			r3Replace(t, r3OutcomePath(repo, v.id, 1), func(p string) error { return os.Mkdir(p, 0o700) })
		},
		"start symlink to sibling": func(t *testing.T, repo string) {
			r3Replace(t, r3StartPath(repo, v.id, 1), func(p string) error {
				return r3CopyThenLink(t, v.start, filepath.Join(r3ExecDir(repo), "copy.json"), p)
			})
		},
		"outcome symlink outside": func(t *testing.T, repo string) {
			r3Replace(t, r3OutcomePath(repo, v.id, 1), func(p string) error {
				return r3CopyThenLink(t, v.outcome, filepath.Join(t.TempDir(), "o.json"), p)
			})
		},
		"executions dir symlink": func(t *testing.T, repo string) {
			ext := r3SeedLedger(t, v.id, v.start, v.outcome)
			r3Replace(t, r3ExecDir(repo), func(p string) error { r3Symlink(t, r3ExecDir(ext), p); return nil })
		},
		"kvasir dir symlink": func(t *testing.T, repo string) {
			ext := r3SeedLedger(t, v.id, v.start, v.outcome)
			r3Replace(t, filepath.Join(repo, ".kvasir"), func(p string) error {
				r3Symlink(t, filepath.Join(ext, ".kvasir"), p)
				return nil
			})
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			repo := r3SeedLedger(t, v.id, v.start, v.outcome)
			mutate(t, repo)
			if a, err := execution.ReadAttempt(repo, v.id, 1); err == nil {
				t.Fatalf("ReadAttempt followed a non-regular or symlinked record: %+v", a)
			}
		})
	}
}

func r3Replace(t *testing.T, path string, create func(string) error) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := create(path); err != nil {
		t.Fatal(err)
	}
}

func r3CopyThenLink(t *testing.T, data []byte, target, link string) error {
	t.Helper()
	if err := os.WriteFile(target, data, 0o600); err != nil {
		return err
	}
	r3Symlink(t, target, link)
	return nil
}

// TestR3InvalidKeysRejectedByReaderAndWriters checks key validation on every
// public entry point and that nothing is created for invalid input.
func TestR3InvalidKeysRejectedByReaderAndWriters(t *testing.T) {
	repo := r3Repo(t)
	valid := r3ID(0xabc50)
	type key struct {
		repo, id string
		attempt  int
	}
	keys := map[string]key{
		"empty repo":      {"", valid, 1},
		"blank repo":      {"  ", valid, 1},
		"empty id":        {repo, "", 1},
		"uppercase id":    {repo, strings.ToUpper(valid), 1},
		"uuid v1":         {repo, strings.Replace(valid, "-4000-", "-1000-", 1), 1},
		"bad variant":     {repo, strings.Replace(valid, "-8000-", "-c000-", 1), 1},
		"traversal id":    {repo, "../../" + valid[6:], 1},
		"separator id":    {repo, valid[:8] + "/" + valid[9:], 1},
		"zero attempt":    {repo, valid, 0},
		"negative":        {repo, valid, -1},
		"missing kvasir":  {t.TempDir(), valid, 1},
		"braced id":       {repo, "{" + valid[1:35] + "}", 1},
		"trailing nul id": {repo, valid[:35] + "\x00", 1},
	}
	for name, k := range keys {
		if _, err := execution.ReadAttempt(k.repo, k.id, k.attempt); err == nil {
			t.Errorf("%s: ReadAttempt must fail", name)
		}
		s := r3Start(k.id, k.attempt)
		if err := execution.WriteStart(k.repo, s); err == nil {
			t.Errorf("%s: WriteStart must fail", name)
		}
		if err := execution.WriteOutcome(k.repo, r3Outcome(k.id, k.attempt, nil, execution.ResultRunnerError)); err == nil {
			t.Errorf("%s: WriteOutcome must fail", name)
		}
	}
	if _, err := os.Lstat(r3ExecDir(repo)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("invalid input must not create the ledger, lstat=%v", err)
	}
	if _, err := execution.ReadAttempt(repo, valid, 1); !errors.Is(err, execution.ErrStartNotFound) {
		t.Fatalf("valid key without records: want ErrStartNotFound, got %v", err)
	}
}

// TestR3AttemptsSurviveDiagnosticsRotationWithoutPruning runs a real worker
// wake, rotates diagnostics past their cap, adds many independent attempts,
// and checks every ledger record stays readable and stable across reads.
func TestR3AttemptsSurviveDiagnosticsRotationWithoutPruning(t *testing.T) {
	ad, sb, reg := newWorkerFixture(t, "gemini")
	sb.snaps = []bus.Snapshot{sb.snap, r3HandoffSnap(sb.snap, "H-A", 2, model.HandoffDelivered)}
	ad.runner = &hookRunner{}
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); err != nil {
		t.Fatalf("HandleWake: %v", err)
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 {
		t.Fatalf("want one invocation, got %v", ids)
	}
	before := mustReadAttempt(t, ad.primaryRepo, ids[0], 1)
	origDiag := filepath.Join(reg.DiagnosticsDir(), ids[0]+"-a1.json")
	r3RotateDiagnostics(t, reg, origDiag)
	r3WriteAndReadMany(t, ad.primaryRepo, 100)
	for range 3 {
		if again := mustReadAttempt(t, ad.primaryRepo, ids[0], 1); !reflect.DeepEqual(again, before) {
			t.Fatalf("repeated read changed after rotation: %+v vs %+v", again, before)
		}
	}
}

// r3RotateDiagnostics ages the original diagnostic and writes past the cap so
// rotation deterministically removes it.
func r3RotateDiagnostics(t *testing.T, reg *Registry, origDiag string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(origDiag, old, old); err != nil {
		t.Fatalf("original diagnostic missing: %v", err)
	}
	for i := range maxDiagnosticFiles + 6 {
		if _, err := reg.writeDiagnostic(AttemptDiagnostic{InvocationID: r3ID(1000 + i), Attempt: 1}); err != nil {
			t.Fatal(err)
		}
	}
	r3AssertAbsent(t, origDiag)
}

func r3WriteAndReadMany(t *testing.T, repo string, n int) {
	t.Helper()
	for i := range n {
		if err := execution.WriteStart(repo, r3Start(r3ID(2000+i), 1+i%3)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range n {
		mustReadAttempt(t, repo, r3ID(2000+i), 1+i%3)
	}
}

func r3AssertBusUntouched(t *testing.T, sb *seqBus) {
	t.Helper()
	if sb.claims != 0 || len(sb.releases) != 0 {
		t.Fatalf("owner path must not touch bus claims: claims=%d releases=%v", sb.claims, sb.releases)
	}
}

// r3AssertOutcome checks a recorded outcome; wantExit < 0 means unknown (nil).
func r3AssertOutcome(t *testing.T, o *execution.Outcome, lost bool, wantExit int, result string) {
	t.Helper()
	if o == nil || o.SessionLost != lost || o.Result != result {
		t.Fatalf("outcome = %+v, want lost=%v result=%s", o, lost, result)
	}
	switch {
	case wantExit < 0 && o.ExitCode != nil:
		t.Fatalf("unknown exit recorded as %d", *o.ExitCode)
	case wantExit >= 0 && (o.ExitCode == nil || *o.ExitCode != wantExit):
		t.Fatalf("exit_code = %v, want %d", o.ExitCode, wantExit)
	}
}

func r3HandoffSnap(base bus.Snapshot, id model.HandoffID, epoch model.ClaimEpoch, status model.HandoffStatus) bus.Snapshot {
	s := base
	s.Handoffs = []model.Handoff{{ID: id, Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: epoch, Status: status}}
	if status == model.HandoffClaimed {
		s.Handoffs[0].ClaimedBy = famPtr("gemini")
	}
	return s
}

type r3Live struct {
	id      string
	attempt execution.Attempt
	err     error
}

func (l *r3Live) capture(repo string) {
	entries, err := os.ReadDir(r3ExecDir(repo))
	if err != nil || len(entries) != 1 {
		l.err = errors.Join(fmt.Errorf("want exactly one live start before outcome, entries=%d", len(entries)), err)
		return
	}
	l.id, _, _ = strings.Cut(entries[0].Name(), "-a1.start.json")
	l.attempt, l.err = execution.ReadAttempt(repo, l.id, 1)
}

func (l *r3Live) assertUnknown(t *testing.T) {
	t.Helper()
	if l.err != nil || l.attempt.Outcome != nil || l.attempt.Complete() {
		t.Fatalf("live start must be readable with unknown completion: err=%v attempt=%+v", l.err, l.attempt)
	}
}

func r3AssertNoSecrets(t *testing.T, repo string, secrets ...string) {
	t.Helper()
	entries, err := os.ReadDir(r3ExecDir(repo))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(r3ExecDir(repo), e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secrets {
			if bytes.Contains(data, []byte(s)) {
				t.Fatalf("%s leaks %q", e.Name(), s)
			}
		}
	}
}

func r3AssertMatchesDiag(t *testing.T, reg *Registry, a execution.Attempt) {
	t.Helper()
	d, _ := readLatestDiag(t, reg)
	got := [8]any{a.Start.InvocationID, a.Start.Role, a.Start.HandoffID, a.Start.Round, a.Start.Epoch, a.Start.RequestedModel, a.Start.Effort, a.Outcome.Result}
	want := [8]any{d.InvocationID, string(d.Role), string(d.HandoffID), d.Round, uint64(d.Epoch), d.Model, d.Effort, d.BusOutcome}
	if got != want {
		t.Fatalf("ledger %v disagrees with diagnostic %v", got, want)
	}
}

// TestR3WorkerSwitchedClaimRecordsActualHandoffAndZeroExitIsNotProgress: the
// wake names H-A, KV-12 claim returns H-B. The live start must name H-B with
// its round/epoch and launch metadata; a zero exit while still claimed is an
// incomplete turn, not bus progress.
func TestR3WorkerSwitchedClaimRecordsActualHandoffAndZeroExitIsNotProgress(t *testing.T) {
	ad, sb, reg := newWorkerFixture(t, "gemini")
	sb.claimRet = model.Handoff{ID: "H-B", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 5}
	claimedB := r3HandoffSnap(sb.snap, "H-B", 5, model.HandoffClaimed)
	sb.snaps = []bus.Snapshot{sb.snap, claimedB, claimedB}
	var live r3Live
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		live.capture(ad.primaryRepo)
		return ExecResult{
			Started: true,
			Stdout:  []byte(`{"session_id":"sid-secret-r3","cost_usd":1.25}`),
			Stderr:  []byte("token=sk-r3-secret"),
		}
	}}
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A", Kind: model.KindImplement, Round: 1}
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("zero exit while still claimed must be ErrIncompleteTurn, got %v", err)
	}
	live.assertUnknown(t)
	s := live.attempt.Start
	if got, want := [8]any{s.Family, s.Role, s.Stm, s.HandoffID, s.Round, s.Epoch, s.RequestedModel, s.Effort},
		[8]any{"gemini", "implement", "STM-1", "H-B", 1, uint64(5), "test-model", "high"}; got != want {
		t.Fatalf("live start = %v, want %v", got, want)
	}
	final := mustReadAttempt(t, ad.primaryRepo, live.id, 1)
	o := final.Outcome
	if o == nil || !o.Started || o.ExitCode == nil || *o.ExitCode != 0 || o.Result != execution.ResultIncompleteClaimed || o.SessionLost {
		t.Fatalf("want started exit 0 with incomplete_claimed, got %+v", o)
	}
	r3AssertMatchesDiag(t, reg, final)
	r3AssertNoSecrets(t, ad.primaryRepo, "sid-secret-r3", "sk-r3-secret", "cost", "do H-B", ad.primaryRepo, "KVASIR_", "--")
	if len(sb.releases) != 0 {
		t.Fatalf("started provider must not release the claim, releases=%v", sb.releases)
	}
}

// TestR3UnstartedProcessNeverRecordsZeroExit: a runner reporting no started
// process and no error must record an unknown exit, whatever the bus says.
func TestR3UnstartedProcessNeverRecordsZeroExit(t *testing.T) {
	ad, sb, _ := newWorkerFixture(t, "gemini")
	sb.snaps = []bus.Snapshot{sb.snap, r3HandoffSnap(sb.snap, "H-A", 2, model.HandoffDelivered)}
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult { return ExecResult{} }}
	ev := watch.WakeEvent{Type: watch.WakeReady, Family: "gemini", Stm: "STM-1", HandoffID: "H-A"}
	if err := ad.HandleWake(t.Context(), ev); err != nil {
		t.Fatalf("HandleWake: %v", err)
	}
	ids := listExecutionIDs(t, ad.primaryRepo)
	if len(ids) != 1 {
		t.Fatalf("want one invocation, got %v", ids)
	}
	o := mustReadAttempt(t, ad.primaryRepo, ids[0], 1).Outcome
	if o == nil || o.Started || o.ExitCode != nil || o.Result != execution.ResultCompletedTransition {
		t.Fatalf("unstarted process must record started=false and nil exit, got %+v", o)
	}
}

func r3OwnerAdapter(t *testing.T, snaps ...bus.Snapshot) (*WorkerAdapter, *seqBus, *Registry) {
	t.Helper()
	sb := &seqBus{
		fakeBus: fakeBus{cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{
			"gemini": {MaxWIP: 1, Tiers: map[string]model.TierConfig{"2": {Model: "owner-r3", Effort: "low"}}},
		}}, snap: snaps[0]},
		snaps: snaps,
	}
	ad, _, reg := setupAdapter(t, &sb.fakeBus, &fakeRunner{}, "gemini")
	ad.bus = sb
	return ad, sb, reg
}

// TestR3OwnerWakesWithOmittedFieldsRecordDiagnosticTuple runs owner wakes
// whose events omit handoff, round and epoch. The ledger must agree with the
// diagnostic tuple and record an exit 0 that the bus post-check rejects.
func TestR3OwnerWakesWithOmittedFieldsRecordDiagnosticTuple(t *testing.T) {
	for _, typ := range []watch.WakeType{watch.WakeLandReady, watch.WakeFailedLand, watch.WakeFailedSettle, watch.WakeDLQ, watch.WakeDelivered} {
		t.Run(string(typ), func(t *testing.T) {
			ev, pre := ownerWakeFixture(typ)
			_, post := ownerWakeFixture(typ)
			post.Bus.Seq++
			ad, sb, reg := r3OwnerAdapter(t, pre, pre, post)
			var live r3Live
			hr := &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
				live.capture(ad.primaryRepo)
				return ExecResult{Started: true}
			}}
			ad.runner = hr
			if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteOwnerDecision) || hr.calls != 1 {
				t.Fatalf("want one launch and ErrIncompleteOwnerDecision, got calls=%d err=%v", hr.calls, err)
			}
			live.assertUnknown(t)
			r3AssertOwnerAttempt(t, ad.primaryRepo, reg, live.id, ev)
			r3AssertBusUntouched(t, sb)
		})
	}
}

func r3AssertOwnerAttempt(t *testing.T, repo string, reg *Registry, id string, ev watch.WakeEvent) {
	t.Helper()
	a := mustReadAttempt(t, repo, id, 1)
	got := [6]string{a.Start.Role, a.Start.Family, a.Start.Stm, a.Start.HandoffID, a.Start.RequestedModel, a.Start.Effort}
	want := [6]string{"owner", "gemini", string(ev.Stm), string(ev.HandoffID), "owner-r3", "low"}
	if got != want {
		t.Fatalf("owner start = %v, want %v", got, want)
	}
	// Exit 0 stays distinct from the failed owner decision check.
	r3AssertOutcome(t, a.Outcome, false, 0, execution.ResultIncompleteOwnerDecision)
	r3AssertMatchesDiag(t, reg, a)
	assertSessionAndSlotReleased(t, reg, "gemini")
}

// TestR3OwnerStartConflictPreventsLaunch blocks the ledger directory with a
// regular file. The owner must not launch, must release session and capacity,
// and must not touch bus claims.
func TestR3OwnerStartConflictPreventsLaunch(t *testing.T) {
	ev, pre := ownerWakeFixture(watch.WakeLandReady)
	ad, sb, reg := r3OwnerAdapter(t, pre)
	hr := &hookRunner{}
	ad.runner = hr
	if err := os.WriteFile(r3ExecDir(ad.primaryRepo), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := ad.HandleWake(t.Context(), ev)
	if err == nil || !strings.Contains(err.Error(), "persist execution start") {
		t.Fatalf("want actionable start persistence error, got %v", err)
	}
	if hr.calls != 0 {
		t.Fatalf("start failure must not launch, calls=%d", hr.calls)
	}
	r3AssertBusUntouched(t, sb)
	assertSessionAndSlotReleased(t, reg, "gemini")
}

// TestR3OwnerRebuildAttempt2StartConflictPreventsSecondLaunch occupies the
// attempt-2 start path during attempt 1. The rebuild must not launch, attempt
// 1 keeps its session-loss outcome, and resources are released.
func TestR3OwnerRebuildAttempt2StartConflictPreventsSecondLaunch(t *testing.T) {
	pre := settledReviewSnap(model.ModeCruise, model.VerdictReject, true)
	ad, sb, reg := r3OwnerAdapter(t, pre)
	seedPriorSession(t, ad, reg, RoleOwner, "STM-0776", "", "old-owner-r3")
	exit3 := exitCodeErr(t, 3)
	var live r3Live
	hr := &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		live.capture(ad.primaryRepo)
		if err := os.Mkdir(r3StartPath(ad.primaryRepo, live.id, 2), 0o700); err != nil {
			live.err = err
		}
		return ExecResult{Started: true, Stderr: []byte("error: conversation \"old-owner-r3\" not found\n"), Err: exit3}
	}}
	ad.runner = hr
	err := ad.HandleWake(t.Context(), settledReviewEvent())
	if !errors.Is(err, execution.ErrStartExists) || hr.calls != 1 {
		t.Fatalf("attempt-2 start conflict must stop the rebuild: calls=%d err=%v", hr.calls, err)
	}
	live.assertUnknown(t)
	r3AssertOutcome(t, mustReadAttempt(t, ad.primaryRepo, live.id, 1).Outcome, true, 3, execution.ResultSessionLostRebuilding)
	if _, err := execution.ReadAttempt(ad.primaryRepo, live.id, 2); err == nil {
		t.Fatal("occupied attempt-2 start path must not read as a valid attempt")
	}
	r3AssertBusUntouched(t, sb)
	assertSessionAndSlotReleased(t, reg, "gemini")
}

// TestR3OwnerOutcomeConflictPreservesResult occupies the outcome path with a
// directory. The original post-check error, diagnostic and release survive.
func TestR3OwnerOutcomeConflictPreservesResult(t *testing.T) {
	ev, pre := ownerWakeFixture(watch.WakeLandReady)
	_, post := ownerWakeFixture(watch.WakeLandReady)
	post.Bus.Seq++
	ad, sb, reg := r3OwnerAdapter(t, pre, pre, post)
	var warn bytes.Buffer
	ad.logger = &warn
	var live r3Live
	ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
		live.capture(ad.primaryRepo)
		if err := os.Mkdir(r3OutcomePath(ad.primaryRepo, live.id, 1), 0o700); err != nil {
			live.err = err
		}
		return ExecResult{Started: true, Stdout: []byte("prompt echo: secret-owner-prompt")}
	}}
	if err := ad.HandleWake(t.Context(), ev); !errors.Is(err, ErrIncompleteOwnerDecision) {
		t.Fatalf("original owner result must be preserved, got %v", err)
	}
	live.assertUnknown(t)
	if !strings.Contains(warn.String(), "failed to write execution outcome") || strings.Contains(warn.String(), "secret-owner-prompt") {
		t.Fatalf("want one safe outcome warning, got %q", warn.String())
	}
	if d, _ := readLatestDiag(t, reg); d.BusOutcome != execution.ResultIncompleteOwnerDecision || d.InvocationID != live.id {
		t.Fatalf("diagnostic must be unaffected: %+v", d)
	}
	if info, err := os.Lstat(r3OutcomePath(ad.primaryRepo, live.id, 1)); err != nil || !info.IsDir() {
		t.Fatalf("conflicting path must not be replaced: info=%v err=%v", info, err)
	}
	r3AssertBusUntouched(t, sb)
	assertSessionAndSlotReleased(t, reg, "gemini")
}
