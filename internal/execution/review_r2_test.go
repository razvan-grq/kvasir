package execution_test

// Independent adversarial review (V-2002, round 2) of the public acceptance
// criteria for execution.WriteStart. Only the exported API is used.

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/razvan-grq/kvasir/internal/execution"
)

const (
	r2ID           = "0f8fad5b-d9cb-469f-a165-70867728950e"
	r2HelperRepo   = "KVASIR_R2_WRITESTART_REPO"
	r2HelperFamily = "KVASIR_R2_WRITESTART_FAMILY"
	r2ResultPrefix = "R2RESULT="
)

// r2Record mirrors the documented on-disk schema so strict decoding fails on
// any missing type agreement or unknown member.
type r2Record struct {
	SchemaVersion  int    `json:"schema_version"`
	InvocationID   string `json:"invocation_id"`
	Attempt        int    `json:"attempt"`
	StartedAtNS    int64  `json:"started_at_ns"`
	Family         string `json:"family"`
	Role           string `json:"role"`
	Stm            string `json:"stm"`
	HandoffID      string `json:"handoff_id"`
	Round          int    `json:"round"`
	Epoch          uint64 `json:"epoch"`
	RequestedModel string `json:"requested_model"`
	Effort         string `json:"effort"`
}

func r2Repo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".kvasir"), 0o700); err != nil {
		t.Fatal(err)
	}
	return repo
}

func r2Start() execution.Start {
	return execution.Start{
		InvocationID:   r2ID,
		Attempt:        1,
		StartedAtNS:    1_797_874_693_743_268_000,
		Family:         "claude",
		Role:           "verify",
		Stm:            "STM-2001",
		HandoffID:      "V-2002",
		Round:          2,
		Epoch:          1,
		RequestedModel: "opus",
		Effort:         "high",
	}
}

func r2ExecDir(repo string) string { return filepath.Join(repo, ".kvasir", "executions") }

func r2FinalPath(repo, id string, attempt int) string {
	return filepath.Join(r2ExecDir(repo), fmt.Sprintf("%s-a%d.start.json", id, attempt))
}

// r2Snapshot captures every path below root with its type and content so a
// test can prove that a failing call wrote nothing.
func r2Snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, lerr := os.Readlink(p)
			if lerr != nil {
				return lerr
			}
			snap[rel] = "link:" + target
		case d.IsDir():
			snap[rel] = "dir"
		default:
			data, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			snap[rel] = "file:" + string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

func r2AssertUnchanged(t *testing.T, label string, before, after map[string]string) {
	t.Helper()
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("%s changed:\nbefore=%v\nafter=%v", label, before, after)
	}
}

// r2DecodeStrict proves the file holds exactly one JSON object with the exact
// documented members and JSON types.
func r2DecodeStrict(t *testing.T, data []byte) r2Record {
	t.Helper()
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	v, err := dec.ReadValue()
	if err != nil || v.Kind() != jsontext.Kind('{') {
		t.Fatalf("not a single JSON object: kind=%v err=%v raw=%q", v.Kind(), err, data)
	}
	if _, err := dec.ReadValue(); !errors.Is(err, io.EOF) {
		t.Fatalf("trailing data after JSON object: err=%v raw=%q", err, data)
	}
	var members map[string]jsontext.Value
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatal(err)
	}
	wantKinds := map[string]jsontext.Kind{
		"schema_version": '0', "invocation_id": '"', "attempt": '0', "started_at_ns": '0',
		"family": '"', "role": '"', "stm": '"', "handoff_id": '"', "round": '0', "epoch": '0',
		"requested_model": '"', "effort": '"',
	}
	if len(members) != len(wantKinds) {
		t.Fatalf("members = %d %v, want exactly %d", len(members), slices.Sorted(maps.Keys(members)), len(wantKinds))
	}
	for k, kind := range wantKinds {
		got, ok := members[k]
		if !ok || got.Kind() != kind {
			t.Fatalf("member %q present=%v kind=%v, want kind %v", k, ok, got.Kind(), kind)
		}
	}
	var rec r2Record
	if err := json.Unmarshal(data, &rec, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("strict decode: %v raw=%q", err, data)
	}
	return rec
}

