package bus_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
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
	answer := func(id model.HandoffID, actor model.Actor, epoch model.ClaimEpoch, text string) (model.Handoff, error) {
		return b.Answer(ctx, bus.AnswerRequest{ID: id, Actor: actor, Epoch: epoch, Text: text})
	}
	_, err := b.OpenStimulus(ctx, "STM-1", "claude")
	mustOK(nil, err)
	_, err = b.Delegate(ctx, bus.DelegateRequest{
		ID: "H-1", Stm: "STM-1", Actor: "claude", DedupeKey: "k", Kind: model.KindImplement, Capability: "core",
		WriteScope: []model.ScopeEntry{model.MustParseScopeEntry("a.go")}, Priority: model.Priority{DurationEst: 1},
	})
	mustOK(nil, err)
	h, err := b.Claim(ctx, "gemini")
	mustOK(h, err)
	began := h.FirstClaimedSeq
	if began == 0 {
		t.Fatal("the first claim is not recorded")
	}
	h, err = ask(2, "which?")
	refused("a question for a claim that does not exist", h, err)
	h, err = b.Renew(ctx, "H-1", "gemini", 1)
	mustOK(h, err)
	h, err = ask(1, " \n")
	refused("an empty question", h, err)
	for n := model.ClaimEpoch(1); n <= 3; n++ {
		h, err = ask(n-1, "json or toml?")
		refused("a question from an earlier claim", h, err)
		h, err = ask(n, "json or toml?")
		mustOK(h, err)
		if h.Status != model.HandoffAsked || h.ClaimedBy != nil || h.LeaseExpiresAtNs != nil || h.RenewCount != 0 {
			t.Fatalf("after ask: %+v", h)
		}
		// Nobody works on it, however long the answer takes.
		clk.Advance(100 * time.Hour)
		mustOK(nil, b.SweepExpired(ctx))
		h, err = b.Claim(ctx, "codex")
		refused("a claim before the answer", h, err)
		h, err = answer("H-1", "codex", n, "json")
		refused("an answer from another family", h, err)
		h, err = answer("H-1", model.ActorHuman, n, "")
		refused("an empty answer", h, err)
		h, err = answer("H-1", model.ActorHuman, n-1, "toml")
		refused("a late answer to an earlier question", h, err)
		h, err = answer("H-1", model.ActorHuman, n, "json")
		mustOK(h, err)
		if h.PreferFamily == nil || *h.PreferFamily != "gemini" {
			t.Fatalf("the asker is not preferred: %v", h.PreferFamily)
		}
		h, err = answer("H-1", model.ActorHuman, n, "toml")
		refused("a second answer", h, err)
		h, err = b.Claim(ctx, "gemini")
		mustOK(h, err)
		want := model.Question{ClaimEpoch: n, Family: "gemini", Tier: 1, Question: "json or toml?", Answer: "json", AnsweredBy: model.ActorHuman}
		if h.ClaimEpoch != n+1 || h.ReofferCount != 0 || len(h.TriedFamilies) != 0 || h.Questions[n-1] != want || h.FirstClaimedSeq != began {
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
	h, err = answer("R-verify", model.ActorHuman, 1, "yes")
	refused("an answer after escalation", h, err)

	log, err := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	mustOK(nil, err)
	mustOK(nil, bus.ValidateTrace(bytes.NewReader(log)))
	assertQuestionReplayRules(t, string(log))
}

// assertQuestionReplayRules puts one fault at a time into the log, in every copy of the detail.
func assertQuestionReplayRules(t *testing.T, log string) {
	t.Helper()
	const asker = `"question":{"claim_epoch":1,"family":"gemini"`
	const ask, answered = asker + `,"tier":1,"question":"json or toml?"}`, `"answer":"json","answered_by":"human"`
	const askActor, renewActor = `"actor":"gemini","from_status":"claimed","to_status":"asked"`, `"actor":"gemini","from_status":"claimed","to_status":"claimed"`
	for name, change := range map[string][]string{
		"question of another claim":   {asker, strings.Replace(asker, "1", "99", 1)},
		"question of another family":  {asker, strings.Replace(asker, "gemini", "codex", 1)},
		"question without the claim":  {`"family":"gemini"`, `"family":"codex"`, askActor, strings.Replace(askActor, "gemini", "codex", 1)},
		"renewal without the claim":   {renewActor, strings.Replace(renewActor, "gemini", "codex", 1)},
		"blank question":              {`"question":"json or toml?"`, `"question":" \n"`},
		"unknown tier":                {`"tier":1`, `"tier":4`},
		"blank answer":                {`"answer":"json"`, `"answer":" "`},
		"empty question":              {ask, strings.Replace(ask, "json or toml?", "", 1)},
		"missing question":            {ask, `"question":null`},
		"question that has an answer": {ask, strings.TrimSuffix(ask, "}") + "," + answered + "}"},
		"answer from somebody else":   {answered, strings.Replace(answered, "human", "codex", 1)},
		"empty answer":                {answered, strings.Replace(answered, `"json"`, `""`, 1)},
		"answer to another question":  {`"question":"json or toml?",` + answered, `"question":"tabs?",` + answered},
	} {
		changed := strings.NewReplacer(change...).Replace(log)
		if changed == log {
			t.Errorf("%s: %q is not in the log", name, change)
		} else if err := bus.ValidateTrace(strings.NewReader(changed)); err == nil {
			t.Errorf("replay accepts a log with this fault: %s", name)
		}
	}
}
