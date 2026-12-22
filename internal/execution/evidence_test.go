package execution_test

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
)

const (
	evTestID          = "0f8fad5b-d9cb-469f-a165-70867728950e"
	evTestCommit40    = "0123456789abcdef0123456789abcdef01234567"
	evTestCommit64    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	evTestCmdSHA256   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	evTestOutSHA256   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	evTestErrSHA256   = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	evSecretSentinel  = "sk-supersecretvalue9876543210"
	evHelperRepoEnv   = "KVASIR_EV_HELPER_REPO"
	evHelperFamilyEnv = "KVASIR_EV_HELPER_FAMILY"
	evHelperPrefix    = "EVRESULT="
)

type evDiskEnvelope struct {
	SchemaVersion int    `json:"schema_version"`
	ID            string `json:"id"`
	Stm           string `json:"stm"`
	HandoffID     string `json:"handoff_id"`
	Family        string `json:"family"`
	Commit        string `json:"commit"`
	CommandSHA256 string `json:"command_sha256"`
	StdoutSHA256  string `json:"stdout_sha256"`
	StderrSHA256  string `json:"stderr_sha256"`
	Result        string `json:"result"`
	Round         int    `json:"round"`
	Epoch         uint64 `json:"epoch"`
	StartedAtNS   int64  `json:"started_at_ns"`
	FinishedAtNS  int64  `json:"finished_at_ns"`
	ExitCode      *int   `json:"exit_code"`
	StdoutBytes   int64  `json:"stdout_bytes"`
	StderrBytes   int64  `json:"stderr_bytes"`
}

func evDir(repo string) string {
	return filepath.Join(repo, ".kvasir", "evidence")
}

func evPath(repo, id string) string {
	return filepath.Join(evDir(repo), id+".json")
}

func evValidReceipt() execution.CheckReceipt {
	return execution.CheckReceipt{
		ID:            evTestID,
		Stm:           "STM-4001",
		HandoffID:     "H-4001",
		Family:        "gemini",
		Commit:        evTestCommit40,
		CommandSHA256: evTestCmdSHA256,
		StdoutSHA256:  evTestOutSHA256,
		StderrSHA256:  evTestErrSHA256,
		Result:        execution.CheckResultPassed,
		Round:         1,
		Epoch:         1,
		StartedAtNS:   1_797_895_555_000_000_000,
		FinishedAtNS:  1_797_895_556_000_000_000,
		ExitCode:      new(0),
		StdoutBytes:   123,
		StderrBytes:   0,
	}
}

func evValidDiskJSON() string {
	return `{"schema_version":1,"id":"` + evTestID + `","stm":"STM-4001","handoff_id":"H-4001","family":"gemini","commit":"` + evTestCommit40 + `","command_sha256":"` + evTestCmdSHA256 + `","stdout_sha256":"` + evTestOutSHA256 + `","stderr_sha256":"` + evTestErrSHA256 + `","result":"passed","round":1,"epoch":1,"started_at_ns":100,"finished_at_ns":200,"exit_code":0,"stdout_bytes":10,"stderr_bytes":0}`
}

func evSeedFile(t *testing.T, id string, data []byte) string {
	t.Helper()
	repo := newRepoWithKvasir(t)
	if err := os.MkdirAll(evDir(repo), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evPath(repo, id), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return repo
}

func evEqualReceipts(a, b execution.CheckReceipt) bool {
	if (a.ExitCode == nil) != (b.ExitCode == nil) {
		return false
	}
	if a.ExitCode != nil && *a.ExitCode != *b.ExitCode {
		return false
	}
	a.ExitCode, b.ExitCode = nil, nil
	return a == b
}

func evAssertOnlyFiles(t *testing.T, repo string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(evDir(repo))
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("evidence entries = %v, want %v", got, want)
	}
}

func evDecodeEnvelope(t *testing.T, data []byte) evDiskEnvelope {
	t.Helper()
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	v, err := dec.ReadValue()
	if err != nil || v.Kind() != '{' {
		t.Fatalf("expected single json object, got kind=%v err=%v", v.Kind(), err)
	}
	if _, err := dec.ReadValue(); !errors.Is(err, io.EOF) {
		t.Fatalf("unexpected trailing data: %v", err)
	}
	var members map[string]jsontext.Value
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatal(err)
	}
	if len(members) != 17 {
		t.Fatalf("disk envelope field count = %d, want 17", len(members))
	}
	var env evDiskEnvelope
	if err := json.Unmarshal(data, &env, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("strict envelope decode: %v", err)
	}
	return env
}

