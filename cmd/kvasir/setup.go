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

type setupCheck struct {
	Status string `json:"status"`
	Remedy string `json:"remedy"`
}

type setupChecks map[string]setupCheck

func newSetupChecks() setupChecks {
	checks := setupChecks{}
	for _, name := range []string{"inspection", "configuration", "executables", "worktree_access", "target_free", "provider_permissions", "quota"} {
		checks[name] = setupCheck{Status: "unknown"}
	}
	return checks
}

func (c setupChecks) record(name, remedy string) {
	status := "ok"
	if remedy != "" {
		status = "failed"
	}
	c[name] = setupCheck{Status: status, Remedy: remedy}
}

// Keep the original summary keys alongside the individual checks.
func (c setupChecks) data(target string) map[string]any {
	var free any
	if status := c["target_free"].Status; status != "unknown" {
		free = status == "ok"
	}
	return map[string]any{
		"ok": false, "target_branch": target, "configuration": c["configuration"].Status,
		"executables": c["executables"].Status, "worktree_access": c["worktree_access"].Status,
		"target_free": free, "provider_permissions": "unknown", "quota": "unknown", "checks": c,
	}
}

func checkSetup(ctx context.Context, opts globalOpts) int {
	p := newPrinter(opts)
	dir := filepath.Join(opts.repo, ".kvasir")
	snap, _, err := bus.Inspect(ctx, dir)
	if err != nil {
		return inspectionFailure(p, opts.repo, snap, err, true)
	}
	target := snap.Bus.TargetBranch
	ga := worktree.NewGitAdapter(opts.repo, target)
	checks := newSetupChecks()
	checks.record("inspection", "")
	cfg, err := worktree.NewTOMLConfigLoader(ga).Load(ctx, target)
	if err != nil {
		checks.record("configuration", fmt.Sprintf("configuration: commit a valid kvasir.toml to %s (%v)", target, err))
	} else {
		checks.record("configuration", "")
		checks.launchers(cleanRepoPath(opts.repo), cfg)
	}
	if err := probeWorktrees(filepath.Join(dir, "worktrees")); err != nil {
		checks.record("worktree_access", "worktree access: restore write access to .kvasir/worktrees or rerun init ("+err.Error()+")")
	} else {
		checks.record("worktree_access", "")
	}
	holders, err := ga.WorktreesWithRef(ctx, "refs/heads/"+target)
	switch {
	case err != nil:
		checks["target_free"] = setupCheck{Status: "unknown", Remedy: "target branch: check git worktree list (" + err.Error() + ")"}
	case len(holders) > 0:
		checks.record("target_free", fmt.Sprintf("target branch %s checked out in %q: save changes and switch each checkout to another branch", target, holders))
	default:
		checks.record("target_free", "")
	}
	return checks.print(p, target)
}

func (c setupChecks) print(p printer, target string) int {
	data := c.data(target)
	problems := make([]string, 0, len(c))
	for _, name := range slices.Sorted(maps.Keys(c)) {
		if name != "executables" && c[name].Remedy != "" {
			problems = append(problems, c[name].Remedy)
		}
	}
	if len(problems) > 0 {
		return p.reportError(bus.ExitConfig, jsonErrorBody{Code: "SETUP", Message: strings.Join(problems, "\n"), Fix: "Correct the checks above and rerun kvasir doctor --setup. " + untested}, data)
	}
	data["ok"] = true
	return p.ok(data, "Offline setup OK — configuration and executables found, worktree writable, target "+target+" free\n"+untested, "")
}

func probeWorktrees(dir string) error {
	probe, err := os.MkdirTemp(dir, ".setup-*")
	if err != nil {
		return err
	}
	return os.Remove(probe)
}

func (c setupChecks) launchers(repo string, cfg model.Config) {
	c.record("executables", "")
	for _, cmd := range []struct {
		name string
		argv []string
	}{{"integration_cmd", cfg.IntegrationCmd}, {"quick_cmd", cfg.QuickCmd}, {"notify_cmd", cfg.NotifyCmd}} {
		if len(cmd.argv) == 0 {
			continue
		}
		remedy := ""
		if _, err := resolveExecutable(repo, cmd.argv[0]); err != nil {
			remedy = fmt.Sprintf("%s: install %q or correct its path in committed kvasir.toml (%v)", cmd.name, cmd.argv[0], err)
		}
		c.executable(cmd.name, remedy)
	}
	for family, fam := range cfg.Families {
		name := "families." + string(family) + ".wake_cmd"
		check := inspectFamilyWakeCmd(repo, family, fam.WakeCmd)
		if check.manual {
			continue
		}
		remedy := ""
		if check.missingBin != "" {
			remedy = check.detail + ". Install the executable or correct " + name + " in committed kvasir.toml"
		}
		c.executable(name, remedy)
		c.familyLaunch(family, fam)
	}
}

// familyLaunch records families.<id>.tiers only for families whose launcher kvasir can read.
func (c setupChecks) familyLaunch(family model.FamilyID, fam model.FamilyConfig) {
	if _, _, _, ok := parseWakeWorkerCmd(family, fam.WakeCmd); !ok {
		return
	}
	c.record("families."+string(family)+".tiers", familyLaunchRemedy(family, fam))
}

func (c setupChecks) executable(name, remedy string) {
	c.record(name, remedy)
	if remedy != "" {
		c.record("executables", "Correct the failed command paths and rerun kvasir doctor --setup.")
	}
}
