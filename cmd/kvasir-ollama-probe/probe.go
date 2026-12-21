package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	harnessID       = "kvasir-ollama-probe"
	executorLocal   = "local"
	backendOllama   = "ollama"
	revisionUnknown = "unknown"

	defaultPort         = 11434
	minPort             = 1
	maxPort             = 65535
	defaultTimeout      = 60 * time.Second
	maxTimeout          = 5 * time.Minute
	maxModelLen         = 128
	maxResponseBytes    = 64 << 10
	maxHeaderBytes      = 16 << 10
	syntheticPrompt     = "Reply with only the single word: ok"
	syntheticNumPredict = 32

	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
	exitTimeout = 75
)

var (
	errRedirectRefused = errors.New("redirect refused")
	errLoopbackOnly    = errors.New("loopback address required")
)

type probeConfig struct {
	Model   string
	Port    int
	Timeout time.Duration
}

type probeOutput struct {
	Harness         string   `json:"harness"`
	Executor        string   `json:"executor"`
	Backend         string   `json:"backend"`
	RequestedModel  string   `json:"requested_model"`
	ServedModel     string   `json:"served_model"`
	ModelRevision   string   `json:"model_revision"`
	PromptEvalCount *int64   `json:"prompt_eval_count,omitzero"`
	EvalCount       *int64   `json:"eval_count,omitzero"`
	Limitations     []string `json:"limitations"`
}

type probeError struct {
	code     string
	message  string
	exitCode int
}

func (e *probeError) Error() string {
	return e.message
}

func newProbeError(code, message string, exitCode int) *probeError {
	return &probeError{code: code, message: message, exitCode: exitCode}
}

type ollamaRequest struct {
	Model   string        `json:"model"`
	Prompt  string        `json:"prompt"`
	Stream  bool          `json:"stream"`
	Options ollamaOptions `json:"options"`
}

type ollamaOptions struct {
	NumPredict  int     `json:"num_predict"`
	Temperature float64 `json:"temperature"`
}

type ollamaResponse struct {
	Model           jsontext.Value `json:"model"`
	Done            jsontext.Value `json:"done"`
	Error           jsontext.Value `json:"error"`
	PromptEvalCount jsontext.Value `json:"prompt_eval_count"`
	EvalCount       jsontext.Value `json:"eval_count"`
}

func defaultLimitations() []string {
	return []string{
		"served_model reflects only the Ollama /api/generate response field and does not identify model weights or digest",
		"model_revision is unknown unless independently observed",
		"standalone probe with no Kvasir bus authority",
	}
}

func validateConfig(cfg probeConfig) error {
	if err := validateRequestedModel(cfg.Model); err != nil {
		return err
	}
	if cfg.Port < minPort || cfg.Port > maxPort {
		return newProbeError("USAGE", "port must be between 1 and 65535", exitUsage)
	}
	if cfg.Timeout <= 0 || cfg.Timeout > maxTimeout {
		return newProbeError("USAGE", "timeout must be positive and at most 5m", exitUsage)
	}
	return nil
}

func validateRequestedModel(model string) error {
	name, tag, ok := validateModelSyntax(model)
	if !ok {
		return newProbeError("USAGE", "model must be a bounded local name (optional single :tag, no remote path or control chars)", exitUsage)
	}
	if hasCloudMarker(name) || (tag != "" && hasCloudMarker(tag)) {
		return newProbeError("USAGE", "cloud model names are not permitted", exitUsage)
	}
	return nil
}

func validateServedModel(model string) error {
	if _, _, ok := validateModelSyntax(model); !ok {
		return newProbeError("INVALID_FIELD", "backend returned an unsafe or invalid model identifier", exitFailure)
	}
	return nil
}

func validateModelSyntax(model string) (name, tag string, ok bool) {
	if model == "" || len(model) > maxModelLen || strings.Contains(model, "..") {
		return "", "", false
	}
	name, tag, hasColon := strings.Cut(model, ":")
	if !isValidModelPart(name) {
		return "", "", false
	}
	if hasColon && (strings.Contains(tag, ":") || !isValidModelPart(tag)) {
		return "", "", false
	}
	return name, tag, true
}

func isValidModelPart(part string) bool {
	if part == "" || !isASCIIAlphaNum(part[0]) {
		return false
	}
	for i := 1; i < len(part); i++ {
		if !isModelChar(part[i]) {
			return false
		}
	}
	return true
}

