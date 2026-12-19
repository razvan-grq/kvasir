// Package session implements named headless provider sessions, repo-scoped
// registry persistence with one-active-invocation enforcement, capacity-gated
// KV-12 claim-then-bind worker adapters, and Codex/Claude/Gemini CLI builders.
// Provider logic stays strictly outside internal/bus.
package session

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

const (
	registryFileName = "registry.json"
	sessionLockName  = "sessions.lock"
)

// ErrSessionBusy indicates another active invocation already holds the logical session.
var ErrSessionBusy = errors.New("session already has an active invocation")

// Role distinguishes owner sessions from worker handoff roles.
type Role string

// Logical session roles matching TODO.md Step 3.5 table.
const (
	RoleOwner     Role = "owner"
	RoleImplement Role = "implement"
	RoleVerify    Role = "verify"
	RoleTiebreak  Role = "tiebreak"
)

// Entry maps a logical session name to its explicit provider session ID and live invocation state.
type Entry struct {
	LogicalName       string           `json:"logical_name"`
	RepoPath          string           `json:"repo_path"`
	Family            model.FamilyID   `json:"family"`
	Provider          string           `json:"provider"`
	ProviderSessionID string           `json:"provider_session_id,omitzero"`
	Role              Role             `json:"role"`
	Stm               model.StimulusID `json:"stm"`
	HandoffID         model.HandoffID  `json:"handoff_id,omitzero"`
	WorktreeDir       string           `json:"worktree_dir,omitzero"`
	Epoch             model.ClaimEpoch `json:"epoch,omitzero"`
	ActivePID         int              `json:"active_pid,omitzero"`
	ActiveStartedNs   int64            `json:"active_started_ns,omitzero"`
	UpdatedAtNs       int64            `json:"updated_at_ns"`
}

// LogicalName returns the canonical repo-scoped logical session name:
//   - Owner:       <family>-<repo>-<stm>-owner
//   - Implementer: <family>-<repo>-<stm>-implement-<handoff> (reused across rework)
//   - Verifier:    <family>-<repo>-<stm>-verify-<handoff>    (fresh per review handoff)
//   - Tiebreaker:  <family>-<repo>-<stm>-tiebreak-<handoff>  (fresh per tiebreak handoff)
func LogicalName(family model.FamilyID, repoSlug string, stm model.StimulusID, role Role, hid model.HandoffID) string {
	f := sanitizeName(string(family))
	r := sanitizeName(repoSlug)
	s := sanitizeName(string(stm))
	if role == RoleOwner {
		return fmt.Sprintf("%s-%s-%s-owner", f, r, s)
	}
	return fmt.Sprintf("%s-%s-%s-%s-%s", f, r, s, role, sanitizeName(string(hid)))
}

func sanitizeName(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := range len(raw) {
		c := raw[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if isAlphaNum {
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			b.WriteByte(c)
			continue
		}
		b.WriteByte('-')
	}
	return strings.Trim(b.String(), "-")
}

// Registry persists logical-to-provider session mappings inside <primaryRepo>/.kvasir/sessions/.
type Registry struct {
	repoPath string
	root     *os.Root
	pidFn    func() int
	aliveFn  func(int) bool
}

// OpenRegistry opens or creates <primaryRepo>/.kvasir/sessions/.
func OpenRegistry(primaryRepo string) (*Registry, error) {
	absRepo, err := filepath.Abs(primaryRepo)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(absRepo, ".kvasir", "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create sessions dir: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open sessions root: %w", err)
	}
	return &Registry{
		repoPath: absRepo,
		root:     root,
		pidFn:    os.Getpid,
		aliveFn:  pidAlive,
	}, nil
}

// Close releases the underlying *os.Root handle.
func (r *Registry) Close() error {
	return r.root.Close()
}

// Acquire claims exclusive active execution of meta.LogicalName across restarts and manual takeover.
// Returns ErrSessionBusy if another live PID holds the session.
func (r *Registry) Acquire(meta Entry) (Entry, error) {
	var out Entry
	err := r.withLock(func(entries map[string]Entry) error {
		cur, exists := entries[meta.LogicalName]
		if exists && cur.ActivePID != 0 && r.aliveFn(cur.ActivePID) {
			return fmt.Errorf("%w: %s (pid=%d)", ErrSessionBusy, meta.LogicalName, cur.ActivePID)
		}
		now := time.Now().UTC().UnixNano()
		if exists {
			meta.ProviderSessionID = cur.ProviderSessionID
		}
		meta.RepoPath = r.repoPath
		meta.ActivePID = r.pidFn()
		meta.ActiveStartedNs = now
		meta.UpdatedAtNs = now
		entries[meta.LogicalName] = meta
		out = meta
		return nil
	})
	return out, err
}

