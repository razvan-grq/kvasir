package bus_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/razvan-grq/kvasir/internal/bus"
	"github.com/razvan-grq/kvasir/internal/model"
)

type fakeClock struct {
	ns atomic.Int64
}

func newFakeClock(startNs int64) *fakeClock {
	c := &fakeClock{}
	c.ns.Store(startNs)
	return c
}

func (c *fakeClock) NowNs() int64 { return c.ns.Load() }

func (c *fakeClock) Advance(d time.Duration) { c.ns.Add(d.Nanoseconds()) }

func (c *fakeClock) Set(ns int64) { c.ns.Store(ns) }

type fakeConfigLoader struct {
	cfg model.Config
}

func (f fakeConfigLoader) Load(_ context.Context, _ string) (model.Config, error) {
	return f.cfg, nil
}

type fakeHoldout struct {
	cmd []string
	ok  bool
}

func (h fakeHoldout) HoldoutCmd() ([]string, bool) {
	return h.cmd, h.ok
}

type fakeRunner struct {
	mu      sync.Mutex
	err     error
	onRun   func(cmd []string, discard bool) error
	ranCmds [][]string
}

func (r *fakeRunner) Run(_ context.Context, cmd []string, _ time.Duration, discard bool) error {
	r.mu.Lock()
	r.ranCmds = append(r.ranCmds, slices.Clone(cmd))
	cb := r.onRun
	defaultErr := r.err
	r.mu.Unlock()
	if cb != nil {
		return cb(cmd, discard)
	}
	if defaultErr != nil {
		return fmt.Errorf("%w: %w", bus.ErrCheckFailed, defaultErr)
	}
	return nil
}

type fakeGit struct {
	pushed        []model.CommitHash // every outside push, oldest first
	mu            sync.Mutex
	refs          map[string]model.CommitHash
	parents       map[model.CommitHash][]model.CommitHash
	diffs         map[model.CommitHash]bus.DiffSummary
	worktrees     map[string]model.CommitHash
	checkedOut    map[string][]string
	wtErr         error
	casErr        error
	casAdvance    bool
	mergeConflict bool
	nextSeq       int
	onMerge       func()
}

func newFakeGit(mainHead model.CommitHash) *fakeGit {
	return &fakeGit{
		refs:      map[string]model.CommitHash{"refs/heads/main": mainHead},
		parents:   map[model.CommitHash][]model.CommitHash{mainHead: nil},
		diffs:     make(map[model.CommitHash]bus.DiffSummary),
		worktrees: make(map[string]model.CommitHash),
	}
}

func (g *fakeGit) addCommit(parent, commit model.CommitHash, diff bus.DiffSummary) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.parents[commit] = []model.CommitHash{parent}
	g.diffs[commit] = diff
}

// push moves the target branch to a new commit on top of its head, as an outside push would.
func (g *fakeGit) push(commit model.CommitHash) {
	const ref = "refs/heads/main"
	g.addCommit(g.refs[ref], commit, bus.DiffSummary{})
	g.refs[ref] = commit
	g.pushed = append(g.pushed, commit)
}

func (g *fakeGit) Head(_ context.Context, ref string) (model.CommitHash, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.refs[ref]
	if !ok {
		return "", fmt.Errorf("ref %s not found", ref)
	}
	return c, nil
}

func (g *fakeGit) IsAncestor(_ context.Context, ancestor, descendant model.CommitHash) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	visited := map[model.CommitHash]bool{}
	stack := []model.CommitHash{descendant}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == ancestor {
			return true, nil
		}
		if visited[cur] {
			continue
		}
		visited[cur] = true
		stack = append(stack, g.parents[cur]...)
	}
	return false, nil
}

func (g *fakeGit) Diff(_ context.Context, _, tip model.CommitHash) (bus.DiffSummary, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.diffs[tip], nil
}

