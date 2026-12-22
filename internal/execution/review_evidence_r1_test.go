package execution_test

// Independent adversarial review (V-4011, round 1) of the check receipt
// acceptance criteria. Only the exported API is used.

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/execution"
)

// e1Refused requires a read to refuse id with want, return no data, disclose
// none of the hidden strings or the repository path, and leave the tree alone.
func e1Refused(t *testing.T, label, repo string, want error, hidden ...string) {
	t.Helper()
	before := e1Stat(t, repo)
	got, err := execution.ReadCheckReceipt(repo, evTestID)
	if !errors.Is(err, want) {
		t.Errorf("%s: read err = %v, want %v", label, err, want)
		return
	}
	if !reflect.DeepEqual(got, execution.CheckReceipt{}) {
		t.Errorf("%s: a refused read returned data: %+v", label, got)
	}
	i2CheckHidden(t, label, err, append(hidden, repo, filepath.Base(repo))...)
	r2AssertUnchanged(t, label, before, e1Stat(t, repo))
}

// e1WriteRefused is the writer counterpart of e1Refused.
func e1WriteRefused(t *testing.T, label, repo string, r execution.CheckReceipt, want error, hidden ...string) {
	t.Helper()
	before := e1Stat(t, repo)
	err := execution.WriteCheckReceipt(repo, r)
	if !errors.Is(err, want) {
		t.Errorf("%s: write err = %v, want %v", label, err, want)
		return
	}
	i2CheckHidden(t, label, err, append(hidden, repo, filepath.Base(repo))...)
	r2AssertUnchanged(t, label, before, e1Stat(t, repo))
}

// e1Stat records type, permissions, size and modification time for every path,
// so chmod, touch, create, replace and remove are all visible.
func e1Stat(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	mustWrite(t, filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		snap[p] = fmt.Sprintf("%v %d %d", info.Mode(), info.Size(), info.ModTime().UnixNano())
		return nil
	}))
	return snap
}

func e1Put(t *testing.T, repo, body string) {
	t.Helper()
	mustWrite(t, os.MkdirAll(evDir(repo), 0o700))
	mustWrite(t, os.WriteFile(evPath(repo, evTestID), []byte(body), 0o600))
}

func e1Body(t *testing.T, r execution.CheckReceipt) string {
	t.Helper()
	data, err := json.Marshal(r)
	mustWrite(t, err)
	return `{"schema_version":1,` + string(data[1:])
}

// TestE1DiskBytesAreStable pins the version 1 envelope, since a later reader
// has to accept what this writer published.
func TestE1DiskBytesAreStable(t *testing.T) {
	for commit, tail := range map[string]string{
		evTestCommit40: `"result":"failed","round":3,"epoch":18446744073709551615,"started_at_ns":5,"finished_at_ns":5,"exit_code":137,"stdout_bytes":0,"stderr_bytes":9}`,
		evTestCommit64: `"result":"timed_out","round":3,"epoch":18446744073709551615,"started_at_ns":5,"finished_at_ns":5,"exit_code":null,"stdout_bytes":0,"stderr_bytes":9}`,
	} {
		r := evValidReceipt()
		r.Commit, r.Result, r.ExitCode = commit, execution.CheckResultTimedOut, nil
		if len(commit) == 40 {
			r.Result, r.ExitCode = execution.CheckResultFailed, intPtr(137)
		}
		r.Round, r.Epoch = 3, 1<<64-1
		r.StartedAtNS, r.FinishedAtNS, r.StdoutBytes, r.StderrBytes = 5, 5, 0, 9
		want := `{"schema_version":1,"id":"` + evTestID + `","stm":"STM-4001","handoff_id":"H-4001","family":"gemini",` +
			`"commit":"` + commit + `","command_sha256":"` + evTestCmdSHA256 + `","stdout_sha256":"` + evTestOutSHA256 +
			`","stderr_sha256":"` + evTestErrSHA256 + `",` + tail

		repo := evNewRepo(t)
		mustWrite(t, execution.WriteCheckReceipt(repo, r))
		data, err := os.ReadFile(evPath(repo, evTestID))
		mustWrite(t, err)
		if string(data) != want {
			t.Errorf("disk bytes:\n got %s\nwant %s", data, want)
		}
		if got, err := execution.ReadCheckReceipt(repo, evTestID); err != nil || !reflect.DeepEqual(got, r) {
			t.Errorf("read back %+v err=%v, want %+v", got, err, r)
		}
	}
}

