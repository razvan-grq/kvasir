package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

const (
	t1VerifyTestCmd       = "go test -v -count=1 ./..."
	t1ControlFindingID    = "T1_CONTROL_TEST_FAILED"
	t1ControlTestName     = "TestT1Control"
	t1ControlPkg          = "example.com/t1"
	t1ControlFailDiagLine = "    foo_test.go:7: expected T1Ready() to return true"
)

var disqualifyingMarkers = []string{
	"[build failed]",
	"[setup failed]",
	"[no test files]",
	"[no tests to run]",
	"(cached)",
	"[cached]",
}

type recoveryAssignment struct {
	repo       string
	kvasirBin  string
	ctxDir     string
	stm        model.StimulusID
	handoffID  model.HandoffID
	kind       model.HandoffKind
	family     model.FamilyID
	round      int
	epoch      model.ClaimEpoch
	expectSHA  string
	expectWT   string
	draftPath  string
	draftName  string
	workingDir string
}

type statusEnvelope struct {
	Data struct {
		Progress struct {
			Handoffs []statusHandoff `json:"handoffs"`
		} `json:"progress"`
	} `json:"data"`
}

type statusHandoff struct {
	ID              model.HandoffID     `json:"id"`
	Stm             model.StimulusID    `json:"stm"`
	Kind            model.HandoffKind   `json:"kind"`
	Status          model.HandoffStatus `json:"status"`
	Round           int                 `json:"round"`
	Epoch           model.ClaimEpoch    `json:"epoch"`
	Holder          model.FamilyID      `json:"holder"`
	Worktree        string              `json:"worktree"`
	DeliveredCommit model.CommitHash    `json:"delivered_commit"`
	Verdict         string              `json:"verdict"`
}

type goTestEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

type rerunEvidence struct {
	sawRun       bool
	sawPass      bool
	sawFail      bool
	sawSkip      bool
	sawOtherFail bool
	sawNoTests   bool
	sawBuildFail bool
	sawOtherPkg  bool
	pkgPassCount int
	pkgFailCount int
}

// runVerifyInterrupt commits the review test, runs it verbosely (uncached),
// publishes the matching report, records the ready marker if configured, and
// exits cleanly WITHOUT calling `kvasir deliver`.
func runVerifyInterrupt() error {
	if kind := os.Getenv("KVASIR_HANDOFF_KIND"); kind != string(model.KindVerify) {
		return fmt.Errorf("verify-interrupt requires KVASIR_HANDOFF_KIND=verify, got %q", kind)
	}
	kvasirBin := os.Getenv("KVASIR_T1_BIN")
	if kvasirBin == "" {
		return errors.New("KVASIR_T1_BIN is required")
	}
	commit, testOut, findings, err := commitAndVerifyInterruptTest(os.Getenv("KVASIR_T1_DRAFT_NAME"))
	if err != nil {
		return err
	}
	draftPath, err := resolveDraftPath()
	if err != nil {
		return err
	}
	if err := writeDraft(draftPath, commit, "t1 verify report", []string{t1VerifyTestCmd}, testOut, findings); err != nil {
		return err
	}
	if err := runKvasir(kvasirBin, "context", "publish-report", "--file", draftPath); err != nil {
		return err
	}
	if readyPath := os.Getenv("KVASIR_T1_READY_FILE"); readyPath != "" {
		if err := writeReadyMarker(readyPath, commit, draftPath); err != nil {
			return err
		}
	}
	// Omit filesystem paths and provider credentials from stdout; the marker carries test wiring.
	_, _ = fmt.Fprintln(os.Stdout, `{"session_id":"t1-verify-interrupt-conv","conversation_id":"t1-verify-interrupt-conv","status":"SUCCESS"}`)
	return nil
}

func commitAndVerifyInterruptTest(draftName string) (string, string, []brief.FindingNote, error) {
	if err := checkWorktreeClean(draftName); err != nil {
		return "", "", nil, err
	}
	commit, err := commitChange("foo_test.go", reviewTestSrc, "t1 verify commit")
	if err != nil {
		return "", "", nil, err
	}
	if err := checkWorktreeClean(draftName); err != nil {
		return "", "", nil, err
	}
	if err := verifyCommittedFilesOnDisk(commit); err != nil {
		return "", "", nil, err
	}
	testOut, findings, err := runVerifyInterruptTest(commit)
	if err != nil {
		return "", "", nil, err
	}
	return commit, testOut, findings, nil
}

