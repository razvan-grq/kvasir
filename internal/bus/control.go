package bus

import (
	"context"
	"slices"

	"github.com/razvan-grq/kvasir/internal/model"
)

// Release returns a claimed handoff to ready (with backoff) or moves it to dlq (KV-13, KV-15).
func (b *Bus) Release(ctx context.Context, id model.HandoffID, actor model.FamilyID, epoch model.ClaimEpoch, retryAfterS int64) (model.Handoff, error) {
	return b.releaseOrFail(ctx, model.VerbRelease, id, actor, epoch, retryAfterS)
}

// Fail reports execution failure on a claimed handoff, rotating or quarantining to dlq (KV-13, KV-15).
func (b *Bus) Fail(ctx context.Context, id model.HandoffID, actor model.FamilyID, epoch model.ClaimEpoch) (model.Handoff, error) {
	return b.releaseOrFail(ctx, model.VerbFail, id, actor, epoch, 0)
}

func (b *Bus) releaseOrFail(
	ctx context.Context,
	verb model.Verb,
	id model.HandoffID,
	actor model.FamilyID,
	epoch model.ClaimEpoch,
	retryAfterS int64,
) (model.Handoff, error) {
	var out model.Handoff
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		b.busNow(&state)
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return err
		}
		h, err := b.store.loadHandoff(id)
		if err != nil {
			return err
		}
		if err := requireHolderFence(h, actor, epoch); err != nil {
			return err
		}
		all, err := b.store.listHandoffs(false)
		if err != nil {
			return err
		}
		r := reoffers{txn: newTxn(), state: &state, cfg: cfg, all: all}
		b.reofferOrDLQ(&r, &h, model.Event{Verb: verb, Actor: model.FamilyActor(actor)}, retryAfterS)
		if verb == model.VerbFail {
			if err := b.maybeAutoDrain(r); err != nil {
				return err
			}
		}
		if err := b.commitReoffers(r); err != nil {
			return err
		}
		out = h
		return nil
	})
	return out, err
}

func (b *Bus) sweepExpiredClaims(state *model.Bus, cfg model.Config, all []model.Handoff) error {
	b.busNow(state)
	r := reoffers{txn: newTxn(), state: state, cfg: cfg, all: all}
	for i := range all {
		h := &all[i]
		if h.Status != model.HandoffClaimed || h.LeaseExpiresAtNs == nil || state.LastNowNs < *h.LeaseExpiresAtNs {
			continue
		}
		b.reofferOrDLQ(&r, h, model.Event{Verb: model.VerbExpire, Actor: model.ActorBus}, 0)
	}
	if len(r.changed) == 0 {
		return nil
	}
	if err := b.maybeAutoDrain(r); err != nil {
		return err
	}
	return b.commitReoffers(r)
}

// reoffers collects claims that end in one transaction.
type reoffers struct {
	txn     *txnRecord
	state   *model.Bus
	cfg     model.Config
	all     []model.Handoff
	changed []*model.Handoff
}

func (b *Bus) commitReoffers(r reoffers) error {
	for _, h := range r.changed {
		if h.Status == model.HandoffReady {
			h.ReadyAfterNs = max(h.ReadyAfterNs, r.state.DrainUntilNs)
		}
		if err := r.txn.putHandoff(*h); err != nil {
			return err
		}
	}
	if err := r.txn.putBus(*r.state); err != nil {
		return err
	}
	return b.store.commitTxn(r.txn)
}

// reofferOrDLQ ends h's claim and records it as ev, which names the verb and the actor.
func (b *Bus) reofferOrDLQ(r *reoffers, h *model.Handoff, ev model.Event, retryAfterS int64) {
	if h.ClaimedBy != nil && !slices.Contains(h.TriedFamilies, *h.ClaimedBy) {
		h.TriedFamilies = append(h.TriedFamilies, *h.ClaimedBy)
	}
	h.ReofferCount++
	base := baseEligible(r.cfg, h.Capability, h.Kind, h.ExcludeFamilies)
	if h.ReofferCount <= r.cfg.Limits.MaxReoffers && len(base) > 0 {
		applyReofferFields(r.state, r.cfg.Limits, h, base, retryAfterS)
	} else {
		h.Status = model.HandoffDLQ
	}
	replaceInSlice(r.all, *h)
	wip, famWIP := computeWIP(h.Stm, r.all)
	ev.Stm, ev.StmWIP, ev.FamilyWIP = &h.Stm, &wip, famWIP
	ev.FromStatus, ev.ToStatus = evStatus(model.HandoffClaimed), evStatus(h.Status)
	ev = b.newEvent(r.state, h, ev)
	if h.Status == model.HandoffDLQ {
		ev.BranchAgeS = new(max((ev.TsNs-h.ReadySinceNs)/1e9, 0))
	}
	r.txn.setEvent(ev)
	r.changed = append(r.changed, h)
}

