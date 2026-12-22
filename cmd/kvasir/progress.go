package main

import (
	"cmp"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/session"
	"github.com/razvan-grq/kvasir/internal/watch"
	"github.com/razvan-grq/kvasir/internal/worktree"
)

type progressState string

const (
	stateIdle    progressState = "idle"
	stateRunning progressState = "running"
	stateWaiting progressState = "waiting"
	stateBlocked progressState = "blocked"
	stateUnknown progressState = "unknown"
	stateSettled progressState = "settled"
)

// statusView embeds bus.Snapshot so existing JSON keys ("Bus", "Stimuli", "Handoffs")
// keep their exact names and values while adding "progress" as an additive field.
type statusView struct {
	bus.Snapshot
	Progress          statusProgress `json:"progress"`
	RetainedWorktrees []string       `json:"retained_worktrees,omitzero"`
}

type statusProgress struct {
	State         progressState      `json:"state"`
	Summary       string             `json:"summary"`
	TargetBranch  string             `json:"target_branch"`
	TargetCommit  model.CommitHash   `json:"target_commit,omitzero"`
	TargetHolders []string           `json:"target_holders"`
	EventCount    int                `json:"event_count"`
	LastAction    *confirmedAction   `json:"last_action"`
	Responsible   *actorAssignment   `json:"responsible"`
	NextAction    string             `json:"next_action"`
	Blockers      []blockerDetail    `json:"blockers"`
	Stimuli       []stimulusProgress `json:"stimuli"`
	Handoffs      []handoffProgress  `json:"handoffs"`
}

type confirmedAction struct {
	Seq        model.Seq         `json:"seq"`
	TsNs       int64             `json:"ts_ns"`
	Timestamp  string            `json:"timestamp,omitzero"`
	Verb       model.Verb        `json:"verb"`
	Actor      model.Actor       `json:"actor"`
	Stm        model.StimulusID  `json:"stm,omitzero"`
	HandoffID  model.HandoffID   `json:"handoff_id,omitzero"`
	Kind       model.HandoffKind `json:"kind,omitzero"`
	Round      int               `json:"round,omitzero"`
	Epoch      model.ClaimEpoch  `json:"epoch,omitzero"`
	FromStatus string            `json:"from_status,omitzero"`
	ToStatus   string            `json:"to_status,omitzero"`
	Verdict    model.Verdict     `json:"verdict,omitzero"`
	Reason     string            `json:"reason,omitzero"`
}

type actorAssignment struct {
	Family    model.FamilyID   `json:"family"`
	Role      string           `json:"role"`
	Stm       model.StimulusID `json:"stm,omitzero"`
	HandoffID model.HandoffID  `json:"handoff_id,omitzero"`
	Round     int              `json:"round,omitzero"`
	Epoch     model.ClaimEpoch `json:"epoch,omitzero"`
}

type blockerDetail struct {
	Kind          string           `json:"kind"`
	Code          string           `json:"code"`
	Family        model.FamilyID   `json:"family"`
	Role          string           `json:"role"`
	Stm           model.StimulusID `json:"stm,omitzero"`
	HandoffID     model.HandoffID  `json:"handoff_id,omitzero"`
	ReviewID      model.HandoffID  `json:"review_id,omitzero"`
	Round         int              `json:"round,omitzero"`
	Epoch         model.ClaimEpoch `json:"epoch,omitzero"`
	MissingBinary string           `json:"missing_binary,omitzero"`
	Diagnostic    string           `json:"diagnostic,omitzero"`
	Decision      string           `json:"decision,omitzero"`
	Summary       string           `json:"summary"`
	NextAction    string           `json:"next_action"`
}

type stimulusProgress struct {
	ID                model.StimulusID     `json:"id"`
	Owner             model.FamilyID       `json:"owner"`
	Status            model.StimulusStatus `json:"status"`
	State             progressState        `json:"state"`
	IntegrationBranch string               `json:"integration_branch,omitzero"`
	TestedCommit      model.CommitHash     `json:"tested_commit,omitzero"`
	LandingBranch     string               `json:"landing_branch,omitzero"`
	LandingCommit     model.CommitHash     `json:"landing_commit,omitzero"`
	FailedLandCommit  model.CommitHash     `json:"failed_land_commit,omitzero"`
	InspectDiff       string               `json:"inspect_diff,omitzero"`
	LastAction        *confirmedAction     `json:"last_action"`
	LastDecision      string               `json:"last_decision,omitzero"`
	Responsible       *actorAssignment     `json:"responsible"`
	Blocker           string               `json:"blocker,omitzero"`
	NextAction        string               `json:"next_action,omitzero"`
}

