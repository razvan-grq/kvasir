package session

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"github.com/razvan-grq/kvasir/internal/brief"
	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/watch"
)

// BusPort is the narrow consumer-owned port satisfied by *bus.Bus.
type BusPort interface {
	Status(ctx context.Context) (bus.Snapshot, error)
	LoadConfig(ctx context.Context) (model.Config, error)
	Claim(ctx context.Context, actor model.FamilyID) (model.Handoff, error)
	Release(ctx context.Context, id model.HandoffID, actor model.FamilyID, epoch model.ClaimEpoch, retryAfterS int64) (model.Handoff, error)
}

// ExecResult captures stdout and exit error from a headless provider invocation.
type ExecResult struct {
	Stdout []byte
	Err    error
}

// Runner executes a single headless CLI invocation in dir with extraEnv.
type Runner interface {
	Run(ctx context.Context, bin string, args []string, dir string, extraEnv []string) ExecResult
}

// OSRunner invokes provider binaries directly (no shell).
type OSRunner struct{}

// Run executes bin with args inside dir.
func (OSRunner) Run(ctx context.Context, bin string, args []string, dir string, extraEnv []string) ExecResult {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	return ExecResult{Stdout: stdout.Bytes(), Err: err}
}

// WorkerAdapter connects watch.WakeEvent hints to capacity-gated KV-12 claims,
// named repo-scoped sessions, shared KVASIR_CONTEXT_DIR briefs, and provider CLIs.
type WorkerAdapter struct {
	primaryRepo string
	repoSlug    string
	bus         BusPort
	registry    *Registry
	ctxStore    *brief.Store
	provider    Provider
	runner      Runner

	mu       sync.Mutex
	reserved map[model.FamilyID]int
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
		reserved:    make(map[model.FamilyID]int),
	}
}

// HandleWake dispatches either an owner wake (no claim) or a capacity-gated worker wake (claim-then-bind).
func (a *WorkerAdapter) HandleWake(ctx context.Context, ev watch.WakeEvent) error {
	if ev.Type == watch.WakeReady {
		return a.handleReadyWake(ctx, ev)
	}
	return a.handleOwnerWake(ctx, ev)
}

func (a *WorkerAdapter) handleOwnerWake(ctx context.Context, ev watch.WakeEvent) error {
	snap, err := a.bus.Status(ctx)
	if err != nil {
		return err
	}
	stm, ok := findStimulus(snap.Stimuli, ev.Stm)
	if !ok || stm.Status != model.StimulusActive || stm.Owner != ev.Family {
		return nil // stale wake hint — discard
	}
	ctxDir, err := a.ctxStore.StimulusDir(stm.ID)
	if err != nil {
		return err
	}
	name := LogicalName(ev.Family, a.repoSlug, stm.ID, RoleOwner, "")
	entry, err := a.registry.Acquire(Entry{
		LogicalName: name,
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
	return a.invokeWithRebuild(ctx, entry, a.primaryRepo, ctxDir, ev, prompt)
}

func (a *WorkerAdapter) handleReadyWake(ctx context.Context, ev watch.WakeEvent) error {
	cfg, err := a.bus.LoadConfig(ctx)
	if err != nil {
		return err
	}
	maxWIP := max(cfg.Families[ev.Family].MaxWIP, 1)
	if !a.reserveSlot(ev.Family, maxWIP) {
		return fmt.Errorf("no free execution capacity for family %q (%d/%d)", ev.Family, maxWIP, maxWIP)
	}
	defer a.releaseSlot(ev.Family)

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
	releaseClaim := func() {
		_, _ = a.bus.Release(ctx, h.ID, family, h.ClaimEpoch, 5)
	}
	ctxDir, prompt, err := a.prepareWorkerPrompt(family, h)
	if err != nil {
		releaseClaim()
		return err
	}
	wtDir := worktreeDir(a.primaryRepo, h.Stm, h.ID, h.ClaimEpoch)
	role := roleForKind(h.Kind)
	name := LogicalName(family, a.repoSlug, h.Stm, role, h.ID)
	entry, err := a.registry.Acquire(Entry{
		LogicalName: name,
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
		releaseClaim()
		return err
	}
	_ = a.registry.BindWorktree(name, wtDir, h.ClaimEpoch)
	ev := watch.WakeEvent{
		Type:       watch.WakeReady,
		Family:     family,
		Stm:        h.Stm,
		HandoffID:  h.ID,
		Kind:       h.Kind,
		Capability: h.Capability,
		Round:      h.Round,
		Epoch:      h.ClaimEpoch,
		Reason:     fmt.Sprintf("assigned %s %s", h.Kind, h.ID),
	}
	err = a.invokeWithRebuild(ctx, entry, wtDir, ctxDir, ev, prompt)
	if err != nil {
		releaseClaim()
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
		var delivered model.CommitHash
		if h.BaseCommit != "" {
			delivered = h.BaseCommit
		}
		rc, err := a.ctxStore.BuildReviewPromptContext(h.Stm, h.ID, h.Round, delivered)
		if err != nil {
			return "", "", err
		}
		return ctxDir, BuildReviewPrompt(h, family, rc, ctxDir, wtDir), nil
	}
	src, br, err := a.ctxStore.CheckBriefForWork(h.Stm, h.ID, h.Round)
	if err != nil {
		return "", "", err
	}
	return ctxDir, BuildImplementPrompt(h, family, src, br, ctxDir, wtDir), nil
}

func (a *WorkerAdapter) invokeWithRebuild(ctx context.Context, entry Entry, dir, ctxDir string, ev watch.WakeEvent, prompt string) error {
	extraEnv := append(ev.EnvVars(), brief.EnvContextDir+"="+ctxDir)
	res, assignedID, err := a.runOnce(ctx, entry, dir, extraEnv, prompt)
	if err != nil {
		_ = a.registry.Release(entry.LogicalName, "")
		return err
	}
	if res.Err != nil && entry.ProviderSessionID != "" {
		// Lost/expired provider session: clear stored ID and rebuild once from live bus state + context.
		_ = a.registry.ResetProviderID(entry.LogicalName)
		entry.ProviderSessionID = ""
		res, assignedID, err = a.runOnce(ctx, entry, dir, extraEnv, prompt)
		if err != nil {
			_ = a.registry.Release(entry.LogicalName, "")
			return err
		}
	}
	sessionID := a.provider.ExtractSessionID(res.Stdout)
	if sessionID == "" {
		sessionID = assignedID
	}
	_ = a.registry.Release(entry.LogicalName, sessionID)
	return res.Err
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
	return a.runner.Run(ctx, bin, args, dir, extraEnv), assignedID, nil
}

func (a *WorkerAdapter) reserveSlot(family model.FamilyID, maxWIP int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reserved[family] >= maxWIP {
		return false
	}
	a.reserved[family]++
	return true
}

func (a *WorkerAdapter) releaseSlot(family model.FamilyID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reserved[family] > 0 {
		a.reserved[family]--
	}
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
