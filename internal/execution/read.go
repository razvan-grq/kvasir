package execution

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

const maxRecordBytes = 1 << 20

// Attempt pairs an immutable start record with its optional outcome record,
// optional v2/v3 usage observations, optional v2 launch identity observations,
// and optional v3 observed identity observations. A nil Outcome indicates
// unknown completion (for example, an in-flight or interrupted attempt whose
// outcome was never persisted). A nil Usage with a non-nil Outcome indicates a
// v1 outcome record or a v3 outcome record with null usage. A nil
// LaunchIdentity indicates a v1 start record. A nil ObservedIdentity indicates
// an absent, v1, or v2 outcome record.
type Attempt struct {
	Start            Start
	Outcome          *Outcome
	Usage            *Usage
	LaunchIdentity   *LaunchIdentity
	ObservedIdentity *ObservedIdentity
}

// Complete reports whether an outcome record exists for this attempt.
func (a Attempt) Complete() bool {
	return a.Outcome != nil
}

// ReadAttempt reads the immutable start record and optional outcome record for
// (invocationID, attempt) under <repo>/.kvasir/executions/.
// A missing outcome file alone yields Outcome == nil and a nil error.
// Invalid keys, missing or broken start records, unsupported schema versions,
// malformed outcome records, path/key mismatches, and symlink escapes return
// an error.
func ReadAttempt(repo, invocationID string, attempt int) (Attempt, error) {
	if err := validateKey(repo, invocationID, attempt); err != nil {
		return Attempt{}, err
	}
	var out Attempt
	err := withExecutionsRoot(repo, false, func(execRoot *os.Root) error {
		start, launch, err := readAndValidateStart(execRoot, invocationID, attempt)
		if err != nil {
			return err
		}
		outcome, usage, observed, err := readOptionalOutcome(execRoot, invocationID, attempt)
		if err != nil {
			return err
		}
		out = Attempt{
			Start:            start,
			Outcome:          outcome,
			Usage:            usage,
			LaunchIdentity:   launch,
			ObservedIdentity: observed,
		}
		return nil
	})
	if err != nil {
		if isExecDirNotFound(err) {
			return Attempt{}, fmt.Errorf("%w: %s: %w", ErrStartNotFound, startFileName(invocationID, attempt), err)
		}
		return Attempt{}, err
	}
	return out, nil
}

func isExecDirNotFound(err error) bool {
	return errors.Is(err, errExecutionsDirMissing)
}

func readAndValidateStart(execRoot *os.Root, invocationID string, attempt int) (Start, *LaunchIdentity, error) {
	name := startFileName(invocationID, attempt)
	data, err := readRegularFile(execRoot, name, "start")
	if err != nil {
		if isStartNotFound(err) {
			return Start{}, nil, fmt.Errorf("%w: %s: %w", ErrStartNotFound, name, err)
		}
		return Start{}, nil, err
	}
	start, launch, err := decodeStartRecord(data, name)
	if err != nil {
		return Start{}, nil, err
	}
	if err := validateStartFields(start); err != nil {
		return Start{}, nil, fmt.Errorf("invalid start record %s: %w", name, err)
	}
	if start.InvocationID != invocationID || start.Attempt != attempt {
		return Start{}, nil, fmt.Errorf("start record %s key mismatch: got (%s, %d)", name, start.InvocationID, start.Attempt)
	}
	if launch != nil {
		if err := validateLaunchIdentity(*launch); err != nil {
			return Start{}, nil, fmt.Errorf("invalid start launch_identity in %s: %w", name, err)
		}
	}
	return start, launch, nil
}

func readOptionalOutcome(execRoot *os.Root, invocationID string, attempt int) (*Outcome, *Usage, *ObservedIdentity, error) {
	name := outcomeFileName(invocationID, attempt)
	data, err := readRegularFile(execRoot, name, "outcome")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil, nil
		}
		return nil, nil, nil, err
	}
	outcome, usage, observed, err := decodeOutcomeRecord(data, name)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := validateOutcomeAndExtensions(outcome, usage, observed, invocationID, attempt, name); err != nil {
		return nil, nil, nil, err
	}
	return &outcome, usage, observed, nil
}

