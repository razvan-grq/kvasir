package execution

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	// reIdentityUUID matches UUID-shaped session IDs of any version or letter
	// case, bare or embedded after a prefix/separator (including underscores,
	// where \b would not trigger). Kept separate from isValidUUIDv4, which
	// validates canonical lowercase v4 invocation keys.
	reIdentityUUID = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	// reIdentitySKKey and reIdentityVendorKey mirror the recognizable credential
	// patterns in internal/session/diagnostics.go so issuer-prefixed secrets are
	// refused without blocking ordinary words such as "task-runner".
	reIdentitySKKey     = regexp.MustCompile(`(?:^|[^A-Za-z])sk-[A-Za-z0-9_-]{8,}`)
	reIdentityVendorKey = regexp.MustCompile(`(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AIza[A-Za-z0-9_-]{30,}|AKIA[A-Z0-9]{16})`)
)

const (
	startSchemaVersionV2   = 2
	outcomeSchemaVersionV3 = 3

	sha256HexLen            = 64
	maxExecutorLen          = 64
	maxInferenceProviderLen = 64
	maxServedModelLen       = 128
	maxServedModelRevLen    = 128
)

// IdentityUnknown is the explicit canonical marker for an unknown bounded
// identifier field when no value is known.
const IdentityUnknown = "unknown"

// Harness identifies the local CLI harness used to launch a provider attempt,
// independent of the logical actor recorded in Start.Family.
type Harness string

// Allowlisted CLI harness values. HarnessUnknown marks an unknown harness
// without inferring one from Start.Family.
const (
	HarnessUnknown Harness = "unknown"
	HarnessClaude  Harness = "claude"
	HarnessCodex   Harness = "codex"
	HarnessAgy     Harness = "agy"
)

// SessionMode identifies how the harness session was started for an attempt.
type SessionMode string

// Allowlisted session mode values. SessionModeUnknown marks an unknown mode
// without inferring one from prior attempts.
const (
	SessionModeUnknown SessionMode = "unknown"
	SessionModeFresh   SessionMode = "fresh"
	SessionModeResumed SessionMode = "resumed"
	SessionModeRebuilt SessionMode = "rebuilt"
)

// LaunchIdentity holds typed, bounded launch-time identity observations stored
// in a versioned (schema_version=2) start record. Logical actor (Start.Family),
// role (Start.Role), requested model (Start.RequestedModel), and effort
// (Start.Effort) live only on Start and are never duplicated here.
//
// Revision fields hold optional lowercase 64-hex SHA-256 digests (nil means
// unknown/absent); raw session IDs, filesystem paths, and instruction text are
// never persisted.
type LaunchIdentity struct {
	Harness        Harness     `json:"harness"`
	Executor       string      `json:"executor"`
	SessionMode    SessionMode `json:"session_mode"`
	PromptSHA256   *string     `json:"prompt_sha256"`
	AgentsMDSHA256 *string     `json:"agents_md_sha256"`
	GuideMDSHA256  *string     `json:"guide_md_sha256"`
}

// ObservedIdentity holds typed, bounded provider-reported identity observations
// stored in a versioned (schema_version=3) outcome record. Each field is
// separate and optional (nil means not reported / unknown); one field is never
// inferred from another or from Start.RequestedModel / Start.Family.
type ObservedIdentity struct {
	ServedModel         *string `json:"served_model"`
	ServedModelRevision *string `json:"served_model_revision"`
	InferenceProvider   *string `json:"inference_provider"`
}

type startV2Record struct {
	SchemaVersion int `json:"schema_version"`
	Start
	LaunchIdentity LaunchIdentity `json:"launch_identity"`
}

type outcomeV3Record struct {
	SchemaVersion int `json:"schema_version"`
	Outcome
	Usage            *Usage           `json:"usage"`
	ObservedIdentity ObservedIdentity `json:"observed_identity"`
}

func validateLaunchIdentity(id LaunchIdentity) error {
	if !isAllowedHarness(id.Harness) {
		return errors.New("invalid launch_identity harness: must be one of claude, codex, agy, unknown")
	}
	if !isValidBoundedSafeID(id.Executor, maxExecutorLen) {
		return errors.New("invalid launch_identity executor: must be a bounded safe identifier or unknown")
	}
	if !isAllowedSessionMode(id.SessionMode) {
		return errors.New("invalid launch_identity session_mode: must be one of fresh, resumed, rebuilt, unknown")
	}
	for _, field := range []struct {
		name string
		val  *string
	}{
		{"prompt_sha256", id.PromptSHA256},
		{"agents_md_sha256", id.AgentsMDSHA256},
		{"guide_md_sha256", id.GuideMDSHA256},
	} {
		if field.val != nil && !isLowerSHA256Hex(*field.val) {
			return fmt.Errorf("invalid launch_identity %s: must be 64 lowercase hex characters or null", field.name)
		}
	}
	return nil
}