func applyReofferFields(
	state *model.Bus,
	limits model.LimitsConfig,
	h *model.Handoff,
	base []model.FamilyID,
	retryAfterS int64,
) {
	h.Status = model.HandoffReady
	h.ClaimedBy = nil
	h.ClaimedAtNs = nil
	h.LeaseExpiresAtNs = nil
	if !hasUntriedFamily(base, h.TriedFamilies) {
		h.TriedFamilies = nil
	}
	clampedRetry := max(0, min(retryAfterS, limits.DefaultClaimTTLS))
	expBackoff := limits.DefaultClaimTTLS
	shift := max(h.ReofferCount-1, 0)
	if shift < 62 && limits.BaseBackoffS <= limits.DefaultClaimTTLS>>shift {
		expBackoff = limits.BaseBackoffS << shift
	}
	backoff := max(clampedRetry, expBackoff)
	h.ReadySinceNs = state.LastNowNs
	h.ReadyAfterNs = max(state.DrainUntilNs, state.LastNowNs+backoff*1e9)
}

func hasUntriedFamily(base, tried []model.FamilyID) bool {
	for _, f := range base {
		if !slices.Contains(tried, f) {
			return true
		}
	}
	return false
}

// Rework advances a delivered implement handoff to round+1 in ready status (KV-18, §4.1, L14).
func (b *Bus) Rework(ctx context.Context, id model.HandoffID, actor model.FamilyID) (model.Handoff, error) {
	var out model.Handoff
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		b.busNow(&state)
		if state.Mode == model.ModeIncident {
			return errConflict("KV-07", "cannot rework while bus.mode is incident")
		}
		h, err := b.store.loadHandoff(id)
		if err != nil {
			return err
		}
		stm, err := b.store.loadStimulus(h.Stm)
		if err != nil {
			return err
		}
		if err := validateRework(stm, h, actor); err != nil {
			return err
		}
		return b.commitRework(ctx, &state, stm, &h, actor, &out)
	})
	return out, err
}

func validateRework(stm model.Stimulus, h model.Handoff, actor model.FamilyID) error {
	if actor != stm.Owner {
		return errForbidden("KV-01", "only stimulus owner %q may rework %s", stm.Owner, h.ID)
	}
	if stm.Status != model.StimulusActive {
		return errConflict("KV-01", "stimulus %s is %s", stm.ID, stm.Status)
	}
	if h.Kind != model.KindImplement || h.Status != model.HandoffDelivered {
		return errConflict("KV-18", "rework requires a delivered implement handoff (got %s/%s)", h.Kind, h.Status)
	}
	if h.Round >= h.MaxRounds {
		return errConflict("KV-11", "handoff %s already at max_rounds (%d)", h.ID, h.MaxRounds)
	}
	return nil
}

func (b *Bus) commitRework(ctx context.Context, state *model.Bus, stm model.Stimulus, h *model.Handoff, actor model.FamilyID, out *model.Handoff) error {
	all, err := b.store.listHandoffs(false)
	if err != nil {
		return err
	}
	if model.HasActiveReview(*h, all) {
		return errConflict("KV-18", "cannot rework %s while a review is ready or claimed", h.ID)
	}
	var pinned model.CommitHash
	if h.FailedSettleHead != nil {
		head, err := b.git.Head(ctx, integrationRef(stm.ID))
		if err != nil {
			return err
		}
		if err := requireRecordedHead("KV-17", stm, head); err != nil {
			return err
		}
		if pinned, err = b.settleBase(ctx, state.TargetBranch, stm.ID, all); err != nil {
			return err
		}
		h.BaseCommit = pinned
	}
	h.ReproducerCommit = model.RejectingReproducerCommit(*h, all)
	h.Status = model.HandoffReady
	h.Round++
	h.ChildBudget = 2
	h.RequiresVerify = false
	h.FailedSettleHead = nil
	// L14 (Obs-Rework-Lease): clear lease fields so every ready record has claimed_by == null.
	h.ClaimedBy = nil
	h.ClaimedAtNs = nil
	h.LeaseExpiresAtNs = nil
	h.ReofferCount = 0
	h.TriedFamilies = nil

	wip, famWIP := computeWIP(h.Stm, all)
	ev := b.newEvent(state, h, model.Event{
		Verb: model.VerbRework, Actor: model.FamilyActor(actor), Stm: &h.Stm, FromStatus: evStatus(model.HandoffDelivered), ToStatus: evStatus(model.HandoffReady), StmWIP: &wip, FamilyWIP: famWIP,
	})
	ev.ReworkBase = pinned
	h.ReadySinceNs = ev.TsNs
	h.ReadyAfterNs = ev.TsNs
	txn := newTxn()
	if err := txn.putHandoff(*h); err != nil {
		return err
	}
	if err := txn.putBus(*state); err != nil {
		return err
	}
	txn.setEvent(ev)
	if err := b.store.commitTxn(txn); err != nil {
		return err
	}
	*out = *h
	return nil
}