func hasCloudMarker(part string) bool {
	if strings.EqualFold(part, "cloud") {
		return true
	}
	if len(part) < 6 {
		return false
	}
	suffix := part[len(part)-6:]
	return strings.EqualFold(suffix, "-cloud") ||
		strings.EqualFold(suffix, "_cloud") ||
		strings.EqualFold(suffix, ".cloud")
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isModelChar(b byte) bool {
	return isASCIIAlphaNum(b) || b == '.' || b == '_' || b == '-'
}

func parsePort(raw string) (int, error) {
	if !isStrictPositiveDigits(raw, 5) {
		return 0, newProbeError("USAGE", "port must be a base-10 integer between 1 and 65535", exitUsage)
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < minPort || port > maxPort {
		return 0, newProbeError("USAGE", "port must be a base-10 integer between 1 and 65535", exitUsage)
	}
	return port, nil
}

func isStrictPositiveDigits(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen || s[0] < '1' || s[0] > '9' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func endpointURL(port int) string {
	var b strings.Builder
	b.Grow(36)
	b.WriteString("http://127.0.0.1:")
	b.WriteString(strconv.Itoa(port))
	b.WriteString("/api/generate")
	return b.String()
}

func newLoopbackTransport(port int, timeout time.Duration) *http.Transport {
	expectedAddr := "127.0.0.1:" + strconv.Itoa(port)
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: -1,
	}
	return &http.Transport{
		Proxy:                  nil,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: maxHeaderBytes,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if addr != expectedAddr {
				return nil, errLoopbackOnly
			}
			return dialer.DialContext(ctx, "tcp4", addr)
		},
	}
}

func newHTTPClient(transport http.RoundTripper, port int, timeout time.Duration) (*http.Client, error) {
	if transport == nil {
		transport = newLoopbackTransport(port, timeout)
	}
	if tr, ok := transport.(*http.Transport); ok && tr.Proxy != nil {
		return nil, newProbeError("PROXY_REFUSED", "transport must not configure a proxy", exitFailure)
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errRedirectRefused
		},
	}, nil
}

