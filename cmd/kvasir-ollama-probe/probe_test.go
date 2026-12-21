package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const secretSentinel = "OLLAMA_SECRET_SENTINEL_9f4e"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type fakeTimeoutError struct{}

func (fakeTimeoutError) Error() string   { return "fake timeout " + secretSentinel }
func (fakeTimeoutError) Timeout() bool   { return true }
func (fakeTimeoutError) Temporary() bool { return true }

type blockingBody struct {
	ctx context.Context
}

func (b blockingBody) Read(_ []byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b blockingBody) Close() error { return nil }

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Header:        http.Header{"Content-Type": {"application/json; charset=utf-8"}},
		ContentLength: int64(len(body)),
		Body:          io.NopCloser(strings.NewReader(body)),
	}
}

func requireProbeErrCode(t *testing.T, err error, wantCode string, wantExit int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error code %s, got nil", wantCode)
	}
	var pe *probeError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *probeError, got %T: %v", err, err)
	}
	if pe.code != wantCode || pe.exitCode != wantExit {
		t.Fatalf("got code=%s exit=%d msg=%q, want code=%s exit=%d", pe.code, pe.exitCode, pe.message, wantCode, wantExit)
	}
	if strings.Contains(pe.message, secretSentinel) || strings.Contains(pe.message, "\x1b") {
		t.Fatalf("error message leaked sensitive or control data: %q", pe.message)
	}
}

func TestBuildAndSendFixedLoopbackRequest(t *testing.T) {
	var (
		gotMethod  string
		gotURL     string
		gotHeaders http.Header
		gotBody    []byte
	)
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotMethod = req.Method
		gotURL = req.URL.String()
		gotHeaders = req.Header.Clone()
		var err error
		gotBody, err = io.ReadAll(req.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		return jsonResponse(http.StatusOK, `{"model":"qwen2.5:7b","done":true,"response":"`+secretSentinel+`","thinking":"`+secretSentinel+`","prompt_eval_count":0,"eval_count":3}`), nil
	})
	cfg := probeConfig{Model: "deepseek-r1:8b", Port: 21434, Timeout: 5 * time.Second}
	out, err := runProbe(t.Context(), cfg, rt)
	if err != nil {
		t.Fatalf("runProbe failed: %v", err)
	}
	assertProbeRequestShape(t, gotMethod, gotURL, gotHeaders, gotBody, "deepseek-r1:8b", "http://127.0.0.1:21434/api/generate")
	assertDistinctIdentityOutput(t, out)
}

func assertProbeRequestShape(t *testing.T, method, rawURL string, hdr http.Header, body []byte, wantModel, wantURL string) {
	t.Helper()
	if method != http.MethodPost || rawURL != wantURL {
		t.Fatalf("request = %s %s, want POST %s", method, rawURL, wantURL)
	}
	for _, banned := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if hdr.Get(banned) != "" {
			t.Fatalf("unexpected header %s", banned)
		}
	}
	if hdr.Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", hdr.Get("Content-Type"))
	}
	if hdr.Get("Accept-Encoding") != "identity" {
		t.Fatalf("Accept-Encoding = %q, want identity", hdr.Get("Accept-Encoding"))
	}
	assertProbeRequestBody(t, body, wantModel)
}

func assertProbeRequestBody(t *testing.T, body []byte, wantModel string) {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode request JSON: %v", err)
	}
	if payload["model"] != wantModel || payload["prompt"] != syntheticPrompt {
		t.Fatalf("unexpected model/prompt payload: %v", payload)
	}
	stream, hasStream := payload["stream"]
	if !hasStream || stream != false {
		t.Fatalf("request stream = (%v, %v), want (false, true)", stream, hasStream)
	}
	opts, ok := payload["options"].(map[string]any)
	if !ok || opts["num_predict"] != float64(syntheticNumPredict) || opts["temperature"] != float64(0) {
		t.Fatalf("unexpected request options: %v", payload["options"])
	}
}

