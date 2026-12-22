package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/razvan-grq/kvasir/internal/platform"
)

// builds holds the binaries shared by every test in this package.
var builds struct {
	sync.Mutex
	dir  string
	path map[string]string
}

func TestMain(m *testing.M) {
	code := m.Run()
	if builds.dir != "" {
		_ = os.RemoveAll(builds.dir)
	}
	os.Exit(code)
}

// buildGoBinary builds pkg once per test run and returns the shared path.
// Tests must not modify it.
func buildGoBinary(t *testing.T, name, pkg string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a binary")
	}
	builds.Lock()
	defer builds.Unlock()
	key := pkg + " " + name
	if bin, ok := builds.path[key]; ok {
		return bin
	}
	if builds.dir == "" {
		dir, err := os.MkdirTemp("", "kvasir-test-bin-*")
		if err != nil {
			t.Fatal(err)
		}
		builds.dir, builds.path = dir, map[string]string{}
	}
	bin := filepath.Join(builds.dir, strconv.Itoa(len(builds.path)), name)
	args := []string{"build", "-o", bin}
	if !platform.Durable {
		args = append(args, "-tags=nosync")
	}
	if out, err := exec.Command("go", append(args, pkg)...).CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, out)
	}
	builds.path[key] = bin
	return bin
}
