package main

import (
	"fmt"
	"strings"

	"github.com/razvan-grq/kvasir/internal/execution"
)

// Identity is opt-in. The legacy provider field names the bus family and
// cannot establish the inference service or the model that answered.
type usageIdentity struct {
	Actor           string                      `json:"actor"`
	RequestedModel  *string                     `json:"requested_model"`
	RequestedEffort *string                     `json:"requested_effort"`
	Launch          *execution.LaunchIdentity   `json:"launch"`
	Observed        *execution.ObservedIdentity `json:"observed"`
}

func describeIdentity(a execution.Attempt) *usageIdentity {
	return &usageIdentity{
		Actor:           a.Start.Family,
		RequestedModel:  displayLaunchValue(a.Start.RequestedModel),
		RequestedEffort: displayLaunchValue(a.Start.Effort),
		Launch:          a.LaunchIdentity,
		Observed:        a.ObservedIdentity,
	}
}

// Older start records can contain arbitrary values. Never render paths,
// terminal escapes or unbounded strings from those fields.
func displayLaunchValue(v string) *string {
	if !isValidSafeID(v, maxUsageIDLen) || execution.PublicLaunchLabel(v) == "" {
		return nil
	}
	return &v
}

func identityText(v *string) string {
	if v == nil {
		return usageUnknownFieldText
	}
	return *v
}

func writeUsageIdentity(b *strings.Builder, id *usageIdentity) {
	fmt.Fprintf(b, "\n    actor=%s requested_model=%s requested_effort=%s", id.Actor, identityText(id.RequestedModel), identityText(id.RequestedEffort))
	if launch := id.Launch; launch != nil {
		fmt.Fprintf(b, "\n    harness=%s executor=%s session_mode=%s", launch.Harness, launch.Executor, launch.SessionMode)
		fmt.Fprintf(b, "\n    sha256: prompt=%s AGENTS.md=%s GUIDE.md=%s", identityText(launch.PromptSHA256), identityText(launch.AgentsMDSHA256), identityText(launch.GuideMDSHA256))
	} else {
		b.WriteString("\n    launch identity: unknown")
	}
	obs := id.Observed
	if obs == nil {
		obs = &execution.ObservedIdentity{}
	}
	fmt.Fprintf(b, "\n    served_model=%s served_model_revision=%s inference_provider=%s", identityText(obs.ServedModel), identityText(obs.ServedModelRevision), identityText(obs.InferenceProvider))
}