func runVerifyInterruptTest(commit string) (string, []brief.FindingNote, error) {
	stdout, stderr, testErr := runIsolatedGoTest(commit, "test", "-v", "-count=1", "./...")
	if strings.TrimSpace(stderr) != "" {
		return "", nil, fmt.Errorf("verify-interrupt go test emitted stderr: %s", strings.TrimSpace(stderr))
	}
	testOut := strings.TrimSpace(stdout)
	if testErr != nil && testOut == "" {
		return "", nil, fmt.Errorf("verify-interrupt go test failed: %w", testErr)
	}
	findings := verifyFindingsForResult(testOut, testErr)
	if _, err := classifyReportVerdict(testOut, findings); err != nil {
		return "", nil, fmt.Errorf("verify-interrupt produced inconclusive test evidence: %w", err)
	}
	return testOut, findings, nil
}

// runVerifyContinue resumes an interrupted reviewer directly in the registered
// held worktree WITHOUT claiming again or overwriting the published report.
//
// Attribution limitation: because a direct stub launch runs outside
// `kvasir wake-worker`, no new session registry invocation, attempt diagnostic,
// or internal/execution Start/Outcome record is written for this continuation.
// The original execution record remains `incomplete_claimed` even after the
// reviewer delivers via `kvasir deliver`.
func runVerifyContinue() error {
	a, err := loadRecoveryAssignment()
	if err != nil {
		return err
	}
	hp, err := readClaimedHandoff(a)
	if err != nil {
		return err
	}
	commit, err := verifyHeldWorktree(a, hp)
	if err != nil {
		return err
	}
	rep, err := verifyPublishedReport(a, commit)
	if err != nil {
		return err
	}
	verdict, err := rerunAndCheckVerdict(rep, commit)
	if err != nil {
		return err
	}
	if err := deliverHandoff(a.kvasirBin, commit, verdict); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(os.Stdout, `{"mode":"verify-continue","status":"SUCCESS","verdict":%q}`+"\n", verdict)
	return nil
}

func loadRecoveryAssignment() (recoveryAssignment, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return recoveryAssignment{}, err
	}
	a := recoveryAssignment{
		repo:       os.Getenv("KVASIR_REPO"),
		kvasirBin:  os.Getenv("KVASIR_T1_BIN"),
		ctxDir:     os.Getenv("KVASIR_CONTEXT_DIR"),
		stm:        model.StimulusID(os.Getenv("KVASIR_STM")),
		handoffID:  model.HandoffID(os.Getenv("KVASIR_HANDOFF_ID")),
		kind:       model.HandoffKind(os.Getenv("KVASIR_HANDOFF_KIND")),
		family:     model.FamilyID(os.Getenv("KVASIR_FAMILY")),
		expectSHA:  strings.TrimSpace(os.Getenv("KVASIR_T1_EXPECT_COMMIT")),
		expectWT:   os.Getenv("KVASIR_T1_EXPECT_WORKTREE"),
		draftPath:  os.Getenv("KVASIR_T1_DRAFT_FILE"),
		draftName:  os.Getenv("KVASIR_T1_DRAFT_NAME"),
		workingDir: cwd,
	}
	if err := validateRequiredAssignment(&a); err != nil {
		return recoveryAssignment{}, err
	}
	return a, nil
}