func evAssertNoLeak(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	msg := err.Error()
	for _, s := range secrets {
		if s != "" && strings.Contains(msg, s) {
			t.Fatalf("error leaked raw input %q in %q", s, msg)
		}
	}
}

func TestCheckReceiptStructContract(t *testing.T) {
	want := []struct {
		name string
		typ  string
		tag  string
	}{
		{"ID", "string", "id"},
		{"Stm", "string", "stm"},
		{"HandoffID", "string", "handoff_id"},
		{"Family", "string", "family"},
		{"Commit", "string", "commit"},
		{"CommandSHA256", "string", "command_sha256"},
		{"StdoutSHA256", "string", "stdout_sha256"},
		{"StderrSHA256", "string", "stderr_sha256"},
		{"Result", "string", "result"},
		{"Round", "int", "round"},
		{"Epoch", "uint64", "epoch"},
		{"StartedAtNS", "int64", "started_at_ns"},
		{"FinishedAtNS", "int64", "finished_at_ns"},
		{"ExitCode", "*int", "exit_code"},
		{"StdoutBytes", "int64", "stdout_bytes"},
		{"StderrBytes", "int64", "stderr_bytes"},
	}
	rt := reflect.TypeFor[execution.CheckReceipt]()
	if rt.NumField() != len(want) {
		t.Fatalf("CheckReceipt field count = %d, want %d", rt.NumField(), len(want))
	}
	for _, w := range want {
		f, ok := rt.FieldByName(w.name)
		if !ok {
			t.Fatalf("missing field %s", w.name)
		}
		if got := f.Type.String(); got != w.typ {
			t.Fatalf("field %s type = %s, want %s", w.name, got, w.typ)
		}
		if got := f.Tag.Get("json"); got != w.tag {
			t.Fatalf("field %s json tag = %q, want %q", w.name, got, w.tag)
		}
	}
}

func TestNewCheckIDIsCanonicalUniqueUUIDv4(t *testing.T) {
	seen := make(map[string]struct{}, 64)
	for range 64 {
		id, err := execution.NewCheckID()
		if err != nil {
			t.Fatalf("NewCheckID: %v", err)
		}
		assertCanonicalUUIDv4(t, id)
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate UUID v4 generated: %q", id)
		}
		seen[id] = struct{}{}
	}
}

func assertCanonicalUUIDv4(t *testing.T, id string) {
	t.Helper()
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[14] != '4' || id[18] != '-' || id[23] != '-' {
		t.Fatalf("non-canonical UUID v4: %q", id)
	}
	if !strings.ContainsRune("89ab", rune(id[19])) || id != strings.ToLower(id) {
		t.Fatalf("invalid UUID v4 variant or case: %q", id)
	}
}

func TestWriteAndReadCheckReceiptRoundTripAndDiskSchema(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*execution.CheckReceipt)
	}{
		{
			name: "sha1 commit passed exit 0",
			mutate: func(r *execution.CheckReceipt) {
				r.Commit = evTestCommit40
				r.Result = execution.CheckResultPassed
				r.ExitCode = new(0)
			},
		},
		{
			name: "sha256 commit failed max boundaries",
			mutate: func(r *execution.CheckReceipt) {
				r.Commit = evTestCommit64
				r.Result = execution.CheckResultFailed
				r.ExitCode = new(math.MaxInt)
				r.Round = math.MaxInt
				r.Epoch = math.MaxUint64
				r.StartedAtNS = math.MaxInt64
				r.FinishedAtNS = math.MaxInt64
				r.StdoutBytes = math.MaxInt64
				r.StderrBytes = math.MaxInt64
				r.Stm = strings.Repeat("s", 64)
				r.HandoffID = strings.Repeat("h", 64)
				r.Family = strings.Repeat("f", 64)
			},
		},
		{
			name: "canceled nil exit",
			mutate: func(r *execution.CheckReceipt) {
				r.Result = execution.CheckResultCanceled
				r.ExitCode = nil
				r.FinishedAtNS = r.StartedAtNS
				r.StdoutBytes = 0
				r.StderrBytes = 0
			},
		},
		{
			name: "timed_out nil exit",
			mutate: func(r *execution.CheckReceipt) {
				r.Result = execution.CheckResultTimedOut
				r.ExitCode = nil
			},
		},
		{
			name: "error nil exit",
			mutate: func(r *execution.CheckReceipt) {
				r.Result = execution.CheckResultError
				r.ExitCode = nil
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newRepoWithKvasir(t)
			want := evValidReceipt()
			tc.mutate(&want)
			if err := execution.WriteCheckReceipt(repo, want); err != nil {
				t.Fatalf("WriteCheckReceipt: %v", err)
			}
			evAssertOnlyFiles(t, repo, want.ID+".json")

			data, err := os.ReadFile(evPath(repo, want.ID))
			if err != nil {
				t.Fatal(err)
			}
			env := evDecodeEnvelope(t, data)
			if env.SchemaVersion != 1 {
				t.Fatalf("schema_version = %d, want 1", env.SchemaVersion)
			}
			assertPrivatePerm(t, evDir(repo), 0o700)
			assertPrivatePerm(t, evPath(repo, want.ID), 0o600)

			got, err := execution.ReadCheckReceipt(repo, want.ID)
			if err != nil {
				t.Fatalf("ReadCheckReceipt: %v", err)
			}
			if !evEqualReceipts(got, want) {
				t.Fatalf("round-trip mismatch:\ngot  %+v\nwant %+v", got, want)
			}
		})
	}
}

