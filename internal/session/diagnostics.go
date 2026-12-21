package session

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/razvan-grq/kvasir/internal/model"
)

const (
	diagnosticsDirName      = "diagnostics"
	diagSchemaVersion       = 1
	maxDiagnosticBytes      = 4096
	maxDiagnosticFiles      = 64
	maxDiagnosticSummaryLen = 200
	maxDiagnosticItems      = 8
)

// AttemptDiagnostic stores a bounded, redacted, allowlisted record for one provider attempt
// under <primaryRepo>/.kvasir/sessions/diagnostics/ (GR-79). It intentionally excludes raw
// transcripts, hidden reasoning, prompts, credentials, env dumps, and raw session IDs.
type AttemptDiagnostic struct {
	SchemaVersion  int              `json:"schema_version"`
	InvocationID   string           `json:"invocation_id"`
	Attempt        int              `json:"attempt"`
	Rebuilt        bool             `json:"rebuilt"`
	Role           Role             `json:"role"`
	Family         model.FamilyID   `json:"family"`
	Provider       string           `json:"provider"`
	Tier           int              `json:"tier,omitzero"`
	Model          string           `json:"model,omitzero"`
	Effort         string           `json:"effort,omitzero"`
	Stm            model.StimulusID `json:"stm"`
	HandoffID      model.HandoffID  `json:"handoff_id,omitzero"`
	Round          int              `json:"round,omitzero"`
	Epoch          model.ClaimEpoch `json:"epoch,omitzero"`
	StartedAt      string           `json:"started_at"`
	FinishedAt     string           `json:"finished_at"`
	DurationMs     int64            `json:"duration_ms"`
	Started        bool             `json:"started"`
	ExitCode       *int             `json:"exit_code,omitzero"`
	ProcessError   string           `json:"process_error,omitzero"`
	SessionLost    bool             `json:"session_lost"`
	BusOutcome     string           `json:"bus_outcome"`
	ProviderStatus string           `json:"provider_status,omitzero"`
	IsError        *bool            `json:"is_error,omitzero"`
	APIErrorStatus int              `json:"api_error_status,omitzero"`
	APIErrorType   string           `json:"api_error_type,omitzero"`
	ToolDenials    []string         `json:"tool_denials,omitzero"`
	FailedCommands []CommandStatus  `json:"failed_commands,omitzero"`
	Usage          *UsageSummary    `json:"usage,omitzero"`
	StderrSignal   string           `json:"stderr_signal,omitzero"`
	StdoutBytes    int              `json:"stdout_bytes"`
	StderrBytes    int              `json:"stderr_bytes"`
	SignalState    string           `json:"signal_state"`
	Truncated      bool             `json:"truncated"`
}

// CommandStatus records only a generic command kind and exit code (no raw args or output).
type CommandStatus struct {
	Kind     string `json:"kind"`
	ExitCode int    `json:"exit_code"`
}

// UsageSummary stores numeric provider usage counters only.
type UsageSummary struct {
	InputTokens    int     `json:"input_tokens,omitzero"`
	OutputTokens   int     `json:"output_tokens,omitzero"`
	CachedTokens   int     `json:"cached_tokens,omitzero"`
	ThinkingTokens int     `json:"thinking_tokens,omitzero"`
	TotalTokens    int     `json:"total_tokens,omitzero"`
	CostUSD        float64 `json:"cost_usd,omitzero"`
}

var (
	reUUID   = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reSKKey  = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`)
	reBearer = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]+=*`)
	// reKVSec matches name=value and name: value pairs whose name contains a secret keyword.
	// The name may carry a prefix and a separator-led suffix, so OPENAI_API_KEY, GITHUB_TOKEN
	// and AWS_SECRET_ACCESS_KEY match, while counters such as max_tokens do not.
	reKVSec = regexp.MustCompile(`(?i)\b([a-z0-9_.-]*(?:token|api[_-]?key|access[_-]?key|password|passwd|secret)(?:[_-][a-z0-9_-]*)?)\s*[:=]\s*['"]?[^\s'",;]+['"]?`)
	// reVendorKey matches bare credentials recognizable by their issuer prefix: GitHub tokens,
	// Google API keys and AWS access key IDs.
	reVendorKey = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AIza[A-Za-z0-9_-]{30,}|AKIA[A-Z0-9]{16})\b`)
	reURLCreds  = regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@`)
)

