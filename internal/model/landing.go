package model

// IntegrationHead is one read of a stimulus's integration ref. Err is set if the read failed.
type IntegrationHead struct {
	Commit CommitHash
	Err    error
}

// LandState says what an integration head allows the owner to do next (KV-19.2).
type LandState int

// Land states. The zero value allows neither a land nor a claim that one failed.
const (
	LandHeadUnverified LandState = iota // Unreadable, or not a commit recorded on the stimulus.
	LandEligible
	LandFailed
)

// LandState compares head with the recorded commits. A red land leaves TestedCommit at the
// last green head and moves only the integration ref, so FailedLandCommit is current only
// while it is that ref's head.
func (s Stimulus) LandState(head IntegrationHead) LandState {
	switch {
	case head.Err != nil:
		return LandHeadUnverified
	case s.FailedLandCommit != nil && *s.FailedLandCommit == head.Commit:
		return LandFailed
	case s.TestedCommit == head.Commit:
		return LandEligible
	default:
		return LandHeadUnverified
	}
}

// ReadyToLand reports whether stm has a settled implementation and no active handoff.
func ReadyToLand(stm StimulusID, all []Handoff) bool {
	hasSettledImpl := false
	for i := range all {
		h := &all[i]
		if h.Stm != stm {
			continue
		}
		if h.Status.IsActive() {
			return false
		}
		if h.Kind == KindImplement && h.Status == HandoffSettled {
			hasSettledImpl = true
		}
	}
	return hasSettledImpl
}