func assertPrivatePerm(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != want {
		t.Fatalf("%s perm = %o, want %o", path, info.Mode().Perm(), want)
	}
}

func TestWriteCheckReceiptTightensPreexistingDirWithoutReadMutation(t *testing.T) {
	repo := newRepoWithKvasir(t)
	if err := os.Mkdir(evDir(repo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(evDir(repo), 0o755); err != nil {
		t.Fatal(err)
	}
	// Ensure ReadCheckReceipt does not chmod a preexisting directory.
	if err := os.WriteFile(evPath(repo, evTestID), []byte(evValidDiskJSON()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(evPath(repo, evTestID), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := execution.ReadCheckReceipt(repo, evTestID); err != nil {
		t.Fatalf("ReadCheckReceipt: %v", err)
	}
	assertPrivatePerm(t, evDir(repo), 0o755)
	assertPrivatePerm(t, evPath(repo, evTestID), 0o644)

	// WriteCheckReceipt tightens the evidence directory mode to 0700.
	otherID, err := execution.NewCheckID()
	if err != nil {
		t.Fatal(err)
	}
	r := evValidReceipt()
	r.ID = otherID
	if err := execution.WriteCheckReceipt(repo, r); err != nil {
		t.Fatalf("WriteCheckReceipt: %v", err)
	}
	assertPrivatePerm(t, evDir(repo), 0o700)
	assertPrivatePerm(t, evPath(repo, otherID), 0o600)
}

func TestWriteCheckReceiptRejectsInvalidInputsWithoutWriting(t *testing.T) {
	cases := map[string]struct {
		mutate func(*execution.CheckReceipt)
		secret string
	}{
		"uppercase id":       {func(r *execution.CheckReceipt) { r.ID = strings.ToUpper(evTestID) }, strings.ToUpper(evTestID)},
		"uuid v7 id":         {func(r *execution.CheckReceipt) { r.ID = "0f8fad5b-d9cb-769f-a165-70867728950e" }, "0f8fad5b-d9cb-769f-a165-70867728950e"},
		"traversal id":       {func(r *execution.CheckReceipt) { r.ID = "../" + evSecretSentinel }, evSecretSentinel},
		"empty stm":          {func(r *execution.CheckReceipt) { r.Stm = "" }, ""},
		"stm secret":         {func(r *execution.CheckReceipt) { r.Stm = evSecretSentinel }, evSecretSentinel},
		"stm uuid":           {func(r *execution.CheckReceipt) { r.Stm = evTestID }, evTestID},
		"stm embedded uuid":  {func(r *execution.CheckReceipt) { r.Stm = "sess_" + evTestID }, evTestID},
		"stm unknown":        {func(r *execution.CheckReceipt) { r.Stm = "unknown" }, "unknown"},
		"stm too long":       {func(r *execution.CheckReceipt) { r.Stm = strings.Repeat("a", 65) }, strings.Repeat("a", 65)},
		"handoff path":       {func(r *execution.CheckReceipt) { r.HandoffID = "a/b" }, "a/b"},
		"handoff secret":     {func(r *execution.CheckReceipt) { r.HandoffID = "ghp_12345678901234567890" }, "ghp_12345678901234567890"},
		"family dotdot":      {func(r *execution.CheckReceipt) { r.Family = "a..b" }, "a..b"},
		"family unknown cap": {func(r *execution.CheckReceipt) { r.Family = "UNKNOWN" }, "UNKNOWN"},
		"commit short":       {func(r *execution.CheckReceipt) { r.Commit = "deadbeef" }, "deadbeef"},
		"commit 41":          {func(r *execution.CheckReceipt) { r.Commit = evTestCommit40 + "0" }, evTestCommit40 + "0"},
		"commit upper":       {func(r *execution.CheckReceipt) { r.Commit = strings.ToUpper(evTestCommit40) }, strings.ToUpper(evTestCommit40)},
		"cmd sha short":      {func(r *execution.CheckReceipt) { r.CommandSHA256 = "abcd" }, "abcd"},
		"out sha upper":      {func(r *execution.CheckReceipt) { r.StdoutSHA256 = strings.ToUpper(evTestOutSHA256) }, strings.ToUpper(evTestOutSHA256)},
		"err sha nonhex":     {func(r *execution.CheckReceipt) { r.StderrSHA256 = strings.Repeat("z", 64) }, strings.Repeat("z", 64)},
		"round zero":         {func(r *execution.CheckReceipt) { r.Round = 0 }, ""},
		"round negative":     {func(r *execution.CheckReceipt) { r.Round = -1 }, ""},
		"epoch zero":         {func(r *execution.CheckReceipt) { r.Epoch = 0 }, ""},
		"start zero":         {func(r *execution.CheckReceipt) { r.StartedAtNS = 0 }, ""},
		"finish zero":        {func(r *execution.CheckReceipt) { r.FinishedAtNS = 0 }, ""},
		"unordered times":    {func(r *execution.CheckReceipt) { r.StartedAtNS = 200; r.FinishedAtNS = 199 }, ""},
		"stdout negative":    {func(r *execution.CheckReceipt) { r.StdoutBytes = -1 }, ""},
		"stderr negative":    {func(r *execution.CheckReceipt) { r.StderrBytes = -1 }, ""},
		"passed nil exit":    {func(r *execution.CheckReceipt) { r.ExitCode = nil }, ""},
		"passed exit 1":      {func(r *execution.CheckReceipt) { r.ExitCode = new(1) }, ""},
		"passed exit -1":     {func(r *execution.CheckReceipt) { r.ExitCode = new(-1) }, ""},
		"failed nil exit":    {func(r *execution.CheckReceipt) { r.Result = execution.CheckResultFailed; r.ExitCode = nil }, ""},
		"failed exit 0":      {func(r *execution.CheckReceipt) { r.Result = execution.CheckResultFailed; r.ExitCode = new(0) }, ""},
		"failed exit -2":     {func(r *execution.CheckReceipt) { r.Result = execution.CheckResultFailed; r.ExitCode = new(-2) }, ""},
		"canceled exit 0":    {func(r *execution.CheckReceipt) { r.Result = execution.CheckResultCanceled; r.ExitCode = new(0) }, ""},
		"timed_out exit 1":   {func(r *execution.CheckReceipt) { r.Result = execution.CheckResultTimedOut; r.ExitCode = new(1) }, ""},
		"error exit 0":       {func(r *execution.CheckReceipt) { r.Result = execution.CheckResultError; r.ExitCode = new(0) }, ""},
		"unknown result":     {func(r *execution.CheckReceipt) { r.Result = evSecretSentinel; r.ExitCode = nil }, evSecretSentinel},
	}
	repo := newRepoWithKvasir(t)
	before := listSnapshot(t, repo)
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := evValidReceipt()
			tc.mutate(&r)
			err := execution.WriteCheckReceipt(repo, r)
			if !errors.Is(err, execution.ErrInvalidCheckReceipt) {
				t.Fatalf("err = %v, want ErrInvalidCheckReceipt", err)
			}
			evAssertNoLeak(t, err, tc.secret)
			assertUnchanged(t, "repo", before, listSnapshot(t, repo))
		})
	}
}

// The pre-run check and the writer must agree on every identifier, or a command
// could run and then leave no receipt.
func TestValidateCheckReceiptIDsAgreesWithWriter(t *testing.T) {
	kvasirIDs := map[string]bool{
		"H-1": true, strings.Repeat("a", 64): true,
		"": false, "H+1": false, "H 1": false, "unknown": false, evSecretSentinel: false, strings.Repeat("a", 65): false,
	}
	fields := map[string]struct {
		set    func(*execution.CheckReceipt, string)
		values map[string]bool
	}{
		"id":         {func(r *execution.CheckReceipt, v string) { r.ID = v }, map[string]bool{evTestID: true, strings.ToUpper(evTestID): false, "H-1": false, "": false}},
		"stm":        {func(r *execution.CheckReceipt, v string) { r.Stm = v }, kvasirIDs},
		"handoff_id": {func(r *execution.CheckReceipt, v string) { r.HandoffID = v }, kvasirIDs},
		"family":     {func(r *execution.CheckReceipt, v string) { r.Family = v }, kvasirIDs},
	}
	for field, tc := range fields {
		for value, valid := range tc.values {
			t.Run(field+"/"+value, func(t *testing.T) {
				r := evValidReceipt()
				tc.set(&r, value)
				// Before a run only the identifiers are known.
				early := execution.ValidateCheckReceiptIDs(execution.CheckReceipt{ID: r.ID, Stm: r.Stm, HandoffID: r.HandoffID, Family: r.Family})
				evAssertValidity(t, "validate", early, valid)
				evAssertValidity(t, "write", execution.WriteCheckReceipt(newRepoWithKvasir(t), r), valid)
			})
		}
	}
}

func evAssertValidity(t *testing.T, op string, err error, valid bool) {
	t.Helper()
	if valid && err != nil {
		t.Errorf("%s err = %v, want nil", op, err)
	}
	if !valid && !errors.Is(err, execution.ErrInvalidCheckReceipt) {
		t.Errorf("%s err = %v, want ErrInvalidCheckReceipt", op, err)
	}
}

func TestWriteCheckReceiptRejectsDuplicateEvenIdentical(t *testing.T) {
	repo := newRepoWithKvasir(t)
	r := evValidReceipt()
	if err := execution.WriteCheckReceipt(repo, r); err != nil {
		t.Fatal(err)
	}
	path := evPath(repo, r.ID)
	beforeInfo, beforeData := evStatAndRead(t, path)

	assertDuplicateErr(t, "identical", execution.WriteCheckReceipt(repo, r))
	r.Family = "claude"
	assertDuplicateErr(t, "different", execution.WriteCheckReceipt(repo, r))

	afterInfo, afterData := evStatAndRead(t, path)
	if !bytes.Equal(beforeData, afterData) || !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("existing check receipt was replaced or mutated")
	}
	evAssertOnlyFiles(t, repo, r.ID+".json")
}

func evStatAndRead(t *testing.T, path string) (fs.FileInfo, []byte) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return info, data
}

