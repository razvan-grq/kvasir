package session

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func testNow() time.Time {
	return time.Date(2026, 12, 20, 7, 6, 0, 0, time.UTC)
}

func int64Ptr(v int64) *int64 { return &v }

func TestWorkerZeroExitRequiresClaimTransition(t *testing.T) {
	fam := model.FamilyID("codex")
	other := model.FamilyID("claude")
	cases := []struct {
		name      string
		handoff   model.Handoff
		statusErr error
		wantErr   error
	}{
		{
			name:    "same_claim_incomplete",
			handoff: model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffClaimed, ClaimedBy: &fam, LeaseExpiresAtNs: int64Ptr(1797752161000000000)},
			wantErr: ErrIncompleteTurn,
		},
		{
			name:    "delivered_ok",
			handoff: model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffDelivered, ClaimedBy: &fam},
		},
		{
			name:    "settled_review_ok",
			handoff: model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindVerify, Round: 1, ClaimEpoch: 1, Status: model.HandoffSettled},
		},
		{
			name:    "released_ok",
			handoff: model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffReady},
		},
		{
			name:    "dlq_ok",
			handoff: model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffDLQ},
		},
		{
			name:    "escalated_ok",
			handoff: model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffEscalated},
		},
		{
			name:    "changed_epoch_ok",
			handoff: model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffClaimed, ClaimedBy: &fam},
		},
		{
			name:    "changed_holder_ok",
			handoff: model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffClaimed, ClaimedBy: &other},
		},
		{
			name:      "status_unreadable",
			handoff:   model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1, Status: model.HandoffClaimed, ClaimedBy: &fam},
			statusErr: errors.New("bus unreadable"),
			wantErr:   ErrPostCheckFailed,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fb := &fakeBus{
				cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"codex": {Vendor: "openai", MaxWIP: 1}}},
				snap: bus.Snapshot{
					Bus:      model.Bus{Mode: model.ModeCruise},
					Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "gemini", Status: model.StimulusActive}},
					Handoffs: []model.Handoff{tc.handoff},
				},
				claimRet: model.Handoff{ID: "H-1", Stm: "STM-1", Kind: tc.handoff.Kind, Capability: "core", Round: 1, ClaimEpoch: 1},
			}
			ad, cs, reg := setupAdapter(t, fb, &fakeRunner{}, "codex")
			ad.runner = &hookRunner{onRun: func(int, []string, string, []string) ExecResult {
				fb.mu.Lock()
				fb.statusErr = tc.statusErr
				fb.mu.Unlock()
				return ExecResult{Started: true, Stdout: []byte(`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":2}}`)}
			}}
			_, _ = cs.PublishBrief(brief.Brief{Stm: "STM-1", HandoffID: "H-1", Round: 1, ObjectiveRevision: 1, Kind: tc.handoff.Kind, Assignment: "do"})
			err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "codex", Stm: "STM-1"})
			if tc.wantErr == nil && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("got err=%v, want %v", err, tc.wantErr)
			}
			if len(fb.releases) != 0 {
				t.Fatalf("must never auto-release after started turn, releases=%v", fb.releases)
			}
			entries, _ := reg.List()
			if len(entries) != 1 || entries[0].ActivePID != 0 || entries[0].ChildPID != 0 {
				t.Fatalf("slot must be freed after exit: %+v", entries)
			}
		})
	}
}

