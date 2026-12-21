package watch

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
)

const (
	maxCapturedStdout = 16384
	maxRulePrefix     = 256
)

type lineRuleMeta struct {
	isFix   bool
	rule    string
	hasRule bool
}

// stderrRuleTracker observes stderr as it streams in and retains only the
// bounded line prefix needed to identify the authoritative trailing CLI rule
// (GR-83.2), regardless of how long the diagnostic message line is.
type stderrRuleTracker struct {
	cur          []byte
	inLine       bool
	curTrunc     bool
	afterFixText bool
	prev         lineRuleMeta
	last         lineRuleMeta
}

func (t *stderrRuleTracker) Write(p []byte) (int, error) {
	for _, b := range p {
		t.consumeByte(b)
	}
	return len(p), nil
}

func isASCIIBlank(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r'
}

func (t *stderrRuleTracker) consumeByte(b byte) {
	if b == '\n' {
		t.finishLine()
		return
	}
	if !t.inLine {
		if isASCIIBlank(b) {
			return
		}
		t.inLine = true
	}
	if len(t.cur) < maxRulePrefix {
		t.cur = append(t.cur, b)
		return
	}
	t.curTrunc = true
	if !t.afterFixText && !isASCIIBlank(b) {
		t.afterFixText = true
	}
}

func (t *stderrRuleTracker) finishLine() {
	if !t.inLine {
		return
	}
	meta := t.classifyCurrent()
	t.prev = t.last
	t.last = meta
	t.cur = t.cur[:0]
	t.inLine = false
	t.curTrunc = false
	t.afterFixText = false
}

func (t *stderrRuleTracker) classifyCurrent() lineRuleMeta {
	prefix := bytes.TrimRight(t.cur, " \t\r")
	if bytes.HasPrefix(t.cur, []byte("Fix: ")) && (t.afterFixText || len(prefix) > len("Fix:")) {
		return lineRuleMeta{isFix: true}
	}
	rule, ok := parseCLIRuleLine(string(prefix))
	if ok {
		return lineRuleMeta{rule: rule, hasRule: true}
	}
	return lineRuleMeta{}
}

// result flushes any trailing line without a newline and returns the
// authoritative trailing CLI rule, skipping at most one trailing "Fix: " line.
func (t *stderrRuleTracker) result() (string, bool) {
	t.finishLine()
	if t.last.isFix {
		return t.prev.rule, t.prev.hasRule
	}
	return t.last.rule, t.last.hasRule
}

type cliErrorEnvelope struct {
	Status string            `json:"status"`
	Error  *cliErrorBodyWire `json:"error"`
}

type cliErrorBodyWire struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Fix       string `json:"fix"`
	Transient *bool  `json:"transient"`
}

// execWakeError carries bounded stderr plus authoritative rule tokens parsed
// while streaming without persisting raw stdout or full stderr (GR-83.2, GR-83.3).
type execWakeError struct {
	structured bool
	err        error
	stderr     string
	stderrRule string
	jsonCode   string
}

func (e *execWakeError) Error() string {
	if e.structured {
		return fmt.Sprintf("error [%s]: %s", e.stderrRule, e.err)
	}
	if e.stderr != "" {
		if e.stderrRule != "" && !strings.Contains(e.stderr, "error ["+e.stderrRule+"]: ") {
			return fmt.Sprintf("%s: error [%s]: %s", e.err, e.stderrRule, e.stderr)
		}
		return fmt.Sprintf("%s: %s", e.err, e.stderr)
	}
	if e.jsonCode != "" {
		return fmt.Sprintf("%s: error [%s] (json)", e.err, e.jsonCode)
	}
	return e.err.Error()
}

func (e *execWakeError) Unwrap() error { return e.err }

func newExecWakeError(err error, stderr, stdout []byte, stderrRule string, hasStderrRule bool) error {
	detail := strings.TrimSpace(string(stderr))
	jsonCode := ""
	if !hasStderrRule {
		if code, ok := parseTrailingJSONErrorCode(stdout); ok {
			jsonCode = code
		}
	}
	if detail == "" && stderrRule == "" && jsonCode == "" {
		return err
	}
	return &execWakeError{err: err, stderr: detail, stderrRule: stderrRule, jsonCode: jsonCode}
}

// parseTrailingJSONErrorCode accepts only a valid Kvasir cliErrorEnvelope on the
// last non-empty stdout line (rejecting unknown fields, malformed JSON, and partial shapes).
func parseTrailingJSONErrorCode(stdout []byte) (string, bool) {
	line := lastNonEmptyLine(stdout)
	if len(line) == 0 || line[0] != '{' {
		return "", false
	}
	var env cliErrorEnvelope
	if err := json.Unmarshal(line, &env, json.RejectUnknownMembers(true)); err != nil {
		return "", false
	}
	if !isValidCLIErrorEnvelope(env) {
		return "", false
	}
	return env.Error.Code, true
}

func isValidCLIErrorEnvelope(env cliErrorEnvelope) bool {
	if env.Status != "error" || env.Error == nil {
		return false
	}
	return env.Error.Code != "" &&
		env.Error.Message != "" &&
		env.Error.Fix != "" &&
		env.Error.Transient != nil
}

func lastNonEmptyLine(data []byte) []byte {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	if idx := bytes.LastIndexByte(trimmed, '\n'); idx >= 0 {
		return bytes.TrimSpace(trimmed[idx+1:])
	}
	return trimmed
}

func authoritativeCLIRule(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	var we *execWakeError
	if errors.As(err, &we) {
		if we.stderrRule != "" {
			return we.stderrRule, true
		}
		if we.jsonCode != "" {
			return we.jsonCode, true
		}
		return "", false
	}
	return trailingCLIRule(err.Error())
}
