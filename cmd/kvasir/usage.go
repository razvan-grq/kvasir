package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/execution"
)

const (
	maxUsageFamilyLen = 64
	maxUsageRoleLen   = 64
	maxUsageIDLen     = 128

	usageCompletionRecorded = "recorded"
	usageCompletionUnknown  = "unknown"

	usageStatusUnknownCompletion = "unknown_completion"
	usageStatusAbsentV1          = "absent_v1"
	usageStatusAbsent            = "absent"
	usageStatusRecordedUnknown   = "recorded_unknown"
	usageStatusObserved          = "observed"

	usageScopePerTurn     = "per_turn"
	usageScopeCumulative  = "cumulative_session"
	usageScopeAmbiguous   = "ambiguous"
	usageScopeUnknown     = "unknown"
	usageUnknownFieldText = "unknown"
)

type usageView struct {
	FilterStm   string               `json:"filter_stm,omitzero"`
	Totals      usageTotals          `json:"totals"`
	Groups      []usageStimulusGroup `json:"groups"`
	Limitations []string             `json:"limitations"`
}

type usageTotals struct {
	Attempts           int `json:"attempts"`
	OutcomesRecorded   int `json:"outcomes_recorded"`
	UnknownCompletion  int `json:"unknown_completion"`
	LaunchesStarted    int `json:"launches_started"`
	LaunchesNotStarted int `json:"launches_not_started"`
	LaunchUnknown      int `json:"launch_unknown"`
	WithUsage          int `json:"with_usage"`
	WithoutUsage       int `json:"without_usage"`
}

type usageStimulusGroup struct {
	Stm      string             `json:"stm"`
	Totals   usageTotals        `json:"totals"`
	Attempts []usageAttemptView `json:"attempts"`
}

type usageAttemptView struct {
	Identity     *usageIdentity    `json:"identity,omitzero"`
	InvocationID string            `json:"invocation_id"`
	Attempt      int               `json:"attempt"`
	Provider     string            `json:"provider"`
	Role         string            `json:"role"`
	Stm          string            `json:"stm"`
	HandoffID    string            `json:"handoff_id,omitzero"`
	Round        int               `json:"round,omitzero"`
	Epoch        uint64            `json:"epoch,omitzero"`
	StartedAtNS  int64             `json:"started_at_ns"`
	Completion   string            `json:"completion"`
	Outcome      *usageOutcomeView `json:"outcome"`
	UsageStatus  string            `json:"usage_status"`
	Usage        *usageCounterView `json:"usage"`
}

type usageOutcomeView struct {
	FinishedAtNS int64  `json:"finished_at_ns"`
	Started      bool   `json:"started"`
	ExitCode     *int   `json:"exit_code"`
	SessionLost  bool   `json:"session_lost"`
	BusOutcome   string `json:"bus_outcome"`
}

type usageCounterView struct {
	Provider                 string   `json:"provider"`
	Coverage                 string   `json:"coverage"`
	Attribution              string   `json:"attribution"`
	Scope                    string   `json:"scope"`
	ObservedEvents           int      `json:"observed_events"`
	RejectedEvents           int      `json:"rejected_events"`
	InputTokens              *int64   `json:"input_tokens"`
	OutputTokens             *int64   `json:"output_tokens"`
	CachedInputTokens        *int64   `json:"cached_input_tokens"`
	CacheCreationInputTokens *int64   `json:"cache_creation_input_tokens"`
	ReasoningTokens          *int64   `json:"reasoning_tokens"`
	TotalTokens              *int64   `json:"total_tokens"`
	ReportedCostUSD          *float64 `json:"reported_cost_usd,omitzero"`
	Limitations              []string `json:"limitations"`
}

func cmdUsage(ctx context.Context, opts globalOpts, args []string) int {
	p := newPrinter(opts)
	flags, code := parseUsageFlags(opts, p, args)
	if code >= 0 {
		return code
	}
	attempts, err := execution.ListAttempts(opts.repo)
	if err != nil {
		return failUsageErr(p, err)
	}
	view, err := buildUsageView(attempts, flags)
	if err != nil {
		return p.reportError(bus.ExitConflict, jsonErrorBody{
			Code:    "INVALID_LEDGER",
			Message: err.Error(),
			Fix:     "Inspect or quarantine the corrupt record under .kvasir/executions.",
		}, nil)
	}
	if flags.compare {
		return compareUsage(ctx, opts, attempts, flags.stm)
	}
	return p.ok(view, formatUsageHuman(view), usageNextStep(view))
}

type usageFlags struct {
	stm      string
	identity bool
	compare  bool
}