func assertDuplicateErr(t *testing.T, label string, err error) {
	t.Helper()
	if !errors.Is(err, execution.ErrCheckReceiptExists) || !errors.Is(err, fs.ErrExist) {
		t.Fatalf("duplicate %s err = %v, want ErrCheckReceiptExists+ErrExist", label, err)
	}
}

func TestCheckReceiptConcurrentWritersSingleWinnerAndStableRead(t *testing.T) {
	repo := newRepoWithKvasir(t)
	const writers = 32
	start := make(chan struct{})
	stop := make(chan struct{})
	readerErr := make(chan error, 1)
	go func() {
		readerErr <- evPollReceiptStable(repo, evTestID, start, stop)
	}()

	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			r := evValidReceipt()
			r.Family = fmt.Sprintf("w%02d", i)
			<-start
			errs[i] = execution.WriteCheckReceipt(repo, r)
		})
	}
	close(start)
	wg.Wait()
	close(stop)

	if err := <-readerErr; err != nil {
		t.Fatal(err)
	}
	winner := assertSingleWinner(t, errs, execution.ErrCheckReceiptExists)
	got, err := execution.ReadCheckReceipt(repo, evTestID)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("w%02d", winner); got.Family != want {
		t.Fatalf("winner family = %q, want %q", got.Family, want)
	}
	evAssertOnlyFiles(t, repo, evTestID+".json")
}