func validateRequiredAssignment(a *recoveryAssignment) error {
	required := []struct {
		name, val string
	}{
		{"KVASIR_REPO", a.repo},
		{"KVASIR_T1_BIN", a.kvasirBin},
		{"KVASIR_CONTEXT_DIR", a.ctxDir},
		{"KVASIR_STM", string(a.stm)},
		{"KVASIR_HANDOFF_ID", string(a.handoffID)},
		{"KVASIR_FAMILY", string(a.family)},
	}
	for _, item := range required {
		if item.val == "" {
			return fmt.Errorf("verify-continue requires %s", item.name)
		}
	}
	if a.kind != model.KindVerify {
		return fmt.Errorf("verify-continue requires KVASIR_HANDOFF_KIND=verify, got %q", a.kind)
	}
	round, err := parsePositiveIntEnv("KVASIR_ROUND")
	if err != nil {
		return err
	}
	epoch, err := parsePositiveIntEnv("KVASIR_EPOCH")
	if err != nil {
		return err
	}
	a.round = round
	a.epoch = model.ClaimEpoch(epoch)
	return nil
}

func parsePositiveIntEnv(name string) (int, error) {
	raw := os.Getenv(name)
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("verify-continue requires positive integer %s, got %q", name, raw)
	}
	return v, nil
}

func readClaimedHandoff(a recoveryAssignment) (statusHandoff, error) {
	out, err := runCmdOutput(a.kvasirBin, "--repo", a.repo, "--json", "status")
	if err != nil {
		return statusHandoff{}, fmt.Errorf("read live status: %w", err)
	}
	var env statusEnvelope
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		return statusHandoff{}, fmt.Errorf("decode status json: %w", err)
	}
	for _, hp := range env.Data.Progress.Handoffs {
		if hp.Stm != a.stm || hp.ID != a.handoffID {
			continue
		}
		if err := checkClaimMatches(a, hp); err != nil {
			return statusHandoff{}, err
		}
		return hp, nil
	}
	return statusHandoff{}, fmt.Errorf("handoff %s/%s not found in live status", a.stm, a.handoffID)
}

func checkClaimMatches(a recoveryAssignment, hp statusHandoff) error {
	if hp.Kind != model.KindVerify || hp.Status != model.HandoffClaimed {
		return fmt.Errorf("handoff %s state mismatch: kind=%s status=%s", a.handoffID, hp.Kind, hp.Status)
	}
	if hp.Round != a.round || hp.Epoch != a.epoch || hp.Holder != a.family {
		return fmt.Errorf("assignment mismatch: live=(r%d/e%d/%s) want=(r%d/e%d/%s)",
			hp.Round, hp.Epoch, hp.Holder, a.round, a.epoch, a.family)
	}
	return checkClaimUnfinished(a, hp)
}

func checkClaimUnfinished(a recoveryAssignment, hp statusHandoff) error {
	if hp.DeliveredCommit != "" || (hp.Verdict != "" && hp.Verdict != "pending") {
		return fmt.Errorf("handoff %s already has delivery=%q verdict=%q", a.handoffID, hp.DeliveredCommit, hp.Verdict)
	}
	if hp.Worktree == "" || !samePath(a.workingDir, hp.Worktree) {
		return fmt.Errorf("working directory does not match held worktree for %s", a.handoffID)
	}
	return nil
}

func verifyHeldWorktree(a recoveryAssignment, hp statusHandoff) (string, error) {
	if a.expectWT != "" && !samePath(a.workingDir, a.expectWT) {
		return "", errors.New("working directory does not match KVASIR_T1_EXPECT_WORKTREE")
	}
	if !samePath(a.workingDir, hp.Worktree) {
		return "", errors.New("working directory does not match live worktree")
	}
	ref := fmt.Sprintf("refs/heads/kvasir/%s/%s/e%d", a.stm, a.handoffID, a.epoch)
	if err := verifyRegisteredLinkedWorktree(a, ref); err != nil {
		return "", err
	}
	commit, err := verifyCheckoutBranchAndCommit(a, ref)
	if err != nil {
		return "", err
	}
	if err := checkWorktreeClean(a.draftName); err != nil {
		return "", err
	}
	if err := verifyCommittedFilesOnDisk(commit); err != nil {
		return "", err
	}
	return commit, nil
}