func r2WantRecord(s execution.Start) r2Record {
	return r2Record{
		SchemaVersion: 1, InvocationID: s.InvocationID, Attempt: s.Attempt, StartedAtNS: s.StartedAtNS,
		Family: s.Family, Role: s.Role, Stm: s.Stm, HandoffID: s.HandoffID, Round: s.Round,
		Epoch: s.Epoch, RequestedModel: s.RequestedModel, Effort: s.Effort,
	}
}

func r2AssertOnlyFinals(t *testing.T, repo string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(r2ExecDir(repo))
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("executions entries = %v, want exactly %v", got, want)
	}
}

func TestR2StartTypeIsExactlyTheDocumentedFields(t *testing.T) {
	want := []struct {
		name string
		kind reflect.Kind
	}{
		{"InvocationID", reflect.String},
		{"Attempt", reflect.Int},
		{"StartedAtNS", reflect.Int64},
		{"Family", reflect.String},
		{"Role", reflect.String},
		{"Stm", reflect.String},
		{"HandoffID", reflect.String},
		{"Round", reflect.Int},
		{"Epoch", reflect.Uint64},
		{"RequestedModel", reflect.String},
		{"Effort", reflect.String},
	}
	rt := reflect.TypeFor[execution.Start]()
	if rt.NumField() != len(want) {
		t.Fatalf("Start has %d fields, want %d", rt.NumField(), len(want))
	}
	for _, w := range want {
		f, ok := rt.FieldByName(w.name)
		if !ok || f.Type.Kind() != w.kind || f.Type.PkgPath() != "" {
			t.Fatalf("field %s present=%v type=%v, want builtin %v", w.name, ok, f.Type, w.kind)
		}
	}
}

func TestR2PublishesExactSchemaAtBoundaryValues(t *testing.T) {
	repo := r2Repo(t)
	s := r2Start()
	s.Attempt = math.MaxInt32
	s.StartedAtNS = math.MaxInt64
	s.Round = math.MaxInt32
	s.Epoch = math.MaxUint64
	s.RequestedModel = `quote"back\slash<>&`
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatalf("WriteStart: %v", err)
	}
	name := fmt.Sprintf("%s-a%d.start.json", s.InvocationID, s.Attempt)
	r2AssertOnlyFinals(t, repo, name)
	data, err := os.ReadFile(r2FinalPath(repo, s.InvocationID, s.Attempt))
	if err != nil {
		t.Fatal(err)
	}
	if got := r2DecodeStrict(t, data); got != r2WantRecord(s) {
		t.Fatalf("record = %+v, want %+v", got, r2WantRecord(s))
	}
	if runtime.GOOS == "windows" {
		return
	}
	for path, mode := range map[string]fs.FileMode{r2ExecDir(repo): 0o700, r2FinalPath(repo, s.InvocationID, s.Attempt): 0o600} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Fatalf("%s mode = %v, want %o", path, info.Mode(), mode)
		}
	}
}

func TestR2OwnerRecordWithZeroHandoffFields(t *testing.T) {
	repo := r2Repo(t)
	s := execution.Start{InvocationID: r2ID, Attempt: 1, StartedAtNS: 1, Family: "codex", Role: "owner", Stm: "STM-2001"}
	if err := execution.WriteStart(repo, s); err != nil {
		t.Fatalf("owner WriteStart: %v", err)
	}
	data, err := os.ReadFile(r2FinalPath(repo, s.InvocationID, 1))
	if err != nil {
		t.Fatal(err)
	}
	if got := r2DecodeStrict(t, data); got != r2WantRecord(s) {
		t.Fatalf("owner record = %+v, want %+v", got, r2WantRecord(s))
	}
}

func TestR2AttemptsAndPrefixKeysStayDistinct(t *testing.T) {
	repo := r2Repo(t)
	// a1 vs a11 and an invocation that differs only in the last nibble.
	keys := []struct {
		id      string
		attempt int
	}{{r2ID, 1}, {r2ID, 11}, {r2ID, 2}, {r2ID[:35] + "f", 1}}
	names := make([]string, 0, len(keys))
	for i, k := range keys {
		s := r2Start()
		s.InvocationID, s.Attempt, s.Family = k.id, k.attempt, fmt.Sprintf("f%d", i)
		if err := execution.WriteStart(repo, s); err != nil {
			t.Fatalf("WriteStart %v: %v", k, err)
		}
		names = append(names, fmt.Sprintf("%s-a%d.start.json", k.id, k.attempt))
	}
	r2AssertOnlyFinals(t, repo, names...)
	for i, k := range keys {
		data, err := os.ReadFile(r2FinalPath(repo, k.id, k.attempt))
		if err != nil {
			t.Fatal(err)
		}
		got := r2DecodeStrict(t, data)
		if got.InvocationID != k.id || got.Attempt != k.attempt || got.Family != fmt.Sprintf("f%d", i) {
			t.Fatalf("record for %v = %+v", k, got)
		}
	}
}

