package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
)

func TestCLIHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"--model", "deepseek-r1:8b", "--help"}} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), args, &stdout, &stderr, nil)
		if code != exitOK || stderr.Len() != 0 {
			t.Fatalf("args=%v exit=%d stderr=%q", args, code, stderr.String())
		}
		help := stdout.String()
		for _, section := range []string{"USAGE", "EXAMPLES", "FLAGS", "EXIT CODES", "deepseek-r1:8b"} {
			if !strings.Contains(help, section) {
				t.Errorf("args=%v help missing %q:\n%s", args, section, help)
			}
		}
	}
}

func TestCLIInvalidArgs(t *testing.T) {
	cases := [][]string{
		{},
		{"--bogus"},
		{"--host", "example.com", "--model", "deepseek-r1:8b"},
		{"--url", "http://example.com", "--model", "deepseek-r1:8b"},
		{"--prompt", "secret", "--model", "deepseek-r1:8b"},
		{"--model", "deepseek-r1:8b", "extra"},
		{"--model", ""},
		{"--model", "deepseek-v3.1:671b-cloud"},
		{"--model", "hf.co/user/model"},
		{"--model", "bad\x1b[31m" + secretSentinel},
		{"--model", "deepseek-r1:8b", "--port", "0"},
		{"--model", "deepseek-r1:8b", "--port", "65536"},
		{"--model", "deepseek-r1:8b", "--port", "011434"},
		{"--model", "deepseek-r1:8b", "--port", "abc"},
		{"--model", "deepseek-r1:8b", "--timeout", "0s"},
		{"--model", "deepseek-r1:8b", "--timeout", "-1s"},
		{"--model", "deepseek-r1:8b", "--timeout", "10m"},
		{"--model", "deepseek-r1:8b", "--timeout", "bogus"},
	}
	for _, args := range cases {
		var stdout, stderr bytes.Buffer
		rt := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			t.Fatalf("transport must not be called for invalid args %v", args)
			return nil, nil
		})
		code := run(t.Context(), args, &stdout, &stderr, rt)
		if code != exitUsage || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Errorf("args=%v exit=%d stdout=%q stderr=%q", args, code, stdout.String(), stderr.String())
		}
		if strings.Contains(stderr.String(), secretSentinel) || strings.Contains(stderr.String(), "\x1b") {
			t.Errorf("args=%v leaked raw input in stderr=%q", args, stderr.String())
		}
	}
}

func TestCLISuccessExactSingleObjectAndKeySet(t *testing.T) {
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != "http://127.0.0.1:11434/api/generate" {
			t.Fatalf("unexpected url %s", req.URL.String())
		}
		return jsonResponse(http.StatusOK, `{"model":"llama3.2:3b","done":true,"response":"`+secretSentinel+`","thinking":"`+secretSentinel+`","prompt_eval_count":0}`), nil
	})
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--model", "deepseek-r1:8b"}, &stdout, &stderr, rt)
	if code != exitOK || stderr.Len() != 0 {
		t.Fatalf("exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	raw := strings.TrimSuffix(stdout.String(), "\n")
	if strings.Contains(raw, "\n") {
		t.Fatalf("expected single-line JSON object, got %q", stdout.String())
	}
	if strings.Contains(raw, secretSentinel) {
		t.Fatalf("stdout leaked secret sentinel: %s", raw)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("decode stdout JSON: %v\n%s", err, raw)
	}
	assertExactSuccessMap(t, m)
}

func assertExactSuccessMap(t *testing.T, m map[string]any) {
	t.Helper()
	wantKeys := []string{"harness", "executor", "backend", "requested_model", "served_model", "model_revision", "prompt_eval_count", "limitations"}
	if len(m) != len(wantKeys) {
		t.Fatalf("unexpected key count %d in %v", len(m), m)
	}
	for _, k := range wantKeys {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing key %q in %v", k, m)
		}
	}
	if _, ok := m["eval_count"]; ok {
		t.Fatalf("expected missing eval_count to be omitted: %v", m)
	}
	if m["prompt_eval_count"] != float64(0) {
		t.Fatalf("prompt_eval_count = %v, want 0", m["prompt_eval_count"])
	}
	if m["requested_model"] != "deepseek-r1:8b" || m["served_model"] != "llama3.2:3b" || m["model_revision"] != "unknown" {
		t.Fatalf("unexpected identity fields: %v", m)
	}
}