// Escalate transitions a stimulus and all its active handoffs atomically to escalated (KV-20).
func (b *Bus) Escalate(
	ctx context.Context,
	stmID model.StimulusID,
	handoffID *model.HandoffID,
	actor model.Actor,
	epoch *model.ClaimEpoch,
) (model.Stimulus, error) {
	var out model.Stimulus
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		b.busNow(&state)
		stm, err := b.store.loadStimulus(stmID)
		if err != nil {
			return err
		}
		if stm.Status != model.StimulusActive {
			return errConflict("KV-20", "stimulus %s is already %s", stm.ID, stm.Status)
		}
		all, err := b.store.listHandoffs(false)
		if err != nil {
			return err
		}
		targetH, err := authorizeEscalate(stm, handoffID, actor, epoch, all)
		if err != nil {
			return err
		}
		if err := b.cascadeEscalate(&state, &stm, targetH, actor, all); err != nil {
			return err
		}
		out = stm
		return nil
	})
	return out, err
}

func authorizeEscalate(
	stm model.Stimulus,
	handoffID *model.HandoffID,
	actor model.Actor,
	epoch *model.ClaimEpoch,
	all []model.Handoff,
) (*model.Handoff, error) {
	if handoffID == nil {
		if actor != model.ActorHuman && actor != model.FamilyActor(stm.Owner) {
			return nil, errForbidden("KV-20", "stimulus escalate requires owner %q or human", stm.Owner)
		}
		return nil, nil
	}
	return authorizeHandoffEscalate(stm, *handoffID, actor, epoch, all)
}

func authorizeHandoffEscalate(
	stm model.Stimulus,
	hid model.HandoffID,
	actor model.Actor,
	epoch *model.ClaimEpoch,
	all []model.Handoff,
) (*model.Handoff, error) {
	h := findHandoff(all, hid)
	if h == nil || h.Stm != stm.ID || !h.Status.IsActive() {
		return nil, errConflict("KV-20", "handoff %q is not active in %s", hid, stm.ID)
	}
	if actor == model.ActorHuman || actor == model.FamilyActor(stm.Owner) {
		return h, nil
	}
	if epoch == nil {
		return nil, errForbidden("KV-13", "holder escalate requires claim_epoch")
	}
	if err := requireHolderFence(*h, model.FamilyID(actor), *epoch); err != nil {
		return nil, err
	}
	return h, nil
}

func (b *Bus) cascadeEscalate(
	state *model.Bus,
	stm *model.Stimulus,
	targetH *model.Handoff,
	actor model.Actor,
	all []model.Handoff,
) error {
	return b.cascadeEscalateWithVerb(state, stm, targetH, model.VerbEscalate, actor, all)
}

func (b *Bus) cascadeEscalateWithVerb(
	state *model.Bus,
	stm *model.Stimulus,
	targetH *model.Handoff,
	verb model.Verb,
	actor model.Actor,
	all []model.Handoff,
) error {
	txn := newTxn()
	stm.Status = model.StimulusEscalated
	for i := range all {
		if all[i].Stm != stm.ID || !all[i].Status.IsActive() {
			continue
		}
		all[i].Status = model.HandoffEscalated
		if err := txn.putHandoff(all[i]); err != nil {
			return err
		}
	}
	if err := txn.putStimulus(*stm); err != nil {
		return err
	}
	wip, famWIP := computeWIP(stm.ID, all)
	ev := b.newEvent(state, targetH, model.Event{
		Verb: verb, Actor: actor, Stm: &stm.ID, FromStatus: evStatus(model.StimulusActive), ToStatus: evStatus(model.StimulusEscalated), StmWIP: &wip, FamilyWIP: famWIP,
	})
	ev.BranchAgeS = new(int64(0))
	if verb == model.VerbLand {
		ev.IntegrationPassed = new(false)
		ev.Evidence = &model.Evidence{Fidelity: model.FidelityReproduced, Permanence: model.PermanenceAutomated}
	}
	if err := txn.putBus(*state); err != nil {
		return err
	}
	txn.setEvent(ev)
	return b.store.commitTxn(txn)
}