func assertDistinctIdentityOutput(t *testing.T, out probeOutput) {
	t.Helper()
	if out.Harness != harnessID || out.Executor != executorLocal || out.Backend != backendOllama || out.ModelRevision != revisionUnknown {
		t.Fatalf("unexpected identity fields: %+v", out)
	}
	if out.RequestedModel != "deepseek-r1:8b" || out.ServedModel != "qwen2.5:7b" {
		t.Fatalf("expected distinct requested/served models, got %+v", out)
	}
	assertProbeCounters(t, out.PromptEvalCount, 0, out.EvalCount, 3)
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal output: %v", err)
	}
	if bytes.Contains(encoded, []byte(secretSentinel)) {
		t.Fatalf("output leaked secret sentinel: %s", encoded)
	}
}

func assertProbeCounters(t *testing.T, prompt *int64, wantPrompt int64, eval *int64, wantEval int64) {
	t.Helper()
	if prompt == nil || *prompt != wantPrompt {
		t.Fatalf("prompt_eval_count = %v, want %d", prompt, wantPrompt)
	}
	if eval == nil || *eval != wantEval {
		t.Fatalf("eval_count = %v, want %d", eval, wantEval)
	}
}

func TestLoopbackTransportIgnoresProxyAndRestrictsDialTarget(t *testing.T) {
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(key, "http://127.0.0.1:1")
	}
	tr := newLoopbackTransport(defaultPort, 2*time.Second)
	if tr.Proxy != nil {
		t.Fatal("default loopback transport must set Proxy to nil")
	}
	if !tr.DisableKeepAlives {
		t.Fatal("default loopback transport must disable keep-alives")
	}
	if !tr.DisableCompression {
		t.Fatal("default loopback transport must disable transparent compression")
	}
	if tr.MaxResponseHeaderBytes != maxHeaderBytes {
		t.Fatalf("MaxResponseHeaderBytes = %d, want %d", tr.MaxResponseHeaderBytes, maxHeaderBytes)
	}
	for _, addr := range []string{"example.com:11434", "127.0.0.1:11435", "[::1]:11434", "localhost:11434"} {
		conn, err := tr.DialContext(t.Context(), "tcp", addr)
		if err == nil {
			_ = conn.Close()
			t.Fatalf("expected dial to %q to be refused", addr)
		}
		if !errors.Is(err, errLoopbackOnly) {
			t.Fatalf("dial %q err = %v, want errLoopbackOnly", addr, err)
		}
	}
}

func TestProxyTransportRefused(t *testing.T) {
	proxyCalled := false
	tr := &http.Transport{
		Proxy: func(_ *http.Request) (*url.URL, error) {
			proxyCalled = true
			return nil, errors.New("should not be called")
		},
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			t.Fatal("dial must not be called when proxy is configured")
			return nil, nil
		},
	}
	cfg := probeConfig{Model: "deepseek-r1:8b", Port: defaultPort, Timeout: time.Second}
	_, err := runProbe(t.Context(), cfg, tr)
	requireProbeErrCode(t, err, "PROXY_REFUSED", exitFailure)
	if proxyCalled {
		t.Fatal("proxy callback was invoked")
	}
}

func TestRedirectRefusedWithoutFollowing(t *testing.T) {
	statuses := []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	}
	targets := []string{
		"http://example.com/api/generate",
		"http://127.0.0.1:9999/api/generate",
	}
	for _, status := range statuses {
		for _, target := range targets {
			calls := 0
			rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{
					StatusCode: status,
					Header:     http.Header{"Location": {target}},
					Body:       io.NopCloser(strings.NewReader(secretSentinel)),
				}, nil
			})
			cfg := probeConfig{Model: "deepseek-r1:8b", Port: defaultPort, Timeout: time.Second}
			_, err := runProbe(t.Context(), cfg, rt)
			requireProbeErrCode(t, err, "REDIRECT_REFUSED", exitFailure)
			if calls != 1 {
				t.Fatalf("status=%d target=%s followed redirect (calls=%d)", status, target, calls)
			}
		}
	}
	// Redirect without Location header still fails HTTP status check.
	rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusFound, secretSentinel), nil
	})
	_, err := runProbe(t.Context(), probeConfig{Model: "deepseek-r1:8b", Port: defaultPort, Timeout: time.Second}, rt)
	requireProbeErrCode(t, err, "HTTP_STATUS", exitFailure)
}

