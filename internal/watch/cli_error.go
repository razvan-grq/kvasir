package watch

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
)

const maxCapturedStdout = 16384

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

// execWakeError carries bounded stderr and an optional validated CLI JSON error code
// without persisting raw stdout or losing the wrapped *exec.ExitError (GR-83.3).
type execWakeError struct {
	err      error
	stderr   string
	jsonCode string
}

func (e *execWakeError) Error() string {
	if e.stderr != "" {
		return fmt.Sprintf("%s: %s", e.err, e.stderr)
	}
	if e.jsonCode != "" {
		return fmt.Sprintf("%s: error [%s] (json)", e.err, e.jsonCode)
	}
	return e.err.Error()
}

func (e *execWakeError) Unwrap() error { return e.err }

func newExecWakeError(err error, stderr, stdout []byte) error {
	detail := strings.TrimSpace(string(stderr))
	jsonCode := ""
	if _, hasStderrRule := trailingCLIRule(detail); !hasStderrRule {
		if code, ok := parseTrailingJSONErrorCode(stdout); ok {
			jsonCode = code
		}
	}
	if detail == "" && jsonCode == "" {
		return err
	}
	return &execWakeError{err: err, stderr: detail, jsonCode: jsonCode}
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
		if rule, ok := trailingCLIRule(we.stderr); ok {
			return rule, true
		}
		if we.jsonCode != "" {
			return we.jsonCode, true
		}
		return "", false
	}
	return trailingCLIRule(err.Error())
}