func validateOutcomeAndExtensions(
	outcome Outcome,
	usage *Usage,
	observed *ObservedIdentity,
	invocationID string,
	attempt int,
	name string,
) error {
	if err := validateOutcomeFields(outcome); err != nil {
		return fmt.Errorf("invalid outcome record %s: %w", name, err)
	}
	if outcome.InvocationID != invocationID || outcome.Attempt != attempt {
		return fmt.Errorf("outcome record %s key mismatch: got (%s, %d)", name, outcome.InvocationID, outcome.Attempt)
	}
	if usage != nil {
		if err := validateUsage(*usage); err != nil {
			return fmt.Errorf("invalid outcome usage in %s: %w", name, err)
		}
	}
	if observed != nil {
		if err := validateObservedIdentity(*observed); err != nil {
			return fmt.Errorf("invalid outcome observed_identity in %s: %w", name, err)
		}
	}
	return nil
}

func readRegularFile(execRoot *os.Root, name, kind string) ([]byte, error) {
	info, err := execRoot.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("stat %s record %s: %w", kind, name, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s record %s must not be a symlink", kind, name)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s record %s is not a regular file", kind, name)
	}
	return readOpenedRegular(execRoot, name, kind)
}

func readOpenedRegular(execRoot *os.Root, name, kind string) ([]byte, error) {
	f, err := execRoot.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open %s record %s: %w", kind, name, err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat open %s record %s: %w", kind, name, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s record %s is not a regular file", kind, name)
	}
	if info.Size() > maxRecordBytes {
		return nil, fmt.Errorf("%s record %s exceeds max size %d bytes", kind, name, maxRecordBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s record %s: %w", kind, name, err)
	}
	if len(data) > maxRecordBytes {
		return nil, fmt.Errorf("%s record %s exceeds max size %d bytes", kind, name, maxRecordBytes)
	}
	return data, nil
}

func decodeSingleObjectMembers(data []byte, name, kind string) (map[string]jsontext.Value, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	v, err := dec.ReadValue()
	if err != nil || v.Kind() != '{' {
		return nil, fmt.Errorf("malformed %s record %s: expected JSON object", kind, name)
	}
	if _, err := dec.ReadValue(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("malformed %s record %s: trailing data after JSON object", kind, name)
	}
	var members map[string]jsontext.Value
	if err := json.Unmarshal(data, &members); err != nil {
		return nil, fmt.Errorf("malformed %s record %s: %w", kind, name, err)
	}
	return members, nil
}

func decodeStartRecord(data []byte, name string) (Start, *LaunchIdentity, error) {
	members, err := decodeSingleObjectMembers(data, name, "start")
	if err != nil {
		return Start{}, nil, err
	}
	ver, err := readSchemaVersion(members, name, "start")
	if err != nil {
		return Start{}, nil, err
	}
	switch ver {
	case schemaVersion:
		return decodeStartV1(data, members, name)
	case startSchemaVersionV2:
		return decodeStartV2(data, members, name)
	default:
		return Start{}, nil, fmt.Errorf("unsupported start schema_version %d in %s", ver, name)
	}
}

func startMemberKinds() map[string]jsontext.Kind {
	return map[string]jsontext.Kind{
		"schema_version": '0', "invocation_id": '"', "attempt": '0', "started_at_ns": '0',
		"family": '"', "role": '"', "stm": '"', "handoff_id": '"', "round": '0', "epoch": '0',
		"requested_model": '"', "effort": '"',
	}
}

func decodeStartV1(data []byte, members map[string]jsontext.Value, name string) (Start, *LaunchIdentity, error) {
	if err := checkExactKinds(members, startMemberKinds(), name, "start"); err != nil {
		return Start{}, nil, err
	}
	var rec startRecord
	if err := json.Unmarshal(data, &rec, json.RejectUnknownMembers(true)); err != nil {
		return Start{}, nil, fmt.Errorf("malformed start record %s: %w", name, err)
	}
	return rec.Start, nil, nil
}

func decodeStartV2(data []byte, members map[string]jsontext.Value, name string) (Start, *LaunchIdentity, error) {
	want := startMemberKinds()
	want["launch_identity"] = '{'
	if err := checkExactKinds(members, want, name, "start"); err != nil {
		return Start{}, nil, err
	}
	if err := checkLaunchIdentityRawMembers(members["launch_identity"], name); err != nil {
		return Start{}, nil, err
	}
	var rec startV2Record
	if err := json.Unmarshal(data, &rec, json.RejectUnknownMembers(true)); err != nil {
		return Start{}, nil, fmt.Errorf("malformed start record %s: %w", name, err)
	}
	launch := rec.LaunchIdentity
	return rec.Start, &launch, nil
}