func TestR2DuplicateNeverReplacesOrRewrites(t *testing.T) {
	repo := r2Repo(t)
	first := r2Start()
	if err := execution.WriteStart(repo, first); err != nil {
		t.Fatal(err)
	}
	path := r2FinalPath(repo, first.InvocationID, first.Attempt)
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(path)
	for i, mutate := range []func(*execution.Start){
		func(s *execution.Start) { s.Attempt = 1 },
		func(s *execution.Start) { s.Family = "gemini"; s.StartedAtNS++ },
		func(s *execution.Start) { s.RequestedModel = strings.Repeat("x", 1<<16) },
	} {
		s := r2Start()
		mutate(&s)
		if err := execution.WriteStart(repo, s); err == nil {
			t.Fatalf("duplicate %d unexpectedly succeeded", i)
		}
	}
	after, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, want) || !os.SameFile(before, after) || after.Size() != before.Size() {
		t.Fatalf("existing record replaced or rewritten: %q -> %q", want, got)
	}
	r2AssertOnlyFinals(t, repo, filepath.Base(path))
}

// TestR2RacingWritersAndReaderOnOneKey races writers with distinct payloads
// on one key while a reader polls the final path: it must see either nothing
// or one complete record that never changes afterwards.
func TestR2RacingWritersAndReaderOnOneKey(t *testing.T) {
	repo := r2Repo(t)
	path := r2FinalPath(repo, r2ID, 1)
	const writers = 32
	start := make(chan struct{})
	stop := make(chan struct{})
	readerErr := make(chan error, 1)
	go func() { readerErr <- r2PollStable(path, start, stop) }()

	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			s := r2Start()
			s.Family = fmt.Sprintf("w%02d", i)
			s.RequestedModel = strings.Repeat("m", 4096+i)
			<-start
			errs[i] = execution.WriteStart(repo, s)
		})
	}
	close(start)
	wg.Wait()
	close(stop)
	if err := <-readerErr; err != nil {
		t.Fatal(err)
	}
	winner := r2SingleWinner(t, errs)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := r2DecodeStrict(t, data); got.Family != fmt.Sprintf("w%02d", winner) {
		t.Fatalf("published family %q, but winner was w%02d", got.Family, winner)
	}
	r2AssertOnlyFinals(t, repo, filepath.Base(path))
}

func r2SingleWinner(t *testing.T, errs []error) int {
	t.Helper()
	winner := -1
	for i, err := range errs {
		if err != nil {
			continue
		}
		if winner >= 0 {
			t.Fatalf("writers %d and %d both succeeded", winner, i)
		}
		winner = i
	}
	if winner < 0 {
		t.Fatalf("no writer succeeded: %v", errs)
	}
	return winner
}

func r2PollStable(path string, start, stop <-chan struct{}) error {
	<-start
	var seen []byte
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) && seen == nil {
			continue
		}
		if err != nil {
			return fmt.Errorf("published record unreadable: %w", err)
		}
		if err := r2CheckObserved(data, seen); err != nil {
			return err
		}
		seen = data
	}
}

func r2CheckObserved(data, seen []byte) error {
	var rec r2Record
	if err := json.Unmarshal(data, &rec, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("reader saw partial or invalid record (%d bytes): %w", len(data), err)
	}
	if rec.SchemaVersion != 1 {
		return fmt.Errorf("reader saw schema_version %d", rec.SchemaVersion)
	}
	if seen != nil && !bytes.Equal(seen, data) {
		return errors.New("published record changed after first observation")
	}
	return nil
}

