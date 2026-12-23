package bus

import (
	"context"
	"strings"

	"github.com/razvan-grq/kvasir/internal/model"
)

// AskRequest is a question that the holder of a claim needs answered before it can go on.
type AskRequest struct {
	ID    model.HandoffID
	Actor model.FamilyID
	Epoch model.ClaimEpoch
	Tier  model.Tier // optional
	Text  string
}

// Ask ends the caller's claim and holds the handoff until somebody answers (KV-26). It does
// not count as a failed attempt, so the asker can claim the handoff again.
func (b *Bus) Ask(ctx context.Context, req AskRequest) (model.Handoff, error) {
	return b.updateQuestion(ctx, req.ID, func(state *model.Bus, h *model.Handoff) (model.Event, error) {
		if err := requireHolderFence(*h, req.Actor, req.Epoch); err != nil {
			return model.Event{}, err
		}
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return model.Event{}, err
		}
		if limit := cfg.Limits.QuestionLimit(); len(h.Questions) >= limit {
			return model.Event{}, errConflict("KV-26", "%s has used its %d questions; decide yourself and report it as uncertain, or escalate", h.ID, limit)
		}
		text := strings.TrimSpace(req.Text)
		if text == "" {
			return model.Event{}, errConflict("KV-26", "the question is empty")
		}
		h.Questions = append(h.Questions, model.Question{ClaimEpoch: h.ClaimEpoch, Family: req.Actor, Tier: req.Tier, Question: text})
		h.Status = model.HandoffAsked
		h.ClearClaim()
		return model.Event{Verb: model.VerbAsk, Actor: model.FamilyActor(req.Actor), FromStatus: evStatus(model.HandoffClaimed)}, nil
	})
}

// Answer records the reply of the owner or a person and makes the handoff ready again (KV-26).
func (b *Bus) Answer(ctx context.Context, id model.HandoffID, actor model.Actor, text string) (model.Handoff, error) {
	return b.updateQuestion(ctx, id, func(state *model.Bus, h *model.Handoff) (model.Event, error) {
		stm, err := b.store.loadStimulus(h.Stm)
		if err != nil {
			return model.Event{}, err
		}
		if actor != model.ActorHuman && actor != model.FamilyActor(stm.Owner) {
			return model.Event{}, errForbidden("KV-26", "only stimulus owner %q or human may answer %s", stm.Owner, h.ID)
		}
		if h.Status != model.HandoffAsked || len(h.Questions) == 0 {
			return model.Event{}, errConflict("KV-26", "handoff %s is %s and has no open question", h.ID, h.Status)
		}
		text = strings.TrimSpace(text)
		if text == "" {
			return model.Event{}, errConflict("KV-26", "the answer is empty")
		}
		q := &h.Questions[len(h.Questions)-1]
		q.Answer, q.AnsweredBy = text, actor
		h.PreferFamily = new(q.Family)
		h.Status = model.HandoffReady
		h.ReadySinceNs = state.LastNowNs
		h.ReadyAfterNs = max(state.DrainUntilNs, state.LastNowNs)
		return model.Event{Verb: model.VerbAnswer, Actor: actor, FromStatus: evStatus(model.HandoffAsked)}, nil
	})
}

// updateQuestion applies change to one handoff and records the event that change describes.
func (b *Bus) updateQuestion(
	ctx context.Context,
	id model.HandoffID,
	change func(*model.Bus, *model.Handoff) (model.Event, error),
) (model.Handoff, error) {
	var out model.Handoff
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		b.busNow(&state)
		h, err := b.store.loadHandoff(id)
		if err != nil {
			return err
		}
		ev, err := change(&state, &h)
		if err != nil {
			return err
		}
		all, err := b.store.listHandoffs(false)
		if err != nil {
			return err
		}
		replaceInSlice(all, h)
		wip, famWIP := computeWIP(h.Stm, all)
		ev.Stm, ev.StmWIP, ev.FamilyWIP = &h.Stm, &wip, famWIP
		ev.ToStatus, ev.Question = evStatus(h.Status), &h.Questions[len(h.Questions)-1]
		txn := newTxn()
		txn.setEvent(b.newEvent(&state, &h, ev))
		if err := txn.putHandoff(h); err != nil {
			return err
		}
		if err := txn.putBus(state); err != nil {
			return err
		}
		if err := b.store.commitTxn(txn); err != nil {
			return err
		}
		out = h
		return nil
	})
	return out, err
}
