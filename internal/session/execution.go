package session

import (
	"errors"
	"fmt"
	"os/exec"

	"github.com/razvan-grq/kvasir/internal/execution"
	"github.com/razvan-grq/kvasir/internal/model"
)

// assignment names the handoff that the run works on or decides about.
func (run *attemptRun) assignment() (model.HandoffID, int, model.ClaimEpoch) {
	if run.assigned != nil {
		return run.entry.HandoffID, run.assigned.Round, run.assigned.ClaimEpoch
	}
	if run.decision != nil {
		return run.decision.wake.HandoffID, run.decision.wake.Round, run.decision.wake.Epoch
	}
	return run.entry.HandoffID, 0, run.entry.Epoch
}

func buildExecutionStart(run *attemptRun) execution.Start {
	entry := run.entry
	handoffID, round, epoch := run.assignment()
	return execution.Start{
		InvocationID:   entry.InvocationID,
		Attempt:        run.attempt,
		StartedAtNS:    run.startAt.UTC().UnixNano(),
		Family:         string(entry.Family),
		Role:           string(entry.Role),
		Stm:            string(entry.Stm),
		HandoffID:      string(handoffID),
		Round:          round,
		Epoch:          uint64(epoch),
		RequestedModel: execution.PublicLaunchLabel(entry.Launch.Model),
		Effort:         execution.PublicLaunchLabel(entry.Launch.Effort),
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

func (a *WorkerAdapter) persistExecutionStart(run *attemptRun, prompt string) error {
	s := buildExecutionStart(run)
	rev := captureInstructionRevisions(run.dir, prompt)
	identity := execution.LaunchIdentity{
		Harness:        launchHarness(a.provider.Name()),
		Executor:       "local",
		SessionMode:    launchMode(run),
		PromptSHA256:   identityField(rev.PromptSHA256),
		AgentsMDSHA256: identityField(rev.AgentsSHA256),
		GuideMDSHA256:  identityField(rev.GuideSHA256),
	}
	if err := execution.WriteStartWithIdentity(a.primaryRepo, s, identity); err != nil {
		return fmt.Errorf("persist execution start for %s attempt %d: %w", run.entry.LogicalName, run.attempt, err)
	}
	return nil
}

func (a *WorkerAdapter) persistExecutionOutcome(run *attemptRun, result string) {
	o := execution.Outcome{
		InvocationID: run.entry.InvocationID,
		Attempt:      run.attempt,
		FinishedAtNS: run.finishAt.UTC().UnixNano(),
		Started:      run.res.Started,
		ExitCode:     exitCodeForResult(run.res),
		SessionLost:  run.lost,
		Result:       result,
	}
	if err := a.writeExecutionOutcome(o, run.res.Stdout, run.entry.ProviderSessionID != ""); err != nil {
		_, _ = fmt.Fprintf(a.logger, "session: failed to write execution outcome for %s attempt %d: %v\n",
			run.entry.LogicalName, run.attempt, err)
	}
}

func (a *WorkerAdapter) writeExecutionOutcome(o execution.Outcome, stdout []byte, resumed bool) error {
	if !o.Started {
		return execution.WriteOutcome(a.primaryRepo, o)
	}
	provider := a.provider.Name()
	usage := extractExecutionUsage(provider, stdout, resumed)
	observed := extractServedIdentity(provider, stdout)
	if observed != (servedIdentity{}) {
		return execution.WriteOutcomeWithIdentity(a.primaryRepo, o, usage, execution.ObservedIdentity{
			ServedModel:         identityField(observed.ServedModel),
			ServedModelRevision: identityField(observed.ModelRevision),
			InferenceProvider:   identityField(observed.InferenceProvider),
		})
	}
	if usage != nil {
		return execution.WriteOutcomeWithUsage(a.primaryRepo, o, *usage)
	}
	return execution.WriteOutcome(a.primaryRepo, o)
}

// The selected adapter describes the harness, even when the bus actor
// has a different name. It cannot establish the inference provider.
func launchHarness(adapter string) execution.Harness {
	switch adapter {
	case "claude":
		return execution.HarnessClaude
	case "codex":
		return execution.HarnessCodex
	case "gemini":
		return execution.HarnessAgy
	default:
		return execution.HarnessUnknown
	}
}

func launchMode(run *attemptRun) execution.SessionMode {
	switch {
	case run.rebuilt:
		return execution.SessionModeRebuilt
	case run.entry.ProviderSessionID != "":
		return execution.SessionModeResumed
	default:
		return execution.SessionModeFresh
	}
}

func identityField(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
