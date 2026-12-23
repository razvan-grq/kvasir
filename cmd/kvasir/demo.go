package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

const demoHelp = `kvasir demo — run an offline review with simulated providers

USAGE
  kvasir [global flags] demo

Requires Git. Runs in a disposable repository and prints the trace path.
Ctrl-C cancels the demo. Remove the printed directory when finished.
`

// The Git adapter, verification commands and doctor all inherit process
// environment. Run in a separate process with no caller Git or provider state.
func cmdDemo(ctx context.Context, opts globalOpts, args []string) int {
	p := newPrinter(opts)
	if len(args) != 0 {
		return p.noArgUsage("demo", args, demoHelp)
	}
	exe, err := os.Executable()
	if err != nil {
		return p.fail(err, "Check the installed kvasir executable.")
	}
	dir, err := demoDirectory()
	if err != nil {
		return p.fail(err, "Use a writable temporary directory outside a Git checkout.")
	}
	cmd := exec.CommandContext(ctx, exe, "__demo")
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "HOME=" + dir, "USERPROFILE=" + dir, "APPDATA=" + dir,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_CEILING_DIRECTORIES=" + dir,
	}
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	var diag strings.Builder
	cmd.Stderr = &diag
	out, err := cmd.Output()
	cleanup := "Remove only this demo directory when finished: " + dir
	if errors.Is(ctx.Err(), context.Canceled) {
		if p.asJSON {
			p.writeErrorJSON(jsonErrorBody{Code: "CANCELLED", Message: "demo cancelled", Fix: cleanup}, nil)
		} else {
			_, _ = fmt.Fprintln(p.stderr, "demo cancelled\n"+cleanup)
		}
		return 130 // 128 + SIGINT
	}
	if err != nil {
		return p.fail(fmt.Errorf("offline demo: %w %s", err, strings.TrimSpace(diag.String())), cleanup)
	}
	trace := filepath.Join(dir, "repo", ".kvasir", "events.jsonl")
	return p.ok(map[string]any{"simulated": true, "directory": dir, "trace": trace, "transcript": string(out)},
		"Offline demo — all providers simulated\n"+string(out)+"Trace: "+trace, cleanup)
}

// Even a user-supplied TMPDIR must not put demo files inside a checkout.
func demoDirectory() (string, error) {
	base, err := filepath.EvalSymlinks(cleanRepoPath(os.TempDir()))
	if err != nil {
		return "", err
	}
	for dir := base; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return "", fmt.Errorf("temporary directory inside Git checkout %s", dir)
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return os.MkdirTemp(base, "kvasir-demo-*")
}

func runDemoChild(ctx context.Context) int {
	dir, err := os.Getwd()
	if err != nil || !strings.HasPrefix(filepath.Base(dir), "kvasir-demo-") || os.Getenv("GIT_CEILING_DIRECTORIES") != dir {
		return bus.ExitUsage
	}
	repo := filepath.Join(dir, "repo")
	if err := demoLifecycle(ctx, repo); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return bus.ExitInternal
	}
	return bus.ExitOK
}

func demoLifecycle(ctx context.Context, repo string) error {
	if err := seedDemo(ctx, repo); err != nil {
		return err
	}
	opts := globalOpts{repo: repo, stdout: os.Stdout, stderr: os.Stderr}
	if _, err := worktree.InitRepo(repo, "main", false); err != nil {
		return err
	}
	b, _, err := openBus(opts)
	if err != nil {
		return err
	}
	defer func() { _ = b.Close() }()
	if _, err = b.Init(ctx, "main"); err != nil {
		return err
	}
	if _, err = b.OpenStimulus(ctx, "STM-1", "claude"); err != nil {
		return err
	}
	_, err = b.Delegate(ctx, bus.DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude",
		DedupeKey: "hello", Kind: model.KindImplement, Capability: "core",
		ExcludeFamilies: []model.FamilyID{"claude"},
		WriteScope:      []model.ScopeEntry{model.MustParseScopeEntry("hello.txt")},
		Priority:        model.Priority{DurationEst: 1},
	})
	if err != nil {
		return err
	}
	d := &demoProvider{repo: repo, b: b}
	if err = d.run(ctx); err != nil {
		return err
	}
	if err = checkDemoLanding(ctx, repo); err != nil {
		return err
	}
	if cmdDoctor(ctx, opts, nil) != bus.ExitOK {
		return errors.New("demo doctor failed")
	}
	return nil
}

