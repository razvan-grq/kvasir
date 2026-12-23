package bus_test

import (
	"slices"
	"testing"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

// sharedVendorConfig registers Claude under two names, as an operator does to keep an
// interactive session apart from headless launches.
func sharedVendorConfig() model.Config {
	cfg := defaultTestConfig()
	cfg.Families["session"] = model.FamilyConfig{Vendor: "anthropic", MaxWIP: 1}
	cfg.Roles.Implement = []model.FamilyID{"session"}
	cfg.Roles.Verify = []model.FamilyID{"session", "claude", "codex", "gemini"}
	cfg.Roles.Tiebreak = []model.FamilyID{"claude", "codex", "gemini"}
	return cfg
}

// deliverBySession opens a bus with cfg and delivers a small change to path as "session".
func deliverBySession(t *testing.T, cfg model.Config, path string, complexMark bool) (*bus.Bus, *fakeGit, model.Handoff) {
	t.Helper()
	b, _, git, _, _ := openTestBus(t, func(o *bus.Options) { o.ConfigLoader = fakeConfigLoader{cfg: cfg} })
	ctx := t.Context()
	if _, err := b.OpenStimulus(ctx, "STM-1", "session"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Delegate(ctx, bus.DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "session", DedupeKey: "k", Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry(path)},
		Priority:   model.Priority{DurationEst: 1}, Complex: complexMark,
	}); err != nil {
		t.Fatal(err)
	}
	c, err := b.Claim(ctx, "session")
	if err != nil {
		t.Fatal(err)
	}
	git.addCommit("c0", "c1", bus.DiffSummary{TouchedWrite: []string{path}, AllChangedFiles: []string{path}, SliceFiles: 1, SliceLOC: 5})
	h, err := b.Deliver(ctx, bus.DeliverRequest{
		ID: "H-1", Actor: "session", Epoch: c.ClaimEpoch, DeliveredCommit: "c1", Evidence: model.DefaultImplementEvidenceFloor,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b, git, h
}

func reviewRequest(kind model.HandoffKind, exclude ...model.FamilyID) bus.DelegateRequest {
	return bus.DelegateRequest{
		ID: model.HandoffID("R-" + kind), Stm: "STM-1", Actor: "session", ParentID: new(model.HandoffID("H-1")),
		DedupeKey: model.DedupeKey(kind), Kind: kind, Capability: "core", ExcludeFamilies: exclude,
		Priority: model.Priority{DurationEst: 1},
	}
}

func settleReview(t *testing.T, b *bus.Bus, git *fakeGit, by model.FamilyID, verdict model.Verdict) {
	t.Helper()
	c, err := b.Claim(t.Context(), by)
	if err != nil {
		t.Fatalf("%s cannot claim the review: %v", by, err)
	}
	commit := model.CommitHash("review-" + by)
	git.addCommit("c1", commit, bus.DiffSummary{AddedOnly: true})
	if _, err := b.Deliver(t.Context(), bus.DeliverRequest{
		ID: c.ID, Actor: by, Epoch: c.ClaimEpoch, DeliveredCommit: commit, Verdict: &verdict,
		Evidence: model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceManual},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestComplexChangeNeedsSecondReviewFromAnotherVendor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		path        string
		mark, small bool
		exclude     []model.FamilyID // by the owner, on the second review
		gated       bool
		second      bool             // needed to land
		want        []model.FamilyID // excluded from the second review
	}{
		"simple change":                       {path: "lib/a.go"},
		"simple change that must be reviewed": {path: "lib/a.go", small: true, gated: true},
		"risk path":                           {path: "auth/a.go", gated: true, second: true, want: []model.FamilyID{"claude", "session"}},
		"marked complex by its owner":         {path: "lib/a.go", mark: true, gated: true, second: true, want: []model.FamilyID{"claude", "session"}},
		"risk path, owner exclusion":          {path: "auth/a.go", exclude: []model.FamilyID{"gemini", "claude"}, gated: true, second: true, want: []model.FamilyID{"gemini", "claude", "session"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cfg := t.Context(), sharedVendorConfig()
			cfg.Gate.ReviewSmall = tc.small
			b, git, h := deliverBySession(t, cfg, tc.path, tc.mark)
			if h.RequiresVerify != tc.gated || h.Complex != tc.second {
				t.Errorf("requires_verify = %v, complex = %v, want %v, %v", h.RequiresVerify, h.Complex, tc.gated, tc.second)
			}
			// The author's family gives the first review of any change.
			if v, err := b.Delegate(ctx, reviewRequest(model.KindVerify)); err != nil || len(v.ExcludeFamilies) != 0 {
				t.Fatalf("first review excludes %v, %v", v.ExcludeFamilies, err)
			}
			settleReview(t, b, git, "session", model.VerdictApprove)
			if tc.second {
				if _, err := b.Land(ctx, "STM-1", "session"); bus.ExitCodeOf(err) != bus.ExitConflict {
					t.Fatalf("landed after one review: %v", err)
				}
			}
			r, err := b.Delegate(ctx, reviewRequest(model.KindTiebreak, tc.exclude...))
			if err != nil || !slices.Equal(r.ExcludeFamilies, tc.want) {
				t.Fatalf("second review excludes %v, %v, want %v", r.ExcludeFamilies, err, tc.want)
			}
			settleReview(t, b, git, "codex", model.VerdictApprove)
			if h, err := b.Land(ctx, "STM-1", "session"); err != nil || h.Status != model.HandoffSettled {
				t.Fatalf("land after both reviews: %s, %v", h.Status, err)
			}
		})
	}
}

func TestAuthorsFamilyCanApproveSimpleChange(t *testing.T) {
	t.Parallel()
	cfg := sharedVendorConfig()
	cfg.Gate.ReviewSmall = true
	b, git, _ := deliverBySession(t, cfg, "lib/a.go", false)
	if _, err := b.Land(t.Context(), "STM-1", "session"); bus.ExitCodeOf(err) != bus.ExitConflict {
		t.Fatalf("landed before its review: %v", err)
	}
	if _, err := b.Delegate(t.Context(), reviewRequest(model.KindVerify)); err != nil {
		t.Fatal(err)
	}
	settleReview(t, b, git, "session", model.VerdictApprove)
	if h, err := b.Land(t.Context(), "STM-1", "session"); err != nil || h.Status != model.HandoffSettled {
		t.Fatalf("land after the review: %s, %v", h.Status, err)
	}
	if head := git.refs["refs/heads/main"]; head == "c0" {
		t.Fatal("the target did not move")
	}
}

func TestDelegateRefusesReviewWithoutIndependentReviewer(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(model.Config, *bus.DelegateRequest){
		// The bus reads the config again for each call, so a landed change can remove the author.
		"author no longer registered": func(cfg model.Config, _ *bus.DelegateRequest) {
			delete(cfg.Families, "session")
			cfg.Roles.Implement[0] = "gemini"
		},
		"every other vendor excluded": func(_ model.Config, req *bus.DelegateRequest) {
			req.ExcludeFamilies = []model.FamilyID{"codex", "gemini"}
		},
		"review marked complex": func(_ model.Config, req *bus.DelegateRequest) { req.Complex = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, req := sharedVendorConfig(), reviewRequest(model.KindTiebreak)
			cfg.Roles.Verify = []model.FamilyID{"claude", "codex", "gemini"}
			b, git, _ := deliverBySession(t, cfg, "auth/a.go", false)
			if _, err := b.Delegate(t.Context(), reviewRequest(model.KindVerify)); err != nil {
				t.Fatal(err)
			}
			settleReview(t, b, git, "claude", model.VerdictApprove)
			prepare(cfg, &req)
			if h, err := b.Delegate(t.Context(), req); bus.ExitCodeOf(err) != bus.ExitConflict {
				t.Fatalf("got %s, %v, want a conflict", h.ID, err)
			}
			// A refusal must not spend the second review.
			if snap, err := b.Status(t.Context()); err != nil || snap.Handoffs[0].ChildBudget != 1 {
				t.Fatalf("child_budget after a refusal: %+v, %v", snap.Handoffs, err)
			}
		})
	}
}