// Writers may all find the evidence directory missing and race to create it.
func TestWriteCheckReceiptRacesToCreateDirectory(t *testing.T) {
	for range 10 {
		repo := newRepoWithKvasir(t)
		gate := make(chan struct{})
		var wg sync.WaitGroup
		for range 16 {
			r := evValidReceipt()
			id, err := execution.NewCheckID()
			if err != nil {
				t.Fatal(err)
			}
			r.ID = id
			wg.Go(func() {
				<-gate
				if err := execution.WriteCheckReceipt(repo, r); err != nil {
					t.Error(err)
				}
			})
		}
		close(gate)
		wg.Wait()
	}
}

func evPollReceiptStable(repo, id string, start, stop <-chan struct{}) error {
	<-start
	var first *execution.CheckReceipt
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		got, err := execution.ReadCheckReceipt(repo, id)
		if errors.Is(err, execution.ErrCheckReceiptNotFound) && first == nil {
			continue
		}
		if err != nil {
			return fmt.Errorf("reader observed error: %w", err)
		}
		if first == nil {
			cp := got
			first = &cp
			continue
		}
		if !evEqualReceipts(*first, got) {
			return errors.New("receipt changed after first observation")
		}
	}
}

func TestEVHelperWriteCheckReceipt(t *testing.T) {
	repo := os.Getenv(evHelperRepoEnv)
	if repo == "" {
		t.Skip("subprocess helper")
	}
	r := evValidReceipt()
	r.Family = os.Getenv(evHelperFamilyEnv)
	err := execution.WriteCheckReceipt(repo, r)
	status := "ok"
	if err != nil {
		status = "err"
	}
	_, _ = os.Stdout.WriteString("\n" + evHelperPrefix + status + "\n")
}