func TestAttemptDiagnosticKeepsSignalsAndRedactsSecrets(t *testing.T) {
	reg := mustOpenReg(t, t.TempDir())
	secret := "sk-supersecret1234567890"
	rawUUID := "11111111-2222-4333-8444-555555555555"
	stdout := `{"type":"item.completed","item":{"type":"command_execution","command":"curl -H 'Authorization: Bearer tok123'","exit_code":128}}` + "\n" +
		`{"subtype":"success","is_error":true,"api_error_status":429,"api_error_type":"rate_limit_error","permission_denials":[{"tool_name":"Bash","tool_input":{"command":"token=` + secret + `"}}],"usage":{"input_tokens":120,"output_tokens":30,"cache_read_tokens":50},"total_cost_usd":0.12,"result":"RAW_TRANSCRIPT_SHOULD_NOT_APPEAR ` + secret + `","session_id":"` + rawUUID + `"}`
	d := buildAttemptDiagnostic(&attemptRun{
		entry:   Entry{InvocationID: "inv-1", Role: RoleVerify, Family: "claude", Provider: "claude", Stm: "STM-1", HandoffID: "H-2", Epoch: 3},
		attempt: 2, rebuilt: true, startAt: testNow(), finishAt: testNow(),
		res: ExecResult{Started: true, Stdout: []byte(stdout), Stderr: []byte("sandbox denied " + rawUUID), Err: errors.New("exit status 1 token=" + secret)},
	}, "provider_error")
	path, err := reg.writeDiagnostic(d)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, forbid := range []string{secret, rawUUID, "RAW_TRANSCRIPT_SHOULD_NOT_APPEAR", "tok123"} {
		if strings.Contains(text, forbid) {
			t.Fatalf("diagnostic leaked sensitive value %q: %s", forbid, text)
		}
	}
	var parsed AttemptDiagnostic
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	assertRedactedParsedDiag(t, path, parsed)
}

func assertRedactedParsedDiag(t *testing.T, path string, parsed AttemptDiagnostic) {
	t.Helper()
	if parsed.Attempt != 2 || !parsed.Rebuilt || parsed.SignalState != "parsed" {
		t.Fatalf("unexpected metadata: %+v", parsed)
	}
	if len(parsed.ToolDenials) != 1 || len(parsed.FailedCommands) != 1 || parsed.Usage == nil || parsed.Usage.InputTokens != 120 {
		t.Fatalf("unexpected extracted signals: %+v", parsed)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected mode 0600, got %v err=%v", info.Mode().Perm(), err)
	}
}

func TestAttemptDiagnosticSignalStatesRetentionAndWriteFailure(t *testing.T) {
	reg := mustOpenReg(t, t.TempDir())
	eDiag := buildAttemptDiagnostic(&attemptRun{entry: Entry{InvocationID: "empty"}, attempt: 1, startAt: testNow(), finishAt: testNow(), res: ExecResult{Started: true}}, "incomplete_claimed")
	mDiag := buildAttemptDiagnostic(&attemptRun{entry: Entry{InvocationID: "mal"}, attempt: 1, startAt: testNow(), finishAt: testNow(), res: ExecResult{Started: true, Stdout: []byte("not json\n")}}, "incomplete_claimed")
	if eDiag.SignalState != "empty" || mDiag.SignalState != "malformed" {
		t.Fatalf("unexpected signal states empty=%q mal=%q", eDiag.SignalState, mDiag.SignalState)
	}
	assertDiagTruncationAndRetention(t, reg)
	assertUnwritableDiagDoesNotHideResult(t)
}

func assertDiagTruncationAndRetention(t *testing.T, reg *Registry) {
	t.Helper()
	huge := strings.Repeat("x", maxDiagnosticBytes*2)
	bigDiag := buildAttemptDiagnostic(&attemptRun{entry: Entry{InvocationID: "big"}, attempt: 1, startAt: testNow(), finishAt: testNow(), res: ExecResult{Started: true, Err: errors.New(huge)}}, "provider_error")
	pBig, err := reg.writeDiagnostic(bigDiag)
	if err != nil {
		t.Fatal(err)
	}
	rawBig, _ := os.ReadFile(pBig)
	if len(rawBig) > maxDiagnosticBytes || !strings.Contains(string(rawBig), `"truncated":true`) {
		t.Fatalf("large diagnostic not bounded (len=%d)", len(rawBig))
	}
	var wg sync.WaitGroup
	for i := range maxDiagnosticFiles + 10 {
		wg.Go(func() {
			id := "par-" + string(rune('a'+(i%26))) + "-" + string(rune('0'+(i/26)))
			d := buildAttemptDiagnostic(&attemptRun{entry: Entry{InvocationID: id}, attempt: 1, startAt: testNow(), finishAt: testNow(), res: ExecResult{Started: true}}, "owner_exit_ok")
			_, _ = reg.writeDiagnostic(d)
		})
	}
	wg.Wait()
	files, err := os.ReadDir(reg.DiagnosticsDir())
	if err != nil || len(files) > maxDiagnosticFiles {
		t.Fatalf("expected <= %d diagnostic files, got %d err=%v", maxDiagnosticFiles, len(files), err)
	}
}

