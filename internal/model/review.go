package model

// HasActiveReview reports whether any review handoff for (impl.ID, impl.Round)
// is currently in ready or claimed status (§4.1 land/rework guard, KV-19).
func HasActiveReview(impl Handoff, candidates []Handoff) bool {
	for i := range candidates {
		r := &candidates[i]
		if isMatchingRoundReview(impl, r) && (r.Status == HandoffReady || r.Status == HandoffClaimed) {
			return true
		}
	}
	return false
}

// ReviewGateSatisfied evaluates KV-18 on delivered implement handoff impl:
//   - When !impl.RequiresVerify: settled reviews do not gate landing impl regardless of verdict (L5).
//   - When impl.RequiresVerify: requires a settled governing review r (the settled tiebreak if one
//     exists for (impl.ID, impl.Round, impl.DeliveredCommit), else the settled verify — falling back
//     to settled verify if tiebreak terminated in dlq) with r.Verdict == "approve",
//     and NOT (verify rejected with fidelity >= "reproduced" while tiebreak approved with a lower fidelity).
//   - When impl.Complex: the settled verify alone is not enough. The tiebreak must have settled too.
func ReviewGateSatisfied(impl Handoff, candidates []Handoff) bool {
	if !impl.RequiresVerify {
		return true
	}
	if impl.DeliveredCommit == nil {
		return false
	}
	verify, tiebreak := findSettledReviews(impl, candidates)
	if impl.Complex && tiebreak == nil {
		return false
	}
	return isReviewApproved(verify, tiebreak)
}

// ApprovingReviewCommits returns the non-null delivered_commit hashes of all settled approving
// reviews (verify and/or tiebreak) for (impl.ID, impl.Round, impl.DeliveredCommit) in deterministic
// verify-then-tiebreak order (KV-19.1).
func ApprovingReviewCommits(impl Handoff, candidates []Handoff) []CommitHash {
	if impl.DeliveredCommit == nil {
		return nil
	}
	verify, tiebreak := findSettledReviews(impl, candidates)
	var out []CommitHash
	if isApprovedWithCommit(verify) {
		out = append(out, *verify.DeliveredCommit)
	}
	if isApprovedWithCommit(tiebreak) && (len(out) == 0 || out[0] != *tiebreak.DeliveredCommit) {
		out = append(out, *tiebreak.DeliveredCommit)
	}
	return out
}

// RejectingReproducerCommit computes h.reproducer_commit on rework(impl) under KV-18:
// when the review gate is unsatisfied after a settled review for (impl.ID, impl.Round, impl.DeliveredCommit),
// returns the governing rejecting review's delivered_commit when its touched_write is non-empty (else nil).
// When both verify and tiebreak reject, tiebreak takes precedence.
func RejectingReproducerCommit(impl Handoff, candidates []Handoff) *CommitHash {
	if impl.DeliveredCommit == nil {
		return nil
	}
	verify, tiebreak := findSettledReviews(impl, candidates)
	if verify == nil && tiebreak == nil {
		return nil
	}
	if isReviewApproved(verify, tiebreak) {
		return nil
	}
	rej := selectRejectingReview(verify, tiebreak)
	if rej == nil || len(rej.TouchedWrite) == 0 || rej.DeliveredCommit == nil {
		return nil
	}
	c := *rej.DeliveredCommit
	return &c
}

func isMatchingRoundReview(impl Handoff, r *Handoff) bool {
	if !r.Kind.IsReview() || r.ParentID == nil {
		return false
	}
	return *r.ParentID == impl.ID && r.Round == impl.Round
}

// GoverningReview returns the settled tiebreak or, failing that, the
// settled verify for this delivery. Optional reviews are informational.
func GoverningReview(impl Handoff, candidates []Handoff) *Handoff {
	verify, tiebreak := findSettledReviews(impl, candidates)
	if tiebreak != nil {
		return tiebreak
	}
	return verify
}

func findSettledReviews(impl Handoff, candidates []Handoff) (verify, tiebreak *Handoff) {
	for i := range candidates {
		r := &candidates[i]
		if !isSettledCommitReview(impl, r) {
			continue
		}
		switch r.Kind {
		case KindVerify:
			verify = r
		case KindTiebreak:
			tiebreak = r
		case KindImplement:
		}
	}
	return verify, tiebreak
}

func isSettledCommitReview(impl Handoff, r *Handoff) bool {
	if r.Status != HandoffSettled || !isMatchingRoundReview(impl, r) {
		return false
	}
	return impl.DeliveredCommit != nil && r.BaseCommit == *impl.DeliveredCommit
}

func isWeakTiebreakOverridden(verify, tiebreak *Handoff) bool {
	if verify == nil || tiebreak == nil {
		return false
	}
	if verify.Verdict == nil || *verify.Verdict != VerdictReject {
		return false
	}
	return verify.Evidence.Fidelity.Rank() >= FidelityReproduced.Rank() &&
		tiebreak.Evidence.Fidelity.Rank() < FidelityReproduced.Rank()
}

func isApprovedWithCommit(r *Handoff) bool {
	return r != nil && r.Verdict != nil && *r.Verdict == VerdictApprove && r.DeliveredCommit != nil
}

func isReviewApproved(verify, tiebreak *Handoff) bool {
	governing := verify
	if tiebreak != nil {
		governing = tiebreak
	}
	if governing == nil || governing.Verdict == nil || *governing.Verdict != VerdictApprove {
		return false
	}
	return !isWeakTiebreakOverridden(verify, tiebreak)
}

func selectRejectingReview(verify, tiebreak *Handoff) *Handoff {
	if tiebreak != nil && tiebreak.Verdict != nil && *tiebreak.Verdict == VerdictReject {
		return tiebreak
	}
	if verify != nil && verify.Verdict != nil && *verify.Verdict == VerdictReject {
		return verify
	}
	return nil
}
