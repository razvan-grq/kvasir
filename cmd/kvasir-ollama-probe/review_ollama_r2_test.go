package main

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

const (
	reviewR2Model = "deepseek-r1:8b"
	reviewR2OK    = `{"model":"other:7b","done":true}`
)

// Exercise the CLI boundary without echoing either stream on failure.
func reviewR2Run(ctx context.Context, t *testing.T, rt http.RoundTripper, want int, args ...string) []byte {
	t.Helper()
	var out, diag bytes.Buffer
	got := run(ctx, args, &out, &diag, rt)
	if got != want {
		t.Fatalf("exit %d, want %d", got, want)
	}
	if (out.Len() > 0) != (want == 0) || (diag.Len() > 0) != (want != 0) {
		t.Fatalf("unexpected stream lengths for exit %d: stdout=%d stderr=%d", got, out.Len(), diag.Len())
	}
	for _, private := range []string{secretSentinel, syntheticPrompt, "\x1b"} {
		if bytes.Contains(out.Bytes(), []byte(private)) || bytes.Contains(diag.Bytes(), []byte(private)) {
			t.Fatal("CLI disclosed private input or control data")
		}
	}
	return out.Bytes()
}

func TestReviewOllamaR2Flags(t *testing.T) {
	offline := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = req.Body.Close()
		t.Fatal("unexpected request during help or argument validation")
		return nil, nil
	})
	help := reviewR2Run(t.Context(), t, offline, 0, "--help")
	for _, s := range []string{"--model", "--port", "11434", "--timeout"} {
		if !bytes.Contains(help, []byte(s)) {
			t.Errorf("missing help for %s", s)
		}
	}
	for _, model := range []string{
		"", strings.Repeat("x", 127) + ":y", "x:1:2", "x:", "x:..", "x:\t" + secretSentinel,
		"x:ClOuD", "x:8b-Cloud", "x_CLOUD:8b", "x.cloud:local", "x@host", "x\\y", "x/y",
		"https://host/x", "registry.invalid:1234/x", "x:q4\u200b", "x?token=" + secretSentinel,
	} {
		reviewR2Run(t.Context(), t, offline, 2, "--model="+model)
	}
	for _, args := range [][]string{
		{},
		{"--model"},
		{"--model=x", "--", secretSentinel},
		{"--model=x", "--port=0"},
		{"--model=x", "--port=65536"},
		{"--model=x", "--port=1/" + secretSentinel},
		{"--model=x", "--timeout=0"},
		{"--model=x", "--timeout=5m1ns"},
		{"--model=x", "--prompt=" + secretSentinel},
		{"--model=x", "--tools=" + secretSentinel},
		{"--model=x", "--host=" + secretSentinel},
		{"--model=x", "--stream"},
	} {
		reviewR2Run(t.Context(), t, offline, 2, args...)
	}
}

func TestReviewOllamaR2Request(t *testing.T) {
	for _, tc := range []struct {
		model, port string
		flags       []string
	}{
		{reviewR2Model, "11434", nil},
		{"x", "1", []string{"--port=1"}},
		{strings.Repeat("x", 123) + ":Q4_0", "65535", []string{"--port", "65535", "--timeout=5m"}},
	} {
		calls := 0
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			defer func() { _ = req.Body.Close() }()
			calls++
			host := "127.0.0.1:" + tc.port
			if req.Method != "POST" || req.URL.String() != "http://"+host+"/api/generate" || req.Host != host {
				t.Fatal("request escaped the fixed POST endpoint")
			}
			reviewR2Payload(t, req, tc.model)
			return jsonResponse(200, reviewR2OK), nil
		})
		args := append([]string{"--model", tc.model}, tc.flags...)
		reviewR2Run(t.Context(), t, rt, 0, args...)
		if calls != 1 {
			t.Errorf("requests = %d, want one", calls)
		}
	}
}

func reviewR2Payload(t *testing.T, req *http.Request, model string) {
	t.Helper()
	headers := http.Header{
		"Content-Type": {"application/json"}, "Accept": {"application/json"}, "Accept-Encoding": {"identity"},
	}
	if !reflect.DeepEqual(req.Header, headers) {
		t.Fatal("unexpected request headers")
	}
	var body map[string]any
	if err := json.UnmarshalRead(req.Body, &body); err != nil {
		t.Fatal("invalid request JSON")
	}
	want := map[string]any{
		"model": model, "prompt": syntheticPrompt, "stream": false,
		"options": map[string]any{"num_predict": float64(32), "temperature": float64(0)},
	}
	if !reflect.DeepEqual(body, want) {
		t.Fatal("request differs from the fixed, bounded, tool-free payload")
	}
}