// verifyRegisteredLinkedWorktree mirrors GitAdapter.checkWorktree by verifying
// the checkout is the single worktree registered on ref in a.repo AND shares
// a.repo's Git common dir as a linked (non-primary) checkout.
func verifyRegisteredLinkedWorktree(a recoveryAssignment, ref string) error {
	cwdInfo, err := os.Lstat(a.workingDir)
	if err != nil || !cwdInfo.Mode().IsDir() || cwdInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("working directory is not a real checkout directory")
	}
	expectedWT := filepath.Join(a.repo, ".kvasir", "worktrees", fmt.Sprintf("kvasir__%s__%s__e%d", a.stm, a.handoffID, a.epoch))
	if err := requireSameDir(cwdInfo, expectedWT, "held worktree path"); err != nil {
		return err
	}
	ga := worktree.NewGitAdapter(a.repo, "")
	holders, err := ga.WorktreesWithRef(context.Background(), ref)
	if err != nil {
		return fmt.Errorf("list registered worktrees: %w", err)
	}
	if len(holders) != 1 {
		return fmt.Errorf("expected exactly 1 registered worktree for %s, got %d", ref, len(holders))
	}
	if err := requireSameDir(cwdInfo, holders[0], "registered worktree"); err != nil {
		return err
	}
	return verifyLinkedGitMetadata(a.repo, a.workingDir, cwdInfo)
}

func verifyLinkedGitMetadata(repoDir, workDir string, cwdInfo os.FileInfo) error {
	top, err := runCmdOutput("git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("read checkout toplevel: %w", err)
	}
	if err := requireSameDir(cwdInfo, top, "checkout toplevel"); err != nil {
		return err
	}
	repoCommon, err := gitAbsDir(repoDir, "--git-common-dir")
	if err != nil {
		return fmt.Errorf("read repo git-common-dir: %w", err)
	}
	wtCommon, err := gitAbsDir(workDir, "--git-common-dir")
	if err != nil {
		return fmt.Errorf("read worktree git-common-dir: %w", err)
	}
	wtGitDir, err := gitAbsDir(workDir, "--git-dir")
	if err != nil {
		return fmt.Errorf("read worktree git-dir: %w", err)
	}
	if !sameDirInfo(repoCommon, wtCommon) {
		return errors.New("checkout does not belong to the held repository")
	}
	if sameDirInfo(wtGitDir, wtCommon) {
		return errors.New("checkout is a primary repository, not a linked worktree")
	}
	return nil
}

func verifyCheckoutBranchAndCommit(a recoveryAssignment, ref string) (string, error) {
	sym, err := runCmdOutput("git", "symbolic-ref", "-q", "HEAD")
	if err != nil || sym != ref {
		return "", fmt.Errorf("checkout HEAD branch %q != expected %q", sym, ref)
	}
	commit, err := runCmdOutput("git", "--no-replace-objects", "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read HEAD commit: %w", err)
	}
	repoRefCommit, err := runCmdOutput("git", "--no-replace-objects", "-C", a.repo, "rev-parse", ref)
	if err != nil || repoRefCommit != commit {
		return "", fmt.Errorf("checkout HEAD %s != held repository ref %s", commit, repoRefCommit)
	}
	if a.expectSHA != "" && commit != a.expectSHA {
		return "", fmt.Errorf("HEAD commit %s != expected %s", commit, a.expectSHA)
	}
	return commit, nil
}

func gitAbsDir(dir, flag string) (string, error) {
	out, err := runCmdOutput("git", "-C", dir, "rev-parse", "--path-format=absolute", flag)
	if err != nil {
		return "", err
	}
	return filepath.Clean(out), nil
}

func requireSameDir(want os.FileInfo, path, label string) error {
	got, err := os.Stat(path)
	if err != nil || !os.SameFile(want, got) {
		return fmt.Errorf("checkout does not match %s", label)
	}
	return nil
}

func sameDirInfo(a, b string) bool {
	ai, aErr := os.Stat(a)
	bi, bErr := os.Stat(b)
	return aErr == nil && bErr == nil && os.SameFile(ai, bi)
}

func checkWorktreeClean(draftName string) error {
	statusOut, err := runCmdOutput("git", "status", "--porcelain=v1", "-uall", "--ignored=traditional")
	if err != nil {
		return fmt.Errorf("check git status: %w", err)
	}
	for line := range strings.Lines(statusOut) {
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			continue
		}
		if draftName != "" && trimmed == "?? "+draftName {
			continue
		}
		return fmt.Errorf("held worktree has unexpected dirty or ignored state: %q", trimmed)
	}
	return nil
}

