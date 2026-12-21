package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

const untested = "provider permissions=unknown quota=unknown"

func checkSetup(ctx context.Context, opts globalOpts) int {
	p := newPrinter(opts)
	dir := filepath.Join(opts.repo, ".kvasir")
	snap, _, err := bus.Inspect(ctx, dir)
	if err != nil {
		return p.fail(err, "Check initialization (kvasir init --branch main) and pending recovery. "+untested)
	}
	target := snap.Bus.TargetBranch
	ga := worktree.NewGitAdapter(opts.repo, target)
	cfg, err := worktree.NewTOMLConfigLoader(ga).Load(ctx, target)
	var problems []string
	if err != nil {
		problems = append(problems, fmt.Sprintf("configuration: commit a valid kvasir.toml to %s (%v)", target, err))
	} else {
		problems = launcherProblems(cleanRepoPath(opts.repo), cfg)
	}
	if err := probeWorktrees(filepath.Join(dir, "worktrees")); err != nil {
		problems = append(problems, "worktree access: restore write access to .kvasir/worktrees or rerun init ("+err.Error()+")")
	}
	holders, err := ga.WorktreesWithRef(ctx, "refs/heads/"+target)
	if err != nil {
		problems = append(problems, "target branch: check git worktree list ("+err.Error()+")")
	} else if len(holders) > 0 {
		problems = append(problems, fmt.Sprintf("target branch %s checked out in %q: save changes and switch each checkout to another branch", target, holders))
	}
	if len(problems) > 0 {
		return p.fail(&bus.Error{Kind: bus.KindConfig, Rule: "SETUP", Msg: strings.Join(problems, "\n")}, "Correct the checks above and rerun kvasir doctor --setup. "+untested)
	}
	return p.ok(map[string]any{"ok": true, "target_branch": target, "configuration": "ok", "executables": "ok", "worktree_access": "ok", "target_free": true, "provider_permissions": "unknown", "quota": "unknown"},
		"Offline setup OK — configuration and executables found, worktree writable, target "+target+" free\n"+untested, "")
}

func probeWorktrees(dir string) error {
	probe, err := os.MkdirTemp(dir, ".setup-*")
	if err != nil {
		return err
	}
	return os.Remove(probe)
}

func launcherProblems(repo string, cfg model.Config) []string {
	problems := make([]string, 0, len(cfg.Families)+2)
	for _, cmd := range []struct {
		name string
		argv []string
	}{{"integration_cmd", cfg.IntegrationCmd}, {"notify_cmd", cfg.NotifyCmd}} {
		if len(cmd.argv) == 0 {
			continue
		}
		if _, err := resolveExecutable(repo, cmd.argv[0]); err != nil {
			problems = append(problems, fmt.Sprintf("%s: install %q or correct its path in committed kvasir.toml (%v)", cmd.name, cmd.argv[0], err))
		}
	}
	for _, family := range slices.Sorted(maps.Keys(cfg.Families)) {
		check := inspectFamilyWakeCmd(repo, family, cfg.Families[family].WakeCmd)
		if check.missingBin != "" {
			problems = append(problems, check.detail+". Install the executable or correct families."+string(family)+".wake_cmd in committed kvasir.toml")
		}
	}
	return problems
}