func buildRequest(ctx context.Context, cfg probeConfig) (*http.Request, error) {
	payload, err := json.Marshal(ollamaRequest{
		Model:  cfg.Model,
		Prompt: syntheticPrompt,
		Stream: false,
		Options: ollamaOptions{
			NumPredict:  syntheticNumPredict,
			Temperature: 0,
		},
	})
	if err != nil {
		return nil, newProbeError("REQUEST_ERROR", "failed to encode probe request", exitFailure)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL(cfg.Port), bytes.NewReader(payload))
	if err != nil {
		return nil, newProbeError("REQUEST_ERROR", "failed to build probe request", exitFailure)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	return req, nil
}

func runProbe(ctx context.Context, cfg probeConfig, transport http.RoundTripper) (probeOutput, error) {
	if err := validateConfig(cfg); err != nil {
		return probeOutput{}, err
	}
	client, err := newHTTPClient(transport, cfg.Port, cfg.Timeout)
	if err != nil {
		return probeOutput{}, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	req, err := buildRequest(reqCtx, cfg)
	if err != nil {
		return probeOutput{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return probeOutput{}, classifyTransportError(reqCtx, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if err := reqCtx.Err(); err != nil {
		return probeOutput{}, classifyTransportError(reqCtx, err)
	}
	if err := validateResponseHeaders(resp); err != nil {
		return probeOutput{}, err
	}
	body, err := readBoundedResponse(reqCtx, resp)
	if err != nil {
		return probeOutput{}, err
	}
	return parseOllamaResponse(body, cfg.Model)
}

func validateResponseHeaders(resp *http.Response) error {
	if resp.StatusCode != http.StatusOK {
		return newProbeError("HTTP_STATUS", "backend returned HTTP status "+strconv.Itoa(resp.StatusCode), exitFailure)
	}
	if err := validateContentEncoding(resp); err != nil {
		return err
	}
	return validateContentType(resp.Header.Get("Content-Type"))
}

func validateContentEncoding(resp *http.Response) error {
	if resp.Uncompressed {
		return newProbeError("UNSUPPORTED_ENCODING", "backend returned compressed response", exitFailure)
	}
	for _, raw := range resp.Header.Values("Content-Encoding") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		for token := range strings.SplitSeq(raw, ",") {
			if !strings.EqualFold(strings.TrimSpace(token), "identity") {
				return newProbeError("UNSUPPORTED_ENCODING", "backend returned unsupported content encoding", exitFailure)
			}
		}
	}
	return nil
}

func classifyTransportError(ctx context.Context, err error) error {
	if errors.Is(err, errRedirectRefused) {
		return newProbeError("REDIRECT_REFUSED", "backend attempted an HTTP redirect", exitFailure)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return newProbeError("TIMEOUT", "backend request timed out", exitTimeout)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return newProbeError("TIMEOUT", "backend request timed out", exitTimeout)
	}
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return newProbeError("REQUEST_CANCELLED", "backend request cancelled", exitFailure)
	}
	return newProbeError("TRANSPORT_ERROR", "backend request failed", exitFailure)
}

func validateContentType(raw string) error {
	if raw == "" {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(raw)
	if err != nil || mediaType != "application/json" {
		return newProbeError("INVALID_CONTENT_TYPE", "backend returned non-JSON content type", exitFailure)
	}
	return nil
}

func readBoundedResponse(ctx context.Context, resp *http.Response) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, classifyTransportError(ctx, err)
	}
	if resp.ContentLength > maxResponseBytes {
		return nil, newProbeError("RESPONSE_TOO_LARGE", "backend response exceeded size limit", exitFailure)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, classifyTransportError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, classifyTransportError(ctx, err)
	}
	if len(body) > maxResponseBytes {
		return nil, newProbeError("RESPONSE_TOO_LARGE", "backend response exceeded size limit", exitFailure)
	}
	return body, nil
}

func parseOllamaResponse(body []byte, requestedModel string) (probeOutput, error) {
	raw, err := decodeSingleObject(body)
	if err != nil {
		return probeOutput{}, err
	}
	if err := checkServerError(raw.Error); err != nil {
		return probeOutput{}, err
	}
	if err := decodeRequiredBoolTrue(raw.Done); err != nil {
		return probeOutput{}, err
	}
	servedModel, err := decodeServedModel(raw.Model)
	if err != nil {
		return probeOutput{}, err
	}
	promptEval, err := decodeOptionalCounter(raw.PromptEvalCount, "prompt_eval_count")
	if err != nil {
		return probeOutput{}, err
	}
	evalCount, err := decodeOptionalCounter(raw.EvalCount, "eval_count")
	if err != nil {
		return probeOutput{}, err
	}
	return probeOutput{
		Harness:         harnessID,
		Executor:        executorLocal,
		Backend:         backendOllama,
		RequestedModel:  requestedModel,
		ServedModel:     servedModel,
		ModelRevision:   revisionUnknown,
		PromptEvalCount: promptEval,
		EvalCount:       evalCount,
		Limitations:     defaultLimitations(),
	}, nil
}

func decodeSingleObject(body []byte) (ollamaResponse, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	if dec.PeekKind() != '{' {
		return ollamaResponse{}, newProbeError("INVALID_RESPONSE", "backend response must be a single JSON object", exitFailure)
	}
	var raw ollamaResponse
	if err := json.Unmarshal(body, &raw); err != nil {
		return ollamaResponse{}, newProbeError("INVALID_RESPONSE", "backend response must be a single valid JSON object", exitFailure)
	}
	return raw, nil
}

func checkServerError(raw jsontext.Value) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var msg string
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		return newProbeError("INVALID_FIELD", "backend error field must be a string", exitFailure)
	}
	if msg != "" {
		return newProbeError("SERVER_ERROR", "backend reported an error", exitFailure)
	}
	return nil
}

func decodeRequiredBoolTrue(raw jsontext.Value) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return newProbeError("INCOMPLETE_RESPONSE", "backend response missing done=true", exitFailure)
	}
	if !bytes.Equal(trimmed, []byte("true")) {
		if bytes.Equal(trimmed, []byte("false")) {
			return newProbeError("INCOMPLETE_RESPONSE", "backend response was not complete (done=false)", exitFailure)
		}
		return newProbeError("INVALID_FIELD", "backend done field must be boolean true", exitFailure)
	}
	return nil
}

func decodeServedModel(raw jsontext.Value) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", newProbeError("INVALID_FIELD", "backend response missing model field", exitFailure)
	}
	if trimmed[0] != '"' {
		return "", newProbeError("INVALID_FIELD", "backend model field must be a string", exitFailure)
	}
	var model string
	if err := json.Unmarshal(trimmed, &model); err != nil {
		return "", newProbeError("INVALID_FIELD", "backend model field must be a valid string", exitFailure)
	}
	if err := validateServedModel(model); err != nil {
		return "", err
	}
	return model, nil
}

func decodeOptionalCounter(raw jsontext.Value, field string) (*int64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '-' || trimmed[0] < '0' || trimmed[0] > '9' {
		return nil, newProbeError("INVALID_FIELD", "backend "+field+" must be a non-negative integer", exitFailure)
	}
	var v int64
	if err := json.Unmarshal(trimmed, &v); err != nil || v < 0 {
		return nil, newProbeError("INVALID_FIELD", "backend "+field+" must be a non-negative integer", exitFailure)
	}
	return &v, nil
}