func seedDemo(ctx context.Context, repo string) error {
	if err := os.Mkdir(repo, 0o700); err != nil {
		return err
	}
	cfg := strings.NewReplacer(`["go", "test", "./..."]`, `["git","diff","--no-index","hello.txt","tests/expected.txt"]`,
		"internal/bus/**", "hello.txt", "claude-wake", "simulated-owner", "gemini-wake", "simulated-worker").Replace(worktree.DefaultStarterConfigTOML("main"))
	if err := os.WriteFile(filepath.Join(repo, "kvasir.toml"), []byte(cfg), 0o600); err != nil {
		return err
	}
	for _, args := range [][]string{{"init", "-b", "main", "--template="}, {"config", "user.name", "Kvasir Demo"}, {"config", "user.email", "demo@local.invalid"}, {"add", "kvasir.toml"}, {"commit", "-m", "Initial demo"}, {"checkout", "--detach"}} {
		if _, err := demoGit(ctx, repo, args...); err != nil {
			return err
		}
	}
	return nil
}

func demoGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var diag strings.Builder
	cmd.Stderr = &diag
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w %s", args[0], err, diag.String())
	}
	return string(out), nil
}

func checkDemoLanding(ctx context.Context, repo string) error {
	diff, err := demoGit(ctx, repo, "diff", "HEAD..main")
	if err != nil {
		return err
	}
	fmt.Println("Local diff HEAD..main\n" + diff)
	if _, err = demoGit(ctx, repo, "checkout", "--detach", "main"); err != nil {
		return err
	}
	if _, err = demoGit(ctx, repo, "diff", "--no-index", "hello.txt", "tests/expected.txt"); err != nil {
		return err
	}
	head, err := demoGit(ctx, repo, "rev-parse", "main")
	if err != nil {
		return err
	}
	fmt.Printf("Landed locally on main at %sTests PASS — hello.txt matches tests/expected.txt\n", head)
	return nil
}

type demoProvider struct {
	watch.ExecNotifier
	repo    string
	b       *bus.Bus
	err     error
	landed  bool
	verdict model.Verdict
}

func (d *demoProvider) run(ctx context.Context) error {
	w := watch.New(d.b, d, 0, watch.WithMaxConcurrent(1))
	// Two rounds of six ticks: implement, delegate, review, delegate, review and decide. The last decision lands.
	for range 12 {
		if err := w.TickOnce(ctx); err != nil {
			return err
		}
		if d.err != nil {
			return d.err
		}
		if d.landed {
			return nil
		}
	}
	return errors.New("watcher did not complete the two review rounds")
}

// WakeEvent replaces only the external family launch. TickOnce waits for
// each dispatched callback before the next snapshot.
func (d *demoProvider) WakeEvent(ctx context.Context, ev watch.WakeEvent, _ []string) error {
	fmt.Printf("Simulated %s • %s\n", ev.Family, ev.Reason)
	d.err = d.turn(ctx, ev)
	return d.err
}

func (d *demoProvider) turn(ctx context.Context, ev watch.WakeEvent) error {
	switch ev.Type {
	case watch.WakeReady:
		return d.work(ctx, ev)
	case watch.WakeDelivered:
		return d.delegateReview(ctx, ev, model.KindVerify, "claude")
	case watch.WakeReviewSettled:
		if ev.Kind == model.KindVerify {
			fmt.Println("hello.txt is a risk path, so another vendor reviews it as well")
			return d.delegateReview(ctx, ev, model.KindTiebreak)
		}
		if d.verdict == model.VerdictReject {
			fmt.Println("Requesting rework for the missing name")
			_, err := d.b.Rework(ctx, "H-1", ev.Family)
			return err
		}
		h, err := d.b.Land(ctx, ev.Stm, ev.Family)
		d.landed = h.Status == model.HandoffSettled
		return err
	case watch.WakeDLQ, watch.WakeFailedLand, watch.WakeQuestion, watch.WakeHalt, watch.WakeEscalated:
		return fmt.Errorf("demo stopped at %s", ev.Type)
	}
	return fmt.Errorf("unexpected wake %s", ev.Type)
}