func TestCLIFailureModesNoStdoutNoSecrets(t *testing.T) {
	cases := []struct {
		name     string
		rt       http.RoundTripper
		args     []string
		wantExit int
		wantCode string
	}{
		{
			name: "server error",
			rt: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return jsonResponse(http.StatusOK, `{"error":"`+secretSentinel+`"}`), nil
			}),
			args:     []string{"--model", "deepseek-r1:8b"},
			wantExit: exitFailure,
			wantCode: "SERVER_ERROR",
		},
		{
			name: "raw transport error",
			rt: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return nil, errors.New("dial failed " + secretSentinel)
			}),
			args:     []string{"--model", "deepseek-r1:8b"},
			wantExit: exitFailure,
			wantCode: "TRANSPORT_ERROR",
		},
		{
			name: "timeout exit 75",
			rt: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}),
			args:     []string{"--model", "deepseek-r1:8b", "--timeout", "30ms"},
			wantExit: exitTimeout,
			wantCode: "TIMEOUT",
		},
		{
			name: "proxy refused",
			rt: &http.Transport{
				Proxy: func(_ *http.Request) (*url.URL, error) {
					return nil, errors.New(secretSentinel)
				},
			},
			args:     []string{"--model", "deepseek-r1:8b"},
			wantExit: exitFailure,
			wantCode: "PROXY_REFUSED",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tc.args, &stdout, &stderr, tc.rt)
			if code != tc.wantExit || stdout.Len() != 0 {
				t.Fatalf("exit=%d (want %d) stdout=%q stderr=%q", code, tc.wantExit, stdout.String(), stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.wantCode) {
				t.Fatalf("stderr=%q missing code %s", stderr.String(), tc.wantCode)
			}
			if strings.Contains(stderr.String(), secretSentinel) {
				t.Fatalf("stderr leaked secret sentinel: %q", stderr.String())
			}
		})
	}
}

func TestCLIBufferedCancelDeadlineAndGzipEmptyStdout(t *testing.T) {
	t.Run("oversized gzip body exits 1 with empty stdout", func(t *testing.T) {
		empty := gzipBytes(t, "")
		encoded := strings.Repeat(empty, maxResponseBytes/len(empty)+1) + gzipBytes(t, `{"model":"other:7b","done":true}`)
		tr := newPipeLoopbackTransport(t, "Content-Encoding: gzip\r\n", encoded)
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"--model", "deepseek-r1:8b"}, &stdout, &stderr, tr)
		if code != exitFailure || stdout.Len() != 0 || !strings.Contains(stderr.String(), "UNSUPPORTED_ENCODING") {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
	})

	t.Run("buffered cancel exits 1 and deadline exits 75 with empty stdout", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			reason   error
			wantExit int
			wantCode string
		}{
			{"cancel", context.Canceled, exitFailure, "REQUEST_CANCELLED"},
			{"deadline", context.DeadlineExceeded, exitTimeout, "TIMEOUT"},
		} {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				tr := newPipeLoopbackTransport(t, "", `{"model":"other:7b","done":true}`)
				rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
					resp, err := tr.RoundTrip(req)
					if err != nil {
						t.Fatalf("expected headers: %v", err)
					}
					if errors.Is(tc.reason, context.Canceled) {
						cancel()
					}
					<-req.Context().Done()
					return resp, nil
				})
				var stdout, stderr bytes.Buffer
				code := run(ctx, []string{"--model", "deepseek-r1:8b"}, &stdout, &stderr, rt)
				if code != tc.wantExit || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.wantCode) {
					t.Fatalf("%s: exit=%d (want %d) stdout=%q stderr=%q", tc.name, code, tc.wantExit, stdout.String(), stderr.String())
				}
			})
		}
	})
}
