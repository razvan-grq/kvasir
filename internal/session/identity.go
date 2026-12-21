package session

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"

	"github.com/razvan-grq/kvasir/internal/execution"
)

// servedIdentity is what provider output says served one invocation. It never
// reflects the requested model or the adapter that ran the CLI. Empty fields
// are unknown.
type servedIdentity struct {
	ServedModel       string
	ModelRevision     string
	InferenceProvider string
}

// claudeModelIDs holds every complete model ID accepted as served-model
// evidence. A pattern cannot tell a released model from an invented name,
// version or date, so matching is exact. Aliases, context-window suffixes,
// cloud-platform spellings and any ID not listed here, including a newer
// release, stay unknown until someone confirms the ID and adds it.
var claudeModelIDs = []string{
	"claude-fable-5-2",
	"claude-opus-5-6",
	"claude-opus-5-5",
	"claude-sonnet-5-6",
	"claude-haiku-5-5",
	"claude-sonnet-4-5-20250929",
	"claude-opus-4-1-20250805",
	"claude-opus-4-20250514",
	"claude-3-7-sonnet-20250219",
	"claude-3-5-sonnet-20241022",
	"claude-3-haiku-20240307",
	"claude-3-opus-20240229",
}

// extractServedIdentity reads served-model evidence from the stdout of one
// invocation. Only Claude output is a verified source. A model ID establishes
// neither a model revision nor an inference service, so both stay unknown.
func extractServedIdentity(provider string, stdout []byte) servedIdentity {
	if normalizeUsageProvider(provider) != execution.UsageProviderClaude {
		return servedIdentity{}
	}
	return servedIdentity{ServedModel: claudeServedModel(stdout)}
}

// claudeServedModel requires stdout to be exactly one result envelope. Unlike
// the usage reader it skips no banners or other lines. Unmarshal rejects
// trailing data, duplicate names and invalid UTF-8.
func claudeServedModel(stdout []byte) string {
	if len(stdout) > maxUsageScanBytes || hasUncertainNesting(stdout) {
		return ""
	}
	var envelope struct {
		Type       string                    `json:"type"`
		Model      *string                   `json:"model"`
		ModelUsage map[string]jsontext.Value `json:"modelUsage"`
	}
	if json.Unmarshal(stdout, &envelope) != nil || envelope.Type != "result" || len(envelope.ModelUsage) != 1 {
		return ""
	}
	return onlyClaudeModel(envelope.ModelUsage, envelope.Model)
}

// onlyClaudeModel returns the key of a single-entry modelUsage object when it
// is a listed ID with an object value that the model member, if present, does
// not contradict.
func onlyClaudeModel(usage map[string]jsontext.Value, model *string) string {
	for id, entry := range usage {
		conflicting := model != nil && *model != id
		if !conflicting && entry.Kind() == '{' && slices.Contains(claudeModelIDs, id) {
			return id
		}
	}
	return ""
}
