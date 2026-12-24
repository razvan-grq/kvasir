package session

import (
	"strings"
	"testing"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

func questionSnap(status model.HandoffStatus) (bus.Snapshot, watch.WakeEvent) {
	snap := bus.Snapshot{
		Bus:     model.Bus{Mode: model.ModeCruise},
		Stimuli: []model.Stimulus{{ID: "STM-1", Owner: "claude", Status: model.StimulusActive}},
		Handoffs: []model.Handoff{{
			ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Status: status, Round: 1, ClaimEpoch: 1,
			Questions: []model.Question{{ClaimEpoch: 1, Family: "gemini", Question: "json or toml?"}},
		}},
	}
	return snap, watch.WakeEvent{Type: watch.WakeQuestion, Family: "claude", Stm: "STM-1", HandoffID: "H-1", Round: 1, Epoch: 1}
}

// The owner answers from what is written down, or leaves the question to a person. Leaving it
// is a valid end of the turn.
func TestOwnerQuestionWake(t *testing.T) {
	snap, ev := questionSnap(model.HandoffAsked)
	ad, _, _ := setupAdapter(t, &fakeBus{snap: snap}, &fakeRunner{}, "claude")
	prompt, ok := ad.ownerPrompt(snap, ev, "ctx")
	if !ok {
		t.Fatal("an open question has no prompt")
	}
	assertContainsAll(t, "owner", prompt, "json or toml?", "kvasir answer --id H-1 --actor claude --epoch 1 --file <answer.txt>", "delete that file", "do not guess", "open for a person")
	if captureOwnerDecision(snap, ev) != nil {
		t.Error("a turn that leaves the question open counts as a failed turn")
	}
	snap, ev = questionSnap(model.HandoffReady)
	if _, ok := ad.ownerPrompt(snap, ev, "ctx"); ok {
		t.Error("an answered question still starts the owner")
	}
}

// The next worker sees the answers. A reviewer does not see what another reviewer asked, since
// that can give its findings away.
func TestAnswersReachTheNextClaim(t *testing.T) {
	answered := func(question string) []model.Question {
		return []model.Question{{ClaimEpoch: 1, Family: "gemini", Question: question, Answer: "yes", AnsweredBy: model.ActorHuman}}
	}
	snap := bus.Snapshot{Handoffs: []model.Handoff{
		{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, Questions: answered("implementer")},
		{ID: "H-2", Stm: "STM-1", Kind: model.KindVerify, Questions: answered("first review")},
		{ID: "H-3", Stm: "STM-1", Kind: model.KindTiebreak, Questions: append(answered("second review"), model.Question{Question: "still open"})},
		{ID: "H-9", Stm: "STM-2", Kind: model.KindImplement, Questions: answered("other stimulus")},
	}}
	for i, want := range [][]string{
		{"implementer", "first review", "second review"},
		{"implementer", "first review"},
		{"implementer", "second review"},
	} {
		var got []string
		for _, d := range answeredQuestions(snap, snap.Handoffs[i]) {
			got = append(got, strings.TrimSuffix(d.Summary, " Answer: yes"))
			if d.Actor != model.ActorHuman {
				t.Errorf("answer without its author: %+v", d)
			}
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s sees %q, want %q", snap.Handoffs[i].ID, got, want)
		}
	}

	ad, _, _ := setupAdapter(t, &fakeBus{}, &fakeRunner{}, "claude")
	h := model.Handoff{ID: "H-1", Stm: "STM-1", ClaimEpoch: 2, Questions: answered("q")}
	if note := ad.pausedNote(h); !strings.Contains(note, "__e1") {
		t.Errorf("the note does not name the earlier worktree: %q", note)
	}
	h.ClaimEpoch = 3
	if note := ad.pausedNote(h); note != "" {
		t.Errorf("a later attempt is sent to an old worktree: %q", note)
	}
}

// The answer has to be in the prompt that is really built, also for another family and after rework.
func TestPromptOfTheNextClaimHasTheAnswer(t *testing.T) {
	h := model.Handoff{
		ID: "H-A", Stm: "STM-1", Kind: model.KindImplement, Round: 1, ClaimEpoch: 2,
		Questions: []model.Question{{ClaimEpoch: 1, Family: "gemini", Question: "json or toml?", Answer: "toml, says the README", AnsweredBy: "claude"}},
	}
	ad, cs, _ := setupAdapter(t, &fakeBus{snap: bus.Snapshot{Handoffs: []model.Handoff{h}}}, &fakeRunner{}, "codex")
	if _, err := cs.PublishBrief(brief.Brief{Stm: h.Stm, HandoffID: h.ID, Round: 2, ObjectiveRevision: 1, Kind: h.Kind, Assignment: "again"}); err != nil {
		t.Fatal(err)
	}
	for _, claim := range []struct {
		round int
		epoch model.ClaimEpoch
	}{{1, 2}, {2, 3}} {
		h.Round, h.ClaimEpoch = claim.round, claim.epoch
		_, prompt, err := ad.prepareWorkerPrompt(t.Context(), "codex", h)
		if err != nil {
			t.Fatal(err)
		}
		assertContainsAll(t, "implementer", prompt, "json or toml? Answer: toml, says the README")
		if got := strings.Contains(prompt, "stopped to ask a question"); got != (claim.epoch == 2) {
			t.Errorf("epoch %d is sent to the paused attempt: %v", claim.epoch, got)
		}
	}
}

func TestWorkersAreToldToAskInsteadOfGuessing(t *testing.T) {
	h := model.Handoff{ID: "H-1", Stm: "STM-1", Kind: model.KindImplement, ClaimEpoch: 2}
	r := h
	r.Kind = model.KindVerify
	for name, prompt := range map[string]string{
		"implementer": BuildImplementPrompt(h, "gemini", brief.SourceSnapshot{}, brief.Brief{}, nil, nil, "ctx", "wt"),
		"reviewer":    BuildReviewPrompt(r, "gemini", brief.ReviewPromptContext{}, "main", "", "ctx", "wt"),
	} {
		assertContainsAll(t, name, prompt, "kvasir ask --id H-1 --actor gemini --epoch 2 --file <question.txt>", "delete that file", "do not guess")
	}
}