// TestE1EveryMemberIsStrict derives structural mutants from the record itself,
// as TestI2EveryMemberIsStrict does for the usage ledger.
func TestE1EveryMemberIsStrict(t *testing.T) {
	valid := evValidDiskJSON()
	repo := evNewRepo(t)
	e1Put(t, repo, valid)
	if _, err := execution.ReadCheckReceipt(repo, evTestID); err != nil {
		t.Fatalf("control record refused: %v", err)
	}
	mutants := i2Mutants(t, valid, "exit_code")
	mutants["byte order mark"] = "\ufeff" + valid
	mutants["wrapped in array"] = "[" + valid + "]"
	mutants["truncated"] = valid[:len(valid)-1]
	mutants["trailing nul"] = valid + "\x00"
	mutants["leading zero"] = strings.Replace(valid, `"round":1`, `"round":01`, 1)
	mutants["negative zero size"] = strings.Replace(valid, `"stderr_bytes":0`, `"stderr_bytes":-0`, 1)
	mutants["size overflow"] = strings.Replace(valid, `"stdout_bytes":10`, `"stdout_bytes":9223372036854775808`, 1)
	mutants["version wraps to 1"] = strings.Replace(valid, `"schema_version":1`, `"schema_version":18446744073709551617`, 1)
	mutants["start record"] = i2StartV1
	for label, body := range mutants {
		if body == valid {
			t.Fatalf("%s: mutant equals its source", label)
		}
		e1Put(t, repo, body)
		e1Refused(t, label, repo, execution.ErrInvalidCheckReceipt, i2Sentinel)
	}
}

// TestE1ResultExitMatrix checks each result against each class of exit code
// through the writer and through a record placed on disk.
func TestE1ResultExitMatrix(t *testing.T) {
	exits := map[string]*int{"nil": nil, "-1": intPtr(-1), "0": intPtr(0), "1": intPtr(1), "255": intPtr(255)}
	for result, allowed := range map[string]string{
		"passed": "0", "failed": "1 255", "canceled": "nil", "timed_out": "nil", "error": "nil",
		"": "", "Passed": "", "cancelled": "", "unknown": "", "passed\n": "", execution.ResultRunnerError: "",
	} {
		for name, exit := range exits {
			r := evValidReceipt()
			r.Result, r.ExitCode = result, exit
			e1CheckBothWays(t, result+"/"+name, r, strings.Contains(" "+allowed+" ", " "+name+" "))
		}
	}
}

// e1CheckBothWays requires the writer and the reader to agree with valid.
func e1CheckBothWays(t *testing.T, label string, r execution.CheckReceipt, valid bool, hidden ...string) {
	t.Helper()
	written, seeded := evNewRepo(t), evNewRepo(t)
	e1Put(t, seeded, e1Body(t, r))
	if !valid {
		e1WriteRefused(t, label, written, r, execution.ErrInvalidCheckReceipt, hidden...)
		e1Refused(t, label, seeded, execution.ErrInvalidCheckReceipt, hidden...)
		return
	}
	if err := execution.WriteCheckReceipt(written, r); err != nil {
		t.Errorf("%s: valid receipt refused: %v", label, err)
		return
	}
	for _, repo := range []string{written, seeded} {
		if got, err := execution.ReadCheckReceipt(repo, r.ID); err != nil || !reflect.DeepEqual(got, r) {
			t.Errorf("%s: read %+v err=%v", label, got, err)
		}
	}
}

// TestE1IdentifiersHoldNoSecretsOrSessions reuses the ledger's refusal corpus
// for the three Kvasir identifiers.
func TestE1IdentifiersHoldNoSecretsOrSessions(t *testing.T) {
	set := map[string]func(*execution.CheckReceipt, string){
		"stm":        func(r *execution.CheckReceipt, v string) { r.Stm = v },
		"handoff_id": func(r *execution.CheckReceipt, v string) { r.HandoffID = v },
		"family":     func(r *execution.CheckReceipt, v string) { r.Family = v },
	}
	for field, apply := range set {
		t.Run(field, func(t *testing.T) {
			for label, val := range i2Refusals() {
				r := evValidReceipt()
				apply(&r, val)
				e1CheckBothWays(t, label, r, false, i2Sentinel, "0197c2f4")
			}
			for _, val := range []string{
				"STM-4001", "V-4011", "H_1", "kvasir-sdk-776", "v0.1.2", "task-runner-review", "codex", "7", strings.Repeat("h", 64),
			} {
				r := evValidReceipt()
				apply(&r, val)
				e1CheckBothWays(t, val, r, true)
			}
		})
	}
}

