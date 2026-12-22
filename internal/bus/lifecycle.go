package bus

import (
	"context"
	"errors"
	"slices"

	"github.com/razvan-grq/kvasir/internal/model"
)

// OpenStimulus initializes a new stimulus STM as owned by actor (KV-01, KV-05, KV-07, §4.2).
func (b *Bus) OpenStimulus(ctx context.Context, stmID model.StimulusID, actor model.FamilyID) (model.Stimulus, error) {
	var created model.Stimulus
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		if state.Mode == model.ModeIncident {
			return errConflict("KV-07", "cannot open stimulus while bus.mode is incident")
		}
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return err
		}
		if _, ok := cfg.Families[actor]; !ok {
			return errForbidden("KV-01", "unregistered family %q", actor)
		}
		return b.commitOpenStimulus(ctx, &state, cfg, stmID, actor, &created)
	})
	return created, err
}

func (b *Bus) commitOpenStimulus(
	ctx context.Context,
	state *model.Bus,
	cfg model.Config,
	stmID model.StimulusID,
	actor model.FamilyID,
	out *model.Stimulus,
) error {
	if err := b.checkOpenLimits(stmID, cfg); err != nil {
		return err
	}
	targetHead, err := b.git.Head(ctx, targetRef(state.TargetBranch))
	if err != nil {
		return err
	}
	if err := b.git.UpdateRef(ctx, integrationRef(stmID), targetHead); err != nil {
		return err
	}
	all, err := b.store.listHandoffs(false)
	if err != nil {
		return err
	}
	wip, famWIP := computeWIP(stmID, all)
	ev := b.newEvent(state, nil, model.Event{
		Verb: model.VerbOpen, Actor: model.FamilyActor(actor), Stm: &stmID, ToStatus: evStatus(model.StimulusActive), StmWIP: &wip, FamilyWIP: famWIP,
	})
	*out = model.Stimulus{
		ID:           stmID,
		Owner:        actor,
		Status:       model.StimulusActive,
		SliceCount:   0,
		TestedCommit: targetHead,
		CreatedSeq:   ev.Seq,
	}
	txn := newTxn()
	if err := txn.putStimulus(*out); err != nil {
		return err
	}
	if err := txn.putBus(*state); err != nil {
		return err
	}
	txn.setEvent(ev)
	return b.store.commitTxn(txn)
}

func (b *Bus) checkOpenLimits(stmID model.StimulusID, cfg model.Config) error {
	if err := validateRecordID("stimulus", string(stmID)); err != nil {
		return err
	}
	stimuli, err := b.store.listStimuli()
	if err != nil {
		return err
	}
	active := 0
	for i := range stimuli {
		if stimuli[i].ID == stmID {
			return errConflict("KV-01", "stimulus %q already exists", stmID)
		}
		if stimuli[i].Status == model.StimulusActive {
			active++
		}
	}
	if active >= cfg.Limits.MaxActiveStimuli {
		return errConflict("KV-06", "active stimuli limit reached (%d/%d)", active, cfg.Limits.MaxActiveStimuli)
	}
	return nil
}

// DelegateRequest carries inputs to the delegate verb (§4.1, KV-10, KV-11, KV-12).
type DelegateRequest struct {
	ID              model.HandoffID
	Stm             model.StimulusID
	Actor           model.FamilyID
	ParentID        *model.HandoffID
	DedupeKey       model.DedupeKey
	Kind            model.HandoffKind
	Capability      model.Capability
	PreferFamily    *model.FamilyID
	ExcludeFamilies []model.FamilyID
	WriteScope      []model.ScopeEntry
	ReadScope       []model.ScopeEntry
	Priority        model.Priority
	MaxRounds       int
	ClaimTTLS       int64
	LeaseCapS       int64
}