// TestR2HelperWriteStart is a subprocess entry point for the cross-process
// race below; it is skipped in normal runs.
func TestR2HelperWriteStart(t *testing.T) {
	repo := os.Getenv(r2HelperRepo)
	if repo == "" {
		t.Skip("subprocess helper")
	}
	s := r2Start()
	s.Family = os.Getenv(r2HelperFamily)
	err := execution.WriteStart(repo, s)
	result := "ok"
	if err != nil {
		result = "err"
	}
	_, _ = os.Stdout.WriteString("\n" + r2ResultPrefix + result + "\n")
}

// r2RunHelpers launches procs copies of the test binary that race
// WriteStart on one key and returns nil for each process that won.
func r2RunHelpers(t *testing.T, repo string, procs int) []error {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmds := make([]*exec.Cmd, procs)
	outs := make([]bytes.Buffer, procs)
	for i := range procs {
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestR2HelperWriteStart$", "-test.count=1")
		cmd.Env = append(os.Environ(), r2HelperRepo+"="+repo, fmt.Sprintf("%s=p%d", r2HelperFamily, i))
		cmd.Stdout = &outs[i]
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds[i] = cmd
	}
	results := make([]error, procs)
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper %d: %v out=%s", i, err, outs[i].String())
		}
		out := outs[i].String()
		switch {
		case strings.Contains(out, r2ResultPrefix+"ok"):
		case strings.Contains(out, r2ResultPrefix+"err"):
			results[i] = errors.New("helper write rejected")
		default:
			t.Fatalf("helper %d produced no result: %s", i, out)
		}
	}
	return results
}

func TestR2CrossProcessWritersSingleWinnerAndPersistence(t *testing.T) {
	repo := r2Repo(t)
	winner := r2SingleWinner(t, r2RunHelpers(t, repo, 6))
	// Persistence: the record written by an exited process is readable here.
	path := r2FinalPath(repo, r2ID, 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := r2DecodeStrict(t, data); got.Family != fmt.Sprintf("p%d", winner) {
		t.Fatalf("persisted family %q, winner p%d", got.Family, winner)
	}
	r2AssertOnlyFinals(t, repo, filepath.Base(path))
}

func TestR2InvalidInputsWriteNothing(t *testing.T) {
	cases := map[string]func(*execution.Start){
		"nil uuid":           func(s *execution.Start) { s.InvocationID = "00000000-0000-0000-0000-000000000000" },
		"max uuid":           func(s *execution.Start) { s.InvocationID = "ffffffff-ffff-ffff-ffff-ffffffffffff" },
		"uppercase variant":  func(s *execution.Start) { s.InvocationID = "0f8fad5b-d9cb-469f-A165-70867728950e" },
		"uppercase hex":      func(s *execution.Start) { s.InvocationID = "0F8FAD5B-d9cb-469f-a165-70867728950e" },
		"braced":             func(s *execution.Start) { s.InvocationID = "{" + r2ID + "}" },
		"urn":                func(s *execution.Start) { s.InvocationID = "urn:uuid:" + r2ID },
		"no hyphens":         func(s *execution.Start) { s.InvocationID = strings.ReplaceAll(r2ID, "-", "") },
		"leading space":      func(s *execution.Start) { s.InvocationID = " " + r2ID[1:] },
		"version 7":          func(s *execution.Start) { s.InvocationID = "0f8fad5b-d9cb-769f-a165-70867728950e" },
		"variant d":          func(s *execution.Start) { s.InvocationID = "0f8fad5b-d9cb-469f-d165-70867728950e" },
		"dot dot":            func(s *execution.Start) { s.InvocationID = ".." },
		"traversal 36 bytes": func(s *execution.Start) { s.InvocationID = "../../../../../../../../../../../../x" },
		"abs path":           func(s *execution.Start) { s.InvocationID = "/tmp/0f8fad5b-d9cb-469f-a165-7086772" },
		"unicode hyphen":     func(s *execution.Start) { s.InvocationID = "0f8fad5b‐d9cb-469f-a165-70867728950" },
		"attempt zero":       func(s *execution.Start) { s.Attempt = 0 },
		"attempt min":        func(s *execution.Start) { s.Attempt = math.MinInt },
		"started zero":       func(s *execution.Start) { s.StartedAtNS = 0 },
		"started min":        func(s *execution.Start) { s.StartedAtNS = math.MinInt64 },
	}
	repo := r2Repo(t)
	before := r2Snapshot(t, repo)
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := r2Start()
			mutate(&s)
			if err := execution.WriteStart(repo, s); err == nil {
				t.Fatalf("WriteStart accepted invalid input %+v", s)
			}
			r2AssertUnchanged(t, "repo", before, r2Snapshot(t, repo))
		})
	}
}

