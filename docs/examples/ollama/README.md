# Local Ollama Identity Probe (`cmd/kvasir-ollama-probe`)

`kvasir-ollama-probe` is an opt-in, standalone, standard-library-only Go command that probes an existing local Ollama server and records requested versus observed model identity as a single JSON object. It has **no Kvasir bus authority** and is not wired into `cmd/kvasir` or `internal/session`.

## Build and Run

```sh
go build ./cmd/kvasir-ollama-probe
./kvasir-ollama-probe --model deepseek-r1:8b
./kvasir-ollama-probe --model llama3.2:3b --port 11434 --timeout 30s
./kvasir-ollama-probe --help
```

Flags:

| Flag | Default | Description |
| --- | --- | --- |
| `--model` | (required) | Bounded local model name (ASCII alphanumeric start, `[a-zA-Z0-9._-]`, optional single `:tag`, max 128 bytes, no `..`, no remote path/URL chars, no cloud suffix/tag). |
| `--port` | `11434` | Strict base-10 loopback port (`1`–`65535`). |
| `--timeout` | `1m0s` | Finite request timeout (`> 0`, max `5m0s`). |
| `--help` / `-h` | — | Print help text on stdout and exit `0`. |

## Safety Boundaries

- **Endpoint:** Sends one `POST` solely to `http://127.0.0.1:<port>/api/generate` using a loopback-only `tcp4` dialer.
- **Fixed synthetic request:** Sends a harmless one-word synthetic task with `"stream": false`, `"options": {"num_predict": 32, "temperature": 0}`. No user prompt or repository data is accepted or transmitted.
- **No proxies or redirects:** Explicitly sets `Proxy: nil` (ignoring `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`), refuses injected `*http.Transport` instances with a non-nil `Proxy`, and rejects all HTTP redirects without following them.
- **Bounded response and timing:** Disables transparent decompression (`DisableCompression: true` and `Accept-Encoding: identity`), refuses compressed/unsupported `Content-Encoding` responses (including `resp.Uncompressed`), caps response headers at `16 KiB` and raw/decoded body at `64 KiB`, checks context cancellation and deadlines both after headers arrive and after reading the body, and enforces a finite timeout across the request and body read.
- **No side effects or secrets:** Performs no file I/O, subprocess execution, model pulls, cloud calls, tool invocation, or credential handling. Never echoes answer text, reasoning, raw server errors, or invalid flag values.

## Output Schema

On success, stdout contains one JSON object and stderr is empty:

| Field | Type | Meaning |
| --- | --- | --- |
| `harness` | string | Distinct harness identifier (`"kvasir-ollama-probe"`). |
| `executor` | string | Local executor marker (`"local"`). |
| `backend` | string | Backend marker (`"ollama"`). |
| `requested_model` | string | Validated value passed to `--model`. |
| `served_model` | string | Explicit, validated `model` field returned by Ollama `/api/generate`. May differ from `requested_model`. |
| `model_revision` | string | Always `"unknown"` unless independently observed (not derivable from `/api/generate`). |
| `prompt_eval_count` | integer (optional) | Preserved when present (including explicit `0`); omitted when absent. |
| `eval_count` | integer (optional) | Preserved when present (including explicit `0`); omitted when absent. |
| `limitations` | string[] | Explicit scope and identity caveats. |

## Validation Rules

Responses must satisfy all of the following:

- HTTP status `200 OK`
- No transparent decompression (`resp.Uncompressed == false`) and absent or `identity`-only `Content-Encoding`
- Empty or `application/json` `Content-Type`
- Single complete JSON object (no trailing tokens, NDJSON, duplicate keys, or invalid UTF-8)
- No non-empty `error` field (must be absent, `null`, or empty string)
- Explicit boolean `done: true`
- Explicit, non-empty, lexically safe `model` string (equality with `requested_model` is not required)
- If present, `prompt_eval_count` and `eval_count` must be non-negative JSON integers (no `null`, floats, exponents, negative values, or strings)

## Exit Codes

| Code | Meaning |
| --- | --- |
| `0` | Success (or `--help`) |
| `1` | Transport, proxy, redirect, cancellation, HTTP status, or response validation failure |
| `2` | Invalid or missing flags/arguments |
| `75` | Request or body-read timeout |

## Limitations

- `served_model` reflects only what the backend reported in the `/api/generate` response; it does not prove which model weights or digest ran.
- `model_revision` is reported as `"unknown"` because `/api/generate` does not independently observe model weights/revision.
- The harness has no Kvasir bus authority and does not record bus events or execution ledger entries.
- Offline unit tests use injected `http.RoundTripper` implementations and do not contact a live Ollama server.

## Offline Verification

```sh
go test -count=1 -race ./cmd/kvasir-ollama-probe
golangci-lint run ./cmd/kvasir-ollama-probe
```