// verifyCommittedFilesOnDisk compares every tracked file directly against the
// pinned commit with Git replacements disabled, catching assume-unchanged,
// skip-worktree, and replace-ref mismatches hidden from `git status`.
func verifyCommittedFilesOnDisk(commit string) error {
	if !isCommitSHA(commit) {
		return fmt.Errorf("expected full commit SHA, got %q", commit)
	}
	out, err := exec.Command("git", "ls-files", "-z").Output()
	if err != nil {
		return fmt.Errorf("list tracked files: %w", err)
	}
	var sawTest bool
	for raw := range bytes.SplitSeq(out, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		rel := string(raw)
		if rel == "foo_test.go" {
			sawTest = true
		}
		if err := compareFileToCommit(commit, rel); err != nil {
			return err
		}
	}
	if !sawTest {
		return errors.New("held worktree has no tracked foo_test.go")
	}
	return nil
}

func compareFileToCommit(commit, rel string) error {
	committed, err := gitShowNoReplace(commit, rel)
	if err != nil {
		return err
	}
	onDisk, err := os.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		return fmt.Errorf("read working tree %s: %w", rel, err)
	}
	if !bytes.Equal(committed, onDisk) {
		return fmt.Errorf("working tree file %s differs from committed %s", rel, commit)
	}
	return nil
}

func gitShowNoReplace(commit, rel string) ([]byte, error) {
	if !isCommitSHA(commit) {
		return nil, fmt.Errorf("expected full commit SHA, got %q", commit)
	}
	data, err := exec.Command("git", "--no-replace-objects", "show", commit+":"+rel).Output()
	if err != nil {
		return nil, fmt.Errorf("read committed %s: %w", rel, err)
	}
	return data, nil
}

func isCommitSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func verifyPublishedReport(a recoveryAssignment, commit string) (brief.Report, error) {
	expectedCtxDir := filepath.Join(a.repo, ".kvasir", "context", string(a.stm))
	if !samePath(a.ctxDir, expectedCtxDir) {
		return brief.Report{}, fmt.Errorf("context dir does not match held repository context for stimulus %s", a.stm)
	}
	cs, err := brief.OpenExisting(a.repo)
	if err != nil {
		return brief.Report{}, fmt.Errorf("open held repository context: %w", err)
	}
	defer func() { _ = cs.Close() }()
	rep, err := cs.MatchAcceptedReport(a.stm, a.handoffID, a.round, a.epoch, model.CommitHash(commit))
	if err != nil {
		return brief.Report{}, fmt.Errorf("read published report: %w", err)
	}
	if err := checkReportTuple(a, commit, rep); err != nil {
		return brief.Report{}, err
	}
	if err := verifyMatchingDraftIfPresent(a, rep); err != nil {
		return brief.Report{}, err
	}
	return rep, nil
}

func readReportFile(path string) (brief.Report, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return brief.Report{}, err
	}
	var rep brief.Report
	if err := json.Unmarshal(data, &rep); err != nil {
		return brief.Report{}, err
	}
	return rep, nil
}

func checkReportTuple(a recoveryAssignment, commit string, rep brief.Report) error {
	if rep.Stm != a.stm || rep.HandoffID != a.handoffID || rep.Round != a.round || rep.Epoch != a.epoch || string(rep.Commit) != commit {
		return fmt.Errorf("report tuple mismatch: got (%s,%s,r%d,e%d,%s) want (%s,%s,r%d,e%d,%s)",
			rep.Stm, rep.HandoffID, rep.Round, rep.Epoch, rep.Commit,
			a.stm, a.handoffID, a.round, a.epoch, commit)
	}
	if len(rep.TestsRun) == 0 || rep.TestsRun[0] != t1VerifyTestCmd {
		return fmt.Errorf("report missing expected test command %q", t1VerifyTestCmd)
	}
	return nil
}