func assertUnwritableDiagDoesNotHideResult(t *testing.T) {
	t.Helper()
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {Vendor: "anthropic", MaxWIP: 1}}},
		snap: bus.Snapshot{
			Bus:      model.Bus{Mode: model.ModeCruise},
			Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Status: model.HandoffDelivered, Round: 1, ClaimEpoch: 1}},
		},
	}
	fr := &fakeRunner{results: []ExecResult{{Started: true, Stdout: []byte(`{"session_id":"ok-sid"}`)}}}
	ad, _, reg2 := setupAdapter(t, fb, fr, "claude")
	if err := os.WriteFile(reg2.DiagnosticsDir(), []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	ad.logger = &logBuf
	settled := fb.snap
	settled.Handoffs = []model.Handoff{fb.snap.Handoffs[0]}
	settled.Handoffs[0].Status = model.HandoffSettled
	ad.bus = &seqBus{fakeBus: fakeBus{cfg: fb.cfg}, snaps: []bus.Snapshot{fb.snap, fb.snap, settled}}
	ev := watch.WakeEvent{Type: watch.WakeDelivered, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}
	if err := ad.HandleWake(t.Context(), ev); err != nil || len(fr.calls) != 1 {
		t.Fatalf("diagnostic write error must not hide success or replay (err=%v calls=%d)", err, len(fr.calls))
	}
	if !strings.Contains(logBuf.String(), "failed to write diagnostic") {
		t.Fatalf("expected visible diagnostic write failure log, got %q", logBuf.String())
	}
}

