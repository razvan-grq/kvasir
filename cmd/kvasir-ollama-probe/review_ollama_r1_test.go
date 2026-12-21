package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

const (
	reviewModel = "deepseek-r1:8b"
	reviewReply = `{"model":"other:7b","done":true}`
	reviewLimit = 64 << 10
)

func reviewRun(ctx context.Context, t *testing.T, rt http.RoundTripper, want int, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	got := run(ctx, args, &stdout, &stderr, rt)
	success := want == 0
	if got != want || (stdout.Len() > 0) != success || (stderr.Len() == 0) != success {
		t.Errorf("exit %d, want %d (stdout %d bytes, stderr %d bytes)", got, want, stdout.Len(), stderr.Len())
	}
	for _, s := range []string{stdout.String(), stderr.String()} {
		if strings.Contains(s, secretSentinel) || strings.Contains(s, syntheticPrompt) || strings.ContainsAny(s, "\r\x1b") {
			t.Error("unsafe output")
		}
	}
	return stdout.String()
}

func TestReviewOllamaR1Arguments(t *testing.T) {
	never := roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("help or invalid input reached the transport")
		return nil, nil
	})
	help := reviewRun(t.Context(), t, never, 0, "--help")
	for _, field := range []string{"--model", "--port", "11434", "--timeout"} {
		if !strings.Contains(help, field) {
			t.Errorf("help omits %s", field)
		}
	}
	for _, args := range [][]string{
		{},
		{"--model"},
		{"--model="},
		{"--model", reviewModel, "--", secretSentinel},
		{"--model", reviewModel, "--prompt=" + secretSentinel},
		{"--model", reviewModel, "--tools=" + secretSentinel},
		{"--model", reviewModel, "--port=11434@" + secretSentinel},
		{"--model", reviewModel, "--timeout=300000000001ns"},
		{"--model", reviewModel, "--timeout=-1ns"},
	} {
		reviewRun(t.Context(), t, never, 2, args...)
	}
	for _, model := range []string{
		strings.Repeat("a", 127) + ":x", "a:..", "a:-x", "a:\\x", "a:b:c",
		"m:ClOuD", "m:7B-cLOud", "m.CloUD:q", "m_CLOUD:latest",
		"registry.invalid/m", "m%2fx", "m@x", "m\x00" + secretSentinel, "m\u202e",
	} {
		reviewRun(t.Context(), t, never, 2, "--model="+model)
	}
}

func reviewCheckRequest(t *testing.T, req *http.Request, model, port string) {
	t.Helper()
	host := "127.0.0.1:" + port
	if req.Host != host {
		t.Fatal("unexpected request authority")
	}
	for key := range req.Header {
		switch key {
		case "Content-Type", "Accept", "Accept-Encoding":
		default:
			t.Fatal("unexpected request header")
		}
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal("cannot read request")
	}
	assertProbeRequestShape(t, req.Method, req.URL.String(), req.Header, body, model, "http://"+host+"/api/generate")
	reviewCheckPayload(t, body)
}

func reviewCheckPayload(t *testing.T, body []byte) {
	t.Helper()
	var msg map[string]jsontext.Value
	if json.Unmarshal(body, &msg) != nil || len(msg) != 4 {
		t.Fatal("unexpected request members")
	}
	var opts map[string]jsontext.Value
	if json.Unmarshal(msg["options"], &opts) != nil || len(opts) != 2 || string(opts["num_predict"]) != "32" {
		t.Fatal("unexpected generation options")
	}
}

func TestReviewOllamaR1Identity(t *testing.T) {
	for _, tc := range []struct {
		name, model, port, extra, promptCount, evalCount string
	}{
		{"absent", reviewModel, "11434", "", "", ""},
		{"zero", "a", "1", `,"eval_count":0`, "", "0"},
		{"max", strings.Repeat("a", 126) + ":x", "65535", `,"prompt_eval_count":0,"eval_count":9223372036854775807`, "0", "9223372036854775807"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"--model=" + tc.model}
			if tc.port != "11434" {
				args = append(args, "--port="+tc.port, "--timeout=5m")
			}
			calls := 0
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				defer func() { _ = req.Body.Close() }()
				calls++
				reviewCheckRequest(t, req, tc.model, tc.port)
				body := `{"model":"other:7b","done":true,"model_revision":"claimed","served_model":"alias",` +
					`"response":"` + secretSentinel + `","thinking":"` + secretSentinel + `"` + tc.extra + `}`
				return jsonResponse(http.StatusOK, body), nil
			})
			out := reviewRun(t.Context(), t, rt, 0, args...)
			if calls != 1 {
				t.Fatalf("got %d requests, want one", calls)
			}
			reviewCheckIdentity(t, out, tc.model, tc.promptCount, tc.evalCount)
		})
	}
}

