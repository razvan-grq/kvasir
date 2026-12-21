package model_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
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

// TestCyclomaticComplexityAtMost10 parses every .go file in the repository and enforces
// cyclomatic complexity <= 10 per function/method inside `go test` itself (AGENTS.md §5).
func TestCyclomaticComplexityAtMost10(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if shouldSkipWalkDir(d) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		checkFileComplexity(t, fset, path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo failed: %v", err)
	}
}

func shouldSkipWalkDir(d os.DirEntry) bool {
	if !d.IsDir() {
		return false
	}
	name := d.Name()
	return name == ".git" || name == ".kvasir" || name == "notes" || name == "vendor"
}

func checkFileComplexity(t *testing.T, fset *token.FileSet, path string) {
	t.Helper()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		c := cyclomaticComplexity(fn.Body)
		if c > 10 {
			pos := fset.Position(fn.Pos())
			t.Errorf("%s:%d: function %s has cyclomatic complexity %d > 10", pos.Filename, pos.Line, fn.Name.Name, c)
		}
	}
}

func cyclomaticComplexity(body *ast.BlockStmt) int {
	complexity := 1
	ast.Inspect(body, func(n ast.Node) bool {
		if isDecisionNode(n) {
			complexity++
		}
		return true
	})
	return complexity
}

func isDecisionNode(n ast.Node) bool {
	switch node := n.(type) {
	case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt:
		return true
	case *ast.CaseClause:
		return node.List != nil
	case *ast.CommClause:
		return node.Comm != nil
	case *ast.BinaryExpr:
		return node.Op == token.LAND || node.Op == token.LOR
	default:
		return false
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
		if pkg != "" && pkg != root+"bus" && pkg != root+"model" && pkg != "golang.org/x/sys/unix" && pkg != "golang.org/x/sys/windows" {
			t.Errorf("internal/bus has an outward dependency on %s", pkg)
		}
	}
}