// Halt transitions bus.mode to incident from any registered family (KV-08, L9).
func (b *Bus) Halt(ctx context.Context, actor model.FamilyID, stmID *model.StimulusID, reason string) (model.Bus, error) {
	if reason == "" {
		return model.Bus{}, errConflict("KV-08", "halt reason must not be empty")
	}
	var out model.Bus
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return err
		}
		if _, ok := cfg.Families[actor]; !ok {
			return errForbidden("KV-08", "unregistered family %q", actor)
		}
		from := string(state.Mode)
		state.Mode = model.ModeIncident
		all, err := b.store.listHandoffs(false)
		if err != nil {
			return err
		}
		_, famWIP := computeWIP("", all)
		ev := b.newEvent(&state, nil, model.Event{
			Verb: model.VerbHalt, Actor: model.FamilyActor(actor), Stm: stmID, FromStatus: evStatus(from), ToStatus: evStatus(model.ModeIncident), FamilyWIP: famWIP,
		})
		ev.Reason = &reason
		// L9: second halt during incident overwrites bus.halt while events.jsonl keeps both.
		state.Halt = &model.HaltRecord{Caller: actor, Stm: stmID, Reason: reason, Seq: ev.Seq}
		txn := newTxn()
		if err := txn.putBus(state); err != nil {
			return err
		}
		txn.setEvent(ev)
		if err := b.store.commitTxn(txn); err != nil {
			return err
		}
		out = state
		return nil
	})
	return out, err
}

// Resume exits incident mode into cruise or strict (human-only, KV-08).
func (b *Bus) Resume(ctx context.Context, actor model.Actor, mode model.Mode, haltConfirmed bool, reason string) (model.Bus, error) {
	if actor != model.ActorHuman {
		return model.Bus{}, errForbidden("KV-08", "resume is human-only")
	}
	if mode != model.ModeCruise && mode != model.ModeStrict {
		return model.Bus{}, errConflict("KV-08", "resume mode must be cruise or strict (got %q)", mode)
	}
	if reason == "" {
		return model.Bus{}, errConflict("KV-08", "resume reason must not be empty")
	}
	var out model.Bus
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		if state.Mode != model.ModeIncident {
			return errConflict("KV-08", "bus.mode is %s, not incident", state.Mode)
		}
		state.Mode = mode
		state.Halt = nil
		all, err := b.store.listHandoffs(false)
		if err != nil {
			return err
		}
		_, famWIP := computeWIP("", all)
		ev := b.newEvent(&state, nil, model.Event{
			Verb: model.VerbResume, Actor: actor, FromStatus: evStatus(model.ModeIncident), ToStatus: evStatus(mode), FamilyWIP: famWIP,
		})
		state.ResumedAtNs = ev.TsNs
		ev.HaltConfirmed = new(haltConfirmed)
		ev.Reason = &reason
		txn := newTxn()
		if err := txn.putBus(state); err != nil {
			return err
		}
		txn.setEvent(ev)
		if err := b.store.commitTxn(txn); err != nil {
			return err
		}
		out = state
		return nil
	})
	return out, err
}