type handoffProgress struct {
	ID                  model.HandoffID     `json:"id"`
	Stm                 model.StimulusID    `json:"stm"`
	ParentID            model.HandoffID     `json:"parent_id,omitzero"`
	Kind                model.HandoffKind   `json:"kind"`
	Role                string              `json:"role"`
	Capability          model.Capability    `json:"capability"`
	Status              model.HandoffStatus `json:"status"`
	State               progressState       `json:"state"`
	Round               int                 `json:"round"`
	MaxRounds           int                 `json:"max_rounds"`
	Epoch               model.ClaimEpoch    `json:"epoch"`
	Holder              model.FamilyID      `json:"holder,omitzero"`
	ResponsibleFamily   model.FamilyID      `json:"responsible_family,omitzero"`
	ResponsibleRole     string              `json:"responsible_role,omitzero"`
	LeaseExpiresAt      string              `json:"lease_expires_at,omitzero"`
	BaseCommit          model.CommitHash    `json:"base_commit"`
	DeliveredCommit     model.CommitHash    `json:"delivered_commit,omitzero"`
	Worktree            string              `json:"worktree,omitzero"`
	WorktreeExists      bool                `json:"worktree_exists"`
	InspectDiff         string              `json:"inspect_diff,omitzero"`
	RequiresVerify      bool                `json:"requires_verify"`
	Verdict             string              `json:"verdict,omitzero"`
	ReviewHandoffID     model.HandoffID     `json:"review_handoff_id,omitzero"`
	ReviewGateSatisfied bool                `json:"review_gate_satisfied"`
	FindingIDs          []string            `json:"finding_ids"`
	ReportPublished     bool                `json:"report_published"`
	SessionName         string              `json:"session_name,omitzero"`
	ActivePID           int                 `json:"active_pid,omitzero"`
	ChildPID            int                 `json:"child_pid,omitzero"`
	Diagnostic          string              `json:"diagnostic,omitzero"`
	DiagnosticOutcome   string              `json:"diagnostic_outcome,omitzero"`
	Blocker             string              `json:"blocker,omitzero"`
	Reason              string              `json:"reason,omitzero"`
	NextAction          string              `json:"next_action,omitzero"`
}

type diagRecord struct {
	diag       session.AttemptDiagnostic
	path       string
	finishedNs int64
}

type launcherCheck struct {
	missingBin     string
	usesWakeWorker bool
	hasBinOverride bool
	detail         string
}

type inspectEnv struct {
	repoDir       string
	nowNs         int64
	snap          bus.Snapshot
	cfg           model.Config
	cfgErr        error
	targetCommit  model.CommitHash
	targetHolders []string
	events        eventsSummary
	sessions      []session.Entry
	diagnostics   []diagRecord
	ctxReader     *roContextReader
	launchers     map[model.FamilyID]launcherCheck
	wipByFamily   map[model.FamilyID]int
	stmByID       map[model.StimulusID]model.Stimulus
}

type eventsSummary struct {
	count int
	last  *confirmedAction
	byStm map[model.StimulusID]confirmedAction
}

func statusHelpText() string {
	return `kvasir status — read-only diagnosis of progress, stalls, verdicts, diffs, and safe next actions

USAGE
  kvasir [global flags] status

DESCRIPTION
  Inspects the live bus snapshot, committed kvasir.toml wake commands, events.jsonl,
  session registry PIDs, attempt diagnostics, shared-context briefs/decisions/reports,
  and Git refs/worktrees without mutating state. Inspection never claims, wakes,
  retries, alters leases, or appends bus events.

EXAMPLES
  kvasir status                         Human summary of progress, blockers, diffs, and next step
  kvasir --json status                  Full bus snapshot plus additive data.progress JSON object
  kvasir --repo /path/to/repo status    Inspect a repository from another directory

REPORTED STATES
  running   Live tracked active_pid or child_pid in .kvasir/sessions/registry.json owns the turn.
  waiting   Work is queued on a healthy boundary with a runnable wake_cmd and no failure record.
  blocked   Evidence shows work cannot advance automatically (missing_launcher, incomplete_owner_decision,
            incomplete_turn, context_missing, failed_settle, failed_land, target_branch_checked_out,
            integration_head_unverified, handoff_dlq, no_eligible_family, stimulus_escalated, bus_incident,
            or invalid_config).
  unknown   A handoff is claimed with an unexpired lease, no live tracked session PID, and no failure
            diagnostic (e.g. manual claim or untracked runner), or post-turn check failed.
  settled   All stimuli have landed on target_branch (or handoff reached terminal settled state).
  idle      Bus is initialized and healthy with zero stimuli opened yet.

RELATED COMMANDS
  Progress & blockers:     kvasir status  (or: kvasir --json status)
  Config & event trace:    kvasir doctor
  Live session PIDs:       kvasir session list
  Source & brief check:    kvasir context check --stm <STM> --id <ID> --round <R> --kind <KIND>
  Accepted report check:   kvasir context match-report --stm <STM> --id <ID> --round <R> --epoch <E> --commit <SHA>
  Owner decisions log:     .kvasir/context/<STM>/decisions.jsonl
  Attempt diagnostics:     .kvasir/sessions/diagnostics/<INVOCATION>-a<ATTEMPT>.json
  In-flight worktree diff: git -C <worktree> diff <base_commit>
  Delivered slice diff:    git -C <repo> diff <base_commit>..<delivered_commit>
  Target branch & holders: git -C <repo> worktree list && git -C <repo> rev-parse refs/heads/<target_branch>
`
}