// Delegate creates a new ready handoff or returns an existing one on duplicate (stm, dedupe_key) (KV-11).
func (b *Bus) Delegate(ctx context.Context, req DelegateRequest) (model.Handoff, error) {
	var out model.Handoff
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		b.busNow(&state)
		stm, err := b.store.loadStimulus(req.Stm)
		if err != nil {
			return err
		}
		if req.Actor != stm.Owner {
			return errForbidden("KV-01", "only stimulus owner %q may delegate under %s", stm.Owner, stm.ID)
		}
		all, err := b.store.listHandoffs(true)
		if err != nil {
			return err
		}
		if dup := findByDedupeKey(all, req.Stm, req.DedupeKey); dup != nil {
			out = *dup
			return nil
		}
		// A handoff ID names one record for its whole life, DLQ included: reusing it would
		// overwrite that record and reset claim_epoch (KV-21, KV-22).
		if existing := findHandoff(all, req.ID); existing != nil {
			return errConflict("KV-11", "handoff %s already exists under %s (status=%s)", existing.ID, existing.Stm, existing.Status)
		}
		if err := b.checkDelegatePreconditions(&state, stm, req); err != nil {
			return err
		}
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return err
		}
		out, err = b.executeDelegate(ctx, &state, &stm, cfg, all, req)
		return err
	})
	return out, err
}

func (b *Bus) checkDelegatePreconditions(state *model.Bus, stm model.Stimulus, req DelegateRequest) error {
	if state.Mode == model.ModeIncident {
		return errConflict("KV-07", "cannot delegate while bus.mode is incident")
	}
	if state.LastNowNs < state.DrainUntilNs {
		return errConflict("KV-16", "cannot delegate during metastable drain window")
	}
	if stm.Status != model.StimulusActive {
		return errConflict("KV-01", "stimulus %s is %s, not active", stm.ID, stm.Status)
	}
	if err := validateRecordID("handoff", string(req.ID)); err != nil {
		return err
	}
	if !req.Kind.Valid() {
		return errConflict("KV-11", "invalid handoff kind %q", req.Kind)
	}
	if err := req.Priority.Validate(); err != nil {
		return errConflict("KV-12", "%v", err)
	}
	return nil
}

func (b *Bus) executeDelegate(
	ctx context.Context,
	state *model.Bus,
	stm *model.Stimulus,
	cfg model.Config,
	all []model.Handoff,
	req DelegateRequest,
) (model.Handoff, error) {
	if err := validateDelegateScopes(cfg, stm.ID, req, all); err != nil {
		return model.Handoff{}, err
	}
	if len(baseEligible(cfg, req.Capability, req.Kind, req.ExcludeFamilies)) == 0 {
		return model.Handoff{}, errConflict("KV-11", "no eligible families for (%s, %s)", req.Capability, req.Kind)
	}
	h, parent, err := b.buildDelegatedHandoff(ctx, stm, cfg, all, req)
	if err != nil {
		return model.Handoff{}, err
	}
	txn := newTxn()
	if parent != nil {
		if err := txn.putHandoff(*parent); err != nil {
			return model.Handoff{}, err
		}
	}
	wip, famWIP := computeWIP(stm.ID, append(all, h))
	ev := b.newEvent(state, &h, model.Event{
		Verb: model.VerbDelegate, Actor: model.FamilyActor(req.Actor), Stm: &stm.ID, ToStatus: evStatus(model.HandoffReady), StmWIP: &wip, FamilyWIP: famWIP,
	})
	h.CreatedSeq = ev.Seq
	h.ReadySinceNs = ev.TsNs
	h.ReadyAfterNs = ev.TsNs
	if err := txn.putHandoff(h); err != nil {
		return model.Handoff{}, err
	}
	if err := txn.putStimulus(*stm); err != nil {
		return model.Handoff{}, err
	}
	if err := txn.putBus(*state); err != nil {
		return model.Handoff{}, err
	}
	txn.setEvent(ev)
	return h, b.store.commitTxn(txn)
}

func (b *Bus) buildDelegatedHandoff(
	ctx context.Context,
	stm *model.Stimulus,
	cfg model.Config,
	all []model.Handoff,
	req DelegateRequest,
) (model.Handoff, *model.Handoff, error) {
	ttl, leaseCap, err := resolveLeaseBounds(cfg.Limits, req.ClaimTTLS, req.LeaseCapS)
	if err != nil {
		return model.Handoff{}, nil, err
	}
	h := model.Handoff{
		ID:              req.ID,
		Stm:             stm.ID,
		ParentID:        req.ParentID,
		DedupeKey:       req.DedupeKey,
		Kind:            req.Kind,
		Capability:      req.Capability,
		PreferFamily:    req.PreferFamily,
		ExcludeFamilies: slices.Clone(req.ExcludeFamilies),
		WriteScope:      slices.Clone(req.WriteScope),
		ReadScope:       slices.Clone(req.ReadScope),
		Priority:        req.Priority,
		ClaimTTLS:       ttl,
		LeaseCapS:       leaseCap,
		Status:          model.HandoffReady,
		SliceFiles:      0,
		SliceLOC:        0,
		Evidence:        model.Evidence{Fidelity: model.FidelityNone, Permanence: model.PermanenceNone},
	}
	if req.Kind == model.KindImplement {
		return b.initImplementHandoff(ctx, stm, cfg, all, req, h)
	}
	return b.initReviewHandoff(stm.ID, all, req, h)
}