func parseUsageFlags(opts globalOpts, p printer, args []string) (usageFlags, int) {
	var flags usageFlags
	var stmSet bool
	fs := flag.NewFlagSet("kvasir usage", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&flags.identity, "identity", false, "show launch and reported identity")
	fs.BoolVar(&flags.compare, "compare", false, "compare launch settings by review result, time and cost")
	fs.StringVar(&flags.stm, "stm", "", "filter attempts by stimulus ID")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return usageFlags{}, printUsageHelp(opts, p)
		}
		return usageFlags{}, p.usageErr("invalid flag for usage command", "Run: kvasir usage --help")
	}
	if fs.NArg() != 0 {
		return usageFlags{}, p.usageErr("usage accepts no positional arguments", "Run: kvasir usage --help")
	}
	if flags.compare && flags.identity {
		return usageFlags{}, p.usageErr("choose --compare or --identity", "Run: kvasir usage --help")
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "stm" {
			stmSet = true
		}
	})
	if stmSet && !isValidSafeID(flags.stm, maxUsageIDLen) {
		return usageFlags{}, p.usageErr("invalid --stm ID: must start with ASCII alphanumeric and contain only letters, digits, '.', '_', or '-'", "Example: kvasir usage --stm STM-0001")
	}
	return flags, -1
}

func printUsageHelp(opts globalOpts, p printer) int {
	help := usageHelpText()
	if opts.asJSON {
		return p.usageErr("help requested", help)
	}
	_, _ = fmt.Fprint(opts.stderr, help)
	return bus.ExitUsage
}

func failUsageErr(p printer, err error) int {
	switch {
	case errors.Is(err, execution.ErrKvasirNotFound):
		return p.reportError(bus.ExitConfig, jsonErrorBody{
			Code:    "NOT_INITIALIZED",
			Message: "repository is not initialized",
			Fix:     "Run kvasir init --branch main or pass --repo for an initialized repository.",
		}, nil)
	case errors.Is(err, execution.ErrOrphanOutcome), errors.Is(err, execution.ErrInvalidLedger):
		return p.reportError(bus.ExitConflict, jsonErrorBody{
			Code:    "INVALID_LEDGER",
			Message: err.Error(),
			Fix:     "Inspect .kvasir/executions for symlinks, unexpected entries, or corrupt records before retrying kvasir usage.",
		}, nil)
	default:
		return p.reportError(bus.ExitInternal, jsonErrorBody{
			Code:    "INTERNAL",
			Message: "unable to read execution ledger",
			Fix:     "Verify --repo points to a readable, initialized repository.",
		}, nil)
	}
}

func buildUsageView(attempts []execution.Attempt, flags usageFlags) (usageView, error) {
	filterStm := flags.stm
	view := usageView{
		FilterStm:   filterStm,
		Groups:      []usageStimulusGroup{},
		Limitations: defaultUsageLimitations(),
	}
	byStm := make(map[string]*usageStimulusGroup)
	for i := range attempts {
		av, err := buildAttemptView(attempts[i])
		if err != nil {
			return usageView{}, err
		}
		if filterStm != "" && av.Stm != filterStm {
			continue
		}
		if flags.identity {
			av.Identity = describeIdentity(attempts[i])
		}
		grp := getOrCreateGroup(byStm, av.Stm)
		grp.Attempts = append(grp.Attempts, av)
		grp.Totals.add(av)
		view.Totals.add(av)
	}
	view.Groups = sortedUsageGroups(byStm)
	return view, nil
}

func buildAttemptView(att execution.Attempt) (usageAttemptView, error) {
	provider, role, stm, handoff, err := validateStartMetadata(att.Start)
	if err != nil {
		return usageAttemptView{}, err
	}
	av := usageAttemptView{
		InvocationID: att.Start.InvocationID,
		Attempt:      att.Start.Attempt,
		Provider:     provider,
		Role:         role,
		Stm:          stm,
		HandoffID:    handoff,
		Round:        att.Start.Round,
		Epoch:        att.Start.Epoch,
		StartedAtNS:  att.Start.StartedAtNS,
		Completion:   usageCompletionUnknown,
		UsageStatus:  usageStatusUnknownCompletion,
	}
	if att.Outcome != nil {
		av.Completion = usageCompletionRecorded
		av.Outcome = buildOutcomeView(*att.Outcome)
		av.UsageStatus = usageStatusAbsentV1
		if att.ObservedIdentity != nil {
			av.UsageStatus = usageStatusAbsent
		}
	}
	if att.Usage != nil {
		av.Usage = buildUsageCounterView(*att.Usage)
		if att.Usage.HasAnyCounter() {
			av.UsageStatus = usageStatusObserved
		} else {
			av.UsageStatus = usageStatusRecordedUnknown
		}
	}
	return av, nil
}

func validateStartMetadata(s execution.Start) (provider, role, stm, handoff string, err error) {
	provider, err = checkOptionalSafeID(s.Family, maxUsageFamilyLen, usageUnknownFieldText, s.InvocationID, s.Attempt)
	if err != nil {
		return "", "", "", "", err
	}
	role, err = checkOptionalSafeID(s.Role, maxUsageRoleLen, usageUnknownFieldText, s.InvocationID, s.Attempt)
	if err != nil {
		return "", "", "", "", err
	}
	stm, err = checkOptionalSafeID(s.Stm, maxUsageIDLen, "", s.InvocationID, s.Attempt)
	if err != nil {
		return "", "", "", "", err
	}
	handoff, err = checkOptionalSafeID(s.HandoffID, maxUsageIDLen, "", s.InvocationID, s.Attempt)
	if err != nil {
		return "", "", "", "", err
	}
	return provider, role, stm, handoff, nil
}

