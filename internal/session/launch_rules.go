package session

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/razvan-grq/kvasir/internal/model"
)

// LaunchValidator is an optional Provider extension that checks a model and effort
// against what the provider CLI is known to accept, before any claim is made.
type LaunchValidator interface {
	ValidateLaunch(model, effort string) error
}

// launchRules records what one provider CLI accepted in the 2026-12-21 live check.
// claude ignores unknown efforts silently, and agy refuses an effort that conflicts
// with an effort-suffixed model ID, so kvasir checks both before launching.
type launchRules struct {
	cli            string
	efforts        []string
	foreignPrefix  []string // model ID prefixes of other vendors' models
	effortVariants bool     // model IDs may end in -<effort>
}

var (
	claudeRules = launchRules{
		cli:           "claude 2.1.353",
		efforts:       []string{"low", "medium", "high", "xhigh", "max"},
		foreignPrefix: []string{"gpt-", "gemini-", "codex-"},
	}
	codexRules = launchRules{
		cli:           "codex 0.179.0",
		efforts:       []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"},
		foreignPrefix: []string{"claude", "gemini"},
	}
	agyRules = launchRules{
		cli:            "agy 1.6.1",
		efforts:        []string{"none", "low", "medium", "high", "xhigh", "max"},
		foreignPrefix:  []string{"claude", "gpt-"},
		effortVariants: true,
	}
)

func (r launchRules) validate(modelID, effort string) error {
	if err := r.checkEffort(effort); err != nil {
		return err
	}
	if err := r.checkVendor(modelID); err != nil {
		return err
	}
	return r.checkVariant(modelID, effort)
}

func (r launchRules) checkEffort(effort string) error {
	if effort == "" || slices.Contains(r.efforts, effort) {
		return nil
	}
	return fmt.Errorf("%w: effort %q is not one of %s accepted by %s", ErrInvalidLaunch, effort, strings.Join(r.efforts, ", "), r.cli)
}

func (r launchRules) checkVendor(modelID string) error {
	lower := strings.ToLower(modelID)
	for _, prefix := range r.foreignPrefix {
		if strings.HasPrefix(lower, prefix) {
			return fmt.Errorf("%w: model %q belongs to another vendor; a family uses only its own models", ErrInvalidLaunch, modelID)
		}
	}
	return nil
}

func (r launchRules) checkVariant(modelID, effort string) error {
	i := strings.LastIndexByte(modelID, '-')
	if !r.effortVariants || effort == "" || i < 0 {
		return nil
	}
	if suffix := modelID[i+1:]; slices.Contains(r.efforts, suffix) && suffix != effort {
		return fmt.Errorf("%w: model %q already selects effort %q, which conflicts with effort %q; use model %q with effort %q, or drop effort",
			ErrInvalidLaunch, modelID, suffix, effort, modelID[:i], effort)
	}
	return nil
}

func (p claudeProvider) ValidateLaunch(modelID, effort string) error {
	return claudeRules.validate(modelID, effort)
}

func (p codexProvider) ValidateLaunch(modelID, effort string) error {
	return codexRules.validate(modelID, effort)
}

func (p geminiProvider) ValidateLaunch(modelID, effort string) error {
	return agyRules.validate(modelID, effort)
}

// ValidateFamilyLaunch checks every tier of fam, with override's model and effort applied
// as a wake would apply them, against p's known model and effort rules. Providers without
// rules pass.
func ValidateFamilyLaunch(p Provider, family model.FamilyID, fam model.FamilyConfig, override LaunchOptions) error {
	v, ok := p.(LaunchValidator)
	if !ok {
		return nil
	}
	for _, tier := range []model.Tier{model.Tier1, model.Tier2, model.Tier3} {
		tc := fam.Tier(tier)
		if err := v.ValidateLaunch(cmp.Or(override.Model, tc.Model), cmp.Or(override.Effort, tc.Effort)); err != nil {
			return fmt.Errorf("families.%s tier %d for provider %s: %w", family, tier, p.Name(), err)
		}
	}
	return nil
}