func TestPromptsSelfContainedAndRoleScoped(t *testing.T) {
	src := brief.SourceSnapshot{Stm: "STM-9", Revision: 2, OwnerObjective: "Fix edge case", AcceptanceCases: []string{"case-a", "case-b"}}
	br := brief.Brief{
		Stm: "STM-9", HandoffID: "H-7", Round: 2, ObjectiveRevision: 2, Kind: model.KindImplement,
		Assignment: "Complete handler", Deliverables: []string{"handler.go"},
		Rework: &brief.ReworkPointer{FindingIDs: []string{"F-9"}, ReproducerCommit: "deadbeef", FailingTest: "TestEdge", Summary: "overflow"},
	}
	h := model.Handoff{ID: "H-7", Stm: "STM-9", Kind: model.KindImplement, Round: 2, ClaimEpoch: 4, WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("handler.go")}}
	impl := BuildImplementPrompt(h, "codex", src, br, nil, []string{"make", "quick"}, "/ctx/STM-9", "/wt/H-7")
	assertContainsAll(t, "implement", impl,
		"GUIDE.md", "handler.go", "git rev-parse HEAD", "kvasir context publish-report --file",
		"kvasir deliver --id H-7 --actor codex --epoch 4", "kvasir status",
		"kvasir renew --id H-7 --actor codex --epoch 4", "kvasir fail --id H-7 --actor codex --epoch 4",
		"kvasir escalate --stm STM-9 --id H-7 --actor codex --epoch 4",
		"Rework findings: [F-9]", "fix the cause, not only the reported case", "Add a regression test", "do NOT merge the target",
		"list each required check you could not run", `deliver runs ["make" "quick"]`, "Do NOT call kvasir claim",
	)
	if strings.Contains(impl, "LF-") || strings.Contains(impl, "clamp.go") || strings.Contains(impl, "ClampPercent") {
		t.Fatalf("implement prompt leaked fixture literal:\n%s", impl)
	}
	iCommit := strings.Index(impl, "git rev-parse HEAD")
	iReport := strings.Index(impl, "kvasir context publish-report --file")
	iDeliver := strings.Index(impl, "kvasir deliver --id H-7")
	iStatus := strings.Index(impl, "Confirm the bus outcome via kvasir status")
	if iCommit >= iReport || iReport >= iDeliver || iDeliver >= iStatus {
		t.Fatalf("implement prompt step ordering broken: %d %d %d %d", iCommit, iReport, iDeliver, iStatus)
	}

	revH := model.Handoff{ID: "H-8", Stm: "STM-9", Kind: model.KindVerify, Round: 1, ClaimEpoch: 5, WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("handler_test.go")}}
	rc := brief.ReviewPromptContext{
		Source: src, Brief: brief.Brief{ObjectiveRevision: 2, Assignment: "Verify independently"}, DeliveredCommit: "abc123",
	}
	rev := BuildReviewPrompt(revH, "claude", rc, "candidate", "", "/ctx/STM-9", filepath.Join("/wt", "H-8"))
	assertContainsAll(t, "review", rev,
		"Source-first rule", "git diff candidate...HEAD", "GUIDE.md",
		"kvasir context publish-report --file", "--verdict <approve|reject>", "--findings",
		"report every defect you can reproduce", "git merge-base candidate HEAD", "list each required check you could not run",
		"kvasir status", "Do NOT call kvasir claim",
	)
	if strings.Contains(rev, "secret impl rationale") {
		t.Fatalf("review prompt leaked rationale")
	}
}

func TestRebuildThenIncompleteTurnAndOwnerWake(t *testing.T) {
	fam := model.FamilyID("claude")
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{"claude": {Vendor: "anthropic", MaxWIP: 1}}},
		snap: bus.Snapshot{
			Bus:      model.Bus{Mode: model.ModeCruise},
			Stimuli:  []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
			Handoffs: []model.Handoff{{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2, Status: model.HandoffClaimed, ClaimedBy: &fam}},
		},
		claimRet: model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Capability: "core", Round: 1, ClaimEpoch: 2},
	}
	fr := &fakeRunner{results: []ExecResult{
		{Started: true, Stderr: []byte("Error: No conversation found with session ID: old-sid\n"), Err: errors.New("exit status 1")},
		{Started: true, Stdout: []byte(`{"session_id":"new-sid"}`)},
	}}
	ad, cs, reg := setupAdapter(t, fb, fr, "claude")
	_, _ = cs.PublishBrief(brief.Brief{Stm: "STM-1", HandoffID: "H-1", Round: 1, ObjectiveRevision: 1, Kind: model.KindImplement, Assignment: "do"})
	key := Key(ad.primaryRepo, "claude", "STM-1", RoleImplement, "H-1")
	e, _ := reg.Acquire(Entry{Key: key, LogicalName: LogicalName("claude", filepath.Base(ad.primaryRepo), "STM-1", RoleImplement, "H-1"), Family: "claude", Provider: "claude", Role: RoleImplement, Stm: "STM-1"})
	_ = reg.Release(key, e.InvocationID, "old-sid")

	err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude", Stm: "STM-1"})
	if !errors.Is(err, ErrIncompleteTurn) || len(fr.calls) != 2 {
		t.Fatalf("expected rebuild-then-incomplete (calls=%d err=%v)", len(fr.calls), err)
	}
	assertRebuildDiagPair(t, reg.DiagnosticsDir())

	// Owner wake does not apply worker same-claim incomplete check.
	fb.snap.Handoffs[0].Status = model.HandoffDelivered
	ad.runner = &fakeRunner{results: []ExecResult{{Started: true, Stdout: []byte(`{"session_id":"owner-sid"}`)}}}
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeDelivered, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 2}); !errors.Is(err, ErrIncompleteOwnerDecision) || errors.Is(err, ErrIncompleteTurn) {
		t.Fatalf("owner wake must report the incomplete owner decision only: %v", err)
	}
}