// DiagnosticsDir returns the absolute directory for adapter-owned attempt diagnostics.
func (r *Registry) DiagnosticsDir() string {
	return filepath.Join(r.repoPath, ".kvasir", "sessions", diagnosticsDirName)
}

func (r *Registry) writeDiagnostic(d AttemptDiagnostic) (string, error) {
	if err := validateSlotID(d.InvocationID); err != nil {
		return "", err
	}
	if d.Attempt < 1 {
		d.Attempt = 1
	}
	data, err := marshalBoundedDiagnostic(d)
	if err != nil {
		return "", err
	}
	fileName := fmt.Sprintf("%s-a%d.json", d.InvocationID, d.Attempt)
	absPath := filepath.Join(r.DiagnosticsDir(), fileName)
	err = r.withFileLock(func() error {
		if err := r.ensureDiagnosticsDirLocked(); err != nil {
			return err
		}
		if err := r.saveRawLocked(diagnosticsDirName+"/"+fileName, data, 0o600); err != nil {
			return err
		}
		r.pruneDiagnosticsLocked()
		return nil
	})
	if err != nil {
		return "", err
	}
	return absPath, nil
}

func (r *Registry) ensureDiagnosticsDirLocked() error {
	if err := r.root.MkdirAll(diagnosticsDirName, 0o700); err != nil {
		return err
	}
	// Ensure restricted mode even if directory pre-existed with looser permissions.
	return os.Chmod(r.DiagnosticsDir(), 0o700)
}

func (r *Registry) saveRawLocked(rel string, data []byte, perm os.FileMode) error {
	dir := path.Dir(rel)
	base := path.Base(rel)
	tmp := path.Join(dir, fmt.Sprintf(".%s.%d.tmp", base, time.Now().UnixNano()))
	f, err := r.root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = r.root.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = r.root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = r.root.Remove(tmp)
		return err
	}
	if err := r.root.Rename(tmp, rel); err != nil {
		_ = r.root.Remove(tmp)
		return err
	}
	return syncDir(r.root)
}

type diagFileInfo struct {
	name    string
	modTime time.Time
}

func (r *Registry) pruneDiagnosticsLocked() {
	entries, err := fs.ReadDir(r.root.FS(), diagnosticsDirName)
	if err != nil || len(entries) <= maxDiagnosticFiles {
		return
	}
	files := collectDiagFiles(entries)
	if len(files) <= maxDiagnosticFiles {
		return
	}
	slices.SortFunc(files, compareDiagFile)
	drop := len(files) - maxDiagnosticFiles
	for i := range drop {
		_ = r.root.Remove(diagnosticsDirName + "/" + files[i].name)
	}
}

func collectDiagFiles(entries []fs.DirEntry) []diagFileInfo {
	files := make([]diagFileInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if info, err := e.Info(); err == nil {
			files = append(files, diagFileInfo{name: e.Name(), modTime: info.ModTime()})
		}
	}
	return files
}

func compareDiagFile(a, b diagFileInfo) int {
	if a.modTime.Equal(b.modTime) {
		return strings.Compare(a.name, b.name)
	}
	if a.modTime.Before(b.modTime) {
		return -1
	}
	return 1
}

func marshalBoundedDiagnostic(d AttemptDiagnostic) ([]byte, error) {
	data, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	if len(data) <= maxDiagnosticBytes {
		return data, nil
	}
	d.Truncated = true
	if data, ok, err := marshalTrimmedOptionals(&d); err != nil || ok {
		return data, err
	}
	for _, limit := range []int{256, 128, 64, 32, 16} {
		trimDiagMetadata(&d, limit)
		data, err = json.Marshal(d)
		if err != nil {
			return nil, err
		}
		if len(data) <= maxDiagnosticBytes {
			return data, nil
		}
	}
	return marshalMinimalFallback(d)
}