func TestReviewOllamaR2Identity(t *testing.T) {
	// A similarly named response field cannot supply independent evidence.
	const extras = `,"requested_model":"` + secretSentinel + `","served_model":"` + secretSentinel +
		`","model_revision":"` + secretSentinel + `","digest":"` + secretSentinel +
		`","response":"` + secretSentinel + `","thinking":"` + secretSentinel + `","limitations":["` + secretSentinel + `"]`
	for _, tc := range []struct {
		counts, prompt, eval string
	}{
		{"", "", ""},
		{`,"eval_count":0`, "", "0"},
		{`,"prompt_eval_count":0`, "0", ""},
		{`,"prompt_eval_count":0,"eval_count":0`, "0", "0"},
		{`,"prompt_eval_count":9007199254740993,"eval_count":17`, "9007199254740993", "17"},
	} {
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			_ = req.Body.Close()
			body := `{"done":true,"mo\u0064el":"Other_2.1:Q4_K"` + extras + tc.counts + "}\n"
			return jsonResponse(200, body), nil
		})
		raw := reviewR2Run(t.Context(), t, rt, 0, "--model", reviewR2Model)
		reviewR2Output(t, raw, tc.prompt, tc.eval)
	}
}

func reviewR2Output(t *testing.T, raw []byte, prompt, eval string) {
	t.Helper()
	var got map[string]jsontext.Value
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal("stdout must contain exactly one JSON object")
	}
	for key, want := range map[string]string{
		"harness": `"kvasir-ollama-probe"`, "backend": `"ollama"`, "executor": `"local"`,
		"requested_model": `"deepseek-r1:8b"`, "served_model": `"Other_2.1:Q4_K"`,
		"model_revision": `"unknown"`, "prompt_eval_count": prompt, "eval_count": eval,
	} {
		if string(got[key]) != want {
			t.Errorf("incorrect value or presence of %s", key)
		}
		delete(got, key)
	}
	var limitations []string
	if len(got) != 1 || json.Unmarshal(got["limitations"], &limitations) != nil ||
		!strings.Contains(strings.Join(limitations, " "), "does not identify model weights") {
		t.Fatal("unexpected output fields or missing weight identity caveat")
	}
}

func TestReviewOllamaR2InvalidResult(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"missing model", `{"done":true,"served_model":"other","response":{"model":"nested"}}`},
		{"wrong case", `{"done":true,"Model":"other"}`},
		{"duplicate escaped model", `{"done":true,"model":"x","m\u006fdel":"y"}`},
		{"duplicate done", `{"model":"x","done":false,"done":true}`},
		{"missing done", `{"model":"x","done_reason":"stop"}`},
		{"not done", `{"model":"x","done":false}`},
		{"wrong type", `{"model":"x","done":"true"}`},
		{"server error", `{"done":true,"model":"x","e\u0072ror":"` + secretSentinel + `"}`},
		{"structured error", `{"done":true,"model":"x","error":{"detail":"` + secretSentinel + `"}}`},
		{"unsafe model", `{"done":true,"model":"x\u000d\u000a` + secretSentinel + `"}`},
		{"non-string model", `{"done":true,"model":["other"]}`},
		{"null count", `{"done":true,"model":"x","prompt_eval_count":null}`},
		{"quoted count", `{"done":true,"model":"x","eval_count":"0"}`},
		{"negative count", `{"done":true,"model":"x","eval_count":-1}`},
		{"overflow", `{"done":true,"model":"x","eval_count":9223372036854775808}`},
		{"fraction", `{"done":true,"model":"x","prompt_eval_count":0.1}`},
		{"invalid encoding", `{"done":true,"model":"x","response":"\ud800"}`},
		{"truncated", strings.TrimSuffix(reviewR2OK, "}")},
		{"array", "[" + reviewR2OK + "]"},
		{"trailing value", reviewR2OK + "\nnull"},
		{"second object", reviewR2OK + "\n" + reviewR2OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				_ = req.Body.Close()
				resp := jsonResponse(200, tc.body)
				resp.ContentLength = -1
				resp.Body = io.NopCloser(iotest.OneByteReader(resp.Body))
				return resp, nil
			})
			reviewR2Run(t.Context(), t, rt, 1, "--model", reviewR2Model)
		})
	}
}

func TestReviewOllamaR2Proxy(t *testing.T) {
	client, err := newHTTPClient(nil, 11434, time.Minute)
	if err != nil {
		t.Fatal("default client unavailable")
	}
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil || !tr.DisableCompression || tr.MaxResponseHeaderBytes != 16<<10 {
		t.Fatal("default transport must ignore proxies and bound response headers without decompression")
	}
	tr.Proxy = func(*http.Request) (*url.URL, error) {
		t.Error("proxy callback invoked")
		return nil, errors.New(secretSentinel)
	}
	tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
		t.Error("unexpected dial")
		return nil, errors.New(secretSentinel)
	}
	reviewR2Run(t.Context(), t, tr, 1, "--model", reviewR2Model)
}