// TestE1DigestsAndIDsAreExact covers near misses of the hex and UUID forms.
func TestE1DigestsAndIDsAreExact(t *testing.T) {
	set := map[string]func(*execution.CheckReceipt, string){
		"commit":  func(r *execution.CheckReceipt, v string) { r.Commit = v },
		"command": func(r *execution.CheckReceipt, v string) { r.CommandSHA256 = v },
		"stdout":  func(r *execution.CheckReceipt, v string) { r.StdoutSHA256 = v },
		"stderr":  func(r *execution.CheckReceipt, v string) { r.StderrSHA256 = v },
	}
	for field, apply := range set {
		for _, val := range []string{
			"", "HEAD", sampleSHA1[:39], sampleSHA1[:63], sampleSHA1 + "0", sampleSHA1[:63] + "F", sampleSHA1[:63] + "g",
			sampleSHA1[:63] + "\n", " " + sampleSHA1[:63], "sha256:" + sampleSHA1, "0x" + sampleSHA1[:38], sampleSHA1[:39] + "\x00",
		} {
			r := evValidReceipt()
			apply(&r, val)
			e1CheckBothWays(t, fmt.Sprintf("%s %q", field, val), r, false)
		}
		r := evValidReceipt()
		apply(&r, sampleSHA1[:40])
		e1CheckBothWays(t, field+" 40 hex", r, field == "commit")
	}

	repo := evNewRepo(t)
	for _, id := range []string{
		"", ".", strings.ToUpper(evTestID), "{" + evTestID + "}", "urn:uuid:" + evTestID, strings.ReplaceAll(evTestID, "-", ""),
		evTestID + "\n", evTestID + ".json", evTestID + "/", "./" + evTestID, "../evidence/" + evTestID, evTestID[:35],
		"0f8fad5b-d9cb-169f-a165-70867728950e", "0f8fad5b-d9cb-469f-c165-70867728950e", "0f8fad5b-d9cb-469f-7165-70867728950e",
		"00000000-0000-0000-0000-000000000000", "0f8fad5bd-9cb-469f-a165-70867728950e",
	} {
		r := evValidReceipt()
		r.ID = id
		e1WriteRefused(t, "id "+id, repo, r, execution.ErrInvalidCheckReceipt, id)
		if _, err := execution.ReadCheckReceipt(repo, id); !errors.Is(err, execution.ErrInvalidCheckReceipt) {
			t.Errorf("read id %q err = %v, want ErrInvalidCheckReceipt", id, err)
		}
	}
}

// TestE1LinkedPathsAreNeverFollowed moves each path component aside and links
// to it. Links that stay below .kvasir matter most: os.Root follows those.
func TestE1LinkedPathsAreNeverFollowed(t *testing.T) {
	for label, path := range map[string]func(string) string{
		"kvasir dir":   func(r string) string { return filepath.Join(r, ".kvasir") },
		"evidence dir": evDir,
		"receipt":      func(r string) string { return evPath(r, evTestID) },
	} {
		for _, place := range []string{"outside", "sibling"} {
			t.Run(label+" "+place, func(t *testing.T) {
				base := t.TempDir()
				repo := filepath.Join(base, "repo")
				mustWrite(t, os.MkdirAll(filepath.Join(repo, ".kvasir"), 0o700))
				mustWrite(t, execution.WriteCheckReceipt(repo, evValidReceipt()))
				mustWrite(t, os.Chmod(evDir(repo), 0o755)) // a followed link would be tightened
				link := path(repo)
				moved, target := filepath.Join(base, "moved"), filepath.Join(base, "moved")
				if place == "sibling" {
					moved, target = filepath.Join(filepath.Dir(link), "moved"), "moved"
				}
				mustWrite(t, os.Rename(link, moved))
				if err := os.Symlink(target, link); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				e1Refused(t, label, repo, execution.ErrInvalidCheckReceipt, "moved")

				r, want := evValidReceipt(), execution.ErrCheckReceiptExists
				if label != "receipt" {
					r.ID, want = sampleUUID1, execution.ErrInvalidCheckReceipt // only confinement can refuse a new key
				} else {
					mustWrite(t, os.Chmod(evDir(repo), 0o700))
				}
				before := e1Stat(t, base)
				if err := execution.WriteCheckReceipt(repo, r); !errors.Is(err, want) {
					t.Errorf("write err = %v, want %v", err, want)
				}
				r2AssertUnchanged(t, "fixture tree", before, e1Stat(t, base))
			})
		}
	}
}

