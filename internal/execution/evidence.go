package execution

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	evidenceDirName       = "evidence"
	evidenceSchemaVersion = 1
	maxEvidenceBytes      = 4096
	maxCheckIdentifierLen = 64
	sha1HexLen            = 40
)

// Allowlisted check receipt result codes.
const (
	CheckResultPassed   = "passed"
	CheckResultFailed   = "failed"
	CheckResultCanceled = "canceled"
	CheckResultTimedOut = "timed_out"
	CheckResultError    = "error"
)

// ErrCheckReceiptExists is returned when a receipt for the same check ID
// already exists. Existing receipts are never overwritten.
var ErrCheckReceiptExists = errors.New("check receipt already exists")

// ErrCheckReceiptNotFound is returned when the requested check receipt or its
// evidence directory does not exist.
var ErrCheckReceiptNotFound = errors.New("check receipt not found")

// ErrInvalidCheckReceipt is returned when a check receipt or on-disk evidence
// record fails schema, boundary, integrity, or confinement validation.
var ErrInvalidCheckReceipt = errors.New("invalid check receipt")

// CheckReceipt holds the strictly validated, immutable metadata for one check
// run executed against an exact handoff commit. Command and output text are
// never stored; only SHA-256 digests and byte lengths are persisted.
type CheckReceipt struct {
	ID            string `json:"id"`
	Stm           string `json:"stm"`
	HandoffID     string `json:"handoff_id"`
	Family        string `json:"family"`
	Commit        string `json:"commit"`
	CommandSHA256 string `json:"command_sha256"`
	StdoutSHA256  string `json:"stdout_sha256"`
	StderrSHA256  string `json:"stderr_sha256"`
	Result        string `json:"result"`
	Round         int    `json:"round"`
	Epoch         uint64 `json:"epoch"`
	StartedAtNS   int64  `json:"started_at_ns"`
	FinishedAtNS  int64  `json:"finished_at_ns"`
	ExitCode      *int   `json:"exit_code"`
	StdoutBytes   int64  `json:"stdout_bytes"`
	StderrBytes   int64  `json:"stderr_bytes"`
}

type checkReceiptRecord struct {
	SchemaVersion int `json:"schema_version"`
	CheckReceipt
}

// NewCheckID returns a canonical lowercase RFC 4122 UUID v4 check identifier
// generated from cryptographically secure randomness.
func NewCheckID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", errors.New("unable to generate check id")
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80

	var buf [36]byte
	hex.Encode(buf[0:8], raw[0:4])
	buf[8] = '-'
	hex.Encode(buf[9:13], raw[4:6])
	buf[13] = '-'
	hex.Encode(buf[14:18], raw[6:8])
	buf[18] = '-'
	hex.Encode(buf[19:23], raw[8:10])
	buf[23] = '-'
	hex.Encode(buf[24:36], raw[10:16])
	return string(buf[:]), nil
}

func validateCheckReceipt(r CheckReceipt) error {
	if err := ValidateCheckReceiptIDs(r); err != nil {
		return err
	}
	if err := validateCheckReceiptHashes(r); err != nil {
		return err
	}
	if err := validateCheckReceiptBounds(r); err != nil {
		return err
	}
	return validateCheckResultAndExit(r.Result, r.ExitCode)
}

// ValidateCheckReceiptIDs applies the receipt format's rules to the check,
// stimulus, handoff and family IDs only, so a caller can refuse a check before
// running a command whose receipt could not be written.
func ValidateCheckReceiptIDs(r CheckReceipt) error {
	if !isValidUUIDv4(r.ID) {
		return fmt.Errorf("%w: id must be a canonical lowercase uuid v4", ErrInvalidCheckReceipt)
	}
	if !isValidKvasirID(r.Stm) {
		return fmt.Errorf("%w: invalid stm identifier", ErrInvalidCheckReceipt)
	}
	if !isValidKvasirID(r.HandoffID) {
		return fmt.Errorf("%w: invalid handoff_id identifier", ErrInvalidCheckReceipt)
	}
	if !isValidKvasirID(r.Family) {
		return fmt.Errorf("%w: invalid family identifier", ErrInvalidCheckReceipt)
	}
	return nil
}

func validateCheckReceiptHashes(r CheckReceipt) error {
	if !isValidCommitHex(r.Commit) {
		return fmt.Errorf("%w: commit must be 40 or 64 lowercase hex characters", ErrInvalidCheckReceipt)
	}
	if !isLowerSHA256Hex(r.CommandSHA256) {
		return fmt.Errorf("%w: command_sha256 must be 64 lowercase hex characters", ErrInvalidCheckReceipt)
	}
	if !isLowerSHA256Hex(r.StdoutSHA256) {
		return fmt.Errorf("%w: stdout_sha256 must be 64 lowercase hex characters", ErrInvalidCheckReceipt)
	}
	if !isLowerSHA256Hex(r.StderrSHA256) {
		return fmt.Errorf("%w: stderr_sha256 must be 64 lowercase hex characters", ErrInvalidCheckReceipt)
	}
	return nil
}

func validateCheckReceiptBounds(r CheckReceipt) error {
	if r.Round < 1 {
		return fmt.Errorf("%w: round must be positive", ErrInvalidCheckReceipt)
	}
	if r.Epoch < 1 {
		return fmt.Errorf("%w: epoch must be positive", ErrInvalidCheckReceipt)
	}
	if r.StartedAtNS <= 0 || r.FinishedAtNS <= 0 {
		return fmt.Errorf("%w: timestamps must be positive unix nanoseconds", ErrInvalidCheckReceipt)
	}
	if r.FinishedAtNS < r.StartedAtNS {
		return fmt.Errorf("%w: finished_at_ns must not precede started_at_ns", ErrInvalidCheckReceipt)
	}
	if r.StdoutBytes < 0 || r.StderrBytes < 0 {
		return fmt.Errorf("%w: byte sizes must be non-negative", ErrInvalidCheckReceipt)
	}
	return nil
}