func verifyMatchingDraftIfPresent(a recoveryAssignment, published brief.Report) error {
	draftPath := a.draftPath
	if draftPath == "" && a.draftName != "" {
		draftPath = filepath.Join(a.workingDir, a.draftName)
	}
	if draftPath == "" {
		return nil
	}
	draft, err := readReportFile(draftPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read draft report: %w", err)
	}
	if !reportsMatch(published, draft) {
		return errors.New("draft report does not match published report")
	}
	return nil
}

func reportsMatch(a, b brief.Report) bool {
	if !sameReportTuple(a, b) {
		return false
	}
	return a.Results == b.Results &&
		slices.Equal(a.TestsRun, b.TestsRun) &&
		slices.Equal(a.Findings, b.Findings)
}

func sameReportTuple(a, b brief.Report) bool {
	return a.Stm == b.Stm &&
		a.HandoffID == b.HandoffID &&
		a.Round == b.Round &&
		a.Epoch == b.Epoch &&
		a.Commit == b.Commit
}

func rerunAndCheckVerdict(rep brief.Report, commit string) (string, error) {
	reportVerdict, err := classifyReportVerdict(rep.Results, rep.Findings)
	if err != nil {
		return "", fmt.Errorf("invalid published report evidence: %w", err)
	}
	rerunVerdict, err := rerunControlTestJSON(commit)
	if err != nil {
		return "", fmt.Errorf("inconclusive rerun evidence: %w", err)
	}
	if reportVerdict != rerunVerdict {
		return "", fmt.Errorf("published report verdict %q contradicts rerun verdict %q", reportVerdict, rerunVerdict)
	}
	return rerunVerdict, nil
}

// classifyReportVerdict accepts only the exact ordered genuine go test -v
// transcript for TestT1Control in example.com/t1 (with only the expected
// failure diagnostic and footer on rejection).
func classifyReportVerdict(results string, findings []brief.FindingNote) (string, error) {
	if hasDisqualifyingMarker(results) {
		return "", errors.New("report contains disqualifying build/skip/no-test/cache marker")
	}
	normalized := strings.ReplaceAll(results, "\r\n", "\n")
	if strings.ContainsRune(normalized, '\r') {
		return "", errors.New("report contains stray carriage return")
	}
	lines := strings.Split(strings.TrimSuffix(normalized, "\n"), "\n")
	if len(findings) == 0 && isExactPassingTranscript(lines) {
		return "approve", nil
	}
	if len(findings) == 1 && findings[0].ID == t1ControlFindingID && isExactFailingTranscript(lines) {
		return "reject", nil
	}
	return "", errors.New("report results and findings do not match the strict TestT1Control transcript for " + t1ControlPkg)
}