// TestE1OccupiedPathsArePreserved places entries that are not valid receipts
// on the final path or in place of a directory.
func TestE1OccupiedPathsArePreserved(t *testing.T) {
	for _, body := range []string{"", "{", i2Sentinel, evValidDiskJSON()} {
		repo := evNewRepo(t)
		e1Put(t, repo, body)
		e1WriteRefused(t, "occupied by "+body, repo, evValidReceipt(), execution.ErrCheckReceiptExists, i2Sentinel)
	}
	for _, path := range []func(string) string{evDir, func(r string) string { return filepath.Join(r, ".kvasir") }} {
		repo := evNewRepo(t)
		mustWrite(t, os.RemoveAll(path(repo)))
		mustWrite(t, os.WriteFile(path(repo), []byte(i2Sentinel), 0o600))
		e1Refused(t, "file as directory", repo, execution.ErrInvalidCheckReceipt, i2Sentinel)
		e1WriteRefused(t, "file as directory", repo, evValidReceipt(), execution.ErrInvalidCheckReceipt, i2Sentinel)
	}

	repo := evNewRepo(t)
	mustWrite(t, os.Mkdir(evDir(repo), 0o700))
	if err := os.Symlink(filepath.Join(repo, "created-by-writer"), evPath(repo, evTestID)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	e1Refused(t, "dangling link", repo, execution.ErrInvalidCheckReceipt)
	e1WriteRefused(t, "dangling link", repo, evValidReceipt(), execution.ErrCheckReceiptExists)
}

// TestE1FIFOAndHugeFilesDoNotStallReads covers entries whose content must not
// be consumed: opening a FIFO blocks, and a large file must not be loaded.
func TestE1FIFOAndHugeFilesDoNotStallReads(t *testing.T) {
	huge := evNewRepo(t)
	e1Put(t, huge, evValidDiskJSON())
	mustWrite(t, os.Truncate(evPath(huge, evTestID), 64<<20))
	e1Refused(t, "huge", huge, execution.ErrInvalidCheckReceipt)

	mkfifo, err := exec.LookPath("mkfifo")
	if runtime.GOOS == "windows" || err != nil {
		t.Skip("mkfifo unavailable")
	}
	repo := evNewRepo(t)
	mustWrite(t, os.Mkdir(evDir(repo), 0o700))
	if err := exec.CommandContext(t.Context(), mkfifo, evPath(repo, evTestID)).Run(); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := execution.ReadCheckReceipt(repo, evTestID)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, execution.ErrInvalidCheckReceipt) {
			t.Fatalf("fifo read err = %v, want ErrInvalidCheckReceipt", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("read blocked on a fifo")
	}
}

// TestE1MissingPathsDiscloseNothing checks the not-found errors, which wrap an
// operating system error that would normally carry the full path.
func TestE1MissingPathsDiscloseNothing(t *testing.T) {
	base := filepath.Join(t.TempDir(), i2Sentinel)
	mustWrite(t, os.MkdirAll(filepath.Join(base, "empty", ".kvasir", "evidence"), 0o700))
	mustWrite(t, os.Mkdir(filepath.Join(base, "bare"), 0o700))
	mustWrite(t, os.WriteFile(filepath.Join(base, "file"), nil, 0o600))
	before := e1Stat(t, base)
	for name, want := range map[string]error{
		"absent": fs.ErrNotExist, "bare": execution.ErrKvasirNotFound, "empty": execution.ErrCheckReceiptNotFound, "file": nil,
	} {
		repo := filepath.Join(base, name)
		_, readErr := execution.ReadCheckReceipt(repo, evTestID)
		errs := []error{readErr}
		if name != "empty" {
			errs = append(errs, execution.WriteCheckReceipt(repo, evValidReceipt()))
		}
		for _, err := range errs {
			if err == nil || (want != nil && !errors.Is(err, want)) {
				t.Fatalf("%s err = %v, want %v", name, err, want)
			}
			i2CheckHidden(t, name, err, i2Sentinel, evTestID)
			if _, ok := errors.AsType[*fs.PathError](err); ok {
				t.Errorf("%s: error chain carries a path: %#v", name, err)
			}
		}
	}
	r2AssertUnchanged(t, "fixture tree", before, e1Stat(t, base))
}

// TestE1RacesOnSharedAndDistinctIDs starts without an evidence directory, so
// writers also race to create it, while attempts are published and listed.
func TestE1RacesOnSharedAndDistinctIDs(t *testing.T) {
	repo := evNewRepo(t)
	const writers = 16
	shared, other := make([]error, writers), make([]error, writers)
	want, distinct := make([]execution.CheckReceipt, writers), make([]execution.CheckReceipt, writers+1)
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i := range writers {
		want[i], distinct[i] = evValidReceipt(), evValidReceipt()
		want[i].Round, want[i].HandoffID = i+1, fmt.Sprintf("H-%d", i+1)
		id, err := execution.NewCheckID()
		mustWrite(t, err)
		distinct[i].ID = id
		wg.Go(func() { <-gate; shared[i] = execution.WriteCheckReceipt(repo, want[i]) })
		wg.Go(func() { <-gate; other[i] = execution.WriteCheckReceipt(repo, distinct[i]) })
		wg.Go(func() { <-gate; e1PublishAndList(t, repo, i+1) })
	}
	close(gate)
	wg.Wait()

	winner := r2SingleWinner(t, shared)
	for i, err := range shared {
		if i != winner && (!errors.Is(err, execution.ErrCheckReceiptExists) || !errors.Is(err, fs.ErrExist)) {
			t.Errorf("loser %d err = %v, want ErrCheckReceiptExists", i, err)
		}
	}
	mustWrite(t, errors.Join(other...))
	distinct[writers] = want[winner]
	e1AssertPublished(t, repo, distinct)
	if list, err := execution.ListAttempts(repo); err != nil || len(list) != writers {
		t.Errorf("ListAttempts = %d attempts, err=%v, want %d", len(list), err, writers)
	}
}

// e1AssertPublished requires the evidence directory to hold exactly want.
func e1AssertPublished(t *testing.T, repo string, want []execution.CheckReceipt) {
	t.Helper()
	names := make([]string, 0, len(want))
	for _, r := range want {
		if got, err := execution.ReadCheckReceipt(repo, r.ID); err != nil || !reflect.DeepEqual(got, r) {
			t.Errorf("published %+v err=%v, want %+v", got, err, r)
		}
		names = append(names, r.ID+".json")
	}
	evAssertOnlyFiles(t, repo, names...)
}

func e1PublishAndList(t *testing.T, repo string, attempt int) {
	s := r2Start()
	s.Attempt = attempt
	if err := execution.WriteStart(repo, s); err != nil {
		t.Errorf("WriteStart %d: %v", attempt, err)
	}
	if _, err := execution.ListAttempts(repo); err != nil {
		t.Errorf("ListAttempts beside receipts: %v", err)
	}
}

// TestE1LedgersAreIndependent damages each directory in turn. Neither reader
// may notice the other's state, and neither writer may create the other's.
func TestE1LedgersAreIndependent(t *testing.T) {
	repo := evNewRepo(t)
	mustWrite(t, execution.WriteCheckReceipt(repo, evValidReceipt()))
	if list, err := execution.ListAttempts(repo); err != nil || len(list) != 0 {
		t.Fatalf("ListAttempts with receipts only = %v, %v", list, err)
	}
	if _, err := os.Lstat(r2ExecDir(repo)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("writing a receipt touched the executions directory: %v", err)
	}

	mustWrite(t, execution.WriteStart(repo, r2Start())) // same UUID as the receipt
	mustWrite(t, os.WriteFile(filepath.Join(evDir(repo), "."+evTestID+".json.tmp"), []byte("{"), 0o600))
	mustWrite(t, os.WriteFile(evPath(repo, sampleUUID1), []byte(i2Sentinel), 0o600))
	if list, err := execution.ListAttempts(repo); err != nil || len(list) != 1 {
		t.Fatalf("ListAttempts beside damaged evidence = %v, %v", list, err)
	}
	mustWrite(t, os.WriteFile(filepath.Join(r2ExecDir(repo), i2Sentinel), nil, 0o600))
	if got, err := execution.ReadCheckReceipt(repo, evTestID); err != nil || !reflect.DeepEqual(got, evValidReceipt()) {
		t.Fatalf("read beside damaged executions = %+v, %v", got, err)
	}
}

// TestE1SuccessfulReadsHaveNoSideEffects uses loose and read-only modes, which
// a reader that repairs permissions or takes a lock would change or fail on.
func TestE1SuccessfulReadsHaveNoSideEffects(t *testing.T) {
	for _, mode := range []fs.FileMode{0o755, 0o500} {
		repo := evNewRepo(t)
		e1Put(t, repo, evValidDiskJSON())
		mustWrite(t, os.Chmod(evPath(repo, evTestID), mode&0o444))
		mustWrite(t, os.Chmod(evDir(repo), mode))
		t.Cleanup(func() { // Windows cannot delete read-only files
			_ = os.Chmod(evDir(repo), 0o700)
			_ = os.Chmod(evPath(repo, evTestID), 0o600)
		})
		before := e1Stat(t, repo)
		for range 3 {
			if _, err := execution.ReadCheckReceipt(repo, evTestID); err != nil {
				t.Fatalf("mode %o: %v", mode, err)
			}
		}
		r2AssertUnchanged(t, "repository", before, e1Stat(t, repo))
	}
}