func TestCheckReceiptCrossProcessSingleWinner(t *testing.T) {
	repo := newRepoWithKvasir(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const procs = 6
	cmds := make([]*exec.Cmd, procs)
	outs := make([]bytes.Buffer, procs)
	for i := range procs {
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestEVHelperWriteCheckReceipt$", "-test.count=1")
		cmd.Env = append(os.Environ(), evHelperRepoEnv+"="+repo, fmt.Sprintf("%s=p%d", evHelperFamilyEnv, i))
		cmd.Stdout = &outs[i]
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds[i] = cmd
	}
	errs := make([]error, procs)
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper %d failed: %v", i, err)
		}
		out := outs[i].String()
		switch {
		case strings.Contains(out, evHelperPrefix+"ok"):
		case strings.Contains(out, evHelperPrefix+"err"):
			errs[i] = errors.Join(execution.ErrCheckReceiptExists, os.ErrExist)
		default:
			t.Fatalf("helper %d produced no marker", i)
		}
	}
	winner := assertSingleWinner(t, errs, execution.ErrCheckReceiptExists)
	got, err := execution.ReadCheckReceipt(repo, evTestID)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("p%d", winner); got.Family != want {
		t.Fatalf("persisted family = %q, want %q", got.Family, want)
	}
	evAssertOnlyFiles(t, repo, evTestID+".json")
}