func validateObservedIdentity(id ObservedIdentity) error {
	if id.ServedModel != nil && !isValidServedModelID(*id.ServedModel) {
		return errors.New("invalid observed_identity served_model: must be a bounded safe identifier, unknown, or null")
	}
	if id.ServedModelRevision != nil && !isValidRevisionID(*id.ServedModelRevision) {
		return errors.New("invalid observed_identity served_model_revision: must be a bounded safe identifier, unknown, or null")
	}
	if id.InferenceProvider != nil && !isValidBoundedSafeID(*id.InferenceProvider, maxInferenceProviderLen) {
		return errors.New("invalid observed_identity inference_provider: must be a bounded safe identifier, unknown, or null")
	}
	return nil
}

func isAllowedHarness(h Harness) bool {
	switch h {
	case HarnessUnknown, HarnessClaude, HarnessCodex, HarnessAgy:
		return true
	default:
		return false
	}
}

func isAllowedSessionMode(m SessionMode) bool {
	switch m {
	case SessionModeUnknown, SessionModeFresh, SessionModeResumed, SessionModeRebuilt:
		return true
	default:
		return false
	}
}

func isLowerSHA256Hex(s string) bool {
	if len(s) != sha256HexLen {
		return false
	}
	return allLowerHex(s)
}

func isValidBoundedSafeID(s string, maxLen int) bool {
	return isValidIdentifier(s, maxLen, isSafeIDByte)
}

func isValidRevisionID(s string) bool {
	return isValidIdentifier(s, maxServedModelRevLen, isRevisionIDByte)
}

func isValidServedModelID(s string) bool {
	return isValidIdentifier(s, maxServedModelLen, isServedModelIDByte)
}

func isValidIdentifier(s string, maxLen int, allow func(byte) bool) bool {
	if s == "" || len(s) > maxLen || !isASCIIAlphaNum(s[0]) {
		return false
	}
	if strings.EqualFold(s, IdentityUnknown) {
		return s == IdentityUnknown
	}
	if isDisallowedIdentifierForm(s) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !allow(s[i]) {
			return false
		}
	}
	return true
}

func isDisallowedIdentifierForm(s string) bool {
	if hasDisallowedSubstring(s) {
		return true
	}
	last := s[len(s)-1]
	if last == '/' || last == ':' || last == '@' {
		return true
	}
	return isDisallowedIdentityPattern(s)
}

func isDisallowedIdentityPattern(s string) bool {
	return reIdentityUUID.MatchString(s) ||
		reIdentitySKKey.MatchString(s) ||
		reIdentityVendorKey.MatchString(s)
}

func hasDisallowedSubstring(s string) bool {
	for _, sub := range []string{"..", "//", "::", "./", "/.", ":/"} {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isSafeIDByte(b byte) bool {
	return isASCIIAlphaNum(b) || b == '.' || b == '_' || b == '-'
}

func isRevisionIDByte(b byte) bool {
	return isSafeIDByte(b) || b == ':'
}

func isServedModelIDByte(b byte) bool {
	return isRevisionIDByte(b) || b == '/' || b == '@' || b == '[' || b == ']'
}

func checkLaunchIdentityRawMembers(raw jsontext.Value, name string) error {
	var members map[string]jsontext.Value
	if err := json.Unmarshal(raw, &members); err != nil {
		return fmt.Errorf("malformed start launch_identity in %s: invalid object", name)
	}
	const wantFields = 6
	if len(members) != wantFields {
		return fmt.Errorf("malformed start launch_identity in %s: got %d fields, want %d", name, len(members), wantFields)
	}
	for _, field := range []string{"harness", "executor", "session_mode"} {
		if got, ok := members[field]; !ok || got.Kind() != '"' {
			return fmt.Errorf("malformed start launch_identity in %s: invalid or missing field %q", name, field)
		}
	}
	for _, field := range []string{"prompt_sha256", "agents_md_sha256", "guide_md_sha256"} {
		if err := checkNullableStringMember(members, field, "start launch_identity", name); err != nil {
			return err
		}
	}
	return nil
}

func checkObservedIdentityRawMembers(raw jsontext.Value, name string) error {
	var members map[string]jsontext.Value
	if err := json.Unmarshal(raw, &members); err != nil {
		return fmt.Errorf("malformed outcome observed_identity in %s: invalid object", name)
	}
	const wantFields = 3
	if len(members) != wantFields {
		return fmt.Errorf("malformed outcome observed_identity in %s: got %d fields, want %d", name, len(members), wantFields)
	}
	for _, field := range []string{"served_model", "served_model_revision", "inference_provider"} {
		if err := checkNullableStringMember(members, field, "outcome observed_identity", name); err != nil {
			return err
		}
	}
	return nil
}

func checkNullableStringMember(members map[string]jsontext.Value, field, scope, name string) error {
	got, ok := members[field]
	if !ok || (got.Kind() != '"' && got.Kind() != 'n') {
		return fmt.Errorf("malformed %s in %s: invalid or missing field %q", scope, name, field)
	}
	return nil
}
