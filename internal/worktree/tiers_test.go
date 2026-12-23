package worktree_test

import (
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

func withClaudeTiers(t *testing.T, familyLines, tiersTable string) string {
	t.Helper()
	base := worktree.DefaultStarterConfigTOML("main")
	const header = "[families.claude]\nvendor = \"anthropic\" # who makes the model\n"
	if !strings.Contains(base, header) {
		t.Fatal("starter config lost [families.claude]")
	}
	out := strings.Replace(base, header, header+familyLines, 1)
	if tiersTable != "" {
		out += "\n[families.claude.tiers]\n" + tiersTable
	}
	return out
}

func TestDecodeConfigFamilyTiers(t *testing.T) {
	cfg, err := worktree.DecodeConfig(withClaudeTiers(t, "wake_tier = 3\n",
		"1 = { model = \"haiku\", effort = \"low\" }\n"+
			"2 = { model = \"sonnet\" }\n"+
			"3 = { model = \"claude-opus-5-5\", effort = \"high\" }\n"), "main")
	if err != nil {
		t.Fatalf("valid tiers rejected: %v", err)
	}
	fam := cfg.Families["claude"]
	if fam.EffectiveWakeTier() != model.Tier3 {
		t.Fatalf("wake tier = %d, want 3", fam.EffectiveWakeTier())
	}
	if got := fam.Tier(model.Tier3); got != (model.TierConfig{Model: "claude-opus-5-5", Effort: "high"}) {
		t.Fatalf("tier 3 = %+v", got)
	}
	if got := fam.Tier(model.Tier2); got != (model.TierConfig{Model: "sonnet"}) {
		t.Fatalf("tier 2 = %+v, want model only", got)
	}
	other := cfg.Families["gemini"]
	if other.EffectiveWakeTier() != model.DefaultWakeTier || other.Tier(model.Tier2) != (model.TierConfig{}) {
		t.Fatalf("family without tiers should default to tier 2 and CLI defaults, got %+v", other)
	}
}

func TestDecodeConfigRejectsBadTiers(t *testing.T) {
	cases := map[string]string{
		"wake_tier out of range":  withClaudeTiers(t, "wake_tier = 4\n", ""),
		"tier key out of range":   withClaudeTiers(t, "", "4 = { model = \"x\" }\n"),
		"model looks like a flag": withClaudeTiers(t, "", "1 = { model = \"--dangerously-skip-permissions\" }\n"),
		"effort has a space":      withClaudeTiers(t, "", "2 = { effort = \"high now\" }\n"),
	}
	for name, doc := range cases {
		if _, err := worktree.DecodeConfig(doc, "main"); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}
}

func TestDecodeConfigCapabilityAndKindTiers(t *testing.T) {
	doc := withClaudeTiers(t, "", "") + "\n[roles.tiers]\nverify = 3\nrework = 3\n\n[capabilities.logs]\ntier = 1\n"
	cfg, err := worktree.DecodeConfig(doc, "main")
	if err != nil {
		t.Fatalf("valid kind and capability tiers rejected: %v", err)
	}
	if got := cfg.WorkTier("claude", &model.Handoff{Capability: "core", Kind: model.KindVerify}); got != model.Tier3 {
		t.Fatalf("verify tier = %d, want 3", got)
	}
	if got := cfg.WorkTier("claude", &model.Handoff{Capability: "logs", Kind: model.KindVerify}); got != model.Tier1 {
		t.Fatalf("logs verify tier = %d, want capability tier 1", got)
	}
	if got := cfg.WorkTier("claude", &model.Handoff{Capability: "core", Kind: model.KindImplement, Round: 1}); got != model.DefaultWakeTier {
		t.Fatalf("implement tier = %d, want default 2", got)
	}
	if got := cfg.WorkTier("claude", &model.Handoff{Capability: "core", Kind: model.KindImplement, Round: 2}); got != model.Tier3 {
		t.Fatalf("rework tier = %d, want 3", got)
	}
	// A capability that sets only tier still inherits [roles] rankings.
	if got := cfg.Ranked("logs", model.KindImplement); len(got) == 0 {
		t.Fatal("tier-only capability lost [roles] ranking")
	}
	for name, bad := range map[string]string{
		"kind tier out of range":       withClaudeTiers(t, "", "") + "\n[roles.tiers]\nverify = 0\ntiebreak = 7\n",
		"rework tier out of range":     withClaudeTiers(t, "", "") + "\n[roles.tiers]\nrework = 4\n",
		"capability tier out of range": withClaudeTiers(t, "", "") + "\n[capabilities.logs]\ntier = -1\n",
	} {
		if _, err := worktree.DecodeConfig(bad, "main"); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}
}