func missingCLIFixHint(family model.FamilyID, bin string, isPathOverride bool) string {
	target := strconv.Quote(bin)
	if bin == "" {
		return "Install the missing launcher executable configured in kvasir.toml and verify readiness with: kvasir status"
	}
	if isPathOverride || filepath.Base(bin) != bin {
		if family != "" {
			return fmt.Sprintf("Install executable %s configured in families.%s.wake_cmd and verify readiness with: kvasir status", target, family)
		}
		return fmt.Sprintf("Install executable %s configured in kvasir.toml and verify readiness with: kvasir status", target)
	}
	if family != "" {
		return fmt.Sprintf("Install %s on PATH for families.%s.wake_cmd and verify readiness with: kvasir status", target, family)
	}
	return fmt.Sprintf("Install %s on PATH and verify readiness with: kvasir status", target)
}

func incompleteOwnerDecisionErrorFixHint() string {
	return "Run 'kvasir status' to inspect the stalled review decision and exact owner command without retrying."
}

func buildStatusView(ctx context.Context, repoDir string, trace []byte, ga *worktree.GitAdapter, snap bus.Snapshot) statusView {
	cleanRepo := cleanRepoPath(repoDir)
	cfg, cfgErr := worktree.NewTOMLConfigLoader(ga).Load(ctx, snap.Bus.TargetBranch)
	var targetCommit model.CommitHash
	var targetHolders []string
	if ga != nil && snap.Bus.TargetBranch != "" {
		tRef := "refs/heads/" + snap.Bus.TargetBranch
		if head, err := ga.Head(ctx, tRef); err == nil {
			targetCommit = head
		}
		if holders, err := ga.WorktreesWithRef(ctx, tRef); err == nil && len(holders) > 0 {
			targetHolders = holders
		}
	}
	if targetHolders == nil {
		targetHolders = []string{}
	}
	if ga != nil {
		snap.ObserveIntegrationHeads(ctx, ga)
	}
	evSum := readEventsSummary(trace)
	sessions, diags := readSessionsReadOnly(cleanRepo)
	ctxReader := openROContext(cleanRepo)
	defer ctxReader.close()

	nowNs := max(time.Now().UTC().UnixNano(), snap.Bus.LastNowNs)
	env := &inspectEnv{
		repoDir:       cleanRepo,
		nowNs:         nowNs,
		snap:          snap,
		cfg:           cfg,
		cfgErr:        cfgErr,
		targetCommit:  targetCommit,
		targetHolders: targetHolders,
		events:        evSum,
		sessions:      sessions,
		diagnostics:   diags,
		ctxReader:     ctxReader,
		launchers:     inspectAllLaunchers(cleanRepo, cfg, cfgErr),
		wipByFamily:   countClaimedWIP(snap.Handoffs),
		stmByID:       mapStimuliByID(snap.Stimuli),
	}
	return statusView{
		Snapshot:          snap,
		Progress:          deriveStatusProgress(ctx, ga, env),
		RetainedWorktrees: retainedWorktrees(ga, snap.Handoffs),
	}
}

func cleanRepoPath(repoDir string) string {
	if repoDir == "" {
		repoDir = "."
	}
	if abs, err := filepath.Abs(repoDir); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(repoDir)
}

func inspectAllLaunchers(repoDir string, cfg model.Config, cfgErr error) map[model.FamilyID]launcherCheck {
	out := make(map[model.FamilyID]launcherCheck, len(cfg.Families))
	if cfgErr != nil {
		return out
	}
	for fam, fc := range cfg.Families {
		out[fam] = inspectFamilyWakeCmd(repoDir, fam, fc.WakeCmd)
	}
	return out
}

