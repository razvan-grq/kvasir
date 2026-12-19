package session

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

// EnvRepo points every worker and owner subprocess at the primary repository root (GR-45).
const EnvRepo = "KVASIR_REPO"

// BusPort is the narrow consumer-owned port satisfied by *bus.Bus.
type BusPort interface {
	Status(ctx context.Context) (bus.Snapshot, error)
	LoadConfig(ctx context.Context) (model.Config, error)
	Claim(ctx context.Context, actor model.FamilyID) (model.Handoff, error)
	Release(ctx context.Context, id model.HandoffID, actor model.FamilyID, epoch model.ClaimEpoch, retryAfterS int64) (model.Handoff, error)
}

// ExecResult captures stdout, stderr, start status, and exit error from a headless provider invocation.
type ExecResult struct {
	Started bool
	Stdout  []byte
	Stderr  []byte
	Err     error
}

// Runner executes a single headless CLI invocation in dir with extraEnv.
type Runner interface {
	Run(ctx context.Context, bin string, args []string, dir string, extraEnv []string) ExecResult
}

// PIDCallbackRunner is an optional extension notifying the caller of the spawned child PID (GR-50).
type PIDCallbackRunner interface {
	RunWithPID(ctx context.Context, bin string, args []string, dir string, extraEnv []string, onStart func(pid int)) ExecResult
}

// OSRunner invokes provider binaries directly (no shell), recording child PID on Start.
type OSRunner struct{}

// Run executes bin with args inside dir.
func (r OSRunner) Run(ctx context.Context, bin string, args []string, dir string, extraEnv []string) ExecResult {
	return r.RunWithPID(ctx, bin, args, dir, extraEnv, nil)
}

// RunWithPID starts bin directly and invokes onStart(pid) immediately after Start succeeds.
func (OSRunner) RunWithPID(ctx context.Context, bin string, args []string, dir string, extraEnv []string, onStart func(int)) ExecResult {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderr)
	if err := cmd.Start(); err != nil {
		return ExecResult{Started: false, Stderr: stderr.Bytes(), Err: err}
	}
	if onStart != nil && cmd.Process != nil {
		onStart(cmd.Process.Pid)
	}
	err := cmd.Wait()
	return ExecResult{Started: true, Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), Err: err}
}

// WorkerAdapter connects watch.WakeEvent hints to cross-process capacity-gated KV-12 claims,
// collision-free repo-scoped sessions, shared KVASIR_CONTEXT_DIR briefs, and provider CLIs.
type WorkerAdapter struct {
	primaryRepo string
	repoSlug    string
	bus         BusPort
	registry    *Registry
	ctxStore    *brief.Store
	provider    Provider
	runner      Runner
	logger      io.Writer
	lookPath    func(string) (string, error)
}

// NewWorkerAdapter constructs a WorkerAdapter for one family/provider against primaryRepo.
func NewWorkerAdapter(
	primaryRepo string,
	b BusPort,
	reg *Registry,
	ctxStore *brief.Store,
	provider Provider,
	runner Runner,
) *WorkerAdapter {
	abs, _ := filepath.Abs(primaryRepo)
	if runner == nil {
		runner = OSRunner{}
	}
	return &WorkerAdapter{
		primaryRepo: abs,
		repoSlug:    filepath.Base(abs),
		bus:         b,
		registry:    reg,
		ctxStore:    ctxStore,
		provider:    provider,
		runner:      runner,
		logger:      os.Stderr,
		lookPath:    exec.LookPath,
	}
}

// HandleWake dispatches either an owner wake (no claim) or a capacity-gated worker wake (claim-then-bind).
func (a *WorkerAdapter) HandleWake(ctx context.Context, ev watch.WakeEvent) error {
	if ev.Type == watch.WakeReady {
		return a.handleReadyWake(ctx, ev)
	}
	return a.handleOwnerWake(ctx, ev)
}

