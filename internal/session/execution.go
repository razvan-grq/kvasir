package session

import (
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
)

func attemptTuple(entry Entry, assigned *model.Handoff, decision *ownerDecision) (model.HandoffID, int, model.ClaimEpoch) {
	if assigned != nil {
		return entry.HandoffID, assigned.Round, assigned.ClaimEpoch
	}
	if decision != nil {
		return decision.wake.HandoffID, decision.wake.Round, decision.wake.Epoch
	}
	return entry.HandoffID, 0, entry.Epoch
}

func buildExecutionStart(
	entry Entry,
	assigned *model.Handoff,
	decision *ownerDecision,
	attempt int,
	startedAt time.Time,
) execution.Start {
	handoffID, round, epoch := attemptTuple(entry, assigned, decision)
	return execution.Start{
		InvocationID:   entry.InvocationID,
		Attempt:        attempt,
		StartedAtNS:    startedAt.UTC().UnixNano(),
		Family:         string(entry.Family),
		Role:           string(entry.Role),
		Stm:            string(entry.Stm),
		HandoffID:      string(handoffID),
		Round:          round,
		Epoch:          uint64(epoch),
		RequestedModel: entry.Launch.Model,
		Effort:         entry.Launch.Effort,
	}
}

// exitCodeForResult returns the observed OS exit code when known, or nil when
// unknown (process did not start, non-ExitError, or signal termination where
// ProcessState.ExitCode returns -1). Never defaults unknown to zero.
func exitCodeForResult(res ExecResult) *int {
	if !res.Started {
		return nil
	}
	if res.Err == nil {
		zero := 0
		return &zero
	}
	var exitErr *exec.ExitError
	if !errors.As(res.Err, &exitErr) {
		return nil
	}
	code := exitErr.ExitCode()
	if code < 0 {
		return nil
	}
	return &code
}

func (a *WorkerAdapter) persistExecutionStart(
	entry Entry,
	assigned *model.Handoff,
	decision *ownerDecision,
	attempt int,
	startedAt time.Time,
) error {
	s := buildExecutionStart(entry, assigned, decision, attempt, startedAt)
	if err := execution.WriteStart(a.primaryRepo, s); err != nil {
		return fmt.Errorf("persist execution start for %s attempt %d: %w", entry.LogicalName, attempt, err)
	}
	return nil
}

func (a *WorkerAdapter) persistExecutionOutcome(
	entry Entry,
	attempt int,
	finishedAt time.Time,
	res ExecResult,
	sessionLost bool,
	result string,
) {
	o := execution.Outcome{
		InvocationID: entry.InvocationID,
		Attempt:      attempt,
		FinishedAtNS: finishedAt.UTC().UnixNano(),
		Started:      res.Started,
		ExitCode:     exitCodeForResult(res),
		SessionLost:  sessionLost,
		Result:       result,
	}
	var usage *execution.Usage
	if res.Started {
		usage = extractExecutionUsage(a.provider.Name(), res.Stdout, entry.ProviderSessionID != "")
	}
	if err := writeExecutionOutcome(a.primaryRepo, o, usage); err != nil {
		_, _ = fmt.Fprintf(a.logger, "session: failed to write execution outcome for %s attempt %d: %v\n",
			entry.LogicalName, attempt, err)
	}
}

func writeExecutionOutcome(repo string, o execution.Outcome, usage *execution.Usage) error {
	if usage != nil {
		return execution.WriteOutcomeWithUsage(repo, o, *usage)
	}
	return execution.WriteOutcome(repo, o)
}