// delegateReview asks for a review of H-1. The author's family gives the first one in a
// fresh session, and the bus keeps its vendor out of the second.
func (d *demoProvider) delegateReview(ctx context.Context, ev watch.WakeEvent, kind model.HandoffKind, exclude ...model.FamilyID) error {
	id := fmt.Sprintf("%s-%d", kind, ev.Round)
	_, err := d.b.Delegate(ctx, bus.DelegateRequest{
		ID: model.HandoffID(id), Stm: ev.Stm, Actor: ev.Family, ParentID: new(model.HandoffID("H-1")),
		DedupeKey: model.DedupeKey(id), Kind: kind, Capability: "core", ExcludeFamilies: exclude,
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("tests/**")},
		Priority:   model.Priority{DurationEst: 1},
	})
	return err
}

func (d *demoProvider) work(ctx context.Context, ev watch.WakeEvent) error {
	h, err := d.b.Claim(ctx, ev.Family)
	if err != nil {
		return err
	}
	dir, exists, _ := handoffWorktreeAndDiff(d.repo, h)
	if !exists {
		return fmt.Errorf("missing claim worktree %s", dir)
	}
	fmt.Printf("Claimed %s epoch %d in %s\n", h.ID, h.ClaimEpoch, dir)
	req := bus.DeliverRequest{ID: h.ID, Actor: ev.Family, Epoch: h.ClaimEpoch, Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}}
	if h.Kind.IsReview() {
		if err = d.review(ctx, dir, h.Round, &req); err != nil {
			return err
		}
	} else if err = demoPatch(ctx, dir, h.Round); err != nil {
		return err
	}
	head, err := demoGit(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	req.DeliveredCommit = model.CommitHash(strings.TrimSpace(head))
	_, err = d.b.Deliver(ctx, req)
	return err
}

func demoCommit(ctx context.Context, dir, file, content string) error {
	if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
		return err
	}
	if _, err := demoGit(ctx, dir, "add", file); err != nil {
		return err
	}
	_, err := demoGit(ctx, dir, "commit", "-m", "Update "+file)
	return err
}

func demoPatch(ctx context.Context, dir string, round int) error {
	text := "Hello\n"
	if round == 2 {
		text = "Hello, Kvasir!\n"
	}
	if err := demoCommit(ctx, dir, "hello.txt", text); err != nil {
		return err
	}
	patch, err := demoGit(ctx, dir, "diff", "HEAD^", "HEAD")
	if err != nil {
		return err
	}
	fmt.Println("Patch\n" + patch)
	_, err = demoGit(ctx, dir, "diff", "--check", "HEAD^", "HEAD")
	return err
}

func (d *demoProvider) review(ctx context.Context, dir string, round int, req *bus.DeliverRequest) error {
	if err := os.MkdirAll(filepath.Join(dir, "tests"), 0o755); err != nil {
		return err
	}
	if err := demoCommit(ctx, dir, "tests/expected.txt", "Hello, Kvasir!\n"); err != nil {
		return err
	}
	diff, err := demoGit(ctx, dir, "diff", "--no-index", "hello.txt", "tests/expected.txt")
	var exit *exec.ExitError
	switch {
	case round == 1 && errors.As(err, &exit) && exit.ExitCode() == 1:
		d.verdict = model.VerdictReject
		req.Findings = []model.Finding{{ID: "missing-name", Path: "hello.txt", Severity: model.SeverityMedium}}
		fmt.Println("Review test FAIL — reject\n" + diff)
	case round == 2 && err == nil:
		d.verdict = model.VerdictApprove
		fmt.Println("Fresh review test PASS — approve")
	default:
		if err != nil {
			return fmt.Errorf("round %d review: %w", round, err)
		}
		return fmt.Errorf("expected a failing test in round %d", round)
	}
	req.Verdict = &d.verdict
	return nil
}
