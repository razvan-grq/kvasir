// Package bus implements Kvasir Protocol 0.1.3's file-locked coordination bus,
// atomic *os.Root state store, two-phase merge.lock -> bus.lock settle/land,
// pending_head crash recovery (KV-03), and KV-25 events.jsonl trace validator.
package bus

import (
	"errors"
	"fmt"
)

// Semantic exit codes matching cmd/kvasir and .agents/skills/better-cli.
const (
	ExitOK        = 0
	ExitInternal  = 1
	ExitUsage     = 2
	ExitNotFound  = 3
	ExitForbidden = 4
	ExitConflict  = 5
	ExitLockBusy  = 75
	ExitConfig    = 78
)

// Kind classifies a bus error for deterministic CLI exit codes.
type Kind int

// Error kind values mapped to deterministic CLI exit codes.
const (
	KindInternal Kind = iota
	KindNotFound
	KindForbidden
	KindConflict
	KindLockBusy
	KindConfig
)

// ExitCode maps k to its semantic CLI exit code.
func (k Kind) ExitCode() int {
	switch k {
	case KindNotFound:
		return ExitNotFound
	case KindForbidden:
		return ExitForbidden
	case KindConflict:
		return ExitConflict
	case KindLockBusy:
		return ExitLockBusy
	case KindConfig:
		return ExitConfig
	case KindInternal:
		return ExitInternal
	default:
		return ExitInternal
	}
}

// Error carries a semantic Kind and human-readable refusal message.
type Error struct {
	Kind Kind
	Rule string
	Msg  string
}

func (e *Error) Error() string {
	if e.Rule != "" {
		return fmt.Sprintf("%s: %s", e.Rule, e.Msg)
	}
	return e.Msg
}

// ExitCode returns the semantic CLI exit code for e.
func (e *Error) ExitCode() int {
	return e.Kind.ExitCode()
}

func errNotFound(rule, format string, args ...any) error {
	return &Error{Kind: KindNotFound, Rule: rule, Msg: fmt.Sprintf(format, args...)}
}

func errForbidden(rule, format string, args ...any) error {
	return &Error{Kind: KindForbidden, Rule: rule, Msg: fmt.Sprintf(format, args...)}
}

func errConflict(rule, format string, args ...any) error {
	return &Error{Kind: KindConflict, Rule: rule, Msg: fmt.Sprintf(format, args...)}
}

func errLockBusy(rule, format string, args ...any) error {
	return &Error{Kind: KindLockBusy, Rule: rule, Msg: fmt.Sprintf(format, args...)}
}

func errConfig(rule, format string, args ...any) error {
	return &Error{Kind: KindConfig, Rule: rule, Msg: fmt.Sprintf(format, args...)}
}

// ExitCodeOf returns the semantic CLI exit code for err (ExitOK for nil).
func ExitCodeOf(err error) int {
	if err == nil {
		return ExitOK
	}
	var busErr *Error
	if errors.As(err, &busErr) {
		return busErr.ExitCode()
	}
	return ExitInternal
}

// IsKind reports whether err is a *Error with the given Kind.
func IsKind(err error, kind Kind) bool {
	var busErr *Error
	return errors.As(err, &busErr) && busErr.Kind == kind
}