// BindWorktree updates worktree and epoch metadata on an already-acquired session.
func (r *Registry) BindWorktree(name, worktreeDir string, epoch model.ClaimEpoch) error {
	return r.withLock(func(entries map[string]Entry) error {
		cur, ok := entries[name]
		if !ok {
			return fmt.Errorf("session %q not found", name)
		}
		cur.WorktreeDir = worktreeDir
		cur.Epoch = epoch
		cur.UpdatedAtNs = time.Now().UTC().UnixNano()
		entries[name] = cur
		return nil
	})
}

// Release releases the active invocation on name and persists providerSessionID if non-empty.
func (r *Registry) Release(name, providerSessionID string) error {
	return r.withLock(func(entries map[string]Entry) error {
		cur, ok := entries[name]
		if !ok {
			return nil
		}
		if providerSessionID != "" {
			cur.ProviderSessionID = providerSessionID
		}
		cur.ActivePID = 0
		cur.ActiveStartedNs = 0
		cur.UpdatedAtNs = time.Now().UTC().UnixNano()
		entries[name] = cur
		return nil
	})
}

// ResetProviderID clears a lost/expired provider session ID so the next run rebuilds from bus state.
func (r *Registry) ResetProviderID(name string) error {
	return r.withLock(func(entries map[string]Entry) error {
		cur, ok := entries[name]
		if !ok {
			return nil
		}
		cur.ProviderSessionID = ""
		cur.UpdatedAtNs = time.Now().UTC().UnixNano()
		entries[name] = cur
		return nil
	})
}

// Clear removes active PID lock for manual takeover (refusing if PID is alive unless force is true).
func (r *Registry) Clear(name string, force bool) error {
	return r.withLock(func(entries map[string]Entry) error {
		cur, ok := entries[name]
		if !ok {
			return fmt.Errorf("session %q not found", name)
		}
		if !force && cur.ActivePID != 0 && r.aliveFn(cur.ActivePID) {
			return fmt.Errorf("%w: %s (pid=%d); stop it first or pass --force", ErrSessionBusy, name, cur.ActivePID)
		}
		cur.ActivePID = 0
		cur.ActiveStartedNs = 0
		cur.UpdatedAtNs = time.Now().UTC().UnixNano()
		entries[name] = cur
		return nil
	})
}

// List returns all registered sessions sorted deterministically by LogicalName.
func (r *Registry) List() ([]Entry, error) {
	var out []Entry
	err := r.withLock(func(entries map[string]Entry) error {
		keys := slices.Sorted(maps.Keys(entries))
		out = make([]Entry, 0, len(keys))
		for _, k := range keys {
			out = append(out, entries[k])
		}
		return nil
	})
	return out, err
}

func (r *Registry) withLock(fn func(map[string]Entry) error) error {
	lf, err := r.root.OpenFile(sessionLockName, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		_ = unlockFile(lf)
		_ = lf.Close()
	}()
	if err := lockFile(lf); err != nil {
		return err
	}
	entries, err := r.loadLocked()
	if err != nil {
		return err
	}
	if err := fn(entries); err != nil {
		return err
	}
	return r.saveLocked(entries)
}

func (r *Registry) loadLocked() (map[string]Entry, error) {
	data, err := r.root.ReadFile(registryFileName)
	if errors.Is(err, fs.ErrNotExist) {
		return make(map[string]Entry), nil
	}
	if err != nil {
		return nil, err
	}
	var m map[string]Entry
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse session registry: %w", err)
	}
	if m == nil {
		return make(map[string]Entry), nil
	}
	return m, nil
}

func (r *Registry) saveLocked(entries map[string]Entry) error {
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf(".%s.%d.tmp", registryFileName, time.Now().UnixNano())
	f, err := r.root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = r.root.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = r.root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = r.root.Remove(tmp)
		return err
	}
	if err := r.root.Rename(tmp, registryFileName); err != nil {
		_ = r.root.Remove(tmp)
		return err
	}
	return nil
}
