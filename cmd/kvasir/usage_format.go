package main

import (
	"fmt"
	"strconv"
	"strings"
)

func usageHelpText() string {
	return `kvasir usage — read-only view of local provider attempts, observed usage, and gaps

USAGE
  kvasir [global flags] usage [--stm <ID>] [--identity | --compare]

DESCRIPTION
  Reads durable attempt records under .kvasir/executions/ without modifying files,
  acquiring bus/merge locks, reading session diagnostics, or invoking providers.
  Helps distinguish recorded outcomes from unknown completion after interruptions
  or session rebuilds without implying exact billing or summing ambiguous scopes.
  --compare also takes the bus lock briefly to read review verdicts.

FLAGS
  --compare      Compare model and effort settings by first review, rework, minutes and cost
  --identity     Include requested and reported models, launch mode and instruction hashes
  --stm string   Optional stimulus ID filter (letters, digits, '.', '_', '-')

EXAMPLES
  kvasir usage --compare               See which setting passes its first review and what it takes
  kvasir usage --identity              Compare launch settings and reported identity
  kvasir usage                         Show all recorded attempts grouped by stimulus
  kvasir usage --stm STM-0001          Filter attempts to one stimulus
  kvasir --json usage --stm STM-0001   Emit structured JSON envelope on stdout

INTERPRETATION
  attempts vs launches   Each attempt has a start record. Check started for launch status.
  identity               The actor owns the turn. Only explicit observations identify a served model.
  exit vs bus outcome    exit_code is the provider exit (or unknown/none); bus_outcome is the adapter result.
  usage coverage         complete, partial, unknown, absent, or unknown (no outcome recorded).
  usage scope            per_turn, cumulative_session, ambiguous, or unknown; no grand total is summed.
  reported_cost_usd      Shown only when reported by the provider; not an invoice or billing guarantee.

EXIT CODES
  0 OK | 1 Internal | 2 Usage | 5 Invalid ledger / symlink / orphan | 78 Not initialized
`
}

func usageNextStep(view usageView) string {
	if view.FilterStm != "" {
		return "Show all stimuli: kvasir usage  |  Check bus state: kvasir status"
	}
	if view.Totals.Attempts == 0 {
		return "Check bus state with: kvasir status"
	}
	return "Filter by stimulus: kvasir usage --stm <STM>  |  Check bus state: kvasir status"
}

func formatUsageHuman(view usageView) string {
	var b strings.Builder
	b.Grow(256)
	writeUsageHeader(&b, view)
	for i := range view.Groups {
		writeUsageGroup(&b, &view.Groups[i])
	}
	b.WriteString("\n\nlimitations:")
	for _, note := range view.Limitations {
		fmt.Fprintf(&b, "\n  - %s", note)
	}
	return b.String()
}

func writeUsageHeader(b *strings.Builder, view usageView) {
	t := view.Totals
	switch {
	case t.Attempts == 0 && view.FilterStm != "":
		fmt.Fprintf(b, "usage: 0 attempts matching --stm %s", view.FilterStm)
	case t.Attempts == 0:
		b.WriteString("usage: 0 attempts (no recorded executions)")
	case t.Attempts == 1 && view.FilterStm != "":
		fmt.Fprintf(b, "usage: 1 attempt for --stm %s (no token/USD grand totals)", view.FilterStm)
	case view.FilterStm != "":
		fmt.Fprintf(b, "usage: %d attempts for --stm %s (no token/USD grand totals)", t.Attempts, view.FilterStm)
	default:
		fmt.Fprintf(b, "usage: %d %s across %d %s (no token/USD grand totals)",
			t.Attempts, pluralWord(t.Attempts, "attempt", "attempts"),
			len(view.Groups), pluralWord(len(view.Groups), "stimulus", "stimuli"))
	}
	fmt.Fprintf(b, "\n  outcomes: recorded=%d unknown_completion=%d", t.OutcomesRecorded, t.UnknownCompletion)
	fmt.Fprintf(b, "\n  launches: started=%d not_started=%d unknown=%d", t.LaunchesStarted, t.LaunchesNotStarted, t.LaunchUnknown)
	fmt.Fprintf(b, "\n  usage: observed=%d missing_or_unknown=%d", t.WithUsage, t.WithoutUsage)
}

