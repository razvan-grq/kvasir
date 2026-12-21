package execution

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// Allowlisted adapter outcome codes recorded in execution outcome records.
// Free text, raw diagnostics, error strings, and prompts are never persisted.
const (
	ResultCompletedTransition     = "completed_transition"
	ResultIncompleteClaimed       = "incomplete_claimed"
	ResultIncompleteOwnerDecision = "incomplete_owner_decision"
	ResultOwnerError              = "owner_error"
	ResultOwnerExitOK             = "owner_exit_ok"
	ResultOwnerPostCheckFailed    = "owner_post_check_failed"
	ResultPostCheckFailed         = "post_check_failed"
	ResultProviderError           = "provider_error"
	ResultRunnerError             = "runner_error"
	ResultSessionLostRebuilding   = "session_lost_rebuilding"
)

// ErrOutcomeExists is returned when an outcome record for the same invocation
// and attempt already exists. Existing records are never overwritten.
var ErrOutcomeExists = errors.New("execution outcome already exists")

// Outcome holds the bounded, typed termination metadata persisted after an
// observed provider attempt ends. ExitCode is nil when unknown (never assumed
// to be zero). It carries no bus authority.
type Outcome struct {
	InvocationID string `json:"invocation_id"`
	Attempt      int    `json:"attempt"`
	FinishedAtNS int64  `json:"finished_at_ns"`
	Started      bool   `json:"started"`
	ExitCode     *int   `json:"exit_code"`
	SessionLost  bool   `json:"session_lost"`
	Result       string `json:"result"`
}

type outcomeRecord struct {
	SchemaVersion int `json:"schema_version"`
	Outcome
}

type outcomeV2Record struct {
	SchemaVersion int `json:"schema_version"`
	Outcome
	Usage Usage `json:"usage"`
}

// WriteOutcome durably publishes one immutable JSON outcome record at
// <repo>/.kvasir/executions/<invocation_id>-a<attempt>.outcome.json.
// A matching valid start record must already exist. Publication uses a flushed
// temp file and atomic hard link with mode 0600 (on Unix) so readers never see
// partial data and duplicate or concurrent writes never overwrite an existing
// record.
func WriteOutcome(repo string, o Outcome) error {
	if err := validateOutcome(repo, o); err != nil {
		return err
	}
	data, err := json.Marshal(outcomeRecord{SchemaVersion: schemaVersion, Outcome: o})
	if err != nil {
		return fmt.Errorf("marshal execution outcome: %w", err)
	}
	return writeOutcomeBytes(repo, o, data)
}

// WriteOutcomeWithUsage durably publishes one immutable versioned (schema_version=2)
// outcome record carrying typed usage observations alongside the validated v1
// Outcome base fields. Existing outcome records are never overwritten.
func WriteOutcomeWithUsage(repo string, o Outcome, u Usage) error {
	if err := validateOutcome(repo, o); err != nil {
		return err
	}
	if err := validateUsage(u); err != nil {
		return err
	}
	data, err := json.Marshal(outcomeV2Record{
		SchemaVersion: outcomeSchemaVersionV2,
		Outcome:       o,
		Usage:         u,
	})
	if err != nil {
		return fmt.Errorf("marshal execution outcome v2: %w", err)
	}
	return writeOutcomeBytes(repo, o, data)
}

// WriteOutcomeWithIdentity durably publishes one immutable versioned
// (schema_version=3) outcome record carrying typed ObservedIdentity
// observations and optional Usage (nil serialized as JSON null) alongside the
// validated v1 Outcome base fields. Existing outcome records are never
// overwritten.
func WriteOutcomeWithIdentity(repo string, o Outcome, u *Usage, id ObservedIdentity) error {
	if err := validateOutcome(repo, o); err != nil {
		return err
	}
	var usageCopy *Usage
	if u != nil {
		if err := validateUsage(*u); err != nil {
			return err
		}
		v := *u
		usageCopy = &v
	}
	if err := validateObservedIdentity(id); err != nil {
		return err
	}
	data, err := json.Marshal(outcomeV3Record{
		SchemaVersion:    outcomeSchemaVersionV3,
		Outcome:          o,
		Usage:            usageCopy,
		ObservedIdentity: id,
	})
	if err != nil {
		return fmt.Errorf("marshal execution outcome v3: %w", err)
	}
	return writeOutcomeBytes(repo, o, data)
}

func writeOutcomeBytes(repo string, o Outcome, data []byte) error {
	if err := checkRecordSize(data, "outcome"); err != nil {
		return err
	}
	finalName := outcomeFileName(o.InvocationID, o.Attempt)
	err := withExecutionsRoot(repo, false, func(execRoot *os.Root) error {
		if _, _, err := readAndValidateStart(execRoot, o.InvocationID, o.Attempt); err != nil {
			return err
		}
		return writeImmutableLocked(execRoot, finalName, data, ErrOutcomeExists, "outcome")
	})
	if isExecDirNotFound(err) {
		return fmt.Errorf("%w: %s: %w", ErrStartNotFound, startFileName(o.InvocationID, o.Attempt), err)
	}
	return err
}

func validateOutcome(repo string, o Outcome) error {
	if err := validateKey(repo, o.InvocationID, o.Attempt); err != nil {
		return err
	}
	return validateOutcomeFields(o)
}

func validateOutcomeFields(o Outcome) error {
	if !isValidUUIDv4(o.InvocationID) {
		return fmt.Errorf("invalid invocation_id %q: must be canonical lowercase UUID v4", o.InvocationID)
	}
	if o.Attempt < 1 {
		return fmt.Errorf("invalid attempt %d: must be positive", o.Attempt)
	}
	if o.FinishedAtNS <= 0 {
		return fmt.Errorf("invalid finished_at_ns %d: must be positive Unix nanoseconds", o.FinishedAtNS)
	}
	if err := validateExitCode(o.Started, o.ExitCode); err != nil {
		return err
	}
	if !isAllowedResult(o.Result) {
		return fmt.Errorf("invalid outcome result %q: not in allowlist", o.Result)
	}
	return nil
}

func validateExitCode(started bool, exitCode *int) error {
	if exitCode == nil {
		return nil
	}
	if !started {
		return errors.New("invalid exit_code: must be nil when started is false")
	}
	if *exitCode < 0 {
		return fmt.Errorf("invalid exit_code %d: must be non-negative or nil for unknown", *exitCode)
	}
	return nil
}

func isAllowedResult(r string) bool {
	switch r {
	case ResultCompletedTransition,
		ResultIncompleteClaimed,
		ResultIncompleteOwnerDecision,
		ResultOwnerError,
		ResultOwnerExitOK,
		ResultOwnerPostCheckFailed,
		ResultPostCheckFailed,
		ResultProviderError,
		ResultRunnerError,
		ResultSessionLostRebuilding:
		return true
	default:
		return false
	}
}

func isStartNotFound(err error) bool {
	return errors.Is(err, fs.ErrNotExist)
}