func TestResponseSizeBounds(t *testing.T) {
	cfg := probeConfig{Model: "deepseek-r1:8b", Port: defaultPort, Timeout: time.Second}

	t.Run("exact limit succeeds", func(t *testing.T) {
		prefix := `{"model":"deepseek-r1:8b","done":true,"response":"`
		suffix := `"}`
		pad := maxResponseBytes - len(prefix) - len(suffix)
		body := prefix + strings.Repeat("x", pad) + suffix
		rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return jsonResponse(http.StatusOK, body), nil
		})
		out, err := runProbe(t.Context(), cfg, rt)
		if err != nil {
			t.Fatalf("exact-limit response failed: %v", err)
		}
		if out.ServedModel != "deepseek-r1:8b" {
			t.Fatalf("served_model = %q", out.ServedModel)
		}
	})

	t.Run("declared content-length over limit refused", func(t *testing.T) {
		rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": {"application/json"}},
				ContentLength: maxResponseBytes + 1,
				Body:          io.NopCloser(strings.NewReader("")),
			}, nil
		})
		_, err := runProbe(t.Context(), cfg, rt)
		requireProbeErrCode(t, err, "RESPONSE_TOO_LARGE", exitFailure)
	})

	t.Run("streaming body over limit refused", func(t *testing.T) {
		oversized := `{"model":"a","done":true,"response":"` + strings.Repeat("x", maxResponseBytes) + `"}`
		rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": {"application/json"}},
				ContentLength: -1,
				Body:          io.NopCloser(strings.NewReader(oversized)),
			}, nil
		})
		_, err := runProbe(t.Context(), cfg, rt)
		requireProbeErrCode(t, err, "RESPONSE_TOO_LARGE", exitFailure)
	})
}

func TestTimeoutAndCancellation(t *testing.T) {
	cfg := probeConfig{Model: "deepseek-r1:8b", Port: defaultPort, Timeout: 40 * time.Millisecond}

	t.Run("pre-cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, req.Context().Err()
		})
		_, err := runProbe(ctx, cfg, rt)
		requireProbeErrCode(t, err, "REQUEST_CANCELLED", exitFailure)
	})

	t.Run("request deadline exceeded", func(t *testing.T) {
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		_, err := runProbe(t.Context(), cfg, rt)
		requireProbeErrCode(t, err, "TIMEOUT", exitTimeout)
	})

	t.Run("body read deadline exceeded", func(t *testing.T) {
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": {"application/json"}},
				ContentLength: -1,
				Body:          blockingBody{ctx: req.Context()},
			}, nil
		})
		_, err := runProbe(t.Context(), cfg, rt)
		requireProbeErrCode(t, err, "TIMEOUT", exitTimeout)
	})

	t.Run("transport net timeout error", func(t *testing.T) {
		rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, fakeTimeoutError{}
		})
		_, err := runProbe(t.Context(), cfg, rt)
		requireProbeErrCode(t, err, "TIMEOUT", exitTimeout)
	})
}

