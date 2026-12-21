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
	wakeRule *string
	asJSON   bool
	stdout   io.Writer
	stderr   io.Writer
}

func newPrinter(opts globalOpts) printer {
	return printer{asJSON: opts.asJSON, stdout: opts.stdout, stderr: opts.stderr}
}

func (p printer) ok(data any, human, nextStep string) int {
	return p.success(data, human, nextStep, []string{})
}

func (p printer) integrationFailure(data any, message string) int {
	return p.success(data, message, "kvasir status", []string{message})
}

func (p printer) success(data any, human, nextStep string, warnings []string) int {
	if p.asJSON {
		env := jsonOKEnvelope{Status: "ok", Data: data, Warnings: warnings}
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
	return p.reportError(code, jsonErrorBody{Code: rule, Message: err.Error(), Fix: fix, Transient: transient}, data)
}

func (p printer) reportError(code int, body jsonErrorBody, data any) int {
	if p.wakeRule != nil {
		*p.wakeRule = body.Code
	}
	if p.asJSON {
		p.writeErrorJSON(body, data)
	} else {
		_, _ = fmt.Fprintf(p.stderr, "error [%s]: %s\nFix: %s\n", body.Code, body.Message, body.Fix)
	}
	return code
}

func (p printer) writeErrorJSON(body jsonErrorBody, data any) {
	raw, _ := json.Marshal(jsonErrorEnvelope{Status: "error", Error: body, Data: data})
	_, _ = fmt.Fprintln(p.stdout, string(raw))
}

// noArgUsage preserves the CLI's exit-2 usage contract for explicit help.
func (p printer) noArgUsage(name string, args []string, help string) int {
	if len(args) != 1 || (args[0] != "-h" && args[0] != "--help") {
		return p.usageErr(name+" takes no arguments", help)
	}
	if p.asJSON {
		return p.usageErr("help requested", help)
	}
	_, _ = fmt.Fprint(p.stderr, help)
	return bus.ExitUsage
}

func (p printer) usageErr(msg, fix string) int {
	return p.reportError(bus.ExitUsage, jsonErrorBody{Code: "USAGE", Message: msg, Fix: fix}, nil)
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
	if fs.NArg() != 0 {
		_ = newPrinter(opts).usageErr(fmt.Sprintf("unexpected argument %q", fs.Arg(0)), "Run: kvasir "+name+" --help")
		return false
	}
	return true
}