func decodeOutcomeRecord(data []byte, name string) (Outcome, *Usage, *ObservedIdentity, error) {
	members, err := decodeSingleObjectMembers(data, name, "outcome")
	if err != nil {
		return Outcome{}, nil, nil, err
	}
	ver, err := readSchemaVersion(members, name, "outcome")
	if err != nil {
		return Outcome{}, nil, nil, err
	}
	switch ver {
	case schemaVersion:
		return decodeOutcomeV1(data, members, name)
	case outcomeSchemaVersionV2:
		return decodeOutcomeV2(data, members, name)
	case outcomeSchemaVersionV3:
		return decodeOutcomeV3(data, members, name)
	default:
		return Outcome{}, nil, nil, fmt.Errorf("unsupported outcome schema_version %d in %s", ver, name)
	}
}

func readSchemaVersion(members map[string]jsontext.Value, name, kind string) (int, error) {
	raw, ok := members["schema_version"]
	if !ok || raw.Kind() != '0' {
		return 0, fmt.Errorf("malformed %s record %s: invalid or missing field \"schema_version\"", kind, name)
	}
	var ver int
	if err := json.Unmarshal(raw, &ver); err != nil {
		return 0, fmt.Errorf("malformed %s record %s: invalid schema_version: %w", kind, name, err)
	}
	return ver, nil
}

func decodeOutcomeV1(data []byte, members map[string]jsontext.Value, name string) (Outcome, *Usage, *ObservedIdentity, error) {
	if err := checkOutcomeMemberKinds(members, name, 8); err != nil {
		return Outcome{}, nil, nil, err
	}
	var rec outcomeRecord
	if err := json.Unmarshal(data, &rec, json.RejectUnknownMembers(true)); err != nil {
		return Outcome{}, nil, nil, fmt.Errorf("malformed outcome record %s: %w", name, err)
	}
	return rec.Outcome, nil, nil, nil
}

func decodeOutcomeV2(data []byte, members map[string]jsontext.Value, name string) (Outcome, *Usage, *ObservedIdentity, error) {
	if err := checkOutcomeMemberKinds(members, name, 9); err != nil {
		return Outcome{}, nil, nil, err
	}
	rawUsage, ok := members["usage"]
	if !ok || rawUsage.Kind() != '{' {
		return Outcome{}, nil, nil, fmt.Errorf("malformed outcome record %s: invalid or missing object \"usage\"", name)
	}
	if err := checkUsageRawMembers(rawUsage, name); err != nil {
		return Outcome{}, nil, nil, err
	}
	var rec outcomeV2Record
	if err := json.Unmarshal(data, &rec, json.RejectUnknownMembers(true)); err != nil {
		return Outcome{}, nil, nil, fmt.Errorf("malformed outcome record %s: %w", name, err)
	}
	u := rec.Usage
	return rec.Outcome, &u, nil, nil
}

func decodeOutcomeV3(data []byte, members map[string]jsontext.Value, name string) (Outcome, *Usage, *ObservedIdentity, error) {
	if err := checkOutcomeMemberKinds(members, name, 10); err != nil {
		return Outcome{}, nil, nil, err
	}
	if err := checkOptionalUsageMember(members, name); err != nil {
		return Outcome{}, nil, nil, err
	}
	if err := checkObservedIdentityMember(members, name); err != nil {
		return Outcome{}, nil, nil, err
	}
	var rec outcomeV3Record
	if err := json.Unmarshal(data, &rec, json.RejectUnknownMembers(true)); err != nil {
		return Outcome{}, nil, nil, fmt.Errorf("malformed outcome record %s: %w", name, err)
	}
	obs := rec.ObservedIdentity
	return rec.Outcome, rec.Usage, &obs, nil
}

func checkOptionalUsageMember(members map[string]jsontext.Value, name string) error {
	rawUsage, ok := members["usage"]
	if !ok || (rawUsage.Kind() != '{' && rawUsage.Kind() != 'n') {
		return fmt.Errorf("malformed outcome record %s: invalid or missing field \"usage\"", name)
	}
	if rawUsage.Kind() == 'n' {
		return nil
	}
	return checkUsageRawMembers(rawUsage, name)
}

