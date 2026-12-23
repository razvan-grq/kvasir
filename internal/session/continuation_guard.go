package session

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
)

var (
	reInvocationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	reObjectID     = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// continuationTarget is the assignment as first observed. Later checks must
// see the identical handoff.
type continuationTarget struct {
	handoff model.Handoff
	dir     string
}

func refuseContinuation(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrContinuationRefused}, args...)...)
}

func (r ContinuationRequest) validate() error {
	for _, id := range []string{string(r.Stm), string(r.HandoffID), string(r.Family)} {
		if !isPlainSegment(id) {
			return refuseContinuation("invalid identifier %q", id)
		}
	}
	if r.Round < 1 || r.Epoch < 1 {
		return refuseContinuation("round and epoch must be positive")
	}
	if !reInvocationID.MatchString(r.PriorInvocationID) {
		return refuseContinuation("prior invocation must be a Kvasir execution UUID")
	}
	if !reObjectID.MatchString(string(r.Commit)) {
		return refuseContinuation("commit must be a full lowercase object ID")
	}
	if r.Validate == nil {
		return refuseContinuation("a validation callback is required")
	}
	return nil
}

// isPlainSegment matches the identifiers the context store accepts as one path
// segment.
func isPlainSegment(s string) bool {
	return s != "" && !strings.HasPrefix(s, ".") && !strings.ContainsAny(s, "/\\\x00")
}

// checkContinuation reads the live claim, its worktree, the one-shot record and
// the execution evidence. Anything missing or unreadable refuses.
func (a *WorkerAdapter) checkContinuation(ctx context.Context, req ContinuationRequest) (continuationTarget, error) {
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return continuationTarget{}, refuseContinuation("read bus state: %w", err)
	}
	h, err := continuableClaim(snap, req, time.Now().UnixNano())
	if err != nil {
		return continuationTarget{}, err
	}
	if err := ensureNotContinued(a.primaryRepo, h); err != nil {
		return continuationTarget{}, err
	}
	dir, err := canonicalWorktree(a.primaryRepo, h)
	if err != nil {
		return continuationTarget{}, err
	}
	if err := a.checkPriorEvidence(req, roleForKind(h.Kind)); err != nil {
		return continuationTarget{}, err
	}
	return continuationTarget{handoff: h, dir: dir}, nil
}

func (a *WorkerAdapter) confirmContinuation(ctx context.Context, req ContinuationRequest, first continuationTarget) error {
	now, err := a.checkContinuation(ctx, req)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(now.handoff, first.handoff) {
		return refuseContinuation("assignment %s changed during checks", req.HandoffID)
	}
	return nil
}

func continuableClaim(snap bus.Snapshot, req ContinuationRequest, nowNs int64) (model.Handoff, error) {
	// The same cruise/strict rule that gates owner turns: never during an incident.
	if !isActionableOwnerMode(snap.Bus.Mode) {
		return model.Handoff{}, refuseContinuation("bus mode %q", snap.Bus.Mode)
	}
	if stm, ok := findStimulus(snap.Stimuli, req.Stm); !ok || stm.Status != model.StimulusActive {
		return model.Handoff{}, refuseContinuation("stimulus %s is not active", req.Stm)
	}
	h, ok := findHandoffForStm(snap.Handoffs, req.Stm, req.HandoffID)
	if !ok || !h.Kind.Valid() || !isRequestedClaim(h, req) {
		return model.Handoff{}, refuseContinuation("%s is not claimed by %s at round %d epoch %d",
			req.HandoffID, req.Family, req.Round, req.Epoch)
	}
	// Like bus renewal, never read a clock behind the bus's last observation.
	if h.LeaseExpiresAtNs == nil || max(nowNs, snap.Bus.LastNowNs) >= *h.LeaseExpiresAtNs {
		return model.Handoff{}, refuseContinuation("lease expired for %s", req.HandoffID)
	}
	return h, nil
}