func writeUsageGroup(b *strings.Builder, grp *usageStimulusGroup) {
	label := grp.Stm
	if label == "" {
		label = "(unscoped)"
	}
	t := grp.Totals
	fmt.Fprintf(b, "\n\nstimulus %s (attempts=%d recorded=%d unknown_completion=%d started=%d not_started=%d launch_unknown=%d observed=%d missing_or_unknown=%d)",
		label, t.Attempts, t.OutcomesRecorded, t.UnknownCompletion,
		t.LaunchesStarted, t.LaunchesNotStarted, t.LaunchUnknown, t.WithUsage, t.WithoutUsage)
	for i := range grp.Attempts {
		writeUsageAttempt(b, &grp.Attempts[i])
	}
}

func writeUsageAttempt(b *strings.Builder, av *usageAttemptView) {
	fmt.Fprintf(b, "\n  attempt %s#%d provider=%s role=%s %s",
		av.InvocationID, av.Attempt, av.Provider, av.Role, formatHandoffLabel(av))
	if av.Identity != nil {
		writeUsageIdentity(b, av.Identity)
	}
	if av.Outcome == nil {
		b.WriteString("\n    outcome: unknown (no outcome recorded)")
	} else {
		writeOutcomeLine(b, av.Outcome)
	}
	writeAttemptUsageLines(b, av)
}

func formatHandoffLabel(av *usageAttemptView) string {
	if av.HandoffID == "" {
		return "handoff=none"
	}
	return fmt.Sprintf("handoff=%s r%d e%d", av.HandoffID, av.Round, av.Epoch)
}

func writeOutcomeLine(b *strings.Builder, o *usageOutcomeView) {
	exitText := "none"
	if o.Started {
		exitText = "unknown"
	}
	if o.ExitCode != nil {
		exitText = strconv.Itoa(*o.ExitCode)
	}
	fmt.Fprintf(b, "\n    outcome: started=%t exit=%s bus=%s", o.Started, exitText, o.BusOutcome)
	if o.SessionLost {
		b.WriteString(" session_lost=true")
	}
}

func writeAttemptUsageLines(b *strings.Builder, av *usageAttemptView) {
	switch av.UsageStatus {
	case usageStatusUnknownCompletion:
		b.WriteString("\n    usage: unknown (completion unknown)")
	case usageStatusAbsent:
		b.WriteString("\n    usage: absent (no usage persisted)")
	case usageStatusAbsentV1:
		b.WriteString("\n    usage: absent (v1 outcome; no usage persisted)")
	case usageStatusRecordedUnknown:
		fmt.Fprintf(b, "\n    usage: unknown (provider=%s coverage=%s scope=%s events=%d rejected=%d)",
			av.Usage.Provider, av.Usage.Coverage, av.Usage.Scope, av.Usage.ObservedEvents, av.Usage.RejectedEvents)
		writeCounterLimits(b, av.Usage.Limitations)
	default:
		u := av.Usage
		fmt.Fprintf(b, "\n    usage: provider=%s coverage=%s scope=%s events=%d rejected=%d",
			u.Provider, u.Coverage, u.Scope, u.ObservedEvents, u.RejectedEvents)
		writeUsageCounters(b, u)
		writeCounterLimits(b, u.Limitations)
	}
}

func writeUsageCounters(b *strings.Builder, u *usageCounterView) {
	b.WriteString("\n      counters:")
	writeOptionalIntCounter(b, "input_tokens", u.InputTokens)
	writeOptionalIntCounter(b, "output_tokens", u.OutputTokens)
	writeOptionalIntCounter(b, "cached_input_tokens", u.CachedInputTokens)
	writeOptionalIntCounter(b, "cache_creation_input_tokens", u.CacheCreationInputTokens)
	writeOptionalIntCounter(b, "reasoning_tokens", u.ReasoningTokens)
	writeOptionalIntCounter(b, "total_tokens", u.TotalTokens)
	if u.ReportedCostUSD != nil {
		fmt.Fprintf(b, " reported_cost_usd=%s", strconv.FormatFloat(*u.ReportedCostUSD, 'f', -1, 64))
	}
}

func writeOptionalIntCounter(b *strings.Builder, name string, val *int64) {
	if val == nil {
		return
	}
	fmt.Fprintf(b, " %s=%d", name, *val)
}

func writeCounterLimits(b *strings.Builder, notes []string) {
	if len(notes) == 0 {
		return
	}
	fmt.Fprintf(b, "\n      limits: %s", strings.Join(notes, "; "))
}

func pluralWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}