func marshalTrimmedOptionals(d *AttemptDiagnostic) ([]byte, bool, error) {
	if len(d.ToolDenials) > 2 {
		d.ToolDenials = d.ToolDenials[:2]
	}
	if len(d.FailedCommands) > 2 {
		d.FailedCommands = d.FailedCommands[:2]
	}
	d.ProcessError, _ = sanitizeDiagText(d.ProcessError, 80)
	d.ProviderStatus, _ = sanitizeDiagText(d.ProviderStatus, 40)
	d.APIErrorType, _ = sanitizeDiagText(d.APIErrorType, 40)
	data, err := json.Marshal(*d)
	if err != nil || len(data) <= maxDiagnosticBytes {
		return data, true, err
	}
	d.ToolDenials = nil
	d.FailedCommands = nil
	d.ProcessError = "truncated"
	data, err = json.Marshal(*d)
	if err != nil || len(data) <= maxDiagnosticBytes {
		return data, true, err
	}
	return nil, false, nil
}

func trimDiagMetadata(d *AttemptDiagnostic, limit int) {
	d.Family = model.FamilyID(sanitizeDiagField(string(d.Family), limit))
	d.Stm = model.StimulusID(sanitizeDiagField(string(d.Stm), limit))
	d.HandoffID = model.HandoffID(sanitizeDiagField(string(d.HandoffID), limit))
	d.Provider = sanitizeDiagField(d.Provider, limit)
	d.Model = sanitizeDiagField(d.Model, min(limit, 64))
	d.Effort = sanitizeDiagField(d.Effort, min(limit, 16))
	d.Role = Role(sanitizeDiagField(string(d.Role), limit))
	d.ProviderStatus = sanitizeDiagField(d.ProviderStatus, min(limit, 40))
	d.APIErrorType = sanitizeDiagField(d.APIErrorType, min(limit, 40))
	d.StderrSignal = sanitizeDiagField(d.StderrSignal, min(limit, 40))
	d.BusOutcome = sanitizeDiagField(d.BusOutcome, max(limit, 32))
	d.SignalState = sanitizeDiagField(d.SignalState, min(limit, 32))
}

func marshalMinimalFallback(d AttemptDiagnostic) ([]byte, error) {
	fb := AttemptDiagnostic{
		SchemaVersion: diagSchemaVersion,
		InvocationID:  truncateDiagRunes(d.InvocationID, 64),
		Attempt:       d.Attempt,
		Rebuilt:       d.Rebuilt,
		Role:          Role(truncateDiagRunes(string(d.Role), 16)),
		Family:        model.FamilyID(sanitizeDiagField(string(d.Family), 16)),
		Provider:      sanitizeDiagField(d.Provider, 16),
		Stm:           model.StimulusID(sanitizeDiagField(string(d.Stm), 16)),
		HandoffID:     model.HandoffID(sanitizeDiagField(string(d.HandoffID), 16)),
		Round:         d.Round,
		Epoch:         d.Epoch,
		StartedAt:     d.StartedAt,
		FinishedAt:    d.FinishedAt,
		DurationMs:    d.DurationMs,
		Started:       d.Started,
		ExitCode:      d.ExitCode,
		ProcessError:  "truncated",
		SessionLost:   d.SessionLost,
		BusOutcome:    sanitizeDiagField(d.BusOutcome, 32),
		StdoutBytes:   d.StdoutBytes,
		StderrBytes:   d.StderrBytes,
		SignalState:   sanitizeDiagField(d.SignalState, 32),
		Truncated:     true,
	}
	data, err := json.Marshal(fb)
	if err != nil {
		return nil, err
	}
	if len(data) > maxDiagnosticBytes {
		return nil, fmt.Errorf("diagnostic fallback exceeds %d bytes (%d)", maxDiagnosticBytes, len(data))
	}
	return data, nil
}