func TestR2MissingOrBrokenRepoFailsWithoutCreating(t *testing.T) {
	noKvasir := t.TempDir()
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	for name, repo := range map[string]string{"no .kvasir": noKvasir, "missing repo": missing} {
		t.Run(name, func(t *testing.T) {
			if err := execution.WriteStart(repo, r2Start()); err == nil {
				t.Fatal("WriteStart succeeded without an existing .kvasir")
			}
		})
	}
	if entries, err := os.ReadDir(noKvasir); err != nil || len(entries) != 0 {
		t.Fatalf("repo without .kvasir was modified: %v %v", entries, err)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing repo was created: %v", err)
	}
}

// TestR2SymlinkedExecutionsNeverEscapes points .kvasir/executions at locations
// outside .kvasir (an outside dir holding a decoy with the final name, the repo
// root itself, and an outside regular file) and requires an error with no
// writes anywhere.
func TestR2SymlinkedExecutionsNeverEscapes(t *testing.T) {
	name := r2ID + "-a1.start.json"
	cases := map[string]func(t *testing.T, repo, outside string) string{
		"outside dir with decoy": func(t *testing.T, _, outside string) string {
			if err := os.WriteFile(filepath.Join(outside, name), []byte("decoy"), 0o600); err != nil {
				t.Fatal(err)
			}
			return outside
		},
		"empty outside dir":  func(*testing.T, string, string) string { return "" },
		"repo root relative": func(*testing.T, string, string) string { return ".." },
		"outside file": func(t *testing.T, _, outside string) string {
			f := filepath.Join(outside, "plain")
			if err := os.WriteFile(f, []byte("plain"), 0o600); err != nil {
				t.Fatal(err)
			}
			return f
		},
	}
	for label, setup := range cases {
		t.Run(label, func(t *testing.T) {
			base := t.TempDir()
			repo := filepath.Join(base, "repo")
			outside := filepath.Join(base, "outside")
			for _, d := range []string{filepath.Join(repo, ".kvasir"), outside} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			target := setup(t, repo, outside)
			if target == "" {
				target = outside
			}
			if err := os.Symlink(target, r2ExecDir(repo)); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			before := r2Snapshot(t, base)
			if err := execution.WriteStart(repo, r2Start()); err == nil {
				t.Fatal("WriteStart followed a symlinked executions directory")
			}
			r2AssertUnchanged(t, "fixture tree", before, r2Snapshot(t, base))
		})
	}
}

func TestR2NonFileAtFinalPathIsPreserved(t *testing.T) {
	for label, setup := range map[string]func(t *testing.T, final, outside string){
		"directory": func(t *testing.T, final, _ string) {
			if err := os.Mkdir(final, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"dangling symlink outside": func(t *testing.T, final, outside string) {
			if err := os.Symlink(filepath.Join(outside, "created-by-writer"), final); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
		},
	} {
		t.Run(label, func(t *testing.T) {
			base := t.TempDir()
			repo := filepath.Join(base, "repo")
			outside := filepath.Join(base, "outside")
			for _, d := range []string{filepath.Join(repo, ".kvasir", "executions"), outside} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			setup(t, r2FinalPath(repo, r2ID, 1), outside)
			before := r2Snapshot(t, base)
			if err := execution.WriteStart(repo, r2Start()); err == nil {
				t.Fatal("WriteStart replaced an existing entry at the final path")
			}
			r2AssertUnchanged(t, "fixture tree", before, r2Snapshot(t, base))
		})
	}
}

func TestR2UnwritableExecutionsLeavesNoPartial(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires POSIX permission enforcement as non-root")
	}
	repo := r2Repo(t)
	if err := os.Mkdir(r2ExecDir(repo), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(r2ExecDir(repo), 0o700) })
	if err := execution.WriteStart(repo, r2Start()); err == nil {
		t.Fatal("WriteStart succeeded in an unwritable executions directory")
	}
	r2AssertOnlyFinals(t, repo)
}
