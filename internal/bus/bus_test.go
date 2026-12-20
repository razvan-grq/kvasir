package bus_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func openTestBus(t *testing.T, opts ...func(*bus.Options)) (*bus.Bus, *fakeClock, *fakeGit, *fakeRunner, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".kvasir")
	clk := newFakeClock(1_000_000_000_000)
	git := newFakeGit("c0")
	runner := &fakeRunner{}
	o := bus.Options{
		Clock:        clk,
		Git:          git,
		ConfigLoader: fakeConfigLoader{cfg: defaultTestConfig()},
		Runner:       runner,
		LockWait:     50 * time.Millisecond,
		BusLockWait:  5 * time.Second,
	}
	for _, fn := range opts {
		fn(&o)
	}
	b, err := bus.Open(dir, o)
	if err != nil {
		t.Fatalf("bus.Open: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	if _, err := b.Init(t.Context(), "main"); err != nil {
		t.Fatalf("bus.Init: %v", err)
	}
	return b, clk, git, runner, dir
}

func assertValidTrace(t *testing.T, dir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatalf("read events.jsonl: %v", err)
	}
	if err := bus.ValidateTrace(bytes.NewReader(data)); err != nil {
		t.Fatalf("events.jsonl trace validation failed: %v\n%s", err, data)
	}
}