func isRequestedClaim(h model.Handoff, req ContinuationRequest) bool {
	return isSameLiveClaim(h, model.Handoff{Round: req.Round, ClaimEpoch: req.Epoch}, req.Family)
}

// canonicalWorktree requires the claim's own directory, not a link to another one.
func canonicalWorktree(primaryRepo string, h model.Handoff) (string, error) {
	dir := worktreeDir(primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	// Filesystem errors are dropped on purpose: they carry local paths.
	resolved, err := filepath.EvalSymlinks(dir)
	if err == nil && resolved == dir {
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			return dir, nil
		}
	}
	return "", refuseContinuation("worktree for %s is missing or is not its own directory", h.ID)
}

// checkPriorEvidence requires the named execution to belong to this assignment
// alone, to be the latest one for it and to have ended with the claim still held.
func (a *WorkerAdapter) checkPriorEvidence(req ContinuationRequest, role Role) error {
	all, err := execution.ListAttempts(a.primaryRepo)
	if err != nil {
		return refuseContinuation("read execution evidence: %w", err)
	}
	var prior, others []execution.Attempt
	for _, att := range all {
		// Match the named ID before the assignment: filtering by assignment
		// first would hide an attempt that contradicts it.
		switch named := att.Start.InvocationID == req.PriorInvocationID; {
		case named && !isForAssignment(att.Start, req):
			return refuseContinuation("execution %s records another assignment", req.PriorInvocationID)
		case named:
			prior = append(prior, att)
		case isForAssignment(att.Start, req):
			others = append(others, att)
		}
	}
	if len(prior) == 0 {
		return refuseContinuation("no execution %s for this assignment", req.PriorInvocationID)
	}
	slices.SortFunc(prior, func(x, y execution.Attempt) int { return cmp.Compare(x.Start.Attempt, y.Start.Attempt) })
	if !allFinishedBefore(others, prior[0].Start.StartedAtNS) {
		return refuseContinuation("execution %s is not unambiguously the latest", req.PriorInvocationID)
	}
	return a.checkPriorAttempts(prior, req, role)
}

func isForAssignment(s execution.Start, req ContinuationRequest) bool {
	return s.Stm == string(req.Stm) && s.HandoffID == string(req.HandoffID) &&
		s.Round == req.Round && s.Epoch == uint64(req.Epoch)
}

// hasOrderedTimes reports whether att ended no earlier than it started. The
// execution ledger validates each timestamp alone, so a record can say
// otherwise, and then neither time bounds the attempt.
func hasOrderedTimes(att execution.Attempt) bool {
	return att.Outcome != nil && att.Outcome.FinishedAtNS >= att.Start.StartedAtNS
}

func allFinishedBefore(attempts []execution.Attempt, startNs int64) bool {
	return !slices.ContainsFunc(attempts, func(att execution.Attempt) bool {
		return !hasOrderedTimes(att) || att.Start.StartedAtNS >= startNs || att.Outcome.FinishedAtNS > startNs
	})
}

// The adapter rebuilds a lost session at most once (see rebuildAttempt).
const maxChainAttempts = 2

// checkPriorAttempts accepts a complete chain: any earlier attempt ended in an
// authorized rebuild and the last one left the claim held. Each attempt must
// also end no earlier than it started and start no earlier than the previous
// one ended, which makes the first start the earliest time in the chain.
func (a *WorkerAdapter) checkPriorAttempts(prior []execution.Attempt, req ContinuationRequest, role Role) error {
	if len(prior) > maxChainAttempts {
		return refuseContinuation("execution %s records more than one rebuild", req.PriorInvocationID)
	}
	var endedNs int64
	for i, att := range prior {
		if att.Start.Attempt != i+1 || !a.isSameWorker(att, req.Family, role) {
			return refuseContinuation("execution %s is not this %s %s worker", req.PriorInvocationID, req.Family, role)
		}
		if !hasInterruptedResult(att, i == len(prior)-1) {
			return refuseContinuation("execution %s did not record an interrupted outcome", req.PriorInvocationID)
		}
		if att.Start.StartedAtNS < endedNs || !hasOrderedTimes(att) {
			return refuseContinuation("execution %s has overlapping or out-of-order attempts", req.PriorInvocationID)
		}
		endedNs = att.Outcome.FinishedAtNS
	}
	return nil
}