func (b *Bus) initImplementHandoff(
	ctx context.Context,
	stm *model.Stimulus,
	cfg model.Config,
	all []model.Handoff,
	req DelegateRequest,
	h model.Handoff,
) (model.Handoff, *model.Handoff, error) {
	if req.ParentID != nil {
		return model.Handoff{}, nil, errConflict("KV-11", "implement handoff must have parent_id == null")
	}
	if stm.SliceCount >= cfg.Limits.MaxSlicesPerStimulus {
		return model.Handoff{}, nil, errConflict("KV-11", "slice limit reached (%d/%d)", stm.SliceCount, cfg.Limits.MaxSlicesPerStimulus)
	}
	wip, _ := computeWIP(stm.ID, all)
	if wip >= cfg.Limits.MaxWIPPerStimulus {
		return model.Handoff{}, nil, errConflict("KV-12", "stimulus WIP limit reached (%d/%d)", wip, cfg.Limits.MaxWIPPerStimulus)
	}
	maxR := req.MaxRounds
	if maxR == 0 {
		maxR = cfg.Limits.DefaultMaxRounds
	}
	if maxR < 1 || maxR > cfg.Limits.HardMaxRounds {
		return model.Handoff{}, nil, errConflict("KV-11", "max_rounds %d out of [1, %d]", maxR, cfg.Limits.HardMaxRounds)
	}
	base, err := b.git.Head(ctx, integrationRef(stm.ID))
	if err != nil {
		return model.Handoff{}, nil, err
	}
	h.BaseCommit = base
	h.Round = 1
	h.MaxRounds = maxR
	h.ChildBudget = 2
	stm.SliceCount++
	return h, nil, nil
}

func (b *Bus) initReviewHandoff(
	stmID model.StimulusID,
	all []model.Handoff,
	req DelegateRequest,
	h model.Handoff,
) (model.Handoff, *model.Handoff, error) {
	if req.ParentID == nil {
		return model.Handoff{}, nil, errConflict("KV-11", "%s handoff requires parent_id", req.Kind)
	}
	parent := findHandoff(all, *req.ParentID)
	if parent == nil || parent.Stm != stmID || parent.Kind != model.KindImplement || parent.Status != model.HandoffDelivered {
		return model.Handoff{}, nil, errConflict("KV-11", "review parent %q must be a delivered implement handoff in %s", *req.ParentID, stmID)
	}
	if parent.DeliveredCommit == nil || parent.ClaimedBy == nil {
		return model.Handoff{}, nil, errConflict("KV-11", "review parent %q missing delivered_commit or claimed_by", parent.ID)
	}
	if !slices.Contains(req.ExcludeFamilies, *parent.ClaimedBy) {
		return model.Handoff{}, nil, errConflict("KV-11", "review exclude_families must include parent author %q", *parent.ClaimedBy)
	}
	if err := checkAndConsumeChildBudget(parent, all, req); err != nil {
		return model.Handoff{}, nil, err
	}
	h.BaseCommit = *parent.DeliveredCommit
	h.Round = parent.Round
	h.MaxRounds = parent.MaxRounds
	h.ChildBudget = 0
	return h, parent, nil
}

func checkAndConsumeChildBudget(parent *model.Handoff, all []model.Handoff, req DelegateRequest) error {
	if req.Kind == model.KindVerify {
		if parent.ChildBudget != 2 {
			return errConflict("KV-11", "verify requires parent child_budget == 2 (got %d)", parent.ChildBudget)
		}
		parent.ChildBudget = 1
		return nil
	}
	if parent.ChildBudget != 1 {
		return errConflict("KV-11", "tiebreak requires parent child_budget == 1 (got %d)", parent.ChildBudget)
	}
	v := findSettledVerifyForParent(all, parent)
	if v == nil || v.ClaimedBy == nil {
		return errConflict("KV-11", "tiebreak requires a settled verify for (%s, round %d)", parent.ID, parent.Round)
	}
	if !slices.Contains(req.ExcludeFamilies, *v.ClaimedBy) {
		return errConflict("KV-11", "tiebreak exclude_families must include verify author %q", *v.ClaimedBy)
	}
	parent.ChildBudget = 0
	return nil
}