func TestReadCheckReceiptRejectsMalformedAndAdversarialDisk(t *testing.T) {
	valid := evValidDiskJSON()
	otherID := "0f8fad5b-d9cb-469f-a165-70867728950f"
	cases := map[string]string{
		"empty":                  "",
		"array":                  "[]",
		"trailing object":        valid + "{}",
		"trailing token":         valid + "1",
		"schema v2":              strings.Replace(valid, `"schema_version":1`, `"schema_version":2`, 1),
		"schema v0":              strings.Replace(valid, `"schema_version":1`, `"schema_version":0`, 1),
		"schema float":           strings.Replace(valid, `"schema_version":1`, `"schema_version":1.0`, 1),
		"schema string":          strings.Replace(valid, `"schema_version":1`, `"schema_version":"1"`, 1),
		"duplicate key":          strings.Replace(valid, `"round":1`, `"round":1,"round":1`, 1),
		"escaped duplicate key":  strings.Replace(valid, `"round":1`, `"round":1,"\u0072ound":1`, 1),
		"extra field":            strings.TrimSuffix(valid, "}") + `,"command":"` + evSecretSentinel + `"}`,
		"missing field":          strings.Replace(valid, `,"stderr_bytes":0`, ``, 1),
		"upper key":              strings.Replace(valid, `"id":`, `"ID":`, 1),
		"id mismatch":            strings.Replace(valid, evTestID, otherID, 1),
		"round float":            strings.Replace(valid, `"round":1`, `"round":1.0`, 1),
		"round exp":              strings.Replace(valid, `"round":1`, `"round":1e0`, 1),
		"round overflow":         strings.Replace(valid, `"round":1`, `"round":99999999999999999999`, 1),
		"epoch overflow":         strings.Replace(valid, `"epoch":1`, `"epoch":18446744073709551616`, 1),
		"negative stdout_bytes":  strings.Replace(valid, `"stdout_bytes":10`, `"stdout_bytes":-1`, 1),
		"negative stderr_bytes":  strings.Replace(valid, `"stderr_bytes":0`, `"stderr_bytes":-1`, 1),
		"exit float":             strings.Replace(valid, `"exit_code":0`, `"exit_code":0.0`, 1),
		"exit negative zero":     strings.Replace(valid, `"exit_code":0`, `"exit_code":-0`, 1),
		"exit string":            strings.Replace(valid, `"exit_code":0`, `"exit_code":"0"`, 1),
		"null string field":      strings.Replace(valid, `"family":"gemini"`, `"family":null`, 1),
		"null numeric field":     strings.Replace(valid, `"stdout_bytes":10`, `"stdout_bytes":null`, 1),
		"passed null exit":       strings.Replace(valid, `"exit_code":0`, `"exit_code":null`, 1),
		"secret in family":       strings.Replace(valid, `"family":"gemini"`, `"family":"`+evSecretSentinel+`"`, 1),
		"oversized padding":      valid + strings.Repeat(" ", 4096),
		"invalid utf8 in family": strings.Replace(valid, `"family":"gemini"`, "\"family\":\"\xff\"", 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			repo := evSeedFile(t, evTestID, []byte(body))
			_, err := execution.ReadCheckReceipt(repo, evTestID)
			if !errors.Is(err, execution.ErrInvalidCheckReceipt) {
				t.Fatalf("err = %v, want ErrInvalidCheckReceipt", err)
			}
			evAssertNoLeak(t, err, evSecretSentinel, otherID)
		})
	}
}

func TestCheckReceiptRejectsSymlinksAndNonRegularFiles(t *testing.T) {
	t.Run("symlinked kvasir dir", testSymlinkedKvasirDir)
	t.Run("symlinked evidence dir", testSymlinkedEvidenceDir)
	t.Run("symlinked receipt file", testSymlinkedReceiptFile)
	t.Run("directory at receipt path", testDirAtReceiptPath)
	t.Run("fifo at receipt path", func(t *testing.T) {
		repo := newRepoWithKvasir(t)
		evMustMkdirAll(t, evDir(repo))
		readFIFO(t, evPath(repo, evTestID), func() error {
			_, err := execution.ReadCheckReceipt(repo, evTestID)
			return err
		})
	})
}