func TestHTTPStatusAndContentTypeValidation(t *testing.T) {
	cfg := probeConfig{Model: "deepseek-r1:8b", Port: defaultPort, Timeout: time.Second}

	for _, status := range []int{http.StatusCreated, http.StatusNoContent, http.StatusBadRequest, http.StatusNotFound, http.StatusInternalServerError, http.StatusBadGateway} {
		rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return jsonResponse(status, `{"error":"`+secretSentinel+`"}`), nil
		})
		_, err := runProbe(t.Context(), cfg, rt)
		requireProbeErrCode(t, err, "HTTP_STATUS", exitFailure)
	}

	for _, ct := range []string{"text/html", "text/plain; charset=utf-8", "application/octet-stream", "invalid/" + secretSentinel} {
		rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": {ct}},
				ContentLength: -1,
				Body:          io.NopCloser(strings.NewReader(`{"model":"a","done":true}`)),
			}, nil
		})
		_, err := runProbe(t.Context(), cfg, rt)
		requireProbeErrCode(t, err, "INVALID_CONTENT_TYPE", exitFailure)
	}

	// Empty Content-Type header is tolerated when body is valid JSON.
	rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"model":"a","done":true}`)),
		}, nil
	})
	if _, err := runProbe(t.Context(), cfg, rt); err != nil {
		t.Fatalf("empty Content-Type failed: %v", err)
	}
}

func TestMalformedAndUnsafeResponses(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantCode string
	}{
		{"empty body", "", "INVALID_RESPONSE"},
		{"whitespace only", "   \n\t ", "INVALID_RESPONSE"},
		{"truncated json", `{"model":"a","done":`, "INVALID_RESPONSE"},
		{"null top-level", `null`, "INVALID_RESPONSE"},
		{"array top-level", `[{"model":"a","done":true}]`, "INVALID_RESPONSE"},
		{"string top-level", `"ok"`, "INVALID_RESPONSE"},
		{"number top-level", `123`, "INVALID_RESPONSE"},
		{"ndjson trailing object", `{"model":"a","done":true}{"model":"b","done":true}`, "INVALID_RESPONSE"},
		{"trailing garbage", `{"model":"a","done":true} garbage`, "INVALID_RESPONSE"},
		{"duplicate keys", `{"model":"a","model":"b","done":true}`, "INVALID_RESPONSE"},
		{"invalid utf8", "{\"model\":\"a\",\"done\":true,\"response\":\"\xff\"}", "INVALID_RESPONSE"},
		{"missing done", `{"model":"a"}`, "INCOMPLETE_RESPONSE"},
		{"done false", `{"model":"a","done":false}`, "INCOMPLETE_RESPONSE"},
		{"done null", `{"model":"a","done":null}`, "INVALID_FIELD"},
		{"done string", `{"model":"a","done":"true"}`, "INVALID_FIELD"},
		{"done number", `{"model":"a","done":1}`, "INVALID_FIELD"},
		{"missing model", `{"done":true}`, "INVALID_FIELD"},
		{"empty model", `{"model":"","done":true}`, "INVALID_FIELD"},
		{"null model", `{"model":null,"done":true}`, "INVALID_FIELD"},
		{"numeric model", `{"model":42,"done":true}`, "INVALID_FIELD"},
		{"model with ansi", `{"model":"bad\u001b[31m","done":true}`, "INVALID_FIELD"},
		{"model with space", `{"model":"bad model","done":true}`, "INVALID_FIELD"},
		{"model with path", `{"model":"../` + secretSentinel + `","done":true}`, "INVALID_FIELD"},
		{"model with url", `{"model":"http://evil/x","done":true}`, "INVALID_FIELD"},
		{"model too long", `{"model":"` + strings.Repeat("a", maxModelLen+1) + `","done":true}`, "INVALID_FIELD"},
		{"server error string", `{"model":"a","done":true,"error":"` + secretSentinel + `"}`, "SERVER_ERROR"},
		{"server error whitespace", `{"model":"a","done":true,"error":"   "}`, "SERVER_ERROR"},
		{"server error non-string", `{"model":"a","done":true,"error":123}`, "INVALID_FIELD"},
		{"prompt_eval_count null", `{"model":"a","done":true,"prompt_eval_count":null}`, "INVALID_FIELD"},
		{"prompt_eval_count negative", `{"model":"a","done":true,"prompt_eval_count":-1}`, "INVALID_FIELD"},
		{"prompt_eval_count neg zero", `{"model":"a","done":true,"prompt_eval_count":-0}`, "INVALID_FIELD"},
		{"prompt_eval_count float", `{"model":"a","done":true,"prompt_eval_count":1.5}`, "INVALID_FIELD"},
		{"prompt_eval_count zero float", `{"model":"a","done":true,"prompt_eval_count":0.0}`, "INVALID_FIELD"},
		{"prompt_eval_count exponent", `{"model":"a","done":true,"prompt_eval_count":1e2}`, "INVALID_FIELD"},
		{"prompt_eval_count string", `{"model":"a","done":true,"prompt_eval_count":"0"}`, "INVALID_FIELD"},
		{"prompt_eval_count bool", `{"model":"a","done":true,"prompt_eval_count":true}`, "INVALID_FIELD"},
		{"prompt_eval_count overflow", `{"model":"a","done":true,"prompt_eval_count":999999999999999999999999}`, "INVALID_FIELD"},
		{"eval_count null", `{"model":"a","done":true,"eval_count":null}`, "INVALID_FIELD"},
		{"eval_count negative", `{"model":"a","done":true,"eval_count":-5}`, "INVALID_FIELD"},
		{"eval_count string", `{"model":"a","done":true,"eval_count":"5"}`, "INVALID_FIELD"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseOllamaResponse([]byte(tc.body), "deepseek-r1:8b")
			requireProbeErrCode(t, err, tc.wantCode, exitFailure)
		})
	}
}

func TestCounterZeroVsMissingAndPrivacy(t *testing.T) {
	cases := []struct {
		name           string
		body           string
		wantPromptKey  bool
		wantPromptVal  float64
		wantEvalKey    bool
		wantEvalVal    float64
		wantServedName string
	}{
		{
			name:           "both counters missing",
			body:           "\n  {\"model\":\"deepseek-r1:8b\",\"done\":true,\"response\":\"" + secretSentinel + "\",\"thinking\":\"" + secretSentinel + "\"}  \n",
			wantServedName: "deepseek-r1:8b",
		},
		{
			name:           "both counters explicit zero",
			body:           `{"model":"llama3.2:3b","done":true,"prompt_eval_count":0,"eval_count":0,"error":null}`,
			wantPromptKey:  true,
			wantPromptVal:  0,
			wantEvalKey:    true,
			wantEvalVal:    0,
			wantServedName: "llama3.2:3b",
		},
		{
			name:           "prompt zero and eval missing",
			body:           `{"model":"gemma3:4b","done":true,"prompt_eval_count":0,"error":""}`,
			wantPromptKey:  true,
			wantPromptVal:  0,
			wantServedName: "gemma3:4b",
		},
		{
			name:           "prompt missing and eval zero",
			body:           `{"model":"phi4:14b-q4_K_M","done":true,"eval_count":0}`,
			wantEvalKey:    true,
			wantEvalVal:    0,
			wantServedName: "phi4:14b-q4_K_M",
		},
		{
			name:           "served model with cloud suffix still faithfully reported",
			body:           `{"model":"deepseek-v3.1:671b-cloud","done":true,"prompt_eval_count":12,"eval_count":4}`,
			wantPromptKey:  true,
			wantPromptVal:  12,
			wantEvalKey:    true,
			wantEvalVal:    4,
			wantServedName: "deepseek-v3.1:671b-cloud",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := parseOllamaResponse([]byte(tc.body), "deepseek-r1:8b")
			if err != nil {
				t.Fatalf("parseOllamaResponse failed: %v", err)
			}
			raw, err := json.Marshal(out)
			if err != nil {
				t.Fatalf("marshal output: %v", err)
			}
			if bytes.Contains(raw, []byte(secretSentinel)) {
				t.Fatalf("leaked secret sentinel in %s", raw)
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("unmarshal output map: %v", err)
			}
			if m["served_model"] != tc.wantServedName || m["requested_model"] != "deepseek-r1:8b" || m["model_revision"] != "unknown" {
				t.Fatalf("unexpected identity map: %v", m)
			}
			assertOptionalJSONCounter(t, m, "prompt_eval_count", tc.wantPromptKey, tc.wantPromptVal)
			assertOptionalJSONCounter(t, m, "eval_count", tc.wantEvalKey, tc.wantEvalVal)
		})
	}
}

func assertOptionalJSONCounter(t *testing.T, m map[string]any, key string, wantPresent bool, wantVal float64) {
	t.Helper()
	got, ok := m[key]
	if ok != wantPresent {
		t.Fatalf("key %s present=%v, want %v (map=%v)", key, ok, wantPresent, m)
	}
	if wantPresent && got != wantVal {
		t.Fatalf("key %s = %v, want %v", key, got, wantVal)
	}
}

func TestValidateRequestedModelAndPort(t *testing.T) {
	validModels := []string{
		"deepseek-r1:8b",
		"llama3.2:3b",
		"qwen2.5-coder:7b-instruct-q4_K_M",
		"mistral",
		"gemma3:latest",
		"my_model.1:v2",
	}
	for _, m := range validModels {
		if err := validateRequestedModel(m); err != nil {
			t.Errorf("validateRequestedModel(%q) failed: %v", m, err)
		}
	}

	invalidModels := []string{
		"",
		"-bad",
		".bad",
		":tag",
		"model:",
		"a:b:c",
		"a..b",
		"library/llama3:8b",
		"hf.co/user/model",
		"https://host/m",
		"user@host:m",
		"model:cloud",
		"model:CLOUD",
		"deepseek-v3.1:671b-cloud",
		"foo-cloud",
		"foo_cloud",
		"foo.cloud",
		"cloud",
		"CLOUD",
		"bad model",
		"bad\x1b[31m" + secretSentinel,
		strings.Repeat("a", maxModelLen+1),
	}
	for _, m := range invalidModels {
		err := validateRequestedModel(m)
		requireProbeErrCode(t, err, "USAGE", exitUsage)
	}

	for _, p := range []string{"1", "11434", "65535"} {
		if _, err := parsePort(p); err != nil {
			t.Errorf("parsePort(%q) failed: %v", p, err)
		}
	}
	for _, p := range []string{"", "0", "-1", "65536", "011434", "+11434", "0x2ca6", "11434a", " 11434"} {
		_, err := parsePort(p)
		requireProbeErrCode(t, err, "USAGE", exitUsage)
	}
}

func newPipeLoopbackTransport(t *testing.T, extraHeaders, body string) *http.Transport {
	t.Helper()
	tr := newLoopbackTransport(defaultPort, time.Minute)
	tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
		client, peer := net.Pipe()
		go func() {
			defer func() { _ = peer.Close() }()
			req, err := http.ReadRequest(bufio.NewReader(peer))
			if err != nil {
				t.Errorf("read request: %v", err)
				return
			}
			_ = req.Body.Close()
			_, _ = io.WriteString(peer, "HTTP/1.1 200 OK\r\n"+extraHeaders+
				"Content-Type: application/json\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body)
		}()
		return client, nil
	}
	return tr
}

func gzipBytes(t *testing.T, text string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

type cancelAfterReadBody struct {
	data   []byte
	read   bool
	cancel context.CancelFunc
}

func (b *cancelAfterReadBody) Read(p []byte) (int, error) {
	if b.read {
		return 0, io.EOF
	}
	n := copy(p, b.data)
	b.read = true
	b.cancel()
	return n, io.EOF
}

func (b *cancelAfterReadBody) Close() error { return nil }

func TestEncodedAndCompressedResponsesRefused(t *testing.T) {
	cfg := probeConfig{Model: "deepseek-r1:8b", Port: defaultPort, Timeout: time.Second}
	validJSON := `{"model":"other:7b","done":true}`

	t.Run("oversized gzip body over pipe transport refused", func(t *testing.T) {
		empty := gzipBytes(t, "")
		encoded := strings.Repeat(empty, maxResponseBytes/len(empty)+1) + gzipBytes(t, validJSON)
		tr := newPipeLoopbackTransport(t, "Content-Encoding: gzip\r\n", encoded)
		_, err := runProbe(t.Context(), cfg, tr)
		requireProbeErrCode(t, err, "UNSUPPORTED_ENCODING", exitFailure)
	})

	t.Run("content-encoding headers refused", func(t *testing.T) {
		cases := []http.Header{
			{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}},
			{"Content-Type": {"application/json"}, "Content-Encoding": {"deflate"}},
			{"Content-Type": {"application/json"}, "Content-Encoding": {"br"}},
			{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip, identity"}},
			{"Content-Type": {"application/json"}, "Content-Encoding": {"identity", "gzip"}},
		}
		for _, hdr := range cases {
			rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        hdr,
					ContentLength: int64(len(validJSON)),
					Body:          io.NopCloser(strings.NewReader(validJSON)),
				}, nil
			})
			_, err := runProbe(t.Context(), cfg, rt)
			requireProbeErrCode(t, err, "UNSUPPORTED_ENCODING", exitFailure)
		}
	})

	t.Run("uncompressed flag refused even without header", func(t *testing.T) {
		rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": {"application/json"}},
				Uncompressed:  true,
				ContentLength: -1,
				Body:          io.NopCloser(strings.NewReader(validJSON)),
			}, nil
		})
		_, err := runProbe(t.Context(), cfg, rt)
		requireProbeErrCode(t, err, "UNSUPPORTED_ENCODING", exitFailure)
	})

	t.Run("identity encoding succeeds within limit and fails over limit", func(t *testing.T) {
		trOK := newPipeLoopbackTransport(t, "Content-Encoding: identity\r\n", validJSON)
		if _, err := runProbe(t.Context(), cfg, trOK); err != nil {
			t.Fatalf("identity response within limit failed: %v", err)
		}
		big := validJSON + strings.Repeat(" ", maxResponseBytes-len(validJSON)+1)
		trBig := newPipeLoopbackTransport(t, "Content-Encoding: identity\r\n", big)
		_, err := runProbe(t.Context(), cfg, trBig)
		requireProbeErrCode(t, err, "RESPONSE_TOO_LARGE", exitFailure)
	})
}

func TestBufferedBodyCancellationAndDeadline(t *testing.T) {
	t.Run("cancel after headers before buffered read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runBufferedCancelCase(t, context.Canceled, "REQUEST_CANCELLED", exitFailure)
		})
	})
	t.Run("deadline after headers before buffered read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			runBufferedCancelCase(t, context.DeadlineExceeded, "TIMEOUT", exitTimeout)
		})
	})
	t.Run("cancel during successful buffered read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": {"application/json"}},
				ContentLength: -1,
				Body:          &cancelAfterReadBody{data: []byte(`{"model":"other:7b","done":true}`), cancel: cancel},
			}, nil
		})
		_, err := runProbe(ctx, probeConfig{Model: "deepseek-r1:8b", Port: defaultPort, Timeout: time.Second}, rt)
		requireProbeErrCode(t, err, "REQUEST_CANCELLED", exitFailure)
	})
}

func runBufferedCancelCase(t *testing.T, reason error, wantCode string, wantExit int) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr := newPipeLoopbackTransport(t, "", `{"model":"other:7b","done":true}`)
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("expected response headers: %v", err)
		}
		if errors.Is(reason, context.Canceled) {
			cancel()
		}
		<-req.Context().Done()
		return resp, nil
	})
	_, err := runProbe(ctx, probeConfig{Model: "deepseek-r1:8b", Port: defaultPort, Timeout: time.Minute}, rt)
	requireProbeErrCode(t, err, wantCode, wantExit)
}