func (a *WorkerAdapter) reserveFamilySlot(cfg model.Config, family model.FamilyID, tag string) (string, error) {
	slotID, err := newUUIDv4()
	if err != nil {
		return "", err
	}
	maxWIP := max(cfg.Families[family].MaxWIP, 1)
	if err := a.registry.ReserveSlot(family, maxWIP, slotID, tag); err != nil {
		return "", err
	}
	return slotID, nil
}

func (a *WorkerAdapter) handleOwnerWake(ctx context.Context, ev watch.WakeEvent) error {
	cfg, err := a.bus.LoadConfig(ctx)
	if err != nil {
		return err
	}
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return err
	}
	stm, ok := findStimulus(snap.Stimuli, ev.Stm)
	if !ok || stm.Status != model.StimulusActive || stm.Owner != ev.Family {
		return nil // stale wake hint — discard
	}
	if err := a.preflightBinary(); err != nil {
		return err
	}
	slotID, err := a.reserveFamilySlot(cfg, ev.Family, "owner:"+string(stm.ID))
	if err != nil {
		return err
	}
	defer func() { _ = a.registry.ReleaseSlot(slotID) }()

	ctxDir, err := a.ctxStore.StimulusDir(stm.ID)
	if err != nil {
		return err
	}
	entry, err := a.registry.Acquire(Entry{
		Key:         Key(a.primaryRepo, ev.Family, stm.ID, RoleOwner, ""),
		LogicalName: LogicalName(ev.Family, a.repoSlug, stm.ID, RoleOwner, ""),
		Family:      ev.Family,
		Provider:    a.provider.Name(),
		Role:        RoleOwner,
		Stm:         stm.ID,
		WorktreeDir: a.primaryRepo,
	})
	if err != nil {
		return err
	}
	prompt := BuildOwnerPrompt(stm, string(ev.Type), ctxDir, ev.Reason)
	_, err = a.invokeWithRebuild(ctx, entry, a.primaryRepo, ctxDir, ev, prompt, nil)
	return err
}

func (a *WorkerAdapter) handleReadyWake(ctx context.Context, ev watch.WakeEvent) error {
	cfg, err := a.bus.LoadConfig(ctx)
	if err != nil {
		return err
	}
	// GR-59: preflight known setup failures BEFORE claiming so reoffer budget is not burned.
	if err := a.preflightBinary(); err != nil {
		return err
	}
	if err := a.preflightHintedBrief(ctx, ev); err != nil {
		return err
	}
	// GR-51: reserve cross-process execution capacity BEFORE calling claim.
	slotID, err := a.reserveFamilySlot(cfg, ev.Family, "ready:"+string(ev.HandoffID))
	if err != nil {
		return err
	}
	defer func() { _ = a.registry.ReleaseSlot(slotID) }()

	if stale, err := a.isReadyHintStale(ctx, ev); err != nil || stale {
		return err
	}
	// KV-12: claim may return handoff B even when the wake hint named A.
	assigned, err := a.bus.Claim(ctx, ev.Family)
	if err != nil {
		if bus.IsKind(err, bus.KindNotFound) || bus.IsKind(err, bus.KindConflict) {
			return nil // already claimed, drained, or excluded — discard cleanly
		}
		return err
	}
	return a.runAssigned(ctx, ev.Family, assigned)
}

func (a *WorkerAdapter) preflightBinary() error {
	bin := a.provider.Binary()
	if bin == "" {
		return fmt.Errorf("%w: empty provider binary", ErrMissingCLI)
	}
	if _, err := a.lookPath(bin); err != nil {
		return fmt.Errorf("%w: %s (%w)", ErrMissingCLI, bin, err)
	}
	return nil
}

func (a *WorkerAdapter) preflightHintedBrief(_ context.Context, ev watch.WakeEvent) error {
	if ev.Stm == "" || ev.HandoffID == "" || ev.Kind == "" || ev.Round < 1 {
		return nil
	}
	if _, _, err := a.ctxStore.CheckBriefForAssignment(ev.Stm, ev.HandoffID, ev.Round, ev.Kind); err != nil {
		return fmt.Errorf("%w: %w", ErrContextMissing, err)
	}
	return nil
}