func sanitizeDiagField(raw string, maxBytes int) string {
	clean, _ := sanitizeDiagText(raw, maxBytes)
	return clean
}

func truncateDiagRunes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	end := 0
	for i, r := range s {
		w := utf8.RuneLen(r)
		if i+w > maxBytes {
			break
		}
		end = i + w
	}
	return s[:end]
}

func buildAttemptDiagnostic(
	entry Entry,
	attempt int,
	rebuilt bool,
	startedAt, finishedAt time.Time,
	res ExecResult,
	sessionLost bool,
	busOutcome string,
) AttemptDiagnostic {
	d := AttemptDiagnostic{
		SchemaVersion: diagSchemaVersion,
		InvocationID:  entry.InvocationID,
		Attempt:       attempt,
		Rebuilt:       rebuilt,
		Role:          entry.Role,
		Family:        entry.Family,
		Provider:      entry.Provider,
		Tier:          entry.Launch.Tier,
		Model:         entry.Launch.Model,
		Effort:        entry.Launch.Effort,
		Stm:           entry.Stm,
		HandoffID:     entry.HandoffID,
		Round:         0,
		Epoch:         entry.Epoch,
		StartedAt:     startedAt.UTC().Format(time.RFC3339Nano),
		FinishedAt:    finishedAt.UTC().Format(time.RFC3339Nano),
		DurationMs:    max(finishedAt.Sub(startedAt).Milliseconds(), 0),
		Started:       res.Started,
		SessionLost:   sessionLost,
		BusOutcome:    busOutcome,
		StdoutBytes:   len(res.Stdout),
		StderrBytes:   len(res.Stderr),
		SignalState:   "unknown",
	}
	populateExitInfo(&d, res.Err)
	d.StderrSignal = classifyStderrSignal(res.Stderr, sessionLost)
	extractStdoutSignals(&d, res.Stdout)
	return d
}

func populateExitInfo(d *AttemptDiagnostic, err error) {
	if err == nil {
		zero := 0
		d.ExitCode = &zero
		return
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		d.ExitCode = &code
	}
	msg, trunc := sanitizeDiagText(err.Error(), maxDiagnosticSummaryLen)
	d.ProcessError = msg
	if trunc {
		d.Truncated = true
	}
}

func classifyStderrSignal(stderr []byte, sessionLost bool) string {
	if sessionLost {
		return "session_lost_match"
	}
	if len(stderr) == 0 {
		return ""
	}
	low := strings.ToLower(string(stderr))
	switch {
	case strings.Contains(low, "sandbox"):
		return "sandbox_denied"
	case strings.Contains(low, "permission"):
		return "permission_denied"
	case strings.Contains(low, "rate_limit") || strings.Contains(low, "usage_limit") || strings.Contains(low, "429") || strings.Contains(low, "auth"):
		return "auth_or_quota"
	default:
		return "unclassified"
	}
}

func extractStdoutSignals(d *AttemptDiagnostic, stdout []byte) {
	if len(strings.TrimSpace(string(stdout))) == 0 {
		d.SignalState = "empty"
		return
	}
	parsed := 0
	for line := range strings.Lines(string(stdout)) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed[0] != '{' {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
			continue
		}
		parsed++
		ingestJSONSignal(d, m)
	}
	if parsed == 0 {
		d.SignalState = "malformed"
		return
	}
	d.SignalState = "parsed"
}

func ingestJSONSignal(d *AttemptDiagnostic, m map[string]any) {
	ingestStatusAndError(d, m)
	ingestDenials(d, m)
	ingestItemFailure(d, m)
	ingestUsage(d, m)
}