func (g *fakeGit) MergeInWorktree(_ context.Context, base model.CommitHash, others []model.CommitHash) (bus.MergeResult, error) {
	g.mu.Lock()
	cb := g.onMerge
	conflict := g.mergeConflict
	g.mu.Unlock()
	if cb != nil {
		cb()
	}
	if conflict {
		return bus.MergeResult{Conflict: true}, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextSeq++
	merged := model.CommitHash(fmt.Sprintf("m%d", g.nextSeq))
	ps := make([]model.CommitHash, 0, 1+len(others))
	ps = append(ps, base)
	ps = append(ps, others...)
	g.parents[merged] = ps
	return bus.MergeResult{Commit: merged}, nil
}

func (g *fakeGit) CASUpdateRef(_ context.Context, ref string, expected, next model.CommitHash) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.casErr != nil {
		if g.casAdvance {
			g.refs[ref] = next
		}
		return g.casErr
	}
	if holders := g.checkedOut[ref]; len(holders) > 0 {
		return &bus.RefUpdateRefusedError{Ref: ref, Holders: holders}
	}
	cur := g.refs[ref]
	if cur != expected {
		return errors.New("CAS ref mismatch")
	}
	g.refs[ref] = next
	return nil
}

func (g *fakeGit) WorktreesWithRef(_ context.Context, ref string) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.wtErr != nil {
		return nil, g.wtErr
	}
	if holders := g.checkedOut[ref]; len(holders) > 0 {
		out := make([]string, len(holders))
		copy(out, holders)
		return out, nil
	}
	return nil, nil
}

func (g *fakeGit) CreateWorktree(_ context.Context, branch string, base model.CommitHash) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.worktrees[branch] = base
	return nil
}

func (g *fakeGit) RemoveWorktree(_ context.Context, branch string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.worktrees, branch)
	return nil
}

func (g *fakeGit) DeleteRef(_ context.Context, ref string, expected model.CommitHash) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refs[ref] != expected {
		return fmt.Errorf("ref %s changed", ref)
	}
	delete(g.refs, ref)
	return nil
}

func defaultTestConfig() model.Config {
	tp1, _ := model.ParseTestPathPattern("**/*_test.go")
	tp2, _ := model.ParseTestPathPattern("tests/**")
	return model.Config{
		TargetBranch:   "main",
		IntegrationCmd: []string{"go", "test", "./..."},
		RiskPaths:      []model.ScopeEntry{model.MustParseScopeEntry("auth/**")},
		Verify:         model.VerifyConfig{TestPaths: []model.TestPathPattern{tp1, tp2}},
		Limits: model.LimitsConfig{
			MaxActiveStimuli:     4,
			DefaultClaimTTLS:     100,
			LeaseCapS:            300,
			MaxRenewals:          2,
			DefaultMaxRounds:     2,
			HardMaxRounds:        3,
			MaxReoffers:          2,
			BaseBackoffS:         5,
			WakeGraceS:           10,
			IntegrationTimeoutS:  60,
			DrainTriggerReoffers: 6,
		},
		Gate: model.GateConfig{
			LeakNum:            1,
			LeakDen:            2,
			Threshold:          40,
			MaxUnverifiedLOC:   400,
			MaxUnverifiedFiles: 8,
			Weights:            model.SeverityWeights{Low: 10, Medium: 40, High: 100},
		},
		Families: map[model.FamilyID]model.FamilyConfig{
			"claude": {MaxWIP: 2, WakeCmd: []string{"claude-wake"}},
			"gemini": {MaxWIP: 2, WakeCmd: []string{"gemini-wake"}},
			"codex":  {MaxWIP: 2, WakeCmd: []string{"codex-wake"}},
		},
		Roles: model.RolesConfig{
			Implement: []model.FamilyID{"gemini", "claude", "codex"},
			Verify:    []model.FamilyID{"claude", "gemini", "codex"},
			Tiebreak:  []model.FamilyID{"codex", "claude", "gemini"},
		},
	}
}