// isSameWorker matches the actor, role and the harness that actually launched.
func (a *WorkerAdapter) isSameWorker(att execution.Attempt, family model.FamilyID, role Role) bool {
	harness := launchHarness(a.provider.Name())
	return att.Start.Family == string(family) && att.Start.Role == string(role) &&
		harness != execution.HarnessUnknown &&
		att.LaunchIdentity != nil && att.LaunchIdentity.Harness == harness
}

// Every attempt must have started a provider. A rebuild is recorded only for a
// started provider that lost its session. A final attempt that never started
// does not count: the adapter that recorded it is about to release that claim.
func hasInterruptedResult(att execution.Attempt, final bool) bool {
	switch {
	case att.Outcome == nil || !att.Outcome.Started:
		return false
	case !final:
		return att.Outcome.SessionLost && att.Outcome.Result == execution.ResultSessionLostRebuilding
	default:
		return att.Outcome.Result == execution.ResultIncompleteClaimed ||
			att.Outcome.Result == execution.ResultProviderError
	}
}

// checkSessionIdle applies the admission rule early, before the guard runs or
// capacity is taken. acquireIdle applies it again when it takes the session.
func (a *WorkerAdapter) checkSessionIdle(req ContinuationRequest, role Role) error {
	entries, err := a.registry.List()
	if err != nil {
		return refuseContinuation("read session registry: %w", err)
	}
	key := Key(a.primaryRepo, req.Family, req.Stm, role, req.HandoffID)
	i := slices.IndexFunc(entries, func(e Entry) bool { return e.Key == key })
	if i < 0 {
		return nil
	}
	return a.registry.admitContinuation(entries[i], a.provider.Name())
}

// admitContinuation is stricter than Acquire, which takes over any entry
// without a live process.
func (r *Registry) admitContinuation(e Entry, provider string) error {
	switch {
	case r.entryHasLiveProcess(e):
		return fmt.Errorf("%w: %s (active_pid=%d, child_pid=%d)", ErrSessionBusy, e.LogicalName, e.ActivePID, e.ChildPID)
	case e.InvocationID != "":
		return refuseContinuation("session %s has an unreleased invocation", e.LogicalName)
	case e.Provider != provider:
		return refuseContinuation("session %s belongs to provider %q", e.LogicalName, e.Provider)
	default:
		return nil
	}
}

// acquireIdle is Acquire for a continuation: the same token, PID, slot and
// stored provider ID handling, with admitContinuation run under the registry
// lock that also writes the entry. A refusal leaves the registry unchanged.
// meta.Key is required.
func (r *Registry) acquireIdle(meta Entry) (Entry, error) {
	tok, err := newUUIDv4()
	if err != nil {
		return Entry{}, err
	}
	var out Entry
	err = r.withRegistryLock(func(entries map[string]Entry) error {
		if cur, exists := entries[meta.Key]; exists {
			if err := r.admitContinuation(cur, meta.Provider); err != nil {
				return err
			}
			meta.ProviderSessionID = cur.resumableID(meta.Launch)
		}
		now := time.Now().UTC().UnixNano()
		meta.RepoPath = r.repoPath
		meta.InvocationID = tok
		meta.ActivePID = r.pidFn()
		meta.ChildPID = 0
		meta.ActiveStartedNs = now
		meta.UpdatedAtNs = now
		entries[meta.Key] = meta
		out = meta
		return nil
	})
	return out, err
}