func ingestStatusAndError(d *AttemptDiagnostic, m map[string]any) {
	setSanitizedField(d, &d.ProviderStatus, m, "status", 64)
	if d.ProviderStatus == "" {
		setSanitizedField(d, &d.ProviderStatus, m, "subtype", 64)
	}
	if b, ok := m["is_error"].(bool); ok {
		v := b
		d.IsError = &v
	}
	if f, ok := m["api_error_status"].(float64); ok && f > 0 {
		d.APIErrorStatus = int(f)
	}
	setSanitizedField(d, &d.APIErrorType, m, "api_error_type", 64)
}

func setSanitizedField(d *AttemptDiagnostic, dst *string, m map[string]any, key string, maxLen int) {
	if s, ok := m[key].(string); ok && s != "" {
		clean, trunc := sanitizeDiagText(s, maxLen)
		*dst = clean
		d.Truncated = d.Truncated || trunc
	}
}

func ingestDenials(d *AttemptDiagnostic, m map[string]any) {
	raw, ok := m["permission_denials"].([]any)
	if !ok {
		return
	}
	for _, elem := range raw {
		if len(d.ToolDenials) >= maxDiagnosticItems {
			d.Truncated = true
			break
		}
		obj, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		tool, _ := obj["tool_name"].(string)
		label, trunc := sanitizeDiagText(tool, 48)
		if label == "" {
			label = "unknown_tool"
		}
		d.ToolDenials = append(d.ToolDenials, label)
		d.Truncated = d.Truncated || trunc
	}
}

func ingestItemFailure(d *AttemptDiagnostic, m map[string]any) {
	item, ok := m["item"].(map[string]any)
	if !ok {
		return
	}
	typ, _ := item["type"].(string)
	if typ != "command_execution" {
		return
	}
	codeF, hasCode := item["exit_code"].(float64)
	if !hasCode || int(codeF) == 0 {
		return
	}
	if len(d.FailedCommands) >= maxDiagnosticItems {
		d.Truncated = true
		return
	}
	d.FailedCommands = append(d.FailedCommands, CommandStatus{
		Kind:     "command_execution",
		ExitCode: int(codeF),
	})
}

func ingestUsage(d *AttemptDiagnostic, m map[string]any) {
	if cost, ok := m["total_cost_usd"].(float64); ok && cost > 0 {
		ensureUsage(d).CostUSD = cost
	}
	raw, ok := m["usage"].(map[string]any)
	if !ok {
		return
	}
	u := ensureUsage(d)
	u.InputTokens = max(u.InputTokens, intField(raw, "input_tokens"))
	u.OutputTokens = max(u.OutputTokens, intField(raw, "output_tokens"))
	u.CachedTokens = max(u.CachedTokens, intField(raw, "cached_input_tokens"), intField(raw, "cache_read_tokens"))
	u.ThinkingTokens = max(u.ThinkingTokens, intField(raw, "thinking_tokens"), intField(raw, "reasoning_output_tokens"))
	u.TotalTokens = max(u.TotalTokens, intField(raw, "total_tokens"))
}

func ensureUsage(d *AttemptDiagnostic) *UsageSummary {
	if d.Usage == nil {
		d.Usage = &UsageSummary{}
	}
	return d.Usage
}

func intField(m map[string]any, key string) int {
	if f, ok := m[key].(float64); ok && f > 0 {
		return int(f)
	}
	return 0
}

func sanitizeDiagText(raw string, maxLen int) (string, bool) {
	if raw == "" {
		return "", false
	}
	s := reBearer.ReplaceAllString(raw, "Bearer <redacted>")
	s = reSKKey.ReplaceAllString(s, "<redacted-key>")
	s = reVendorKey.ReplaceAllString(s, "<redacted-key>")
	s = reURLCreds.ReplaceAllString(s, "://<redacted>@")
	s = reKVSec.ReplaceAllString(s, "$1=<redacted>")
	s = reUUID.ReplaceAllString(s, "<redacted-id>")
	var b strings.Builder
	b.Grow(min(len(s), maxLen))
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimSpace(b.String())
	if maxLen > 0 && len(clean) > maxLen {
		return truncateDiagRunes(clean, maxLen), true
	}
	return clean, false
}
