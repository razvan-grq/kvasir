package worktree

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/BurntSushi/toml"
	"github.com/razvan-grq/kvasir/internal/model"
)

// TOMLConfigLoader loads and validates kvasir.toml from refs/heads/<targetBranch> HEAD (KV-06).
type TOMLConfigLoader struct {
	git *GitAdapter
}

// NewTOMLConfigLoader creates a ConfigLoader backed by git show against targetBranch HEAD.
func NewTOMLConfigLoader(git *GitAdapter) *TOMLConfigLoader {
	return &TOMLConfigLoader{git: git}
}

// Load fetches and decodes kvasir.toml from refs/heads/<targetBranch>:kvasir.toml (KV-06).
func (l *TOMLConfigLoader) Load(ctx context.Context, targetBranch string) (model.Config, error) {
	raw, err := l.git.ShowFile(ctx, headsRefPrefix+targetBranch, "kvasir.toml")
	if err != nil {
		return model.Config{}, fmt.Errorf("read kvasir.toml from refs/heads/%s: %w", targetBranch, err)
	}
	return DecodeConfig(raw, targetBranch)
}

// DecodeConfig parses kvasir.toml with unknown-key tolerance (CS-08), rejects top-level
// holdout_cmd and gate.threshold (KV-06), rejects explicitly empty capability role overrides,
// and validates against targetBranch.
func DecodeConfig(data, targetBranch string) (model.Config, error) {
	var cfg model.Config
	md, err := toml.Decode(data, &cfg)
	if err != nil {
		return model.Config{}, fmt.Errorf("parse kvasir.toml: %w", err)
	}
	if md.IsDefined("holdout_cmd") {
		return model.Config{}, errors.New("KV-06: holdout_cmd MUST NOT appear in kvasir.toml; move it to <UserConfigDir>/kvasir/holdouts.toml")
	}
	// Ignoring the removed key would silently drop reviews: 0 used to require one for every delivery.
	if md.IsDefined("gate", "threshold") {
		return model.Config{}, errors.New("KV-06: gate.threshold was removed; delete it, and set gate.max_unverified_files = 0 if every change needs a review")
	}
	if err := rejectEmptyCapabilityOverrides(md, cfg); err != nil {
		return model.Config{}, err
	}
	if err := cfg.Validate(targetBranch); err != nil {
		return model.Config{}, err
	}
	return cfg, nil
}

// rejectEmptyCapabilityOverrides distinguishes an absent override key (inherits [roles])
// from an explicitly set empty array such as verify = [] (KV-06).
func rejectEmptyCapabilityOverrides(md toml.MetaData, cfg model.Config) error {
	for _, capTag := range slices.Sorted(maps.Keys(cfg.Capabilities)) {
		ov := cfg.Capabilities[capTag]
		key := string(capTag)
		if md.IsDefined("capabilities", key, "implement") && len(ov.Implement) == 0 {
			return fmt.Errorf("KV-06: capabilities.%s.implement is explicitly empty", key)
		}
		if md.IsDefined("capabilities", key, "verify") && len(ov.Verify) == 0 {
			return fmt.Errorf("KV-06: capabilities.%s.verify is explicitly empty", key)
		}
		if md.IsDefined("capabilities", key, "tiebreak") && len(ov.Tiebreak) == 0 {
			return fmt.Errorf("KV-06: capabilities.%s.tiebreak is explicitly empty", key)
		}
	}
	return nil
}

// HoldoutFileProvider reads optional owner-authored holdout_cmd outside the repository
// from <UserConfigDir>/kvasir/holdouts.toml keyed by canonical repository path (KV-06).
type HoldoutFileProvider struct {
	cmd []string
}

type holdoutsFile struct {
	Repos map[string]struct {
		HoldoutCmd []string `toml:"holdout_cmd"`
	} `toml:"repos"`
}

// LoadHoldoutProvider reads holdouts.toml if present. Missing file or repo entry returns an empty provider.
func LoadHoldoutProvider(repoDir string) (*HoldoutFileProvider, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("resolve user config dir: %w", err)
	}
	path := filepath.Join(cfgDir, "kvasir", "holdouts.toml")
	return LoadHoldoutProviderFromFile(path, repoDir)
}

// LoadHoldoutProviderFromFile reads an explicit holdouts.toml file keyed by canonical repo path.
func LoadHoldoutProviderFromFile(path, repoDir string) (*HoldoutFileProvider, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &HoldoutFileProvider{}, nil
		}
		return nil, fmt.Errorf("read holdouts file %s: %w", path, err)
	}
	var parsed holdoutsFile
	if _, err := toml.Decode(string(data), &parsed); err != nil {
		return nil, fmt.Errorf("parse holdouts file %s: %w", path, err)
	}
	canon, err := canonicalRepoPath(repoDir)
	if err != nil {
		return nil, err
	}
	entry, ok := parsed.Repos[canon]
	if !ok || len(entry.HoldoutCmd) == 0 {
		return &HoldoutFileProvider{}, nil
	}
	return &HoldoutFileProvider{cmd: slices.Clone(entry.HoldoutCmd)}, nil
}

// HoldoutCmd implements bus.HoldoutProvider.
func (p *HoldoutFileProvider) HoldoutCmd() ([]string, bool) {
	if p == nil || len(p.cmd) == 0 {
		return nil, false
	}
	return slices.Clone(p.cmd), true
}

func canonicalRepoPath(repoDir string) (string, error) {
	abs, err := filepath.Abs(repoDir)
	if err != nil {
		return "", err
	}
	eval, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return eval, nil
}

// DefaultStarterConfigTOML returns a minimal KV-06-valid starter kvasir.toml for kvasir init.
func DefaultStarterConfigTOML(targetBranch string) string {
	return fmt.Sprintf(`target_branch = %q
integration_cmd = ["go", "test", "./..."]
# notify_cmd = ["..."] # gets KVASIR_NOTIFY_REASON; without it, questions and escalations show only in kvasir status
risk_paths = ["internal/bus/**"]
risk_min_evidence = { fidelity = "reproduced", permanence = "automated" }
verify_min_evidence = { fidelity = "read", permanence = "none" }

[verify]
test_paths = ["**/*_test.go", "tests/**"]

[limits]
max_active_stimuli = 8
default_claim_ttl_s = 1800
lease_cap_s = 7200
max_renewals = 16
default_max_rounds = 2
hard_max_rounds = 3
max_reoffers = 3
base_backoff_s = 5
wake_grace_s = 15
integration_timeout_s = 600
drain_trigger_reoffers = 6

[gate]
max_unverified_loc = 400
max_unverified_files = 8 # 0 = every change gets both reviews
review_small = false # true = review smaller changes too, by any family

[families.claude]
vendor = "anthropic" # who makes the model
max_wip = 2
wake_cmd = ["claude-wake"]

[families.gemini]
vendor = "google"
max_wip = 2
wake_cmd = ["gemini-wake"]

[roles]
implement = ["gemini", "claude"]
verify = ["claude", "gemini"] # first review
tiebreak = ["claude", "gemini"] # second review of a complex change, by another vendor
`, targetBranch)
}