func TestEndToEndReviewSettleAndLand(t *testing.T) {
	t.Parallel()
	b, _, git, _, dir := openTestBus(t)
	ctx := t.Context()

	if _, err := b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
		t.Fatalf("OpenStimulus: %v", err)
	}
	h, err := b.Delegate(ctx, bus.DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k-1",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("auth/**")},
		Priority:   model.Priority{CostOfDelay: 10, DurationEst: 1},
	})
	if err != nil {
		t.Fatalf("Delegate: %v", err)
	}
	dup, err := b.Delegate(ctx, bus.DelegateRequest{ID: "H-DUP", Stm: "STM-1", Actor: "claude", DedupeKey: "k-1"})
	if err != nil || dup.ID != h.ID {
		t.Fatalf("idempotent delegate got (%+v, %v), want %s", dup.ID, err, h.ID)
	}
	deliverAndVerifyRiskSlice(t, b, git)
	if settled, err := b.Settle(ctx, "H-1", "claude"); err != nil || settled.Status != model.HandoffSettled {
		t.Fatalf("Settle: (%+v, %v)", settled, err)
	}
	if landed, err := b.Land(ctx, "STM-1", "claude"); err != nil || landed.Status != model.StimulusSettled {
		t.Fatalf("Land: (%+v, %v)", landed, err)
	}
	assertValidTrace(t, dir)
}

func deliverAndVerifyRiskSlice(t *testing.T, b *bus.Bus, git *fakeGit) {
	t.Helper()
	ctx := t.Context()
	claimed, err := b.Claim(ctx, "gemini")
	if err != nil || claimed.ClaimEpoch != 1 {
		t.Fatalf("Claim: (%+v, %v)", claimed, err)
	}
	git.addCommit("c0", "c1", bus.DiffSummary{
		TouchedWrite: []string{"auth/jwt.go"}, AllChangedFiles: []string{"auth/jwt.go"},
		SliceFiles: 1, SliceLOC: 42,
	})
	delivered, err := b.Deliver(ctx, bus.DeliverRequest{
		ID: "H-1", Actor: "gemini", Epoch: 1, DeliveredCommit: "c1",
		Evidence: model.DefaultImplementEvidenceFloor,
	})
	if err != nil || !delivered.RequiresVerify {
		t.Fatalf("Deliver risk slice: (%+v, %v), want requires_verify=true", delivered, err)
	}
	if _, err := b.Settle(ctx, "H-1", "claude"); bus.ExitCodeOf(err) != bus.ExitConflict {
		t.Fatalf("expected conflict settling unverified risk slice, got %v", err)
	}
	runApprovingVerify(t, b, git, "H-1")
}

func runApprovingVerify(t *testing.T, b *bus.Bus, git *fakeGit, pid model.HandoffID) {
	t.Helper()
	ctx := t.Context()
	if _, err := b.Delegate(ctx, bus.DelegateRequest{
		ID: "V-1", Stm: "STM-1", Actor: "claude", ParentID: &pid, DedupeKey: "v-1",
		Kind: model.KindVerify, Capability: "core", ExcludeFamilies: []model.FamilyID{"gemini"},
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("tests/**")},
		Priority:   model.Priority{CostOfDelay: 10, DurationEst: 1},
	}); err != nil {
		t.Fatalf("Delegate verify: %v", err)
	}
	vClaimed, err := b.Claim(ctx, "claude")
	if err != nil {
		t.Fatalf("Claim verify: %v", err)
	}
	git.addCommit("c1", "vc1", bus.DiffSummary{
		TouchedWrite: []string{"tests/jwt_test.go"}, AllChangedFiles: []string{"tests/jwt_test.go"},
		AddedOnly: true, SliceFiles: 1, SliceLOC: 20,
	})
	approve := model.VerdictApprove
	if _, err := b.Deliver(ctx, bus.DeliverRequest{
		ID: vClaimed.ID, Actor: "claude", Epoch: vClaimed.ClaimEpoch, DeliveredCommit: "vc1",
		Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated},
		Verdict:  &approve,
	}); err != nil {
		t.Fatalf("Deliver verify: %v", err)
	}
}

// TestSettleRejectsMidRunReworkAndReviewSpawn tests TR-03 (E_0) and TR-16 (B_0) commit re-checks.
func TestSettleRejectsMidRunReworkAndReviewSpawn(t *testing.T) {
	t.Parallel()
	b, _, git, _, dir := openTestBus(t)
	ctx := t.Context()

	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	_, _ = b.Delegate(ctx, bus.DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k1",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("pkg/**")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	})
	c, _ := b.Claim(ctx, "gemini")
	git.addCommit("c0", "c1", bus.DiffSummary{TouchedWrite: []string{"pkg/a.go"}, AllChangedFiles: []string{"pkg/a.go"}, SliceFiles: 1, SliceLOC: 10})
	_, _ = b.Deliver(ctx, bus.DeliverRequest{
		ID: "H-1", Actor: "gemini", Epoch: c.ClaimEpoch, DeliveredCommit: "c1",
		Evidence: model.DefaultImplementEvidenceFloor,
	})

	// Simulate mid-settle rework (changes claim_epoch/status, violating E_0 / delivered re-check).
	git.onMerge = func() {
		git.onMerge = nil
		if _, err := b.Rework(ctx, "H-1", "claude"); err != nil {
			t.Errorf("mid-settle Rework failed: %v", err)
		}
	}
	if _, err := b.Settle(ctx, "H-1", "claude"); bus.ExitCodeOf(err) != bus.ExitConflict {
		t.Fatalf("expected Settle refusal after mid-run Rework, got %v", err)
	}
	// L14: Verify Rework cleared claimed_by, claimed_at_ns, lease_expires_at_ns on the ready record.
	snap, err := b.Status(ctx)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if snap.Handoffs[0].Status != model.HandoffReady || snap.Handoffs[0].ClaimedBy != nil ||
		snap.Handoffs[0].ClaimedAtNs != nil || snap.Handoffs[0].LeaseExpiresAtNs != nil {
		t.Fatalf("L14: reworked ready handoff must clear lease fields, got %+v", snap.Handoffs[0])
	}
	assertValidTrace(t, dir)
}

// TestMergeLockBoundedWaitReturns75 verifies §13.5 bounded lock wait + stderr progress callback.
func TestMergeLockBoundedWaitReturns75(t *testing.T) {
	t.Parallel()
	var notified atomic.Bool
	blockCh := make(chan struct{})
	enteredCh := make(chan struct{})
	b, _, git, _, _ := openTestBus(t, func(o *bus.Options) {
		o.LockWait = 60 * time.Millisecond
		o.OnLockWait = func(name string, _ time.Duration) {
			if name == "merge.lock" {
				notified.Store(true)
			}
		}
	})
	ctx := t.Context()

	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	_, _ = b.Delegate(ctx, bus.DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k1",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("pkg/**")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	})
	c, _ := b.Claim(ctx, "gemini")
	git.addCommit("c0", "c1", bus.DiffSummary{TouchedWrite: []string{"pkg/a.go"}, AllChangedFiles: []string{"pkg/a.go"}, SliceFiles: 1, SliceLOC: 5})
	_, _ = b.Deliver(ctx, bus.DeliverRequest{
		ID: "H-1", Actor: "gemini", Epoch: c.ClaimEpoch, DeliveredCommit: "c1",
		Evidence: model.DefaultImplementEvidenceFloor,
	})

	git.onMerge = func() {
		close(enteredCh)
		<-blockCh
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = b.Settle(ctx, "H-1", "claude")
	}()
	<-enteredCh

	// Second caller waits up to 60ms, invokes OnLockWait, and exits 75 before touching guards.
	_, err := b.Land(ctx, "STM-1", "claude")
	close(blockCh)
	wg.Wait()

	if bus.ExitCodeOf(err) != bus.ExitLockBusy {
		t.Fatalf("expected ExitLockBusy (75), got %d (%v)", bus.ExitCodeOf(err), err)
	}
	if !notified.Load() {
		t.Fatal("expected OnLockWait progress notification while waiting on merge.lock")
	}
}

// TestLandRefusesRedCommitQueuedRetry verifies TR-22: queued land sees red failed_land_commit.
func TestLandRefusesRedCommitQueuedRetry(t *testing.T) {
	t.Parallel()
	b, _, git, runner, dir := openTestBus(t, func(o *bus.Options) {
		o.LockWait = 2 * time.Second
	})
	ctx := t.Context()

	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	_, _ = b.Delegate(ctx, bus.DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k1",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("pkg/**")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	})
	c, _ := b.Claim(ctx, "gemini")
	git.addCommit("c0", "c1", bus.DiffSummary{TouchedWrite: []string{"pkg/a.go"}, AllChangedFiles: []string{"pkg/a.go"}, SliceFiles: 1, SliceLOC: 5})
	_, _ = b.Deliver(ctx, bus.DeliverRequest{
		ID: "H-1", Actor: "gemini", Epoch: c.ClaimEpoch, DeliveredCommit: "c1",
		Evidence: model.DefaultImplementEvidenceFloor,
	})
	if _, err := b.Settle(ctx, "H-1", "claude"); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	// External push to main forces sync merge; tests fail red.
	git.addCommit("c0", "c_ext", bus.DiffSummary{})
	_ = git.UpdateRef(ctx, "refs/heads/main", "c_ext")
	runner.err = errors.New("red integration run")

	entered := make(chan struct{})
	release := make(chan struct{})
	git.onMerge = func() {
		git.onMerge = nil
		close(entered)
		<-release
	}
	var err1 error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err1 = b.Land(ctx, "STM-1", "claude")
	}()
	<-entered

	// Queued second Land MUST wait on merge.lock, then observe failed_land_commit == M and refuse!
	var err2 error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err2 = b.Land(ctx, "STM-1", "claude")
	}()
	time.Sleep(30 * time.Millisecond)
	close(release)
	wg.Wait()

	if err1 != nil {
		t.Fatalf("first red land should record failed_land_commit cleanly, got %v", err1)
	}
	if bus.ExitCodeOf(err2) != bus.ExitConflict {
		t.Fatalf("TR-22: queued second land must refuse with ExitConflict (5), got %v", err2)
	}
	assertValidTrace(t, dir)
}

func TestPreClaimExpireSweepHaltResetAndRace(t *testing.T) {
	t.Parallel()
	b, clk, _, _, dir := openTestBus(t)
	ctx := t.Context()

	_, _ = b.OpenStimulus(ctx, "STM-1", "claude")
	_, _ = b.Delegate(ctx, bus.DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k1",
		Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("pkg/**")},
		Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
	})
	_, _ = b.Claim(ctx, "gemini")

	// L4: Advance past TTL; claim by gemini fails (already in tried_families) but pre-claim expire stands!
	clk.Advance(150 * time.Second)
	if _, err := b.Claim(ctx, "gemini"); bus.ExitCodeOf(err) != bus.ExitNotFound {
		t.Fatalf("expected ExitNotFound for tried family, got %v", err)
	}
	snap, _ := b.Status(ctx)
	if snap.Handoffs[0].Status != model.HandoffReady || snap.Handoffs[0].ReofferCount != 1 {
		t.Fatalf("L4: pre-claim expire must persist even on refused claim, got %+v", snap.Handoffs[0])
	}

	// L9: Two halts in incident overwrite bus.halt while events.jsonl keeps both.
	if _, err := b.Halt(ctx, "claude", nil, "first"); err != nil {
		t.Fatalf("first Halt: %v", err)
	}
	h2, err := b.Halt(ctx, "gemini", nil, "second")
	if err != nil || h2.Halt == nil || h2.Halt.Reason != "second" {
		t.Fatalf("L9: second Halt mismatch: %+v, %v", h2.Halt, err)
	}
	if _, err := b.Resume(ctx, model.ActorHuman, model.ModeCruise, true, "cleared"); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	// L8: Human reset rebases clock without error.
	clk.Set(500_000_000_000)
	if _, err := b.Reset(ctx, model.ActorHuman); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	// Delegates are refused for the whole drain window, so step past it: otherwise every
	// concurrent call below fails at the KV-16 guard and nothing runs concurrently.
	clk.Advance(101 * time.Second)
	assertConcurrentDelegatesRespectWIP(t, b, 3)
	assertValidTrace(t, dir)
}

// halt may be the first event of a trace: `init` appends none, so a bus halted before any
// stimulus opens must still pass KV-25 validation, as must the resume and second halt after it.
func TestHaltAsFirstEventKeepsTraceValid(t *testing.T) {
	t.Parallel()
	b, _, _, _, dir := openTestBus(t)
	ctx := t.Context()

	if _, err := b.Halt(ctx, "claude", nil, "first"); err != nil {
		t.Fatalf("Halt on a fresh bus: %v", err)
	}
	assertValidTrace(t, dir)
	if _, err := b.Resume(ctx, model.ActorHuman, model.ModeCruise, true, "cleared"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if _, err := b.Halt(ctx, "gemini", nil, "second"); err != nil {
		t.Fatalf("second Halt: %v", err)
	}
	if n, err := b.ValidateTraceFile(ctx); err != nil || n != 3 {
		t.Fatalf("ValidateTraceFile: got %d events, err %v; want 3 valid events", n, err)
	}

	// Mode tracking stays live after the seed: the second halt leaves cruise, not incident.
	events := readEvents(t, dir)
	const fromCruise = `"from_status":"cruise"`
	last := strings.LastIndex(events, fromCruise)
	bad := events[:last] + `"from_status":"incident"` + events[last+len(fromCruise):]
	if err := bus.ValidateTrace(strings.NewReader(bad)); err == nil {
		t.Fatal("ValidateTrace accepted a halt whose from_status contradicts the tracked mode")
	}
}

func readEvents(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatalf("read events.jsonl: %v", err)
	}
	return string(data)
}

func TestRejectsTraversalRecordIDs(t *testing.T) {
	t.Parallel()
	b, _, _, _, _ := openTestBus(t)
	ctx := t.Context()

	for _, bad := range []model.StimulusID{"", ".", "..", "../bus", "a/b", ".hidden"} {
		if _, err := b.OpenStimulus(ctx, bad, "claude"); bus.ExitCodeOf(err) != bus.ExitConflict {
			t.Fatalf("OpenStimulus(%q) should fail with ExitConflict, got %v", bad, err)
		}
	}
	if _, err := b.OpenStimulus(ctx, "STM-SAFE", "claude"); err != nil {
		t.Fatalf("OpenStimulus(STM-SAFE): %v", err)
	}
	for _, bad := range []model.HandoffID{"", ".", "..", "../bus", "a/b", ".hidden"} {
		_, err := b.Delegate(ctx, bus.DelegateRequest{
			ID: bad, Stm: "STM-SAFE", Actor: "claude", DedupeKey: model.DedupeKey("k-" + string(bad)),
			Kind: model.KindImplement, Capability: "core",
			WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("pkg/a.go")},
			Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
		})
		if bus.ExitCodeOf(err) != bus.ExitConflict {
			t.Fatalf("Delegate(%q) should fail with ExitConflict, got %v", bad, err)
		}
	}
}

// A handoff ID is never reusable: delegating it again under a new dedupe key must refuse and
// leave the existing record untouched, whether that record is live, in another stimulus, or in dlq/.
func TestDelegateRejectsExistingHandoffID(t *testing.T) {
	t.Parallel()
	b, clk, _, _, dir := openTestBus(t)
	ctx := t.Context()
	implement := func(id model.HandoffID, stm model.StimulusID, key, path string) bus.DelegateRequest {
		return bus.DelegateRequest{
			ID: id, Stm: stm, Actor: "claude", DedupeKey: model.DedupeKey(key),
			Kind: model.KindImplement, Capability: "core",
			WriteScope: []model.ScopeEntry{model.MustParseScopeEntry(path)},
			Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
		}
	}
	for _, stm := range []model.StimulusID{"STM-1", "STM-2"} {
		if _, err := b.OpenStimulus(ctx, stm, "claude"); err != nil {
			t.Fatalf("OpenStimulus(%s): %v", stm, err)
		}
	}
	if _, err := b.Delegate(ctx, implement("H-1", "STM-1", "k1", "pkg/a.go")); err != nil {
		t.Fatalf("Delegate(H-1): %v", err)
	}
	claimed, err := b.Claim(ctx, "gemini")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	collisions := []struct {
		name string
		req  bus.DelegateRequest
	}{
		{"same stimulus, new dedupe key", implement("H-1", "STM-1", "k2", "pkg/b.go")},
		{"other stimulus", implement("H-1", "STM-2", "k1", "pkg/c.go")},
	}
	for _, tc := range collisions {
		if _, err := b.Delegate(ctx, tc.req); bus.ExitCodeOf(err) != bus.ExitConflict {
			t.Fatalf("%s: Delegate on a claimed handoff ID should fail with ExitConflict, got %v", tc.name, err)
		}
	}
	assertHandoffUnchanged(t, b, claimed)

	// The idempotent duplicate (same stimulus and dedupe key) still returns the existing record.
	if again, err := b.Delegate(ctx, implement("H-1", "STM-1", "k1", "pkg/a.go")); err != nil || again.ClaimEpoch != claimed.ClaimEpoch {
		t.Fatalf("idempotent Delegate: got epoch %d, err %v; want epoch %d", again.ClaimEpoch, err, claimed.ClaimEpoch)
	}

	dead := failUntilDLQ(t, b, clk, claimed)
	if _, err := b.Delegate(ctx, implement("H-1", "STM-1", "k3", "pkg/d.go")); bus.ExitCodeOf(err) != bus.ExitConflict {
		t.Fatalf("Delegate on a dlq handoff ID should fail with ExitConflict, got %v", err)
	}
	assertHandoffUnchanged(t, b, dead)
	assertValidTrace(t, dir)
}

func assertHandoffUnchanged(t *testing.T, b *bus.Bus, want model.Handoff) {
	t.Helper()
	snap, err := b.Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(snap.Handoffs) != 1 {
		t.Fatalf("want exactly 1 handoff, got %d", len(snap.Handoffs))
	}
	got := snap.Handoffs[0]
	if got.Stm != want.Stm || got.DedupeKey != want.DedupeKey || got.Status != want.Status ||
		got.ClaimEpoch != want.ClaimEpoch || !slices.Equal(got.WriteScope, want.WriteScope) {
		t.Fatalf("handoff %s was mutated by a refused delegate:\n got %+v\nwant %+v", want.ID, got, want)
	}
}

// failUntilDLQ fails the claimed handoff, then re-claims and fails it until reoffers run out.
func failUntilDLQ(t *testing.T, b *bus.Bus, clk *fakeClock, h model.Handoff) model.Handoff {
	t.Helper()
	ctx := t.Context()
	for range 8 {
		failed, err := b.Fail(ctx, h.ID, *h.ClaimedBy, h.ClaimEpoch)
		if err != nil {
			t.Fatalf("Fail(%s): %v", h.ID, err)
		}
		if failed.Status == model.HandoffDLQ {
			return failed
		}
		clk.Advance(time.Hour)
		if h, err = claimByAny(ctx, b); err != nil {
			t.Fatalf("re-claim %s: %v", failed.ID, err)
		}
	}
	t.Fatalf("handoff %s never reached dlq", h.ID)
	return model.Handoff{}
}

func claimByAny(ctx context.Context, b *bus.Bus) (model.Handoff, error) {
	var lastErr error
	for _, family := range []model.FamilyID{"gemini", "claude", "codex"} {
		h, err := b.Claim(ctx, family)
		if err == nil {
			return h, nil
		}
		lastErr = err
	}
	return model.Handoff{}, lastErr
}

// assertConcurrentDelegatesRespectWIP races six delegates on one *Bus (run under -race) and
// checks that exactly wantOK fit under limits.max_wip_per_stimulus while the rest refuse with KV-12.
func assertConcurrentDelegatesRespectWIP(t *testing.T, b *bus.Bus, wantOK int) {
	t.Helper()
	errs := make([]error, 6)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = b.Delegate(t.Context(), bus.DelegateRequest{
				ID: model.HandoffID(fmt.Sprintf("HP-%d", i)), Stm: "STM-1", Actor: "claude",
				DedupeKey: model.DedupeKey(fmt.Sprintf("kp-%d", i)), Kind: model.KindImplement, Capability: "core",
				WriteScope: []model.ScopeEntry{model.MustParseScopeEntry(fmt.Sprintf("race/p%d.go", i))},
				Priority:   model.Priority{CostOfDelay: 1, DurationEst: 1},
			})
		})
	}
	wg.Wait()
	ok := 0
	for i, err := range errs {
		switch {
		case err == nil:
			ok++
		case bus.ExitCodeOf(err) != bus.ExitConflict || !strings.Contains(err.Error(), "KV-12"):
			t.Fatalf("concurrent delegate %d: want success or a KV-12 WIP refusal, got %v", i, err)
		}
	}
	if ok != wantOK {
		t.Fatalf("concurrent delegates: %d succeeded, want %d: %v", ok, wantOK, errs)
	}
}