func testSymlinkedKvasirDir(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	outside := filepath.Join(base, "outside")
	evMustMkdirAll(t, repo, filepath.Join(outside, "evidence"))
	if err := os.Symlink(outside, filepath.Join(repo, ".kvasir")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	evAssertInvalidReadWrite(t, repo)
}

func testSymlinkedEvidenceDir(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	outside := filepath.Join(base, "outside")
	evMustMkdirAll(t, filepath.Join(repo, ".kvasir"), outside)
	if err := os.WriteFile(filepath.Join(outside, evTestID+".json"), []byte(evValidDiskJSON()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, evDir(repo)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	before := listSnapshot(t, base)
	evAssertInvalidReadWrite(t, repo)
	assertUnchanged(t, "fixture", before, listSnapshot(t, base))
}

func testSymlinkedReceiptFile(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	outside := filepath.Join(base, "outside")
	evMustMkdirAll(t, evDir(repo), outside)
	target := filepath.Join(outside, "target.json")
	if err := os.WriteFile(target, []byte(evValidDiskJSON()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, evPath(repo, evTestID)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := execution.ReadCheckReceipt(repo, evTestID); !errors.Is(err, execution.ErrInvalidCheckReceipt) {
		t.Fatalf("read err = %v, want ErrInvalidCheckReceipt", err)
	}
	if err := execution.WriteCheckReceipt(repo, evValidReceipt()); !errors.Is(err, execution.ErrCheckReceiptExists) {
		t.Fatalf("write err = %v, want ErrCheckReceiptExists", err)
	}
}

func testDirAtReceiptPath(t *testing.T) {
	repo := newRepoWithKvasir(t)
	evMustMkdirAll(t, evPath(repo, evTestID))
	if _, err := execution.ReadCheckReceipt(repo, evTestID); !errors.Is(err, execution.ErrInvalidCheckReceipt) {
		t.Fatalf("read err = %v, want ErrInvalidCheckReceipt", err)
	}
	if err := execution.WriteCheckReceipt(repo, evValidReceipt()); !errors.Is(err, execution.ErrCheckReceiptExists) {
		t.Fatalf("write err = %v, want ErrCheckReceiptExists", err)
	}
}

func evMustMkdirAll(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func evAssertInvalidReadWrite(t *testing.T, repo string) {
	t.Helper()
	if err := execution.WriteCheckReceipt(repo, evValidReceipt()); !errors.Is(err, execution.ErrInvalidCheckReceipt) {
		t.Fatalf("write err = %v, want ErrInvalidCheckReceipt", err)
	}
	if _, err := execution.ReadCheckReceipt(repo, evTestID); !errors.Is(err, execution.ErrInvalidCheckReceipt) {
		t.Fatalf("read err = %v, want ErrInvalidCheckReceipt", err)
	}
}

func TestCheckReceiptMissingRepos(t *testing.T) {
	noKvasir := t.TempDir()
	if err := execution.WriteCheckReceipt(noKvasir, evValidReceipt()); !errors.Is(err, execution.ErrKvasirNotFound) {
		t.Fatalf("write without .kvasir err = %v, want ErrKvasirNotFound", err)
	}
	if _, err := execution.ReadCheckReceipt(noKvasir, evTestID); !errors.Is(err, execution.ErrKvasirNotFound) {
		t.Fatalf("read without .kvasir err = %v, want ErrKvasirNotFound", err)
	}
	if entries, err := os.ReadDir(noKvasir); err != nil || len(entries) != 0 {
		t.Fatalf("repo without .kvasir mutated: %v %v", entries, err)
	}

	_, err := execution.ReadCheckReceipt(filepath.Join(noKvasir, evSecretSentinel), evTestID)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read from missing repository err = %v, want fs.ErrNotExist", err)
	}
	evAssertNoLeak(t, err, evSecretSentinel)

	repo := newRepoWithKvasir(t)
	if _, err := execution.ReadCheckReceipt(repo, evTestID); !errors.Is(err, execution.ErrCheckReceiptNotFound) {
		t.Fatalf("read missing evidence dir err = %v, want ErrCheckReceiptNotFound", err)
	}
	if _, err := os.Lstat(evDir(repo)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadCheckReceipt created evidence dir: %v", err)
	}
}

func TestCheckReceiptBadRepoAndIDNoLeak(t *testing.T) {
	repo := newRepoWithKvasir(t)
	if err := execution.WriteCheckReceipt("  ", evValidReceipt()); !errors.Is(err, execution.ErrInvalidCheckReceipt) {
		t.Fatalf("empty repo write err = %v", err)
	}
	_, err := execution.ReadCheckReceipt(repo, "../"+evSecretSentinel)
	if !errors.Is(err, execution.ErrInvalidCheckReceipt) {
		t.Fatalf("bad id read err = %v, want ErrInvalidCheckReceipt", err)
	}
	evAssertNoLeak(t, err, evSecretSentinel)
}

func TestCheckReceiptCoexistsWithListAttempts(t *testing.T) {
	repo := newRepoWithKvasir(t)
	s := sampleWorkerStart()
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatal(err)
	}
	r := evValidReceipt()
	if err := execution.WriteCheckReceipt(repo, r); err != nil {
		t.Fatal(err)
	}
	attempts, err := execution.ListAttempts(repo)
	if err != nil {
		t.Fatalf("ListAttempts after WriteCheckReceipt: %v", err)
	}
	if len(attempts) != 1 || attempts[0].Start.InvocationID != s.InvocationID {
		t.Fatalf("unexpected ListAttempts result: %+v", attempts)
	}
	got, err := execution.ReadCheckReceipt(repo, r.ID)
	if err != nil || !evEqualReceipts(got, r) {
		t.Fatalf("ReadCheckReceipt after ListAttempts: %+v err=%v", got, err)
	}
}

func TestWriteCheckReceiptUnwritableDirLeavesNoPartial(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires POSIX permission enforcement as non-root")
	}
	repo := newRepoWithKvasir(t)
	if err := os.Mkdir(evDir(repo), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(evDir(repo), 0o700) })
	if err := execution.WriteCheckReceipt(repo, evValidReceipt()); err == nil {
		t.Fatal("WriteCheckReceipt succeeded in unwritable dir")
	}
	evAssertOnlyFiles(t, repo)
}
