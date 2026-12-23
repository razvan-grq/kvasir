// Command kvasir is the thin dual human/agent CLI for Kvasir Protocol 0.2.0.
package main

import (
	"context"
	"encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/platform"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

const version = "0.2.0"

type globalOpts struct {
	repo     string
	asJSON   bool
	lockWait time.Duration
	stdout   io.Writer
	stderr   io.Writer
}

type cmdHandler func(ctx context.Context, opts globalOpts, args []string) int

func main() {
	os.Exit(runMain())
}

func runMain() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) == 2 && os.Args[1] == "__demo" {
		return runDemoChild(ctx)
	}
	return Run(ctx, os.Args[1:], os.Stdout, os.Stderr)
}

// Run executes the kvasir CLI and returns a semantic exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, rest, code := parseGlobalArgs(args, stdout, stderr)
	if code >= 0 {
		return code
	}
	if len(rest) == 0 {
		printRootHelp(stderr)
		return bus.ExitUsage
	}
	sub := rest[0]
	switch sub {
	case "help", "-h", "--help":
		if len(rest) > 1 {
			return newPrinter(opts).noArgUsage("help", rest[1:], "USAGE\n  kvasir help\n")
		}
		printRootHelp(stdout)
		return bus.ExitOK
	case "version", "--version":
		p := newPrinter(opts)
		if len(rest) > 1 {
			return p.noArgUsage("version", rest[1:], "USAGE\n  kvasir version\n")
		}
		text := "kvasir " + version + " (protocol 0.2.0)"
		if !platform.Durable {
			text += " TEST BUILD: disk syncs are off, do not use for real work"
		}
		return p.ok(map[string]any{"version": version, "protocol": "0.2.0", "durable": platform.Durable}, text, "")
	}
	handlers := commandRegistry()
	fn, ok := handlers[sub]
	if !ok {
		p := newPrinter(opts)
		return p.usageErr(fmt.Sprintf("unknown command %q", sub), "Run: kvasir --help")
	}
	return fn(ctx, opts, rest[1:])
}

func commandRegistry() map[string]cmdHandler {
	return map[string]cmdHandler{
		"init":        cmdInit,
		"demo":        cmdDemo,
		"status":      cmdStatus,
		"usage":       cmdUsage,
		"evidence":    cmdEvidence,
		"continue":    cmdContinue,
		"watch":       cmdWatch,
		"doctor":      cmdDoctor,
		"prune":       cmdPrune,
		"session":     cmdSession,
		"context":     cmdContext,
		"wake-worker": cmdWakeWorker,
		"open":        cmdOpen,
		"delegate":    cmdDelegate,
		"claim":       cmdClaim,
		"renew":       cmdRenew,
		"deliver":     cmdDeliver,
		"release":     cmdRelease,
		"fail":        cmdFail,
		"ask":         cmdAsk,
		"answer":      cmdAnswer,
		"rework":      cmdRework,
		"land":        cmdLand,
		"escalate":    cmdEscalate,
		"halt":        cmdHalt,
		"resume":      cmdResume,
		"reset":       cmdReset,
	}
}

func parseGlobalArgs(args []string, stdout, stderr io.Writer) (globalOpts, []string, int) {
	defaultRepo := os.Getenv("KVASIR_REPO")
	if defaultRepo == "" {
		defaultRepo = "."
	}
	opts := globalOpts{
		repo:   defaultRepo,
		stdout: stdout,
		stderr: stderr,
	}
	fs := flag.NewFlagSet("kvasir", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.repo, "repo", opts.repo, "repository root directory (env: KVASIR_REPO)")
	fs.BoolVar(&opts.asJSON, "json", false, "emit structured JSON envelope on stdout")
	fs.DurationVar(&opts.lockWait, "lock-wait", opts.lockWait, "bounded wait for a land ahead before exit 75")
	fs.Usage = func() { printRootHelp(stderr) }
	if err := fs.Parse(args); err != nil {
		return opts, nil, bus.ExitUsage
	}
	return opts, fs.Args(), -1
}

func openBus(opts globalOpts) (*bus.Bus, *worktree.GitAdapter, error) {
	busDir := filepath.Join(opts.repo, ".kvasir")
	target := readTargetBranchHint(opts.repo)
	ga := worktree.NewGitAdapter(opts.repo, target)
	loader := worktree.NewTOMLConfigLoader(ga)
	holds, err := worktree.LoadHoldoutProvider(opts.repo)
	if err != nil {
		return nil, nil, err
	}
	runner := worktree.NewExecRunner(ga.IntegrationWorktreeDir)
	notify := func(lockName string, waited time.Duration) {
		_, _ = fmt.Fprintf(opts.stderr, "waiting for %s (%s elapsed)...\n", lockName, waited.Round(time.Millisecond))
	}
	b, err := bus.Open(busDir, bus.Options{
		Git:          ga,
		ConfigLoader: loader,
		Holdouts:     holds,
		Runner:       runner,
		LockWait:     opts.lockWait,
		OnLockWait:   notify,
	})
	if err != nil {
		return nil, nil, err
	}
	return b, ga, nil
}

func readTargetBranchHint(repoDir string) string {
	data, err := os.ReadFile(filepath.Join(repoDir, ".kvasir", "bus.json"))
	if err != nil {
		return "main"
	}
	var hdr struct {
		TargetBranch string `json:"target_branch"`
	}
	if err := json.Unmarshal(data, &hdr); err != nil || hdr.TargetBranch == "" {
		return "main"
	}
	return hdr.TargetBranch
}

func printRootHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `kvasir — local-first, capability-routed multi-family coordination bus (Protocol 0.2.0)

USAGE
  kvasir [global flags] <command> [command flags]

EXAMPLES
  kvasir init --branch main --write-config     Initialize .kvasir/ and starter kvasir.toml
  kvasir doctor --setup                        Check offline readiness before starting workers
  kvasir open --stm STM-0001 --actor claude    Open a new stimulus owned by claude
  kvasir --json claim --actor gemini           Claim the highest-WSJF ready handoff

GLOBAL FLAGS (before <command>)
  --repo string        Repository root directory (env: KVASIR_REPO, default ".")
  --json               Emit structured JSON envelope on stdout
  --lock-wait duration Bounded wait for a land ahead before exit 75
                       (default limits.integration_timeout_s)

OPERATIONAL COMMANDS
  demo, init, status, usage, evidence, continue, watch, doctor, prune, session, context, wake-worker, version, help

PROTOCOL VERBS (0.2.0)
  open, delegate, claim, renew, deliver, release, fail, ask, answer, rework,
  land, escalate, halt, resume, reset

EXIT CODES
  0 OK | 1 Internal | 2 Usage | 3 Not found | 4 Forbidden | 5 Conflict | 75 Lock busy | 78 Config
`)
}