func checkOptionalSafeID(val string, maxLen int, fallback, invocationID string, attempt int) (string, error) {
	if val == "" {
		return fallback, nil
	}
	if !isValidSafeID(val, maxLen) {
		return "", fmt.Errorf("invalid execution ledger for invocation %s attempt %d (unsafe start metadata)", invocationID, attempt)
	}
	return val, nil
}

func buildOutcomeView(o execution.Outcome) *usageOutcomeView {
	var exitCopy *int
	if o.ExitCode != nil {
		v := *o.ExitCode
		exitCopy = &v
	}
	return &usageOutcomeView{
		FinishedAtNS: o.FinishedAtNS,
		Started:      o.Started,
		ExitCode:     exitCopy,
		SessionLost:  o.SessionLost,
		BusOutcome:   o.Result,
	}
}

func buildUsageCounterView(u execution.Usage) *usageCounterView {
	return &usageCounterView{
		Provider:                 u.Provider,
		Coverage:                 string(u.Coverage),
		Attribution:              string(u.Attribution),
		Scope:                    usageScopeLabel(u.Attribution),
		ObservedEvents:           u.ObservedEvents,
		RejectedEvents:           u.RejectedEvents,
		InputTokens:              copyInt64Ptr(u.InputTokens),
		OutputTokens:             copyInt64Ptr(u.OutputTokens),
		CachedInputTokens:        copyInt64Ptr(u.CachedInputTokens),
		CacheCreationInputTokens: copyInt64Ptr(u.CacheCreationInputTokens),
		ReasoningTokens:          copyInt64Ptr(u.ReasoningTokens),
		TotalTokens:              copyInt64Ptr(u.TotalTokens),
		ReportedCostUSD:          copyFloat64Ptr(u.ReportedCostUSD),
		Limitations:              counterLimitations(u),
	}
}

func copyInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func usageScopeLabel(a execution.UsageAttribution) string {
	switch a {
	case execution.AttributionTurn:
		return usageScopePerTurn
	case execution.AttributionCumulative:
		return usageScopeCumulative
	case execution.AttributionAmbiguous:
		return usageScopeAmbiguous
	case execution.AttributionUnknown:
		return usageScopeUnknown
	default:
		return usageScopeUnknown
	}
}

func counterLimitations(u execution.Usage) []string {
	notes := []string{"provider-observed counters only; not exact billing or a cross-attempt sum"}
	switch u.Coverage {
	case execution.CoveragePartial:
		notes = append(notes, "partial coverage: absent or invalid provider counters are omitted")
	case execution.CoverageUnknown:
		notes = append(notes, "unknown coverage: no valid usage counters were observed")
	case execution.CoverageComplete:
	}
	switch u.Attribution {
	case execution.AttributionCumulative:
		notes = append(notes, "cumulative session scope: may include prior turns; do not sum")
	case execution.AttributionAmbiguous:
		notes = append(notes, "ambiguous scope: multiple events observed; do not sum")
	case execution.AttributionUnknown:
		notes = append(notes, "unknown attribution: counter scope could not be established")
	case execution.AttributionTurn:
	}
	if u.RejectedEvents > 0 {
		notes = append(notes, "some provider usage events were rejected during capture")
	}
	return notes
}

func defaultUsageLimitations() []string {
	return []string{
		"no token or USD totals are summed across attempts or ambiguous scopes",
		"provider-reported values are observations, not exact billing or invoices",
		"launch metadata reflects local .kvasir/executions records only; diagnostics and model guesses are excluded",
		"attempt count is distinct from successful launches, provider exit codes, and bus outcomes",
	}
}

func (t *usageTotals) add(av usageAttemptView) {
	t.Attempts++
	if av.Outcome == nil {
		t.UnknownCompletion++
		t.LaunchUnknown++
	} else {
		t.OutcomesRecorded++
		if av.Outcome.Started {
			t.LaunchesStarted++
		} else {
			t.LaunchesNotStarted++
		}
	}
	if av.UsageStatus == usageStatusObserved {
		t.WithUsage++
	} else {
		t.WithoutUsage++
	}
}

func getOrCreateGroup(byStm map[string]*usageStimulusGroup, stm string) *usageStimulusGroup {
	grp, ok := byStm[stm]
	if !ok {
		grp = &usageStimulusGroup{Stm: stm, Attempts: []usageAttemptView{}}
		byStm[stm] = grp
	}
	return grp
}

func sortedUsageGroups(byStm map[string]*usageStimulusGroup) []usageStimulusGroup {
	groups := make([]usageStimulusGroup, 0, len(byStm))
	for _, grp := range byStm {
		groups = append(groups, *grp)
	}
	slices.SortFunc(groups, func(a, b usageStimulusGroup) int {
		return cmp.Compare(a.Stm, b.Stm)
	})
	return groups
}

func isValidSafeID(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen || !isASCIIAlphaNum(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isSafeIDChar(s[i]) {
			return false
		}
	}
	return true
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isSafeIDChar(b byte) bool {
	return isASCIIAlphaNum(b) || b == '-' || b == '_' || b == '.'
}
