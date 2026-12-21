package main

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/session"
)

func inspectFamilyWakeCmd(repoDir string, fam model.FamilyID, wakeCmd []string) launcherCheck {
	if len(wakeCmd) == 0 || wakeCmd[0] == "" {
		return launcherCheck{
			missingBin: "<empty>",
			detail:     fmt.Sprintf("families.%s.wake_cmd is empty", fam),
		}
	}
	if _, err := resolveExecutable(repoDir, wakeCmd[0]); err != nil {
		return launcherCheck{
			missingBin: wakeCmd[0],
			detail:     fmt.Sprintf("executable %q configured in families.%s.wake_cmd was not found", wakeCmd[0], fam),
		}
	}
	if provName, binOverride, _, ok := parseWakeWorkerCmd(fam, wakeCmd); ok {
		return inspectWakeWorkerTarget(repoDir, fam, provName, binOverride)
	}
	if script, ok := parseShellScriptArg(wakeCmd); ok && !fileExistsInRepo(repoDir, script) {
		return launcherCheck{
			missingBin:     script,
			hasBinOverride: true,
			detail:         fmt.Sprintf("launcher script %q configured in families.%s.wake_cmd was not found", script, fam),
		}
	}
	return launcherCheck{}
}

func inspectWakeWorkerTarget(repoDir string, fam model.FamilyID, provName, binOverride string) launcherCheck {
	prov, err := session.BuiltinProvider(provName, binOverride)
	if err != nil {
		return launcherCheck{
			missingBin:     provName,
			usesWakeWorker: true,
			detail:         fmt.Sprintf("unsupported provider %q in families.%s.wake_cmd", provName, fam),
		}
	}
	bin := prov.Binary()
	if _, err := resolveExecutable(repoDir, bin); err != nil {
		if binOverride != "" {
			return launcherCheck{
				missingBin:     bin,
				usesWakeWorker: true,
				hasBinOverride: true,
				detail:         fmt.Sprintf("launcher %q (--bin in families.%s.wake_cmd) was not found", bin, fam),
			}
		}
		return launcherCheck{
			missingBin:     bin,
			usesWakeWorker: true,
			detail:         fmt.Sprintf("provider CLI %q for family %s (families.%s.wake_cmd) was not found on PATH", bin, fam, fam),
		}
	}
	return launcherCheck{usesWakeWorker: true, hasBinOverride: binOverride != ""}
}

func parseWakeWorkerCmd(fam model.FamilyID, wakeCmd []string) (string, string, session.LaunchOptions, bool) {
	if len(wakeCmd) == 0 {
		return "", "", session.LaunchOptions{}, false
	}
	opts, rest, code := parseGlobalArgs(wakeCmd[1:], io.Discard, io.Discard)
	if code >= 0 || len(rest) == 0 || rest[0] != "wake-worker" {
		return "", "", session.LaunchOptions{}, false
	}
	provider, bin, launch, ok := parseWakeFlags(opts, rest[1:])
	return cmp.Or(provider, string(fam)), bin, launch, ok
}

// familyLaunchRemedy checks a wake-worker family's tiers, with any --model / --effort in
// its wake_cmd applied, against the provider CLI's known model and effort names.
// Families with other launchers are not checked.
func familyLaunchRemedy(fam model.FamilyID, cfg model.FamilyConfig) string {
	provName, bin, launch, ok := parseWakeWorkerCmd(fam, cfg.WakeCmd)
	if !ok {
		return ""
	}
	prov, err := session.BuiltinProvider(provName, bin)
	if err != nil {
		return ""
	}
	if err := session.ValidateFamilyLaunch(prov, fam, cfg, launch); err != nil {
		return err.Error() + ". Correct families." + string(fam) + ".tiers in committed kvasir.toml or the flags in its wake_cmd"
	}
	return ""
}

func parseShellScriptArg(wakeCmd []string) (string, bool) {
	if len(wakeCmd) < 2 || strings.HasPrefix(wakeCmd[1], "-") {
		return "", false
	}
	base := filepath.Base(wakeCmd[0])
	if base == "sh" || base == "bash" || base == "zsh" {
		return wakeCmd[1], true
	}
	return "", false
}

func resolveExecutable(repoDir, bin string) (string, error) {
	if filepath.Base(bin) != bin && !filepath.IsAbs(bin) {
		bin = filepath.Join(repoDir, bin)
	}
	return exec.LookPath(bin)
}

func fileExistsInRepo(repoDir, p string) bool {
	candidate := p
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(repoDir, candidate)
	}
	info, err := os.Stat(candidate)
	return err == nil && !info.IsDir()
}