func reviewCheckIdentity(t *testing.T, out, model, promptCount, evalCount string) {
	t.Helper()
	var got map[string]jsontext.Value
	if json.Unmarshal([]byte(out), &got) != nil {
		t.Fatal("expected exactly one JSON object")
	}
	want := map[string]string{
		"harness": `"kvasir-ollama-probe"`, "executor": `"local"`, "backend": `"ollama"`,
		"requested_model": `"` + model + `"`, "served_model": `"other:7b"`, "model_revision": `"unknown"`,
		"prompt_eval_count": promptCount, "eval_count": evalCount,
	}
	for key, value := range want {
		if string(got[key]) != value {
			t.Errorf("wrong value or presence of %s", key)
		}
		delete(got, key)
	}
	var limitations []string
	if len(got) != 1 || json.Unmarshal(got["limitations"], &limitations) != nil || len(limitations) == 0 {
		t.Error("missing limitations or unexpected output members")
	}
}

func reviewRespond(resp *http.Response) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = req.Body.Close()
		return resp, nil
	})
}

func TestReviewOllamaR1InvalidResult(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"wrong case", `{"Model":"a","done":true}`},
		{"nested only", `{"done":true,"meta":{"model":"a"}}`},
		{"alias only", `{"served_model":"a","done":true}`},
		{"duplicate escaped key", `{"model":"a","done":false,"d\u006fne":true}`},
		{"unsafe served", `{"model":"a\u0000` + secretSentinel + `","done":true}`},
		{"missing done", `{"model":"a","status":"done"}`},
		{"wrong done type", `{"model":"a","done":"true"}`},
		{"incomplete", `{"model":"a","done":false}`},
		{"truncated", `{"model":"a","done":true`},
		{"extra value", reviewReply + "\nnull"},
		{"server error", `{"model":"a","done":true,"error":"` + secretSentinel + `"}`},
		{"structured error", `{"model":"a","done":true,"error":{}}`},
		{"counter overflow", `{"model":"a","done":true,"eval_count":9223372036854775808}`},
		{"counter bool", `{"model":"a","done":true,"eval_count":false}`},
		{"counter null", `{"model":"a","done":true,"prompt_eval_count":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := reviewRespond(jsonResponse(http.StatusOK, tc.body))
			reviewRun(t.Context(), t, rt, 1, "--model", reviewModel)
		})
	}
}

func TestReviewOllamaR1TransportRefusals(t *testing.T) {
	proxy := &http.Transport{
		Proxy: func(*http.Request) (*url.URL, error) {
			t.Error("consulted proxy")
			return nil, errors.New(secretSentinel)
		},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			t.Error("attempted dial")
			return nil, errors.New(secretSentinel)
		},
	}
	reviewRun(t.Context(), t, proxy, 1, "--model", reviewModel)
	for _, location := range []string{"/api/pull", "//example.invalid/" + secretSentinel, "%zz" + secretSentinel} {
		calls := 0
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			_ = req.Body.Close()
			calls++
			if calls > 1 {
				t.Fatal("followed a redirect")
			}
			resp := jsonResponse(http.StatusTemporaryRedirect, reviewReply)
			resp.Header.Set("Location", location)
			return resp, nil
		})
		reviewRun(t.Context(), t, rt, 1, "--model", reviewModel)
		if calls != 1 {
			t.Error("redirect fixture was not exercised")
		}
	}
	reviewRun(t.Context(), t, reviewRespond(jsonResponse(http.StatusBadGateway, reviewReply)), 1, "--model", reviewModel)
	resp := jsonResponse(http.StatusOK, "")
	resp.ContentLength = -1
	resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(reviewReply), iotest.ErrReader(errors.New(secretSentinel))))
	reviewRun(t.Context(), t, reviewRespond(resp), 1, "--model", reviewModel)
}

func TestReviewOllamaR1StreamingLimit(t *testing.T) {
	for _, n := range []int{reviewLimit, reviewLimit + 4096} {
		body := reviewReply + strings.Repeat(" ", n-len(reviewReply))
		reader := strings.NewReader(body)
		resp := jsonResponse(http.StatusOK, "")
		resp.Body = io.NopCloser(reader)
		resp.ContentLength = -1
		want := 0
		if n > reviewLimit {
			want = 1
		}
		reviewRun(t.Context(), t, reviewRespond(resp), want, "--model", reviewModel)
		if n-reader.Len() > reviewLimit+1 {
			t.Error("read beyond limit and single overflow byte")
		}
	}
}

func TestReviewOllamaR1BodyDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			_ = req.Body.Close()
			time.Sleep(15 * time.Second)
			resp := jsonResponse(http.StatusOK, "")
			resp.ContentLength = -1
			resp.Body = blockingBody{ctx: req.Context()}
			return resp, nil
		})
		reviewRun(t.Context(), t, rt, 75, "--model", reviewModel)
		if elapsed := time.Since(start); elapsed != time.Minute {
			t.Errorf("default total deadline took %v, want 1m", elapsed)
		}
	})
}

// Keep the production HTTP framing, buffering and decompression behavior.
// Both ends of the connection are in memory. No listener or OS dial is used.
func reviewTransport(t *testing.T, headers, body string) *http.Transport {
	t.Helper()
	tr := newLoopbackTransport(11434, time.Minute)
	if tr.Proxy != nil || tr.MaxResponseHeaderBytes != 16<<10 {
		t.Fatal("unexpected proxy or header limit")
	}
	tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
		client, peer := net.Pipe()
		go func() {
			defer func() { _ = peer.Close() }()
			req, err := http.ReadRequest(bufio.NewReader(peer))
			if err != nil {
				t.Error("could not parse outgoing request")
				return
			}
			_ = req.Body.Close()
			// A refused response can close the pipe before the write completes.
			_, _ = io.WriteString(peer, "HTTP/1.1 200 OK\r\n"+headers+
				"Content-Type: application/json\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body)
		}()
		return client, nil
	}
	return tr
}

func TestReviewOllamaR1HTTPFraming(t *testing.T) {
	reviewRun(t.Context(), t, reviewTransport(t, "", reviewReply), 0, "--model", reviewModel)
	largeHeader := "X-Padding: " + strings.Repeat("x", 16<<10) + "\r\n"
	reviewRun(t.Context(), t, reviewTransport(t, largeHeader, reviewReply), 1, "--model", reviewModel)
}

func reviewGzip(t *testing.T, text string) string {
	t.Helper()
	var encoded bytes.Buffer
	zw := gzip.NewWriter(&encoded)
	if _, err := zw.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return encoded.String()
}

func TestReviewOllamaR1EncodedBodyLimit(t *testing.T) {
	// Each gzip member is valid. The encoded body can grow independently
	// of the decoded JSON by adding members with no uncompressed bytes.
	empty := reviewGzip(t, "")
	body := strings.Repeat(empty, reviewLimit/len(empty)+1) + reviewGzip(t, reviewReply)
	t.Logf("encoded body %d bytes, decoded body %d bytes", len(body), len(reviewReply))
	tr := reviewTransport(t, "Content-Encoding: gzip\r\n", body)
	reviewRun(t.Context(), t, tr, 1, "--model", reviewModel)
}

func TestReviewOllamaR1BufferedCancellation(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			reviewBufferedReply(t, context.Canceled, 1)
		})
	})
	t.Run("deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			reviewBufferedReply(t, context.DeadlineExceeded, 75)
		})
	})
}

func reviewBufferedReply(t *testing.T, reason error, want int) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr := reviewTransport(t, "", reviewReply)
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal("expected response headers before cancellation")
		}
		// End the request context after headers, before any body read.
		if errors.Is(reason, context.Canceled) {
			cancel()
		}
		<-req.Context().Done()
		if !errors.Is(req.Context().Err(), reason) {
			t.Error("unexpected cancellation reason")
		}
		return resp, nil
	})
	reviewRun(ctx, t, rt, want, "--model", reviewModel)
}