// Reset performs human-issued clock rebase and metastable drain window (KV-16, L8).
func (b *Bus) Reset(ctx context.Context, actor model.Actor) (model.Bus, error) {
	if actor != model.ActorHuman {
		return model.Bus{}, errForbidden("KV-16", "reset is human-only")
	}
	var out model.Bus
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return err
		}
		all, err := b.store.listHandoffs(false)
		if err != nil {
			return err
		}
		utcNow := b.clock.NowNs()
		busNow := max(utcNow, state.LastNowNs)
		if err := validateHumanReset(state, utcNow, busNow, all); err != nil {
			return err
		}
		// B-1 / KV-04 / KV-16: the reset event itself carries the clamped time;
		// bus.last_now_ns then rebases to utcNow so only the following event may regress ts_ns.
		clampedTs := busNow
		shift := busNow - utcNow
		state.Seq++
		state.LastNowNs = utcNow
		state.ResumedAtNs = max(0, state.ResumedAtNs-shift)
		state.DrainUntilNs = utcNow + cfg.Limits.DefaultClaimTTLS*1e9
		_, famWIP := computeWIP("", all)
		ev := model.Event{
			Seq:  state.Seq,
			TsNs: clampedTs, ClockShiftNs: &shift,
			Verb:      model.VerbReset,
			Actor:     actor,
			Mode:      state.Mode,
			FamilyWIP: famWIP,
		}
		txn := newTxn()
		if err := shiftDeadlines(txn, all, shift); err != nil {
			return err
		}
		if err := txn.putBus(state); err != nil {
			return err
		}
		txn.setEvent(ev)
		if err := b.store.commitTxn(txn); err != nil {
			return err
		}
		out = state
		return nil
	})
	return out, err
}

func validateHumanReset(state model.Bus, utcNow, busNow int64, all []model.Handoff) error {
	if busNow < state.DrainUntilNs {
		return errConflict("KV-16", "already in drain window until %d", state.DrainUntilNs)
	}
	if utcNow < state.LastNowNs {
		return nil
	}
	for i := range all {
		if all[i].Status == model.HandoffClaimed || all[i].ReofferCount > 0 {
			return nil
		}
	}
	return errConflict("KV-16", "reset requires clock regression or claimed/reoffered handoff")
}

func (b *Bus) maybeAutoDrain(r reoffers) error {
	if r.state.LastNowNs < r.state.DrainUntilNs {
		return nil
	}
	cutoff := r.state.LastNowNs - r.cfg.Limits.DefaultClaimTTLS*1e9
	count := 0
	for i := range r.txn.Events {
		ev := &r.txn.Events[i]
		if ev.TsNs >= cutoff && (ev.Verb == model.VerbExpire || ev.Verb == model.VerbFail) {
			count++
		}
	}
	recent, err := b.store.recentReoffers(cutoff, r.cfg.Limits.DrainTriggerReoffers-count)
	if err != nil {
		return err
	}
	count += recent
	if count < r.cfg.Limits.DrainTriggerReoffers {
		return nil
	}
	r.state.DrainUntilNs = r.state.LastNowNs + r.cfg.Limits.DefaultClaimTTLS*1e9
	_, families := computeWIP("", r.all)
	ev := b.newEvent(r.state, nil, model.Event{
		Verb: model.VerbReset, Actor: model.ActorBus, FamilyWIP: families,
	})
	r.txn.setEvent(ev)
	return nil
}

func replaceInSlice(all []model.Handoff, updated model.Handoff) {
	for i := range all {
		if all[i].ID == updated.ID {
			all[i] = updated
			return
		}
	}
}

// requireRecordedHead refuses a head that something other than Kvasir put on the integration
// branch. Building on the target would drop that commit, and land refuses it anyway.
func requireRecordedHead(rule string, stm model.Stimulus, head model.CommitHash) error {
	if stm.LandState(model.IntegrationHead{Commit: head}) == model.LandHeadUnverified {
		return errConflict(rule, "integration head %s is not a recorded integration commit, expected %s", head, stm.TestedCommit)
	}
	return nil
}

// Keep both relative TTL and the hard cap in the new clock domain.
// An overdue lease stays overdue. Historical terminal timestamps stay intact.
func shiftDeadlines(txn *txnRecord, all []model.Handoff, shift int64) error {
	if shift == 0 {
		return nil
	}
	for i := range all {
		h := &all[i]
		switch h.Status {
		case model.HandoffClaimed:
			if h.LeaseExpiresAtNs == nil || h.ClaimedAtNs == nil {
				return errConflict("KV-14", "missing lease for %s", h.ID)
			}
			h.LeaseExpiresAtNs = new(max(0, *h.LeaseExpiresAtNs-shift))
			h.ClaimedAtNs = new(*h.ClaimedAtNs - shift)
		case model.HandoffReady:
			h.ReadySinceNs = max(0, h.ReadySinceNs-shift)
			h.ReadyAfterNs = max(0, h.ReadyAfterNs-shift)
		case model.HandoffDelivered, model.HandoffSettled, model.HandoffEscalated, model.HandoffDLQ:
			continue
		}
		if err := txn.putHandoff(*h); err != nil {
			return err
		}
	}
	return nil
}