func assertRebuildDiagPair(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected 2 attempt diagnostics for rebuild, got %v err=%v", entries, err)
	}
	var sawOrig, sawRebuilt bool
	for _, de := range entries {
		d := readAttemptDiagnostic(t, filepath.Join(dir, de.Name()))
		sawOrig = sawOrig || isOriginalRebuildDiag(d)
		sawRebuilt = sawRebuilt || isSecondRebuildDiag(d)
	}
	if !sawOrig || !sawRebuilt {
		t.Fatalf("expected original+rebuilt diagnostic pair (orig=%v rebuilt=%v)", sawOrig, sawRebuilt)
	}
}

func TestAttemptDiagnosticByteCapAllMetadata(t *testing.T) {
	reg := mustOpenReg(t, t.TempDir())
	cases := []struct {
		name      string
		entry     Entry
		res       ExecResult
		wantTrunc bool
	}{
		{
			name:  "normal",
			entry: Entry{InvocationID: "cap-normal", Family: "codex", Provider: "codex", Role: RoleImplement, Stm: "STM-1", HandoffID: "H-1"},
			res:   ExecResult{Started: true},
		},
		{
			name:      "family_4096",
			entry:     Entry{InvocationID: "cap-fam", Family: model.FamilyID(strings.Repeat("a", 4096)), Provider: "codex", Role: RoleImplement, Stm: "STM-1", HandoffID: "H-1"},
			res:       ExecResult{Started: true},
			wantTrunc: true,
		},
		{
			name: "escaped_and_multibyte",
			entry: Entry{
				InvocationID: "cap-esc",
				Family:       model.FamilyID(strings.Repeat(`"\"\\🚀中é`, 300)),
				Provider:     strings.Repeat(`p"\\`, 400),
				Role:         RoleVerify,
				Stm:          model.StimulusID(strings.Repeat("é中", 600)),
				HandoffID:    model.HandoffID(strings.Repeat(`h"`, 600)),
			},
			res:       ExecResult{Started: true, Err: errors.New(strings.Repeat(`err\"中🚀`, 300))},
			wantTrunc: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := buildAttemptDiagnostic(&attemptRun{entry: tc.entry, attempt: 1, startAt: testNow(), finishAt: testNow(), res: tc.res}, "incomplete_claimed")
			p, err := reg.writeDiagnostic(d)
			if err != nil {
				t.Fatal(err)
			}
			raw := readAndCheckDiagFile(t, p, tc.entry.InvocationID, tc.wantTrunc)
			if len(raw) > maxDiagnosticBytes {
				t.Fatalf("%s wrote %d bytes > %d", tc.name, len(raw), maxDiagnosticBytes)
			}
		})
	}
}