func validateCheckResultAndExit(result string, exitCode *int) error {
	switch result {
	case CheckResultPassed:
		if exitCode == nil || *exitCode != 0 {
			return fmt.Errorf("%w: passed result requires exit_code 0", ErrInvalidCheckReceipt)
		}
		return nil
	case CheckResultFailed:
		if exitCode == nil || *exitCode <= 0 {
			return fmt.Errorf("%w: failed result requires positive exit_code", ErrInvalidCheckReceipt)
		}
		return nil
	case CheckResultCanceled, CheckResultTimedOut, CheckResultError:
		if exitCode != nil {
			return fmt.Errorf("%w: non-exit result requires nil exit_code", ErrInvalidCheckReceipt)
		}
		return nil
	default:
		return fmt.Errorf("%w: result is not allowed", ErrInvalidCheckReceipt)
	}
}

func isValidKvasirID(s string) bool {
	if !isValidBoundedSafeID(s, maxCheckIdentifierLen) {
		return false
	}
	return !strings.EqualFold(s, IdentityUnknown)
}

func isValidCommitHex(s string) bool {
	if len(s) != sha1HexLen && len(s) != sha256HexLen {
		return false
	}
	return allLowerHex(s)
}

func decodeCheckReceiptRecord(data []byte) (CheckReceipt, error) {
	members, err := decodeSingleEvidenceObject(data)
	if err != nil {
		return CheckReceipt{}, err
	}
	if err := checkReceiptExactKinds(members); err != nil {
		return CheckReceipt{}, err
	}
	if err := checkReceiptIntegerTokens(members); err != nil {
		return CheckReceipt{}, err
	}
	if err := checkEvidenceSchemaVersion(members["schema_version"]); err != nil {
		return CheckReceipt{}, err
	}
	var rec checkReceiptRecord
	if err := json.Unmarshal(data, &rec, json.RejectUnknownMembers(true)); err != nil {
		return CheckReceipt{}, fmt.Errorf("%w: malformed receipt payload", ErrInvalidCheckReceipt)
	}
	return rec.CheckReceipt, nil
}

func decodeSingleEvidenceObject(data []byte) (map[string]jsontext.Value, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	v, err := dec.ReadValue()
	if err != nil || v.Kind() != '{' {
		return nil, fmt.Errorf("%w: expected single json object", ErrInvalidCheckReceipt)
	}
	if _, err := dec.ReadValue(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data after json object", ErrInvalidCheckReceipt)
	}
	var members map[string]jsontext.Value
	if err := json.Unmarshal(data, &members); err != nil {
		return nil, fmt.Errorf("%w: malformed json object", ErrInvalidCheckReceipt)
	}
	return members, nil
}

func checkReceiptMemberKinds() map[string]jsontext.Kind {
	return map[string]jsontext.Kind{
		"schema_version": '0',
		"id":             '"',
		"stm":            '"',
		"handoff_id":     '"',
		"family":         '"',
		"commit":         '"',
		"command_sha256": '"',
		"stdout_sha256":  '"',
		"stderr_sha256":  '"',
		"result":         '"',
		"round":          '0',
		"epoch":          '0',
		"started_at_ns":  '0',
		"finished_at_ns": '0',
		"stdout_bytes":   '0',
		"stderr_bytes":   '0',
	}
}

func checkReceiptExactKinds(members map[string]jsontext.Value) error {
	want := checkReceiptMemberKinds()
	if len(members) != len(want)+1 {
		return fmt.Errorf("%w: unexpected receipt field count", ErrInvalidCheckReceipt)
	}
	for field, wantKind := range want {
		got, ok := members[field]
		if !ok || got.Kind() != wantKind {
			return fmt.Errorf("%w: missing or mistyped receipt field", ErrInvalidCheckReceipt)
		}
	}
	exitRaw, ok := members["exit_code"]
	if !ok || (exitRaw.Kind() != '0' && exitRaw.Kind() != 'n') {
		return fmt.Errorf("%w: missing or mistyped exit_code field", ErrInvalidCheckReceipt)
	}
	return nil
}

func checkReceiptIntegerTokens(members map[string]jsontext.Value) error {
	for _, field := range []string{
		"schema_version",
		"round",
		"epoch",
		"started_at_ns",
		"finished_at_ns",
		"stdout_bytes",
		"stderr_bytes",
	} {
		if !isCanonicalNonNegativeIntToken(members[field]) {
			return fmt.Errorf("%w: numeric receipt field must be a non-negative integer", ErrInvalidCheckReceipt)
		}
	}
	if exitRaw := members["exit_code"]; exitRaw.Kind() != 'n' && !isCanonicalNonNegativeIntToken(exitRaw) {
		return fmt.Errorf("%w: exit_code must be a non-negative integer or null", ErrInvalidCheckReceipt)
	}
	return nil
}

func isCanonicalNonNegativeIntToken(raw jsontext.Value) bool {
	return raw.Kind() == '0' && !bytes.ContainsAny(raw, ".eE-")
}

func checkEvidenceSchemaVersion(raw jsontext.Value) error {
	var ver int
	if err := json.Unmarshal(raw, &ver); err != nil {
		return fmt.Errorf("%w: invalid schema_version", ErrInvalidCheckReceipt)
	}
	if ver != evidenceSchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version", ErrInvalidCheckReceipt)
	}
	return nil
}