func validateDelegateScopes(cfg model.Config, stmID model.StimulusID, req DelegateRequest, all []model.Handoff) error {
	for i := range req.WriteScope {
		if !req.WriteScope[i].Valid() {
			return errConflict("KV-10", "invalid write_scope entry")
		}
	}
	for i := range req.ReadScope {
		if !req.ReadScope[i].Valid() {
			return errConflict("KV-10", "invalid read_scope entry")
		}
	}
	if req.Kind == model.KindImplement && len(req.WriteScope) == 0 {
		return errConflict("KV-10", "implement handoff requires non-empty write_scope")
	}
	if req.Kind.IsReview() && !model.TestPathsContainScope(cfg.Verify.TestPaths, req.WriteScope) {
		return errConflict("KV-10", "review write_scope must be wholly contained within verify.test_paths")
	}
	return checkWriteDisjointness(stmID, req, all)
}

func checkWriteDisjointness(stmID model.StimulusID, req DelegateRequest, all []model.Handoff) error {
	for i := range all {
		peer := &all[i]
		if peer.Stm != stmID || !peer.Status.IsActive() {
			continue
		}
		if req.Kind.IsReview() && req.ParentID != nil && peer.ID == *req.ParentID {
			continue
		}
		if model.ScopesOverlap(req.WriteScope, peer.WriteScope) {
			return errConflict("KV-10", "write_scope overlaps active handoff %s", peer.ID)
		}
	}
	return nil
}

// Claim sweeps expired leases (committed regardless of claim outcome, KV-12/L4)
// and claims the highest-WSJF eligible ready handoff for actor (KV-12..KV-14).
func (b *Bus) Claim(ctx context.Context, actor model.FamilyID) (model.Handoff, error) {
	// Serialize setup of the same epoch across processes without blocking renewals.
	lock, err := b.store.acquireLock(ctx, "claim.lock", b.busLockWait, nil)
	if err != nil {
		return model.Handoff{}, err
	}
	defer releaseLock(lock)
	claimed, err := b.claimAttempt(ctx, actor)
	if errors.Is(err, errClaimChanged) {
		return b.claimAttempt(ctx, actor)
	}
	return claimed, err
}

var errClaimChanged = errConflict("KV-12", "claim selection changed during worktree creation")

// Retry only a displaced selection, never an attempt that reached commitClaim.
func (b *Bus) claimAttempt(ctx context.Context, actor model.FamilyID) (model.Handoff, error) {
	var candidate, claimed model.Handoff
	err := b.selectClaim(ctx, actor, func(_ *model.Bus, _ model.Config, _ []model.Handoff, h *model.Handoff) error {
		candidate = *h
		return nil
	})
	if err != nil {
		return claimed, err
	}
	branch := worktreeBranch(candidate.Stm, candidate.ID, candidate.ClaimEpoch+1)
	start := worktreeStart(candidate)
	if err := b.git.CreateWorktree(ctx, branch, start); err != nil {
		return claimed, err
	}
	committing := false
	err = b.selectClaim(ctx, actor, func(state *model.Bus, cfg model.Config, all []model.Handoff, h *model.Handoff) error {
		if h.ID != candidate.ID || h.ClaimEpoch != candidate.ClaimEpoch || worktreeStart(*h) != start {
			return errClaimChanged
		}
		committing = true // From here a failed commit may still be replayed.
		return b.commitClaim(state, cfg, actor, all, h, &claimed)
	})
	if !committing {
		if removeErr := b.git.RemoveWorktree(ctx, branch); removeErr == nil {
			_ = b.git.DeleteRef(ctx, targetRef(branch), start)
		}
	}
	return claimed, err
}

func worktreeStart(h model.Handoff) model.CommitHash {
	if h.DeliveredCommit != nil {
		return *h.DeliveredCommit
	}
	return h.BaseCommit
}

type claimSelection func(*model.Bus, model.Config, []model.Handoff, *model.Handoff) error