func countClaimedWIP(list []model.Handoff) map[model.FamilyID]int {
	m := make(map[model.FamilyID]int)
	for i := range list {
		if list[i].Status == model.HandoffClaimed && list[i].ClaimedBy != nil {
			m[*list[i].ClaimedBy]++
		}
	}
	return m
}

func mapStimuliByID(list []model.Stimulus) map[model.StimulusID]model.Stimulus {
	m := make(map[model.StimulusID]model.Stimulus, len(list))
	for i := range list {
		m[list[i].ID] = list[i]
	}
	return m
}

func deriveStatusProgress(ctx context.Context, ga *worktree.GitAdapter, env *inspectEnv) statusProgress {
	blockers := collectGlobalBlockers(env)
	sortedHandoffs := sortedHandoffsCopy(env.snap.Handoffs)
	hProgress := make([]handoffProgress, 0, len(sortedHandoffs))
	hByStm := make(map[model.StimulusID][]handoffProgress, len(env.snap.Stimuli))

	for i := range sortedHandoffs {
		hp, hb := deriveHandoffProgress(env, sortedHandoffs[i])
		hProgress = append(hProgress, hp)
		hByStm[hp.Stm] = append(hByStm[hp.Stm], hp)
		if hb != nil {
			blockers = append(blockers, *hb)
		}
	}

	sortedStimuli := sortedStimuliCopy(env.snap.Stimuli)
	sProgress := make([]stimulusProgress, 0, len(sortedStimuli))
	for i := range sortedStimuli {
		sp, sb := deriveStimulusProgress(ctx, ga, env, sortedStimuli[i], hByStm[sortedStimuli[i].ID])
		sProgress = append(sProgress, sp)
		if sb != nil {
			blockers = append(blockers, *sb)
		}
	}

	state := rollupBusState(blockers, sProgress, hProgress)
	resp, nextAction, summary := summarizeBusProgress(env, state, blockers, sProgress, hProgress)
	return statusProgress{
		State:         state,
		Summary:       summary,
		TargetBranch:  env.snap.Bus.TargetBranch,
		TargetCommit:  env.targetCommit,
		TargetHolders: env.targetHolders,
		EventCount:    env.events.count,
		LastAction:    env.events.last,
		Responsible:   resp,
		NextAction:    nextAction,
		Blockers:      blockers,
		Stimuli:       sProgress,
		Handoffs:      hProgress,
	}
}

func collectGlobalBlockers(env *inspectEnv) []blockerDetail {
	blockers := make([]blockerDetail, 0, 2)
	if env.snap.Bus.Mode == model.ModeIncident {
		reason := "bus is in incident mode"
		var stmID model.StimulusID
		if env.snap.Bus.Halt != nil {
			reason = fmt.Sprintf("bus halted by %s: %s", env.snap.Bus.Halt.Caller, env.snap.Bus.Halt.Reason)
			if env.snap.Bus.Halt.Stm != nil {
				stmID = *env.snap.Bus.Halt.Stm
			}
		}
		blockers = append(blockers, blockerDetail{
			Kind:       "bus_incident",
			Code:       "KV-08",
			Family:     model.FamilyID(model.ActorHuman),
			Role:       "operator",
			Stm:        stmID,
			Summary:    reason,
			NextAction: `Run: kvasir resume --actor human --mode cruise --confirm --reason "<resolved>"`,
		})
	}
	if env.cfgErr != nil && hasActiveWork(env.snap) {
		blockers = append(blockers, blockerDetail{
			Kind:       "invalid_config",
			Code:       "KV-06",
			Family:     model.FamilyID(model.ActorHuman),
			Role:       "operator",
			Summary:    fmt.Sprintf("committed kvasir.toml on %s is missing or invalid: %v", env.snap.Bus.TargetBranch, env.cfgErr),
			NextAction: fmt.Sprintf("Commit a valid kvasir.toml to %s and verify with: kvasir doctor", env.snap.Bus.TargetBranch),
		})
	}
	return blockers
}

func hasActiveWork(snap bus.Snapshot) bool {
	for i := range snap.Stimuli {
		if snap.Stimuli[i].Status == model.StimulusActive {
			return true
		}
	}
	for i := range snap.Handoffs {
		if snap.Handoffs[i].Status.IsActive() {
			return true
		}
	}
	return false
}