func TestReviewOllamaR2HTTPFailure(t *testing.T) {
	for _, tc := range []struct {
		status   int
		location string
	}{
		{307, "/api/pull"},
		{308, "//other.invalid/" + secretSentinel},
		{302, "http://127.0.0.1:11434/api/generate"},
		{303, "%zz" + secretSentinel},
		{401, ""},
		{429, ""},
		{503, ""},
	} {
		calls := 0
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			_ = req.Body.Close()
			calls++
			if calls > 1 {
				t.Fatal("followed redirect or retried failed POST")
			}
			resp := jsonResponse(tc.status, reviewR2OK)
			resp.Status = secretSentinel
			resp.Header.Set("Location", tc.location)
			return resp, nil
		})
		reviewR2Run(t.Context(), t, rt, 1, "--model", reviewR2Model)
		if calls != 1 {
			t.Fatal("transport was never reached")
		}
	}
}

func TestReviewOllamaR2ResponseBounds(t *testing.T) {
	const limit = 64 << 10
	atLimit := reviewR2OK + strings.Repeat(" ", limit-len(reviewR2OK))
	for _, tc := range []struct {
		extra string
		exit  int
	}{
		{"", 0}, {" ", 1}, {strings.Repeat(" ", limit), 1},
	} {
		reader := strings.NewReader(atLimit + tc.extra)
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			_ = req.Body.Close()
			return &http.Response{StatusCode: 200, ContentLength: -1, Body: io.NopCloser(reader)}, nil
		})
		reviewR2Run(t.Context(), t, rt, tc.exit, "--model", reviewR2Model)
		if reader.Len() < len(tc.extra)-1 {
			t.Fatal("read beyond the first excess byte")
		}
	}
	for _, header := range []string{
		"X-Pad: " + strings.Repeat("a", 16<<10) + "\r\n",
		"Content-Encoding: identity\r\nContent-Encoding: identity, GZip\r\n",
		"Content-Type: text/plain\r\n",
	} {
		tr := newPipeLoopbackTransport(t, header, reviewR2OK)
		reviewR2Run(t.Context(), t, tr, 1, "--model", reviewR2Model)
	}
}

func TestReviewOllamaR2ReadFailure(t *testing.T) {
	// A complete JSON prefix is insufficient until the entire body reaches EOF.
	for _, tail := range []error{io.ErrUnexpectedEOF, errors.New(secretSentinel)} {
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			_ = req.Body.Close()
			r := io.MultiReader(strings.NewReader(reviewR2OK), iotest.ErrReader(tail))
			return &http.Response{StatusCode: 200, Body: io.NopCloser(r), ContentLength: -1}, nil
		})
		reviewR2Run(t.Context(), t, rt, 1, "--model", reviewR2Model)
	}
}

func TestReviewOllamaR2Deadline(t *testing.T) {
	for _, tc := range []struct {
		name string
		wait time.Duration
		args []string
	}{
		{"default", time.Minute, nil},
		{"short", time.Millisecond, []string{"--timeout=1ms"}},
		{"maximum", 5 * time.Minute, []string{"--timeout=5m"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
					_ = req.Body.Close()
					deadline, ok := req.Context().Deadline()
					if !ok || deadline.Sub(start) != tc.wait {
						t.Fatal("wrong request deadline")
					}
					// Spend half the budget receiving headers, then stall after a complete object.
					time.Sleep(tc.wait / 2)
					r := io.MultiReader(strings.NewReader(reviewR2OK), blockingBody{ctx: req.Context()})
					return &http.Response{StatusCode: 200, ContentLength: -1, Body: io.NopCloser(r)}, nil
				})
				args := append([]string{"--model", reviewR2Model}, tc.args...)
				reviewR2Run(t.Context(), t, rt, 75, args...)
				if time.Since(start) != tc.wait {
					t.Fatal("timeout budget changed across headers and body")
				}
			})
		})
	}
}

func TestReviewOllamaR2Cancellation(t *testing.T) {
	for _, stage := range []string{"headers", "final read"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				_ = req.Body.Close()
				resp := jsonResponse(200, reviewR2OK)
				if stage == "headers" {
					cancel()
				} else {
					resp.Body = &cancelAfterReadBody{data: []byte(reviewR2OK), cancel: cancel}
				}
				return resp, nil
			})
			reviewR2Run(ctx, t, rt, 1, "--model", reviewR2Model)
		})
	}
}
