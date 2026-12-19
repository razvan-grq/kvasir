package worktree

import (
	"errors"
	"fmt"
	"os"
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

func ensureGitExclude(repoDir string) (bool, error) {
	excludePath := filepath.Join(repoDir, ".git", "info", "exclude")
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		return false, fmt.Errorf("not a git repository: %w", err)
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