func (a *WorkerAdapter) isReadyHintStale(ctx context.Context, ev watch.WakeEvent) (bool, error) {
	if ev.HandoffID == "" {
		return false, nil
	}
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return false, err
	}
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		if h.ID == ev.HandoffID {
			return h.Status != model.HandoffReady, nil
		}
	}
	return false, nil
}

func (a *WorkerAdapter) runAssigned(ctx context.Context, family model.FamilyID, h model.Handoff) error {
	releaseClaim := func(cause string) {
		if _, relErr := a.bus.Release(ctx, h.ID, family, h.ClaimEpoch, 5); relErr != nil {
			_, _ = fmt.Fprintf(a.logger, "session: failed to release unstartable claim %s (epoch %d, cause=%s): %v\n",
				h.ID, h.ClaimEpoch, cause, relErr)
		}
	}
	ctxDir, prompt, err := a.prepareWorkerPrompt(family, h)
	if err != nil {
		// GR-59: genuinely unstartable authorized claim (e.g. KV-12 switched to B with missing brief) MUST release.
		releaseClaim("context check failed")
		return fmt.Errorf("%w: %w", ErrContextMissing, err)
	}
	wtDir := worktreeDir(a.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	role := roleForKind(h.Kind)
	key := Key(a.primaryRepo, family, h.Stm, role, h.ID)
	entry, err := a.registry.Acquire(Entry{
		Key:         key,
		LogicalName: LogicalName(family, a.repoSlug, h.Stm, role, h.ID),
		Family:      family,
		Provider:    a.provider.Name(),
		Role:        role,
		Stm:         h.Stm,
		HandoffID:   h.ID,
		WorktreeDir: wtDir,
		Epoch:       h.ClaimEpoch,
	})
	if err != nil {
		// Never queue a claimed task behind a busy session.
		releaseClaim("session busy")
		return err
	}
	_ = a.registry.BindWorktree(entry.Key, entry.InvocationID, wtDir, h.ClaimEpoch)
	ev := watch.WakeEvent{
		Type: watch.WakeReady, Family: family, Stm: h.Stm, HandoffID: h.ID,
		Kind: h.Kind, Capability: h.Capability, Round: h.Round, Epoch: h.ClaimEpoch,
		Reason: fmt.Sprintf("assigned %s %s", h.Kind, h.ID),
	}
	started, err := a.invokeWithRebuild(ctx, entry, wtDir, ctxDir, ev, prompt, &h)
	if err != nil && !started {
		// GR-59: release ONLY when provider never started; after start, preserve epoch for partial progress.
		releaseClaim("provider failed to start")
	}
	return err
}

func (a *WorkerAdapter) prepareWorkerPrompt(family model.FamilyID, h model.Handoff) (string, string, error) {
	ctxDir, err := a.ctxStore.StimulusDir(h.Stm)
	if err != nil {
		return "", "", err
	}
	wtDir := worktreeDir(a.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	if h.Kind.IsReview() {
		rc, err := a.ctxStore.BuildReviewPromptContext(h.Stm, h.ID, h.Round, h.BaseCommit)
		if err != nil {
			return "", "", err
		}
		if rc.Brief.Kind != h.Kind {
			return "", "", fmt.Errorf("brief kind %q != assigned kind %q", rc.Brief.Kind, h.Kind)
		}
		return ctxDir, BuildReviewPrompt(h, family, rc, ctxDir, wtDir), nil
	}
	// GR-54: verify embedded stm, handoff, round, kind, and objective_revision.
	src, br, err := a.ctxStore.CheckBriefForAssignment(h.Stm, h.ID, h.Round, h.Kind)
	if err != nil {
		return "", "", err
	}
	return ctxDir, BuildImplementPrompt(h, family, src, br, ctxDir, wtDir), nil
}

func (a *WorkerAdapter) invokeWithRebuild(
	ctx context.Context,
	entry Entry,
	dir string,
	ctxDir string,
	ev watch.WakeEvent,
	prompt string,
	assigned *model.Handoff,
) (bool, error) {
	// GR-45: always export primary KVASIR_REPO so commands from worktrees hit the primary bus.
	extraEnv := append(ev.EnvVars(), EnvRepo+"="+a.primaryRepo, brief.EnvContextDir+"="+ctxDir)
	res, assignedID, err := a.runOnce(ctx, entry, dir, extraEnv, prompt)
	if err != nil {
		_ = a.registry.Release(entry.Key, entry.InvocationID, "")
		return false, err
	}
	// GR-49: rebuild ONLY on explicit provider session-loss evidence, NEVER on ordinary failure.
	if res.Err != nil && entry.ProviderSessionID != "" && a.provider.IsSessionLost(res) {
		if ok, refreshedPrompt := a.reverifyBeforeRebuild(ctx, ev.Family, assigned, prompt); ok {
			_ = a.registry.ResetProviderID(entry.Key, entry.InvocationID)
			entry.ProviderSessionID = ""
			res, assignedID, err = a.runOnce(ctx, entry, dir, extraEnv, refreshedPrompt)
			if err != nil {
				_ = a.registry.Release(entry.Key, entry.InvocationID, "")
				return res.Started, err
			}
		}
	}
	sessionID := a.provider.ExtractSessionID(res.Stdout)
	if sessionID == "" {
		sessionID = assignedID
	}
	_ = a.registry.Release(entry.Key, entry.InvocationID, sessionID)
	return res.Started, res.Err
}

// reverifyBeforeRebuild reloads live bus state before replaying in a fresh session (GR-49).
func (a *WorkerAdapter) reverifyBeforeRebuild(
	ctx context.Context,
	family model.FamilyID,
	assigned *model.Handoff,
	fallbackPrompt string,
) (bool, string) {
	if assigned == nil {
		return true, fallbackPrompt
	}
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return false, ""
	}
	for i := range snap.Handoffs {
		h := &snap.Handoffs[i]
		if h.ID != assigned.ID {
			continue
		}
		if h.Status != model.HandoffClaimed || h.ClaimEpoch != assigned.ClaimEpoch || h.ClaimedBy == nil || *h.ClaimedBy != family {
			return false, ""
		}
		_, prompt, err := a.prepareWorkerPrompt(family, *h)
		if err != nil {
			return false, ""
		}
		return true, prompt
	}
	return false, ""
}

func (a *WorkerAdapter) runOnce(ctx context.Context, entry Entry, dir string, extraEnv []string, prompt string) (ExecResult, string, error) {
	bin, args, assignedID, err := a.provider.BuildInvocation(InvocationRequest{
		LogicalName:       entry.LogicalName,
		ProviderSessionID: entry.ProviderSessionID,
		WorktreeDir:       dir,
		Prompt:            prompt,
	})
	if err != nil {
		return ExecResult{}, "", err
	}
	if pr, ok := a.runner.(PIDCallbackRunner); ok {
		return pr.RunWithPID(ctx, bin, args, dir, extraEnv, func(pid int) {
			_ = a.registry.SetChildPID(entry.Key, entry.InvocationID, pid)
		}), assignedID, nil
	}
	return a.runner.Run(ctx, bin, args, dir, extraEnv), assignedID, nil
}

func worktreeDir(primaryRepo string, stm model.StimulusID, hid model.HandoffID, epoch model.ClaimEpoch) string {
	safe := fmt.Sprintf("kvasir__%s__%s__e%d", stm, hid, epoch)
	return filepath.Join(primaryRepo, ".kvasir", "worktrees", safe)
}

func roleForKind(k model.HandoffKind) Role {
	switch k {
	case model.KindImplement:
		return RoleImplement
	case model.KindVerify:
		return RoleVerify
	case model.KindTiebreak:
		return RoleTiebreak
	default:
		return RoleImplement
	}
}

func findStimulus(list []model.Stimulus, id model.StimulusID) (model.Stimulus, bool) {
	for i := range list {
		if list[i].ID == id {
			return list[i], true
		}
	}
	return model.Stimulus{}, false
}
