package bus_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

func TestQuestionPausesHandoffUntilAnswered(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	b, clk, git, _, dir := openTestBus(t)
	mustOK := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what string, _ any, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s was accepted", what)
		}
	}
	ask := func(epoch model.ClaimEpoch, text string) (model.Handoff, error) {
		return b.Ask(ctx, bus.AskRequest{ID: "H-1", Actor: "gemini", Epoch: epoch, Tier: 1, Text: text})
	}
	_, err := b.OpenStimulus(ctx, "STM-1", "claude")
	mustOK(nil, err)
	_, err = b.Delegate(ctx, bus.DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k", Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("a.go")}, Priority: model.Priority{DurationEst: 1},
	})
	mustOK(nil, err)
	_, err = b.Claim(ctx, "gemini")
	mustOK(nil, err)

	h, err := ask(2, "which?")
	refused("a question with an old claim", h, err)
	h, err = ask(1, " \n")
	refused("an empty question", h, err)
	for n := model.ClaimEpoch(1); n <= 3; n++ {
		h, err = ask(n, "json or toml?")
		mustOK(h, err)
		if h.Status != model.HandoffAsked || h.ClaimedBy != nil || h.LeaseExpiresAtNs != nil {
			t.Fatalf("after ask: %+v", h)
		}
		// Nobody works on it, however long the answer takes.
		clk.Advance(100 * time.Hour)
		mustOK(nil, b.SweepExpired(ctx))
		h, err = b.Claim(ctx, "codex")
		refused("a claim before the answer", h, err)
		h, err = b.Answer(ctx, "H-1", "codex", "json")
		refused("an answer from another family", h, err)
		h, err = b.Answer(ctx, "H-1", model.ActorHuman, "")
		refused("an empty answer", h, err)
		h, err = b.Answer(ctx, "H-1", model.ActorHuman, "json")
		mustOK(h, err)
		h, err = b.Answer(ctx, "H-1", model.ActorHuman, "toml")
		refused("a second answer", h, err)
		h, err = b.Claim(ctx, "gemini")
		mustOK(h, err)
		want := model.Question{ClaimEpoch: n, Family: "gemini", Tier: 1, Question: "json or toml?", Answer: "json", AnsweredBy: model.ActorHuman}
		if h.ClaimEpoch != n+1 || h.ReofferCount != 0 || len(h.TriedFamilies) != 0 || h.Questions[n-1] != want {
			t.Fatalf("after answer %d: %+v", n, h)
		}
	}
	h, err = ask(4, "and now?")
	refused("a fourth question", h, err)

	// A review can pause too. Its change has to wait.
	git.addCommit("c0", "c1", bus.DiffSummary{TouchedWrite: []string{"a.go"}, AllChangedFiles: []string{"a.go"}, SliceFiles: 1, SliceLOC: 1})
	h, err = b.Deliver(ctx, bus.DeliverRequest{ID: "H-1", Actor: "gemini", Epoch: 4, DeliveredCommit: "c1", Evidence: model.DefaultImplementEvidenceFloor})
	mustOK(h, err)
	req := reviewRequest(model.KindVerify)
	req.Actor = "claude"
	h, err = b.Delegate(ctx, req)
	mustOK(h, err)
	h, err = b.Claim(ctx, "codex")
	mustOK(h, err)
	_, err = b.Halt(ctx, "claude", nil, "stop")
	mustOK(nil, err)
	h, err = b.Ask(ctx, bus.AskRequest{ID: h.ID, Actor: "codex", Epoch: 1, Text: "is a missing file an error?"})
	mustOK(h, err)
	_, err = b.Resume(ctx, model.ActorHuman, model.ModeCruise, true, "go on")
	mustOK(nil, err)
	h, err = b.Land(ctx, "STM-1", "claude")
	refused("a land during a paused review", h, err)
	h, err = b.Rework(ctx, "H-1", "claude")
	refused("a rework during a paused review", h, err)
	_, err = b.Escalate(ctx, "STM-1", nil, model.ActorHuman, nil)
	mustOK(nil, err)
	h, err = b.Answer(ctx, "R-verify", model.ActorHuman, "yes")
	refused("an answer after escalation", h, err)

	f, err := os.Open(filepath.Join(dir, "events.jsonl"))
	mustOK(nil, err)
	defer func() { _ = f.Close() }()
	mustOK(nil, bus.ValidateTrace(f))
}
