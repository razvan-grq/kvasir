// Command kvasir-ollama-probe is an opt-in standalone tool-free probe that
// records requested vs observed identity against a local Ollama backend.
package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func main() {
	os.Exit(runMain())
}

func runMain() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, os.Args[1:], os.Stdout, os.Stderr, nil)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, transport http.RoundTripper) int {
	cfg, showHelp, err := parseFlags(args)
	if showHelp {
		printHelp(stdout)
		return exitOK
	}
	if err != nil {
		return writeError(stderr, err)
	}
	out, err := runProbe(ctx, cfg, transport)
	if err != nil {
		return writeError(stderr, err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return writeError(stderr, newProbeError("OUTPUT_ERROR", "failed to encode probe output", exitFailure))
	}
	if _, err := fmt.Fprintln(stdout, string(raw)); err != nil {
		return writeError(stderr, newProbeError("OUTPUT_ERROR", "failed to write probe output", exitFailure))
	}
	return exitOK
}

func parseFlags(args []string) (probeConfig, bool, error) {
	var (
		model   string
		portRaw string
		timeout time.Duration
	)
	fs := flag.NewFlagSet(harnessID, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&model, "model", "", "local Ollama model name (required, e.g. deepseek-r1:8b)")
	fs.StringVar(&portRaw, "port", strconv.Itoa(defaultPort), "local loopback port for http://127.0.0.1:<port>/api/generate")
	fs.DurationVar(&timeout, "timeout", defaultTimeout, "finite request timeout (max 5m)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return probeConfig{}, true, nil
		}
		return probeConfig{}, false, newProbeError("USAGE", "invalid flags (run with --help)", exitUsage)
	}
	if fs.NArg() != 0 {
		return probeConfig{}, false, newProbeError("USAGE", "positional arguments are not accepted", exitUsage)
	}
	port, err := parsePort(portRaw)
	if err != nil {
		return probeConfig{}, false, err
	}
	cfg := probeConfig{
		Model:   model,
		Port:    port,
		Timeout: timeout,
	}
	if err := validateConfig(cfg); err != nil {
		return probeConfig{}, false, err
	}
	return cfg, false, nil
}

func writeError(stderr io.Writer, err error) int {
	var pe *probeError
	if errors.As(err, &pe) {
		_, _ = fmt.Fprintf(stderr, "error [%s]: %s\n", pe.code, pe.message)
		return pe.exitCode
	}
	_, _ = fmt.Fprintln(stderr, "error [INTERNAL]: probe failed")
	return exitFailure
}

func printHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `kvasir-ollama-probe — standalone local Ollama identity probe (no Kvasir bus authority)

USAGE
  kvasir-ollama-probe --model <local-model> [--port <port>] [--timeout <duration>]

EXAMPLES
  kvasir-ollama-probe --model deepseek-r1:8b
  kvasir-ollama-probe --model llama3.2:3b --port 11434 --timeout 30s

FLAGS
  --model string       Required bounded local model name (no cloud/remote names)
  --port string        Local loopback port for /api/generate (default "11434", range 1-65535)
  --timeout duration   Finite request timeout (default 1m0s, max 5m0s)
  --help               Show this help text

CONTRACT
  Sends one fixed synthetic task to http://127.0.0.1:<port>/api/generate with
  stream=false and bounded generation. Disables proxies, refuses redirects,
  limits response size to 64 KiB, and performs no file, subprocess, credential,
  pull, cloud, or tool operations.

  Emits one JSON object on stdout containing harness, executor, backend,
  requested_model, served_model, model_revision ("unknown"), optional
  prompt_eval_count and eval_count (preserving explicit zero vs missing), and
  limitations. Omits answer text, reasoning, and raw server errors.

EXIT CODES
  0 OK | 1 Probe/transport/response failure | 2 Usage error | 75 Timeout
`)
}