func sortedStimuliCopy(src []model.Stimulus) []model.Stimulus {
	out := slices.Clone(src)
	slices.SortFunc(out, func(a, b model.Stimulus) int {
		if c := cmp.Compare(a.CreatedSeq, b.CreatedSeq); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

func sortedHandoffsCopy(src []model.Handoff) []model.Handoff {
	out := slices.Clone(src)
	slices.SortFunc(out, func(a, b model.Handoff) int {
		if c := cmp.Compare(a.Stm, b.Stm); c != 0 {
			return c
		}
		if c := cmp.Compare(a.CreatedSeq, b.CreatedSeq); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

func deriveStimulusProgress(
	ctx context.Context,
	ga *worktree.GitAdapter,
	env *inspectEnv,
	stm model.Stimulus,
	handoffs []handoffProgress,
) (stimulusProgress, *blockerDetail) {
	sp := stimulusProgress{
		ID:               stm.ID,
		Owner:            stm.Owner,
		Status:           stm.Status,
		TestedCommit:     stm.TestedCommit,
		FailedLandCommit: deref(stm.FailedLandCommit),
	}
	if ev, ok := env.events.byStm[stm.ID]; ok {
		evCopy := ev
		sp.LastAction = &evCopy
	}
	if dec, ok := env.ctxReader.latestDecision(stm.ID); ok {
		sp.LastDecision = dec.Summary
	}
	switch stm.Status {
	case model.StimulusSettled:
		populateSettledStimulus(ctx, ga, env, stm, handoffs, &sp)
		return sp, nil
	case model.StimulusEscalated:
		return populateEscalatedStimulus(stm, &sp)
	case model.StimulusActive:
		sp.IntegrationBranch = "kvasir/" + string(stm.ID) + "/integration"
		if stm.TestedCommit != "" && stm.TestedCommit != env.targetCommit && env.snap.Bus.TargetBranch != "" {
			sp.InspectDiff = fmt.Sprintf("git -C %s diff refs/heads/%s...%s",
				shellQuotePath(env.repoDir), env.snap.Bus.TargetBranch, stm.TestedCommit)
		}
		return populateActiveStimulus(env, stm, handoffs, &sp)
	}
	sp.State = stateUnknown
	return sp, nil
}

func populateSettledStimulus(
	ctx context.Context,
	ga *worktree.GitAdapter,
	env *inspectEnv,
	stm model.Stimulus,
	handoffs []handoffProgress,
	sp *stimulusProgress,
) {
	sp.State = stateSettled
	sp.LandingBranch = env.snap.Bus.TargetBranch
	sp.LandingCommit = resolveLandingCommit(ctx, ga, env.repoDir, env.snap.Bus.TargetBranch, env.targetCommit, stm.TestedCommit)
	if len(handoffs) > 0 && handoffs[0].BaseCommit != "" && sp.LandingCommit != "" {
		sp.InspectDiff = fmt.Sprintf("git -C %s diff %s..%s",
			shellQuotePath(env.repoDir), handoffs[0].BaseCommit, sp.LandingCommit)
	} else if sp.LandingCommit != "" {
		sp.InspectDiff = fmt.Sprintf("git -C %s show --stat %s", shellQuotePath(env.repoDir), sp.LandingCommit)
	}
	sp.NextAction = "Check conformance with: kvasir doctor"
}

func populateEscalatedStimulus(stm model.Stimulus, sp *stimulusProgress) (stimulusProgress, *blockerDetail) {
	sp.State = stateBlocked
	sp.Blocker = "stimulus_escalated"
	sp.Responsible = &actorAssignment{Family: model.FamilyID(model.ActorHuman), Role: "operator", Stm: stm.ID}
	sp.NextAction = "Inspect escalation history in .kvasir/events.jsonl and open a new stimulus when resolved."
	b := &blockerDetail{
		Kind:       "stimulus_escalated",
		Code:       "KV-15",
		Family:     model.FamilyID(model.ActorHuman),
		Role:       "operator",
		Stm:        stm.ID,
		Summary:    fmt.Sprintf("stimulus %s is in terminal escalated status", stm.ID),
		NextAction: sp.NextAction,
	}
	return *sp, b
}

func populateActiveStimulus(
	env *inspectEnv,
	stm model.Stimulus,
	handoffs []handoffProgress,
	sp *stimulusProgress,
) (stimulusProgress, *blockerDetail) {
	if isStimulusLandReady(stm, env.snap.Handoffs) {
		b := populateLandReadyStimulus(env, stm, sp)
		return *sp, b
	}
	if len(handoffs) == 0 {
		b := populateEmptyActiveStimulus(env, stm, sp)
		return *sp, b
	}
	rollupStimulusFromHandoffs(stm, handoffs, sp)
	return *sp, nil
}

func isStimulusLandReady(stm model.Stimulus, all []model.Handoff) bool {
	hasSettledImpl := false
	for i := range all {
		h := &all[i]
		if h.Stm != stm.ID {
			continue
		}
		if h.Status.IsActive() || h.Status == model.HandoffDLQ {
			return false
		}
		if h.Kind == model.KindImplement && h.Status == model.HandoffSettled {
			hasSettledImpl = true
		}
	}
	return hasSettledImpl
}

func populateLandReadyStimulus(env *inspectEnv, stm model.Stimulus, sp *stimulusProgress) *blockerDetail {
	sp.Responsible = &actorAssignment{Family: stm.Owner, Role: string(session.RoleOwner), Stm: stm.ID}
	if entry, ok := findOwnerSession(env.sessions, stm.Owner, stm.ID); ok && entryIsLive(entry) {
		sp.State = stateRunning
		sp.NextAction = "Monitor live owner land session with: kvasir session list"
		return nil
	}
	switch env.snap.LandState(stm) {
	case model.LandFailed:
		return blockFailedLand(env, stm, sp)
	case model.LandHeadUnverified:
		return blockUnverifiedHead(env, stm, sp)
	case model.LandEligible:
	}
	if len(env.targetHolders) > 0 {
		holder := env.targetHolders[0]
		return blockLand(stm, sp, "target_branch_checked_out",
			fmt.Sprintf("target branch %s is checked out in worktree %s", env.snap.Bus.TargetBranch, holder),
			fmt.Sprintf("Detach target branch %s in %s (git -C %s checkout --detach) then run: kvasir land --stm %s --actor %s",
				env.snap.Bus.TargetBranch, holder, shellQuotePath(holder), stm.ID, stm.Owner))
	}
	sp.NextAction = fmt.Sprintf("Run: kvasir land --stm %s --actor %s", stm.ID, stm.Owner)
	if b := landOwnerBlocker(env, stm, sp.NextAction); b != nil {
		sp.State = stateBlocked
		sp.Blocker = b.Kind
		sp.NextAction = b.NextAction
		return b
	}
	sp.State = stateWaiting
	return nil
}

func blockFailedLand(env *inspectEnv, stm model.Stimulus, sp *stimulusProgress) *blockerDetail {
	failed := *stm.FailedLandCommit
	return blockLand(stm, sp, "failed_land",
		fmt.Sprintf("prior land of %s failed at integration commit %s", stm.ID, failed),
		fmt.Sprintf("Do not retry land at %s. Inspect what the failed merge added with: git -C %s diff %s..%s. Delegate a corrective slice or escalate with: kvasir escalate --stm %s --actor %s",
			failed, shellQuotePath(env.repoDir), stm.TestedCommit, failed, stm.ID, stm.Owner))
}

// blockUnverifiedHead covers a missing, unreadable or unrecorded integration head. A settle or
// land that finishes between the bus and ref reads can cause it once, so ask for a second look.
func blockUnverifiedHead(env *inspectEnv, stm model.Stimulus, sp *stimulusProgress) *blockerDetail {
	head := env.snap.IntegrationHead(stm)
	summary := fmt.Sprintf("integration head %s of %s is neither its tested commit nor a current failed land", head.Commit, stm.ID)
	if head.Err != nil {
		summary = fmt.Sprintf("integration head of %s cannot be read: %v", stm.ID, head.Err)
	}
	return blockLand(stm, sp, "integration_head_unverified", summary,
		fmt.Sprintf("Do not land. Repeat kvasir status, and if this persists inspect: git -C %s log -1 refs/heads/%s",
			shellQuotePath(env.repoDir), sp.IntegrationBranch))
}

func blockLand(stm model.Stimulus, sp *stimulusProgress, kind, summary, next string) *blockerDetail {
	sp.State = stateBlocked
	sp.Blocker = kind
	sp.NextAction = next
	return &blockerDetail{
		Kind:       kind,
		Code:       "KV-19",
		Family:     stm.Owner,
		Role:       string(session.RoleOwner),
		Stm:        stm.ID,
		Summary:    summary,
		NextAction: next,
	}
}

func landOwnerBlocker(env *inspectEnv, stm model.Stimulus, next string) *blockerDetail {
	checkLauncher := env.snap.Bus.Mode != model.ModeIncident && env.cfgErr == nil
	if checkLauncher {
		if b := landLaunchBlocker(env, stm); b != nil {
			return b
		}
	}
	if rec, ok := findLatestCurrentOwnerDiagnostic(env, stm, model.Handoff{}); ok {
		return ownerDiagnosticBlocker(stm, model.Handoff{}, rec, next)
	}
	if lc := env.launchers[stm.Owner]; checkLauncher && lc.missingBin != "" {
		return markMissingLauncher(watch.LaunchTarget{Family: stm.Owner, Stm: stm.ID}, string(session.RoleOwner), lc, nil)
	}
	return nil
}

func populateEmptyActiveStimulus(env *inspectEnv, stm model.Stimulus, sp *stimulusProgress) *blockerDetail {
	sp.Responsible = &actorAssignment{Family: stm.Owner, Role: string(session.RoleOwner), Stm: stm.ID}
	if entry, ok := findOwnerSession(env.sessions, stm.Owner, stm.ID); ok && entryIsLive(entry) {
		sp.State = stateRunning
		sp.NextAction = "Monitor live owner session with: kvasir session list"
		return nil
	}
	if env.snap.Bus.Mode != model.ModeIncident && env.cfgErr == nil {
		if lc := env.launchers[stm.Owner]; lc.missingBin != "" {
			b := markMissingLauncher(watch.LaunchTarget{Family: stm.Owner, Stm: stm.ID}, string(session.RoleOwner), lc, nil)
			sp.State = stateBlocked
			sp.Blocker = "missing_launcher"
			sp.NextAction = b.NextAction
			return b
		}
	}
	sp.State = stateWaiting
	sp.NextAction = fmt.Sprintf("Publish source/brief and delegate first slice: kvasir delegate --stm %s --id H-0001 --dedupe d1 --kind implement --cap core --write <path> --actor %s",
		stm.ID, stm.Owner)
	return nil
}

func rollupStimulusFromHandoffs(stm model.Stimulus, handoffs []handoffProgress, sp *stimulusProgress) {
	chosen := selectFocusHandoff(handoffs)
	sp.State = chosen.State
	sp.Blocker = chosen.Blocker
	sp.NextAction = chosen.NextAction
	if chosen.ResponsibleFamily != "" {
		sp.Responsible = &actorAssignment{
			Family:    chosen.ResponsibleFamily,
			Role:      chosen.ResponsibleRole,
			Stm:       stm.ID,
			HandoffID: chosen.ID,
			Round:     chosen.Round,
			Epoch:     chosen.Epoch,
		}
	}
}

func selectFocusHandoff(handoffs []handoffProgress) handoffProgress {
	best := handoffs[0]
	for i := 1; i < len(handoffs); i++ {
		if handoffFocusScore(handoffs[i]) > handoffFocusScore(best) {
			best = handoffs[i]
		}
	}
	return best
}

func handoffFocusScore(hp handoffProgress) int {
	score := statePriority(hp.State) * 10
	if hp.Status == model.HandoffReady || hp.Status == model.HandoffClaimed {
		score += 2
	} else if hp.Kind.IsReview() && hp.Status.IsActive() {
		score++
	}
	return score
}

func statePriority(s progressState) int {
	switch s {
	case stateBlocked:
		return 5
	case stateRunning:
		return 4
	case stateUnknown:
		return 3
	case stateWaiting:
		return 2
	case stateSettled:
		return 1
	case stateIdle:
		return 0
	}
	return 0
}

func rollupBusState(blockers []blockerDetail, stimuli []stimulusProgress, handoffs []handoffProgress) progressState {
	if len(blockers) > 0 {
		return stateBlocked
	}
	best := stateIdle
	for i := range stimuli {
		if statePriority(stimuli[i].State) > statePriority(best) {
			best = stimuli[i].State
		}
	}
	for i := range handoffs {
		if statePriority(handoffs[i].State) > statePriority(best) {
			best = handoffs[i].State
		}
	}
	return best
}

func summarizeBusProgress(
	env *inspectEnv,
	state progressState,
	blockers []blockerDetail,
	stimuli []stimulusProgress,
	handoffs []handoffProgress,
) (*actorAssignment, string, string) {
	if len(blockers) > 0 {
		b := blockers[0]
		resp := &actorAssignment{
			Family:    b.Family,
			Role:      b.Role,
			Stm:       b.Stm,
			HandoffID: cmp.Or(b.HandoffID, b.ReviewID),
			Round:     b.Round,
			Epoch:     b.Epoch,
		}
		summary := fmt.Sprintf("%s on %s (%s): %s", b.Kind, b.Family, b.Role, b.Summary)
		return resp, b.NextAction, summary
	}
	switch state {
	case stateBlocked:
		return nil, "Check conformance with: kvasir doctor", "blocked"
	case stateRunning, stateUnknown, stateWaiting:
		return summarizeActiveProgress(state, stimuli, handoffs)
	case stateSettled:
		return summarizeSettledProgress(env, stimuli)
	case stateIdle:
		return nil, "Open a stimulus with: kvasir open --stm STM-0001 --actor <family>", "bus initialized with no stimuli"
	}
	return nil, "Check conformance with: kvasir doctor", string(state)
}

func summarizeActiveProgress(
	state progressState,
	stimuli []stimulusProgress,
	handoffs []handoffProgress,
) (*actorAssignment, string, string) {
	var best *handoffProgress
	for i := range handoffs {
		hp := &handoffs[i]
		if hp.State != state {
			continue
		}
		if best == nil || handoffFocusScore(*hp) > handoffFocusScore(*best) {
			best = hp
		}
	}
	if best != nil {
		var resp *actorAssignment
		if best.ResponsibleFamily != "" {
			resp = &actorAssignment{
				Family:    best.ResponsibleFamily,
				Role:      best.ResponsibleRole,
				Stm:       best.Stm,
				HandoffID: best.ID,
				Round:     best.Round,
				Epoch:     best.Epoch,
			}
		}
		return resp, best.NextAction, fmt.Sprintf("%s/%s r%d/e%d: %s", best.Stm, best.ID, best.Round, best.Epoch, best.Reason)
	}
	for i := range stimuli {
		sp := &stimuli[i]
		if sp.State == state {
			return sp.Responsible, sp.NextAction, fmt.Sprintf("%s: %s", sp.ID, sp.NextAction)
		}
	}
	return nil, "Check conformance with: kvasir doctor", string(state)
}

// summarizeSettledProgress names a landing only when a single stimulus exists.
// Stimuli are sorted by creation, which says nothing about landing order, so
// several stimuli get a count and the observed target head instead.
func summarizeSettledProgress(env *inspectEnv, stimuli []stimulusProgress) (*actorAssignment, string, string) {
	const next = "Check conformance with: kvasir doctor"
	if len(stimuli) == 1 && stimuli[0].LandingCommit != "" {
		only := stimuli[0]
		return nil, next, fmt.Sprintf("landed %s on %s at %s", only.ID, only.LandingBranch, only.LandingCommit)
	}
	summary := fmt.Sprintf("settled %d stimuli on %s", len(stimuli), env.snap.Bus.TargetBranch)
	if env.targetCommit != "" {
		summary += fmt.Sprintf(" (current target head %s)", env.targetCommit)
	}
	return nil, next, summary
}

func resolveLandingCommit(
	ctx context.Context,
	ga *worktree.GitAdapter,
	repoDir string,
	targetBranch string,
	targetCommit model.CommitHash,
	testedCommit model.CommitHash,
) model.CommitHash {
	if testedCommit == "" || targetCommit == testedCommit {
		return testedCommit
	}
	if ga == nil {
		return ""
	}
	if ok, err := ga.IsAncestor(ctx, testedCommit, targetCommit); err != nil || !ok {
		return ""
	}
	// KV-19 leaves tested_commit at the integration tip. A sync landing
	// advances the target from the merge's SECOND parent. Topology alone
	// cannot distinguish that from an unrelated later merge.
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "reflog", "show", "--format=%H %P", "refs/heads/"+targetBranch)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return landingFromReflog(string(out), testedCommit)
}

func landingFromReflog(log string, testedCommit model.CommitHash) model.CommitHash {
	var candidate model.CommitHash
	var previous string
	for line := range strings.Lines(log) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == string(testedCommit) {
			return testedCommit
		}
		if candidate != "" && fields[0] == previous {
			return candidate
		}
		candidate = ""
		if len(fields) == 3 && fields[1] == string(testedCommit) {
			candidate = model.CommitHash(fields[0])
			previous = fields[2]
		}
	}
	return ""
}

func allEligibleFamilies(h model.Handoff, cfg model.Config) []model.FamilyID {
	ranked := cfg.Ranked(h.Capability, h.Kind)
	out := make([]model.FamilyID, 0, len(ranked))
	add := func(f model.FamilyID) {
		if slices.Contains(h.ExcludeFamilies, f) || slices.Contains(h.TriedFamilies, f) || slices.Contains(out, f) {
			return
		}
		if _, ok := cfg.Families[f]; !ok {
			return
		}
		out = append(out, f)
	}
	if h.PreferFamily != nil && slices.Contains(ranked, *h.PreferFamily) {
		add(*h.PreferFamily)
	}
	for _, f := range ranked {
		add(f)
	}
	return out
}

func eligibleFamiliesUnderWIP(h model.Handoff, cfg model.Config, wip map[model.FamilyID]int) []model.FamilyID {
	all := allEligibleFamilies(h, cfg)
	out := make([]model.FamilyID, 0, len(all))
	for _, f := range all {
		if wip[f] < cfg.Families[f].MaxWIP {
			out = append(out, f)
		}
	}
	return out
}

func deref[T any](p *T) (v T) {
	if p != nil {
		return *p
	}
	return v
}