func (b *Bus) selectClaim(ctx context.Context, actor model.FamilyID, selectFn claimSelection) error {
	return b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return err
		}
		if _, ok := cfg.Families[actor]; !ok {
			return errForbidden("KV-12", "unregistered family %q", actor)
		}
		all, err := b.store.listHandoffs(false)
		if err != nil {
			return err
		}
		if err := b.sweepExpiredClaims(&state, cfg, all); err != nil {
			return err
		}
		if state.Mode == model.ModeIncident {
			return errConflict("KV-07", "cannot claim while bus.mode is incident")
		}
		if state.LastNowNs < state.DrainUntilNs {
			return errConflict("KV-16", "cannot claim during metastable drain window")
		}
		return b.claimBestReady(&state, cfg, actor, all, selectFn)
	})
}

func (b *Bus) claimBestReady(state *model.Bus, cfg model.Config, actor model.FamilyID, all []model.Handoff, selectFn claimSelection) error {
	stimuli, err := b.store.listStimuli()
	if err != nil {
		return err
	}
	activeStms := make(map[model.StimulusID]bool, len(stimuli))
	for i := range stimuli {
		if stimuli[i].Status == model.StimulusActive {
			activeStms[stimuli[i].ID] = true
		}
	}
	idx := selectBestReady(cfg, actor, all, activeStms, state.LastNowNs)
	if idx < 0 {
		return errNotFound("KV-12", "no eligible ready handoff for family %q", actor)
	}
	return selectFn(state, cfg, all, &all[idx])
}

func (b *Bus) commitClaim(state *model.Bus, cfg model.Config, actor model.FamilyID, all []model.Handoff, h, out *model.Handoff) error {
	now := state.LastNowNs
	h.Status = model.HandoffClaimed
	h.ClaimedBy = new(actor)
	h.ClaimEpoch++
	h.ClaimedAtNs = new(now)
	exp := min(now+h.ClaimTTLS*1e9, now+h.LeaseCapS*1e9)
	h.LeaseExpiresAtNs = new(exp)
	h.RenewCount = 0

	wip, famWIP := computeWIP(h.Stm, all)
	rank := slices.Index(baseEligible(cfg, h.Capability, h.Kind, h.ExcludeFamilies), actor)
	ev := b.newEvent(state, h, model.Event{
		Verb: model.VerbClaim, Actor: model.FamilyActor(actor), Stm: &h.Stm, FromStatus: evStatus(model.HandoffReady), ToStatus: evStatus(model.HandoffClaimed), StmWIP: &wip, FamilyWIP: famWIP,
	})
	ev.ClaimRank = new(rank)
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

func selectBestReady(
	cfg model.Config,
	actor model.FamilyID,
	all []model.Handoff,
	activeStms map[model.StimulusID]bool,
	nowNs int64,
) int {
	_, famWIP := computeWIP("", all)
	if famWIP[actor] >= cfg.Families[actor].MaxWIP {
		return -1
	}
	best := -1
	for i := range all {
		h := &all[i]
		if !isClaimableBy(cfg, actor, h, activeStms, nowNs) {
			continue
		}
		if best < 0 || betterCandidate(cfg, actor, h, &all[best]) {
			best = i
		}
	}
	return best
}

func isClaimableBy(
	cfg model.Config,
	actor model.FamilyID,
	h *model.Handoff,
	activeStms map[model.StimulusID]bool,
	nowNs int64,
) bool {
	if h.Status != model.HandoffReady || !activeStms[h.Stm] || nowNs < h.ReadyAfterNs {
		return false
	}
	if slices.Contains(h.TriedFamilies, actor) {
		return false
	}
	return slices.Contains(baseEligible(cfg, h.Capability, h.Kind, h.ExcludeFamilies), actor)
}

func betterCandidate(cfg model.Config, actor model.FamilyID, cand, best *model.Handoff) bool {
	if c := cand.Priority.CompareWSJF(best.Priority); c != 0 {
		return c > 0
	}
	candPref := cand.PreferFamily != nil && *cand.PreferFamily == actor
	bestPref := best.PreferFamily != nil && *best.PreferFamily == actor
	if candPref != bestPref {
		return candPref
	}
	cr := slices.Index(cfg.Ranked(cand.Capability, cand.Kind), actor)
	br := slices.Index(cfg.Ranked(best.Capability, best.Kind), actor)
	if cr != br {
		return cr < br
	}
	return cand.CreatedSeq < best.CreatedSeq
}

// Renew extends lease_expires_at_ns up to hard_deadline and limits.max_renewals (KV-13, KV-14).
func (b *Bus) Renew(ctx context.Context, id model.HandoffID, actor model.FamilyID, epoch model.ClaimEpoch) (model.Handoff, error) {
	var out model.Handoff
	err := b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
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
		return b.commitRenew(&state, cfg, &h, actor, &out)
	})
	return out, err
}