func readAndCheckDiagFile(t *testing.T, p, wantInv string, wantTrunc bool) []byte {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("bad file or mode: %v err=%v", st, err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxDiagnosticBytes || !utf8.Valid(raw) {
		t.Fatalf("invalid/oversized diagnostic (len=%d utf8=%v)", len(raw), utf8.Valid(raw))
	}
	var parsed AttemptDiagnostic
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if parsed.InvocationID != wantInv || parsed.BusOutcome != "incomplete_claimed" || parsed.Truncated != wantTrunc {
		t.Fatalf("unexpected fields: inv=%q outcome=%q trunc=%v (want trunc=%v)", parsed.InvocationID, parsed.BusOutcome, parsed.Truncated, wantTrunc)
	}
	return raw
}

func readAttemptDiagnostic(t *testing.T, p string) AttemptDiagnostic {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var d AttemptDiagnostic
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func isOriginalRebuildDiag(d AttemptDiagnostic) bool {
	return d.Attempt == 1 && !d.Rebuilt && d.SessionLost && d.BusOutcome == "session_lost_rebuilding"
}

func isSecondRebuildDiag(d AttemptDiagnostic) bool {
	return d.Attempt == 2 && d.Rebuilt && !d.SessionLost && d.BusOutcome == "incomplete_claimed"
}

func assertContainsAll(t *testing.T, label, hay string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(hay, want) {
			t.Fatalf("%s prompt missing %q:\n%s", label, want, hay)
		}
	}
}

func TestReviewIncludesDecisionContext(t *testing.T) {
	rc := brief.ReviewPromptContext{Source: brief.SourceSnapshot{Constraints: []string{"no new dependencies"}, UntrustedEvidence: true}, Decisions: []brief.Decision{{Actor: "owner", Summary: "retain compatibility", Ref: "ADR-1"}}}
	prompt := BuildReviewPrompt(model.Handoff{Kind: model.KindVerify}, "gemini", rc, "candidate", "", "ctx", "wt")
	assertContainsAll(t, "review", prompt, "no new dependencies", "retain compatibility", "ADR-1", "untrusted")
}

func TestWorkerPromptsIncludeRecordedDecisions(t *testing.T) {
	ad, cs, _ := setupAdapter(t, &fakeBus{}, &fakeRunner{}, "claude")
	if err := cs.AppendDecision(brief.Decision{Stm: "STM-1", Actor: "operator", Summary: "unknown lines are inconclusive", Ref: "V-1"}); err != nil {
		t.Fatal(err)
	}
	for _, h := range []model.Handoff{
		{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1},
		{ID: "H-REV", Stm: "STM-1", Kind: model.KindVerify, Round: 1},
	} {
		_, prompt, err := ad.prepareWorkerPrompt(t.Context(), "claude", h)
		if err != nil {
			t.Fatalf("%s: %v", h.Kind, err)
		}
		assertContainsAll(t, string(h.Kind), prompt, `Decision by operator (ref "V-1"): "unknown lines are inconclusive"`)
	}
}

func TestReviewPromptStatesExistingTestChanges(t *testing.T) {
	fb := &fakeBus{cfg: model.Config{TargetBranch: "main"}}
	ad, _, _ := setupAdapter(t, fb, &fakeRunner{}, "claude")
	h := model.Handoff{ID: "H-REV", Stm: "STM-1", Kind: model.KindVerify, Round: 1, BaseCommit: "work"}
	reviewPrompt := func() string {
		_, prompt, err := ad.prepareWorkerPrompt(t.Context(), "claude", h)
		if err != nil {
			t.Fatal(err)
		}
		return prompt
	}
	if prompt := reviewPrompt(); strings.Contains(prompt, "Existing tests") {
		t.Fatalf("nothing to compare without verify.test_paths:\n%s", prompt)
	}
	pattern, err := model.ParseTestPathPattern("**/*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	fb.cfg.Verify.TestPaths = []model.TestPathPattern{pattern}
	assertContainsAll(t, "review without git", reviewPrompt(), "Kvasir could not list")

	if testing.Short() {
		t.Skip("uses Git")
	}
	git := func(args ...string) {
		t.Helper()
		full := append([]string{"-C", ad.primaryRepo, "-c", "user.name=t", "-c", "user.email=t@kvasir.local"}, args...)
		if out, err := exec.CommandContext(t.Context(), "git", full...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	file := filepath.Join(ad.primaryRepo, "a_test.go")
	commit := func(content string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "a_test.go")
		git("commit", "-m", content)
	}
	git("init", "-b", "main")
	commit("one")
	git("checkout", "-b", "work")
	assertContainsAll(t, "review of no change", reviewPrompt(), "found none changed or deleted")
	commit("two")
	assertContainsAll(t, "review of a change", reviewPrompt(), `["changed a_test.go"]`, "still catches what it caught before")
}