func checkObservedIdentityMember(members map[string]jsontext.Value, name string) error {
	rawObs, ok := members["observed_identity"]
	if !ok || rawObs.Kind() != '{' {
		return fmt.Errorf("malformed outcome record %s: invalid or missing object \"observed_identity\"", name)
	}
	return checkObservedIdentityRawMembers(rawObs, name)
}

func checkUsageRawMembers(raw jsontext.Value, name string) error {
	var members map[string]jsontext.Value
	if err := json.Unmarshal(raw, &members); err != nil {
		return fmt.Errorf("malformed outcome usage in %s: %w", name, err)
	}
	const wantFields = 12
	if len(members) != wantFields {
		return fmt.Errorf("malformed outcome usage in %s: got %d fields, want %d", name, len(members), wantFields)
	}
	if err := checkUsageStringAndCountKinds(members, name); err != nil {
		return err
	}
	for _, field := range []string{
		"input_tokens", "output_tokens", "cached_input_tokens",
		"cache_creation_input_tokens", "reasoning_tokens", "total_tokens",
	} {
		got, ok := members[field]
		if !ok {
			return fmt.Errorf("malformed outcome usage in %s: missing field %q", name, field)
		}
		if err := checkNullableNonNegativeIntToken(got, field); err != nil {
			return fmt.Errorf("malformed outcome usage in %s: %w", name, err)
		}
	}
	costRaw, ok := members["reported_cost_usd"]
	if !ok {
		return fmt.Errorf("malformed outcome usage in %s: missing field \"reported_cost_usd\"", name)
	}
	if err := parseStrictCostToken(costRaw); err != nil {
		return fmt.Errorf("malformed outcome usage in %s: %w", name, err)
	}
	return nil
}

func checkUsageStringAndCountKinds(members map[string]jsontext.Value, name string) error {
	for k, wk := range map[string]jsontext.Kind{
		"provider": '"', "coverage": '"', "attribution": '"',
		"observed_events": '0', "rejected_events": '0',
	} {
		if got, ok := members[k]; !ok || got.Kind() != wk {
			return fmt.Errorf("malformed outcome usage in %s: invalid or missing field %q", name, k)
		}
	}
	return nil
}

func checkExactKinds(members map[string]jsontext.Value, want map[string]jsontext.Kind, name, kind string) error {
	if len(members) != len(want) {
		return fmt.Errorf("malformed %s record %s: got %d fields, want %d", kind, name, len(members), len(want))
	}
	for k, wk := range want {
		got, ok := members[k]
		if !ok || got.Kind() != wk {
			return fmt.Errorf("malformed %s record %s: invalid or missing field %q", kind, name, k)
		}
	}
	return nil
}

func checkOutcomeMemberKinds(members map[string]jsontext.Value, name string, wantFields int) error {
	if len(members) != wantFields {
		return fmt.Errorf("malformed outcome record %s: got %d fields, want %d", name, len(members), wantFields)
	}
	for k, wk := range map[string]jsontext.Kind{
		"schema_version": '0', "invocation_id": '"', "attempt": '0', "finished_at_ns": '0', "result": '"',
	} {
		if got, ok := members[k]; !ok || got.Kind() != wk {
			return fmt.Errorf("malformed outcome record %s: invalid or missing field %q", name, k)
		}
	}
	if err := checkBoolMember(members, "started", name); err != nil {
		return err
	}
	if err := checkBoolMember(members, "session_lost", name); err != nil {
		return err
	}
	return checkNullableIntMember(members, "exit_code", name)
}

func checkBoolMember(members map[string]jsontext.Value, field, name string) error {
	got, ok := members[field]
	if !ok || (got.Kind() != 't' && got.Kind() != 'f') {
		return fmt.Errorf("malformed outcome record %s: invalid or missing boolean %q", name, field)
	}
	return nil
}

func checkNullableIntMember(members map[string]jsontext.Value, field, name string) error {
	got, ok := members[field]
	if !ok || (got.Kind() != '0' && got.Kind() != 'n') {
		return fmt.Errorf("malformed outcome record %s: invalid or missing field %q", name, field)
	}
	return nil
}
