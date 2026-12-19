package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const excludeEntry = ".kvasir/"

// InitResult reports actions performed by InitRepo (idempotent).
type InitResult struct {
	BusDir         string
	ExcludeUpdated bool
	ConfigCreated  bool
}

// InitRepo prepares .kvasir/ directories, adds .kvasir/ to .git/info/exclude (KV-03),
// and optionally writes a starter kvasir.toml when missing.
func InitRepo(repoDir, targetBranch string, writeConfig bool) (InitResult, error) {
	busDir := filepath.Join(repoDir, ".kvasir")
	for _, sub := range []string{"", "stimuli", "handoffs", "dlq", "worktrees"} {
		if err := os.MkdirAll(filepath.Join(busDir, sub), 0o755); err != nil {
			return InitResult{}, fmt.Errorf("create %s: %w", filepath.Join(busDir, sub), err)
		}
	}
	excluded, err := ensureGitExclude(repoDir)
	if err != nil {
		return InitResult{}, err
	}
	res := InitResult{BusDir: busDir, ExcludeUpdated: excluded}
	if writeConfig {
		created, err := ensureStarterConfig(repoDir, targetBranch)
		if err != nil {
			return InitResult{}, err
		}
		res.ConfigCreated = created
	}
	return res, nil
}

func resolveExcludePath(repoDir string) (string, error) {
	cmd := exec.CommandContext(context.Background(), "git", "-C", repoDir, "rev-parse", "--git-path", "info/exclude")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("not a git repository: %w", err)
	}
	p := strings.TrimSpace(string(out))
	if !filepath.IsAbs(p) {
		p = filepath.Join(repoDir, p)
	}
	return p, nil
}

// ensureGitExclude resolves info/exclude via git rev-parse so linked worktrees and submodules work (GR-33).
func ensureGitExclude(repoDir string) (bool, error) {
	excludePath, err := resolveExcludePath(repoDir)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return false, err
	}
	data, err := os.ReadFile(excludePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	for line := range strings.Lines(string(data)) {
		if strings.TrimSpace(line) == excludeEntry || strings.TrimSpace(line) == ".kvasir" {
			return false, nil
		}
	}
	var b strings.Builder
	b.Grow(len(data) + len(excludeEntry) + 2)
	b.Write(data)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		b.WriteByte('\n')
	}
	b.WriteString(excludeEntry)
	b.WriteByte('\n')
	return true, os.WriteFile(excludePath, []byte(b.String()), 0o644)
}

func ensureStarterConfig(repoDir, targetBranch string) (bool, error) {
	cfgPath := filepath.Join(repoDir, "kvasir.toml")
	if _, err := os.Stat(cfgPath); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, os.WriteFile(cfgPath, []byte(DefaultStarterConfigTOML(targetBranch)), 0o644)
}
