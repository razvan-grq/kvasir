package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Provider stderr and command lines routinely echo environment-style credentials, so
// redaction must cover prefixed and suffixed secret names, bare vendor tokens and URL
// credentials, not only a bare `token=` or `api_key=`.
func TestSanitizeDiagTextRedactsCredentials(t *testing.T) {
	cases := []struct {
		in, secret, want string
	}{
		{"OPENAI_API_KEY=abc123def", "abc123def", "OPENAI_API_KEY=<redacted>"},
		{"export ANTHROPIC_API_KEY='abc123def'", "abc123def", "export ANTHROPIC_API_KEY=<redacted>"},
		{"GEMINI_API_KEY: abc123def", "abc123def", "GEMINI_API_KEY=<redacted>"},
		{"GITHUB_TOKEN=abc123def next", "abc123def", "GITHUB_TOKEN=<redacted> next"},
		{"DB_PASSWORD=hunter2;", "hunter2", "DB_PASSWORD=<redacted>;"},
		{"AWS_SECRET_ACCESS_KEY=abc123def", "abc123def", "AWS_SECRET_ACCESS_KEY=<redacted>"},
		{"aws_access_key_id = AKIAIOSFODNN7EXAMPLE", "AKIAIOSFODNN7EXAMPLE", "aws_access_key_id=<redacted>"},
		{"client-secret=abc123def", "abc123def", "client-secret=<redacted>"},
		{"api_key=abc123def", "abc123def", "api_key=<redacted>"},
		{"pushed with ghp_0123456789abcdefghijABCDEFGHIJ012345 ok", "ghp_0123456789", "pushed with <redacted-key> ok"},
		{"key AIzaSyA0123456789abcdefghijklmnopqrstuv rejected", "AIzaSyA0123456789", "key <redacted-key> rejected"},
		{"id AKIAIOSFODNN7EXAMPLE denied", "AKIAIOSFODNN7EXAMPLE", "id <redacted-key> denied"},
		{"used foo_sk-abcdefghijkl1234 ok", "sk-abcdefghijkl1234", "used foo_<redacted-key> ok"},
		{"used token_ghp_0123456789abcdefghijABCDEFGHIJ012345 ok", "ghp_0123456789", "used token_<redacted-key> ok"},
		{"fetch https://alice:hunter2@example.com/repo.git failed", "hunter2", "fetch https://<redacted>@example.com/repo.git failed"},
	}
	for _, tc := range cases {
		got, _ := sanitizeDiagText(tc.in, 0)
		if strings.Contains(got, tc.secret) || got != tc.want {
			t.Errorf("sanitizeDiagText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Usage counters and ordinary URLs share words with secret names and must stay readable.
func TestSanitizeDiagTextKeepsNonSecrets(t *testing.T) {
	for _, in := range []string{
		"max_tokens=4096",
		"total_tokens: 1200 tokens_in=800",
		"token limit reached",
		"started task-runner-service",
		"GET https://example.com:8443/v1/items@latest 404",
		"git@github.com:org/repo.git",
	} {
		if got, _ := sanitizeDiagText(in, 0); got != in {
			t.Errorf("sanitizeDiagText(%q) = %q, want it unchanged", in, got)
		}
	}
}

// registry.json and capacity.json hold provider session IDs, so they and their directory are
// owner-only, including a sessions directory created 0755 by an earlier version.
func TestRegistryFilesAreOwnerOnly(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, ".kvasir", "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("pre-create sessions dir: %v", err)
	}
	reg, err := OpenRegistry(repo)
	if err != nil {
		t.Fatalf("OpenRegistry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	if err := reg.ReserveSlot("claude", 1, "inv-1", "test"); err != nil {
		t.Fatalf("ReserveSlot: %v", err)
	}
	if _, err := reg.Acquire(Entry{Family: "claude", Key: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.List(); err != nil {
		t.Fatalf("List: %v", err)
	}
	for name, want := range map[string]os.FileMode{
		"":               0o700,
		registryFileName: 0o600,
		capacityFileName: 0o600,
	} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %q: %v", name, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("mode of sessions/%s = %v, want %v", name, got, want)
		}
	}
}

// The oldest diagnostic goes first, whatever its name sorts as.
func TestDiagnosticsPruneOldestFirst(t *testing.T) {
	reg, err := OpenRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	write := func(id string) string {
		t.Helper()
		if _, err := reg.writeDiagnostic(AttemptDiagnostic{InvocationID: id, Attempt: 1}); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(reg.DiagnosticsDir(), id+"-a1.json")
	}
	oldest := write("ffffffff-0000-4000-8000-000000000000")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(oldest, old, old); err != nil {
		t.Fatal(err)
	}
	for i := range maxDiagnosticFiles {
		write(fmt.Sprintf("%08x-0000-4000-8000-000000000000", i))
	}
	if _, err := os.Stat(oldest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("oldest diagnostic kept: %v", err)
	}
	entries, err := os.ReadDir(reg.DiagnosticsDir())
	if err != nil || len(entries) != maxDiagnosticFiles {
		t.Fatalf("%d diagnostics kept, err=%v, want %d", len(entries), err, maxDiagnosticFiles)
	}
}