func (b *Bus) commitRenew(
	state *model.Bus,
	cfg model.Config,
	h *model.Handoff,
	actor model.FamilyID,
	out *model.Handoff,
) error {
	if h.ClaimedAtNs == nil {
		return errConflict("KV-14", "handoff %s missing claimed_at_ns", h.ID)
	}
	now := max(b.clock.NowNs(), state.LastNowNs)
	if h.LeaseExpiresAtNs == nil || now >= *h.LeaseExpiresAtNs {
		return errConflict("KV-14", "lease expired for %s", h.ID)
	}
	hardDeadline := *h.ClaimedAtNs + h.LeaseCapS*1e9
	if now >= hardDeadline || h.RenewCount >= cfg.Limits.MaxRenewals {
		return errConflict("KV-14", "lease renewal cap reached for %s (renew_count=%d)", h.ID, h.RenewCount)
	}
	exp := min(now+h.ClaimTTLS*1e9, hardDeadline)
	h.LeaseExpiresAtNs = new(exp)
	h.RenewCount++
	all, err := b.store.listHandoffs(false)
	if err != nil {
		return err
	}
	wip, famWIP := computeWIP(h.Stm, all)
	ev := b.newEvent(state, h, model.Event{
		Verb: model.VerbRenew, Actor: model.FamilyActor(actor), Stm: &h.Stm, FromStatus: evStatus(model.HandoffClaimed), ToStatus: evStatus(model.HandoffClaimed), StmWIP: &wip, FamilyWIP: famWIP,
	})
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

// DeliverRequest carries inputs to deliver (KV-13, KV-17, KV-09, KV-07).
type DeliverRequest struct {
	ID              model.HandoffID
	Actor           model.FamilyID
	Epoch           model.ClaimEpoch
	DeliveredCommit model.CommitHash
	Evidence        model.Evidence
	Verdict         *model.Verdict
	Findings        []model.Finding
}

// Deliver validates commit ancestry, scope containment, evidence floor, and verdict (KV-17).
func (b *Bus) Deliver(ctx context.Context, req DeliverRequest) (model.Handoff, error) {
	var out model.Handoff
	diff, prior, err := b.prepareDelivery(ctx, req)
	if err != nil {
		return out, err
	}
	err = b.withBusLock(ctx, func() error {
		state, err := b.store.loadBus()
		if err != nil {
			return err
		}
		cfg, err := b.loadConfig(ctx, state.TargetBranch)
		if err != nil {
			return err
		}
		h, err := b.store.loadHandoff(req.ID)
		if err != nil {
			return err
		}
		if err := requireHolderFence(h, req.Actor, req.Epoch); err != nil {
			return err
		}
		if err := checkDeliverScope(cfg, h, prior, diff); err != nil {
			return err
		}
		return b.commitDeliver(&state, cfg, &h, req, diff, &out)
	})
	if err == nil && out.Kind.IsReview() {
		// KV-03: prune review worktree outside bus.lock.
		b.pruneEpochs(ctx, out, "")
	}
	return out, err
}

func (b *Bus) deliveryDiff(ctx context.Context, h model.Handoff, delivered model.CommitHash) (DiffSummary, error) {
	prev := worktreeStart(h)
	ok, err := b.git.IsAncestor(ctx, prev, delivered)
	if err != nil {
		return DiffSummary{}, err
	}
	if !ok {
		return DiffSummary{}, errConflict("KV-17", "delivered_commit %s does not descend from %s", delivered, prev)
	}
	if prev != h.BaseCommit {
		ok, err := b.git.IsAncestor(ctx, h.BaseCommit, delivered)
		if err != nil {
			return DiffSummary{}, err
		}
		if !ok {
			return DiffSummary{}, errConflict("KV-17", "delivery must also descend from pinned base %s", h.BaseCommit)
		}
	}
	return b.git.Diff(ctx, h.BaseCommit, delivered)
}

func checkDeliverScope(cfg model.Config, h, prior model.Handoff, diff DiffSummary) error {
	if h.BaseCommit != prior.BaseCommit || worktreeStart(h) != worktreeStart(prior) {
		return errConflict("KV-17", "delivery base changed during diff")
	}
	if !model.ScopeContainsAllFiles(h.WriteScope, diff.TouchedWrite) {
		return errConflict("KV-17", "touched_write escapes write_scope relative to the pinned base")
	}
	if h.Kind.IsReview() && (!diff.AddedOnly || !model.TestPathsMatchAllFiles(cfg.Verify.TestPaths, diff.AllChangedFiles)) {
		return errConflict("KV-17", "review commit may only add files (status A) under verify.test_paths")
	}
	return nil
}

func (b *Bus) commitDeliver(
	state *model.Bus,
	cfg model.Config,
	h *model.Handoff,
	req DeliverRequest,
	diff DiffSummary,
	out *model.Handoff,
) error {
	overlapsRisk := model.ScopesOverlap(h.WriteScope, cfg.RiskPaths) || model.ScopeOverlapsAnyPath(cfg.RiskPaths, diff.TouchedWrite)
	minEv := cfg.MinEvidenceFor(h.Kind, h.Capability, overlapsRisk)
	if !req.Evidence.AtLeast(minEv) {
		return errConflict("KV-17", "evidence %+v below floor %+v", req.Evidence, minEv)
	}
	if err := validateFindings(req.Findings); err != nil {
		return errConflict("KV-07", "%v", err)
	}
	c := req.DeliveredCommit
	h.DeliveredCommit = &c
	h.TouchedWrite = slices.Clone(diff.TouchedWrite)
	h.TouchedRead = slices.Clone(diff.TouchedRead)
	h.SliceFiles = diff.SliceFiles
	h.SliceLOC = diff.SliceLOC
	h.HasBinary = diff.HasBinary
	h.Evidence = req.Evidence
	h.Verdict = req.Verdict
	h.Findings = slices.Clone(req.Findings)

	toStatus := model.HandoffDelivered
	if h.Kind.IsReview() {
		toStatus = model.HandoffSettled
	}
	h.Status = toStatus
	if err := b.updateGateOnDeliver(state, cfg, h, overlapsRisk); err != nil {
		return err
	}
	all, err := b.store.listHandoffs(false)
	if err != nil {
		return err
	}
	replaceInSlice(all, *h)
	wip, famWIP := computeWIP(h.Stm, all)
	ev := b.newEvent(state, h, model.Event{
		Verb: model.VerbDeliver, Actor: model.FamilyActor(req.Actor), Stm: &h.Stm, FromStatus: evStatus(model.HandoffClaimed), ToStatus: evStatus(toStatus), StmWIP: &wip, FamilyWIP: famWIP,
	})
	populateDeliveryEvent(&ev, h)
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

func (b *Bus) updateGateOnDeliver(state *model.Bus, cfg model.Config, h *model.Handoff, overlapsRisk bool) error {
	cur := state.Gates[h.Capability].V
	if h.Kind == model.KindImplement {
		in := model.GateInput{
			Mode:              state.Mode,
			Round:             h.Round,
			SliceLOC:          h.SliceLOC,
			HasBinary:         h.HasBinary,
			SliceFiles:        h.SliceFiles,
			TouchesKvasirTOML: model.TouchesKvasirConfig(h.WriteScope, h.TouchedWrite),
			OverlapsRiskPaths: overlapsRisk,
			Findings:          h.Findings,
		}
		fire, nextV, err := model.EvaluateImplementGate(cur, cfg.Gate, in)
		if err != nil {
			return err
		}
		h.RequiresVerify = fire
		state.Gates[h.Capability] = model.GateState{V: nextV}
		return nil
	}
	if h.Kind == model.KindVerify && h.Verdict != nil && *h.Verdict == model.VerdictReject {
		nextV, err := model.ApplyVerifyRejectGate(cur, h.Findings, cfg.Gate.Weights)
		if err != nil {
			return err
		}
		state.Gates[h.Capability] = model.GateState{V: nextV}
	}
	return nil
}

func populateDeliveryEvent(ev *model.Event, h *model.Handoff) {
	ev.ReadScope = slices.Clone(h.ReadScope)
	ev.WriteScope = slices.Clone(h.WriteScope)
	ev.TouchedRead = slices.Clone(h.TouchedRead)
	ev.TouchedWrite = slices.Clone(h.TouchedWrite)
	e := h.Evidence
	ev.Evidence = &e
	ev.Verdict = h.Verdict
	ev.SliceFiles = new(h.SliceFiles)
	ev.SliceLOC = new(h.SliceLOC)
	ev.HasBinary = h.HasBinary
	ev.Findings = slices.Clone(h.Findings)
	ev.OpenHighFindings = new(model.CountOpenHighFindings(h.Findings))
	ageS := (ev.TsNs - h.ReadySinceNs) / 1e9
	ev.BranchAgeS = new(max(ageS, 0))
}

func validateFindings(findings []model.Finding) error {
	for i := range findings {
		if err := findings[i].Validate(); err != nil {
			return err
		}
	}
	return nil
}

func validateDeliverVerdict(kind model.HandoffKind, v *model.Verdict) error {
	if kind == model.KindImplement {
		if v != nil {
			return errConflict("KV-17", "implement deliver must have verdict == null")
		}
		return nil
	}
	if v == nil || !v.Valid() {
		return errConflict("KV-17", "review deliver requires verdict approve or reject")
	}
	return nil
}

func requireHolderFence(h model.Handoff, actor model.FamilyID, epoch model.ClaimEpoch) error {
	if h.Status != model.HandoffClaimed {
		return errConflict("KV-13", "handoff %s is %s, not claimed", h.ID, h.Status)
	}
	if h.ClaimedBy == nil || *h.ClaimedBy != actor || h.ClaimEpoch != epoch {
		return errConflict("KV-13", "stale claim fence for %s (got actor=%q epoch=%d)", h.ID, actor, epoch)
	}
	return nil
}

func resolveLeaseBounds(limits model.LimitsConfig, ttl, leaseCap int64) (int64, int64, error) {
	if ttl == 0 {
		ttl = limits.DefaultClaimTTLS
	}
	if leaseCap == 0 {
		leaseCap = limits.LeaseCapS
	}
	if ttl < 1 || leaseCap < 1 || ttl > leaseCap || leaseCap > limits.LeaseCapS {
		return 0, 0, errConflict("KV-14", "invalid lease bounds ttl=%d cap=%d (limit=%d)", ttl, leaseCap, limits.LeaseCapS)
	}
	return ttl, leaseCap, nil
}

func baseEligible(cfg model.Config, capTag model.Capability, kind model.HandoffKind, exclude []model.FamilyID) []model.FamilyID {
	ranked := cfg.Ranked(capTag, kind)
	out := make([]model.FamilyID, 0, len(ranked))
	for _, f := range ranked {
		if !slices.Contains(exclude, f) {
			out = append(out, f)
		}
	}
	return out
}

func findByDedupeKey(all []model.Handoff, stm model.StimulusID, key model.DedupeKey) *model.Handoff {
	if key == "" {
		return nil
	}
	for i := range all {
		if all[i].Stm == stm && all[i].DedupeKey == key {
			return &all[i]
		}
	}
	return nil
}

func findHandoff(all []model.Handoff, id model.HandoffID) *model.Handoff {
	for i := range all {
		if all[i].ID == id {
			return &all[i]
		}
	}
	return nil
}

func findSettledVerifyForParent(all []model.Handoff, parent *model.Handoff) *model.Handoff {
	if parent.DeliveredCommit == nil {
		return nil
	}
	for i := range all {
		r := &all[i]
		if r.Kind == model.KindVerify && r.Status == model.HandoffSettled &&
			r.ParentID != nil && *r.ParentID == parent.ID &&
			r.Round == parent.Round && r.BaseCommit == *parent.DeliveredCommit {
			return r
		}
	}
	return nil
}

func (b *Bus) prepareDelivery(ctx context.Context, req DeliverRequest) (DiffSummary, model.Handoff, error) {
	var prior model.Handoff
	err := b.withBusLock(ctx, func() error {
		h, err := b.store.loadHandoff(req.ID)
		if err != nil {
			return err
		}
		if err := requireHolderFence(h, req.Actor, req.Epoch); err != nil {
			return err
		}
		prior = h
		return validateDeliverVerdict(h.Kind, req.Verdict)
	})
	if err != nil {
		return DiffSummary{}, prior, err
	}
	diff, err := b.deliveryDiff(ctx, prior, req.DeliveredCommit)
	return diff, prior, err
}