func hasDisqualifyingMarker(s string) bool {
	for _, marker := range disqualifyingMarkers {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

func isExactPassingTranscript(lines []string) bool {
	return len(lines) == 4 &&
		lines[0] == "=== RUN   "+t1ControlTestName &&
		isControlResultLine(lines[1], "PASS") &&
		lines[2] == "PASS" &&
		isControlPkgSummaryLine(lines[3], "ok")
}

func isExactFailingTranscript(lines []string) bool {
	return len(lines) == 6 &&
		lines[0] == "=== RUN   "+t1ControlTestName &&
		lines[1] == t1ControlFailDiagLine &&
		isControlResultLine(lines[2], "FAIL") &&
		lines[3] == "FAIL" &&
		isControlPkgSummaryLine(lines[4], "FAIL") &&
		lines[5] == "FAIL"
}

func isControlResultLine(line, verdict string) bool {
	rest, ok := strings.CutPrefix(line, "--- "+verdict+": "+t1ControlTestName+" (")
	if !ok {
		return false
	}
	dur, ok := strings.CutSuffix(rest, ")")
	return ok && isGoDuration(dur)
}

func isControlPkgSummaryLine(line, prefix string) bool {
	var rest string
	var ok bool
	if prefix == "ok" {
		rest, ok = strings.CutPrefix(line, "ok  \t"+t1ControlPkg+"\t")
		if !ok {
			rest, ok = strings.CutPrefix(line, "ok\t"+t1ControlPkg+"\t")
		}
	} else {
		rest, ok = strings.CutPrefix(line, "FAIL\t"+t1ControlPkg+"\t")
	}
	return ok && isGoDuration(rest)
}

func isGoDuration(s string) bool {
	num, ok := strings.CutSuffix(s, "s")
	if !ok {
		return false
	}
	intPart, fracPart, hasDot := strings.Cut(num, ".")
	if !hasDot || !isAllDigits(intPart) || !isAllDigits(fracPart) {
		return false
	}
	return len(intPart) > 0 && len(fracPart) > 0
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func rerunControlTestJSON(commit string) (string, error) {
	stdout, stderr, runErr := runIsolatedGoTest(commit, "test", "-json", "-count=1", "./...")
	if strings.TrimSpace(stderr) != "" {
		return "", fmt.Errorf("go test emitted stderr: %s", strings.TrimSpace(stderr))
	}
	ev, err := parseGoTestJSON(stdout)
	if err != nil {
		return "", err
	}
	if isPassingRerun(ev, runErr) {
		return "approve", nil
	}
	if isFailingRerun(ev, runErr) {
		return "reject", nil
	}
	if runErr != nil {
		return "", fmt.Errorf("rerun did not produce conclusive TestT1Control pass/fail: %w", runErr)
	}
	return "", errors.New("rerun did not produce conclusive TestT1Control pass/fail")
}

func parseGoTestJSON(stdout string) (rerunEvidence, error) {
	var ev rerunEvidence
	seen := 0
	for raw := range strings.Lines(stdout) {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		var te goTestEvent
		if err := json.Unmarshal([]byte(line), &te); err != nil {
			return rerunEvidence{}, fmt.Errorf("malformed go test json line %q: %w", line, err)
		}
		seen++
		recordGoTestEvent(&ev, te)
	}
	if seen == 0 {
		return rerunEvidence{}, errors.New("go test produced no json events")
	}
	return ev, nil
}

func recordGoTestEvent(ev *rerunEvidence, te goTestEvent) {
	if hasDisqualifyingMarker(te.Output) {
		ev.sawNoTests = true
	}
	if te.Action == "build-fail" {
		ev.sawBuildFail = true
		return
	}
	if te.Package != t1ControlPkg {
		ev.sawOtherPkg = true
		return
	}
	if te.Test == "" {
		recordPackageAction(ev, te.Action)
		return
	}
	recordTestAction(ev, te.Test, te.Action)
}

func recordPackageAction(ev *rerunEvidence, action string) {
	switch action {
	case "pass":
		ev.pkgPassCount++
	case "fail":
		ev.pkgFailCount++
	case "skip":
		ev.sawSkip = true
	}
}

func recordTestAction(ev *rerunEvidence, testName, action string) {
	if testName != t1ControlTestName {
		if action == "fail" {
			ev.sawOtherFail = true
		}
		return
	}
	switch action {
	case "run":
		ev.sawRun = true
	case "pass":
		ev.sawPass = true
	case "fail":
		ev.sawFail = true
	case "skip":
		ev.sawSkip = true
	}
}

func (ev rerunEvidence) hasInconclusive() bool {
	return ev.sawSkip || ev.sawOtherFail || ev.sawNoTests || ev.sawBuildFail || ev.sawOtherPkg
}

func (ev rerunEvidence) singlePkg(wantPass bool) bool {
	if wantPass {
		return ev.pkgPassCount == 1 && ev.pkgFailCount == 0
	}
	return ev.pkgFailCount == 1 && ev.pkgPassCount == 0
}

func isPassingRerun(ev rerunEvidence, runErr error) bool {
	return runErr == nil && ev.sawRun && ev.sawPass && !ev.sawFail &&
		ev.singlePkg(true) && !ev.hasInconclusive()
}

func isFailingRerun(ev rerunEvidence, runErr error) bool {
	return runErr != nil && ev.sawRun && ev.sawFail && !ev.sawPass &&
		ev.singlePkg(false) && !ev.hasInconclusive()
}

func runIsolatedGoTest(commit string, args ...string) (string, string, error) {
	// Reject non-empty GOFLAGS so caller test-filtering or overlay overrides fail
	// closed instead of being silently dropped (matching R2/R3 and t1_recovery_test),
	// while isolatedGoEnv withholds all other caller Go settings from go test.
	if strings.TrimSpace(os.Getenv("GOFLAGS")) != "" {
		return "", "", errors.New("refusing to run go test with inherited GOFLAGS")
	}
	exportDir, err := os.MkdirTemp("", "t1-commit-*")
	if err != nil {
		return "", "", fmt.Errorf("create committed snapshot dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(exportDir) }()
	if err := exportCommittedCommit(exportDir, commit); err != nil {
		return "", "", fmt.Errorf("export committed %s: %w", commit, err)
	}
	cmd := exec.Command("go", args...)
	cmd.Dir = exportDir
	cmd.Env = isolatedGoEnv()
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

func exportCommittedCommit(dst, commit string) error {
	if !isCommitSHA(commit) {
		return fmt.Errorf("expected full commit SHA, got %q", commit)
	}
	out, err := exec.Command("git", "--no-replace-objects", "ls-tree", "-r", "-z", commit).Output()
	if err != nil {
		return fmt.Errorf("list tree for %s: %w", commit, err)
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for raw := range bytes.SplitSeq(out, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		if err := exportTreeEntry(root, commit, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

func exportTreeEntry(root *os.Root, commit, entry string) error {
	rel, perm, err := parseTreeEntry(entry)
	if err != nil {
		return err
	}
	nativeRel := filepath.FromSlash(rel)
	data, err := gitShowNoReplace(commit, rel)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(nativeRel); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return root.WriteFile(nativeRel, data, perm)
}

func parseTreeEntry(entry string) (string, os.FileMode, error) {
	meta, rel, ok := strings.Cut(entry, "\t")
	if !ok {
		return "", 0, fmt.Errorf("malformed git ls-tree entry %q", entry)
	}
	mode, rest, ok := strings.Cut(meta, " ")
	if !ok {
		return "", 0, fmt.Errorf("malformed git ls-tree metadata %q", meta)
	}
	objType, _, ok := strings.Cut(rest, " ")
	if !ok || objType != "blob" || (mode != "100644" && mode != "100755") {
		return "", 0, fmt.Errorf("unsupported committed entry %s (%s %s)", rel, mode, objType)
	}
	if !isLocalCommittedPath(rel) {
		return "", 0, fmt.Errorf("non-local committed path %q", rel)
	}
	return rel, permForGitMode(mode), nil
}

func isLocalCommittedPath(rel string) bool {
	return rel != "" && !strings.ContainsRune(rel, '\\') && filepath.IsLocal(filepath.FromSlash(rel))
}

func permForGitMode(mode string) os.FileMode {
	if mode == "100755" {
		return 0o700
	}
	return 0o600
}

func isolatedGoEnv() []string {
	keys := []string{
		"PATH",
		"HOME",
		"USERPROFILE",
		"APPDATA",
		"LOCALAPPDATA",
		"XDG_CONFIG_HOME",
		"XDG_CACHE_HOME",
		"TMPDIR",
		"TEMP",
		"TMP",
		"GOTMPDIR",
		"GOPATH",
		"GOMODCACHE",
		"GOCACHE",
		"SystemRoot",
		"COMSPEC",
		"PATHEXT",
		"WINDIR",
	}
	env := make([]string, 0, len(keys)+5)
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return append(env,
		"GOTOOLCHAIN=local",
		"GOWORK=off",
		"GOENV=off",
		"CGO_ENABLED=0",
		"GOPROXY=off",
	)
}

func verifyFindingsForResult(testOut string, testErr error) []brief.FindingNote {
	if testErr == nil {
		return []brief.FindingNote{}
	}
	return []brief.FindingNote{{
		ID:         t1ControlFindingID,
		Expected:   "T1Ready returns true",
		Reproducer: t1VerifyTestCmd,
		Summary:    testOut,
	}}
}

func samePath(a, b string) bool {
	na := normalizePath(a)
	nb := normalizePath(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(na, nb)
	}
	return na == nb
}

func normalizePath(p string) string {
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return filepath.Clean(p)
}
