package model_test

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// TestZeroIOImportDAG structurally enforces that internal/model remains 100% free
// of OS, filesystem, subprocess, network, syscall, clock, or third-party imports (AGENTS.md §5).
func TestZeroIOImportDAG(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), "go", "list", "-f", "{{range .Imports}}{{.}}\n{{end}}", "github.com/razvan-grq/kvasir/internal/model")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list imports failed: %v\n%s", err, out)
	}
	allowed := []string{
		"cmp",
		"encoding/json/v2",
		"errors",
		"fmt",
		"maps",
		"math",
		"math/bits",
		"slices",
		"strings",
	}
	for line := range strings.Lines(string(out)) {
		pkg := strings.TrimSpace(line)
		if pkg == "" {
			continue
		}
		if !slices.Contains(allowed, pkg) {
			t.Errorf("internal/model imports forbidden or non-zero-IO package %q (allowed: %v)", pkg, allowed)
		}
	}
}

// TestBusImportDAG keeps adapters outside the coordination layer.
func TestBusImportDAG(t *testing.T) {
	t.Parallel()
	const root = "github.com/razvan-grq/kvasir/internal/"
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", root+"bus")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v: %s", err, out)
	}
	for line := range strings.Lines(string(out)) {
		pkg := strings.TrimSpace(line)
		if pkg != "" && pkg != root+"bus" && pkg != root+"model" && pkg != root+"platform" {
			t.Errorf("internal/bus has an outward dependency on %s", pkg)
		}
	}
}
