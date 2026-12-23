package session

import (
	"errors"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func TestProviderLaunchRules(t *testing.T) {
	cases := []struct {
		fam, model, effort string
		ok                 bool
	}{
		{"claude", "haiku", "low", true},
		{"claude", "claude-opus-5-5", "max", true},
		{"claude", "sonnet", "hgih", false},      // claude would silently run at default effort
		{"claude", "sonnet", "none", false},      // valid for agy, not claude
		{"claude", "gpt-6-luna", "", false},      // another vendor's model
		{"codex", "gpt-6-luna", "ultra", true},   // model-dependent codex effort
		{"codex", "gpt-6-luna", "minimal", true}, // listed by the API error
		{"codex", "claude-haiku-5-5", "", false}, // another vendor's model
		{"codex", "", "bogus", false},
		{"gemini", "gemini-4-neon", "high", true},      // base model plus effort
		{"gemini", "gemini-4-neon-low", "", true},      // variant alone
		{"gemini", "gemini-4-neon-low", "low", true},   // variant with matching effort
		{"gemini", "gemini-4-neon-low", "high", false}, // conflict refused by agy
		{"gemini", "gemini-pro-orchestrator-neon", "high", true},
		{"gemini", "claude-sonnet-5-5-high", "", false}, // agy lists Claude models
		{"gemini", "gemini-4-neon", "minimal", false},
		{"gemini", "", "", true},
	}
	for _, tc := range cases {
		p, err := BuiltinProvider(tc.fam, "")
		if err != nil {
			t.Fatal(err)
		}
		err = p.(LaunchValidator).ValidateLaunch(tc.model, tc.effort)
		if (err == nil) != tc.ok {
			t.Errorf("%s model=%q effort=%q: err=%v, want ok=%v", tc.fam, tc.model, tc.effort, err, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrInvalidLaunch) {
			t.Errorf("%s: error %v is not ErrInvalidLaunch", tc.fam, err)
		}
	}
}

func TestValidateFamilyLaunchAppliesOverride(t *testing.T) {
	p, _ := BuiltinProvider("gemini", "")
	fam := model.FamilyConfig{Tiers: map[string]model.TierConfig{"1": {Model: "gemini-4-neon-low"}, "3": {Model: "gemini-4-neon", Effort: "high"}}}
	if err := ValidateFamilyLaunch(p, "gemini", fam, LaunchOptions{}); err != nil {
		t.Fatalf("valid tiers rejected: %v", err)
	}
	// --effort high would conflict with tier 1's effort-suffixed model.
	if err := ValidateFamilyLaunch(p, "gemini", fam, LaunchOptions{Effort: "high"}); !errors.Is(err, ErrInvalidLaunch) {
		t.Fatalf("override conflict not caught: %v", err)
	}
}

// An unusable tier fails the wake before any slot, claim or provider run.
func TestReadyWakeRejectsInvalidLaunchBeforeClaim(t *testing.T) {
	fb := &fakeBus{
		cfg: model.Config{Families: map[model.FamilyID]model.FamilyConfig{
			"claude": {Vendor: "anthropic", MaxWIP: 1, Tiers: map[string]model.TierConfig{"3": {Model: "opus", Effort: "hgih"}}},
		}},
		claimRet: model.Handoff{ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 1},
	}
	fr := &fakeRunner{}
	ad, _, _ := setupAdapter(t, fb, fr, "claude")
	if err := ad.HandleWake(t.Context(), watch.WakeEvent{Type: watch.WakeReady, Family: "claude"}); !errors.Is(err, ErrInvalidLaunch) {
		t.Fatalf("expected ErrInvalidLaunch, got %v", err)
	}
	if fb.claims != 0 || len(fr.calls) != 0 {
		t.Fatalf("invalid launch must not claim or run the provider: claims=%d runs=%d", fb.claims, len(fr.calls))
	}
}
