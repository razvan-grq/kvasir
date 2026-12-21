package main

import (
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/razvan-grq/kvasir/internal/bus"
)

type jsonOKEnvelope struct {
	Status   string   `json:"status"`
	Data     any      `json:"data"`
	Warnings []string `json:"warnings"`
}

type jsonErrorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Fix       string `json:"fix"`
	Transient bool   `json:"transient"`
}

type jsonErrorEnvelope struct {
	Data   any           `json:"data,omitzero"`
	Status string        `json:"status"`
	Error  jsonErrorBody `json:"error"`
}

type printer struct {
	asJSON bool
	stdout io.Writer
	stderr io.Writer
}

func newPrinter(opts globalOpts) printer {
	return printer{asJSON: opts.asJSON, stdout: opts.stdout, stderr: opts.stderr}
}

func (p printer) ok(data any, human, nextStep string) int {
	if p.asJSON {
		env := jsonOKEnvelope{Status: "ok", Data: data, Warnings: []string{}}
		raw, err := json.Marshal(env)
		if err != nil {
			return p.fail(err, "Run with --help or inspect state with: kvasir doctor")
		}
		_, _ = fmt.Fprintln(p.stdout, string(raw))
		return bus.ExitOK
	}
	if human != "" {
		_, _ = fmt.Fprintln(p.stdout, human)
	}
	if nextStep != "" {
		_, _ = fmt.Fprintf(p.stdout, "\nNext steps:\n  %s\n", nextStep)
	}
	return bus.ExitOK
}

func (p printer) fail(err error, fix string) int {
	return p.failWithData(err, fix, nil)
}

func (p printer) failWithData(err error, fix string, data any) int {
	code := bus.ExitCodeOf(err)
	rule := "INTERNAL"
	var busErr *bus.Error
	if errors.As(err, &busErr) && busErr.Rule != "" {
		rule = busErr.Rule
	}
	transient := code == bus.ExitLockBusy
	if fix == "" {
		fix = defaultFixHint(code)
	}
	if p.asJSON {
		env := jsonErrorEnvelope{
			Data:   data,
			Status: "error",
			Error: jsonErrorBody{
				Code:      rule,
				Message:   err.Error(),
				Fix:       fix,
				Transient: transient,
			},
		}
		raw, _ := json.Marshal(env)
		_, _ = fmt.Fprintln(p.stdout, string(raw))
		return code
	}
	_, _ = fmt.Fprintf(p.stderr, "error [%s]: %s\nFix: %s\n", rule, err.Error(), fix)
	return code
}

func (p printer) usageErr(msg, fix string) int {
	if p.asJSON {
		env := jsonErrorEnvelope{
			Status: "error",
			Error: jsonErrorBody{
				Code:      "USAGE",
				Message:   msg,
				Fix:       fix,
				Transient: false,
			},
		}
		raw, _ := json.Marshal(env)
		_, _ = fmt.Fprintln(p.stdout, string(raw))
		return bus.ExitUsage
	}
	_, _ = fmt.Fprintf(p.stderr, "error [USAGE]: %s\nFix: %s\n", msg, fix)
	return bus.ExitUsage
}

func defaultFixHint(exitCode int) string {
	switch exitCode {
	case bus.ExitLockBusy:
		return "Retry shortly or raise --lock-wait."
	case bus.ExitConfig:
		return "Validate kvasir.toml at target branch HEAD and run: kvasir doctor"
	case bus.ExitNotFound:
		return "Inspect existing stimuli and handoffs with: kvasir status"
	case bus.ExitForbidden:
		return "Check --actor and --epoch against: kvasir status"
	default:
		return "Inspect bus state and trace conformance with: kvasir doctor"
	}
}

func parseSubFlags(opts globalOpts, name string, args []string, configure func(*flag.FlagSet)) bool {
	fs := flag.NewFlagSet("kvasir "+name, flag.ContinueOnError)
	if opts.asJSON {
		fs.SetOutput(io.Discard)
	} else {
		fs.SetOutput(opts.stderr)
	}
	configure(fs)
	if err := fs.Parse(args); err != nil {
		if opts.asJSON {
			_ = newPrinter(opts).usageErr(err.Error(), "Run: kvasir "+name+" --help")
		}
		return false
	}
	return true
}
