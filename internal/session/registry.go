// Package session implements named headless provider sessions, repo-scoped
// registry persistence with collision-free keys, invocation-token ownership,
// cross-process capacity reservation, capacity-gated KV-12 claim-then-bind
// worker adapters, and Codex/Claude/Gemini CLI builders.
// Provider logic stays strictly outside internal/bus.
package session

import (
	"crypto/rand"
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
	capacityFileName = "capacity.json"
	sessionLockName  = "sessions.lock"
)

// Actionable sentinel errors mapped to exit codes and watch diagnostics (GR-57, GR-59, GR-60).
var (
	ErrSessionBusy             = errors.New("SESSION_BUSY: session already has an active invocation")
	ErrCapacityFull            = errors.New("CAPACITY_FULL: no free execution capacity")
	ErrStaleInvocation         = errors.New("STALE_INVOCATION: invocation token no longer owns session")
	ErrMissingCLI              = errors.New("MISSING_CLI: provider CLI binary not found")
	ErrContextMissing          = errors.New("CONTEXT_MISSING: required source or brief missing or inconsistent")
	ErrAuthFailure             = errors.New("AUTH_FAILURE: provider authentication or permission failed")
	ErrIncompleteTurn          = errors.New("INCOMPLETE_TURN: worker exited 0 while assignment remains claimed")
	ErrPostCheckFailed         = errors.New("POST_CHECK_FAILED: unable to confirm assignment state after worker exit")
	ErrIncompleteOwnerDecision = errors.New("INCOMPLETE_OWNER_DECISION: owner exited 0 while decision remains actionable")
	ErrOwnerPostCheckFailed    = errors.New("OWNER_POST_CHECK_FAILED: unable to confirm decision state after owner exit")
	ErrInvalidLaunch           = errors.New("INVALID_LAUNCH: model or effort not accepted by the provider CLI")
)

// Role distinguishes owner sessions from worker handoff roles.
type Role string

// Logical session roles matching TODO.md Step 3.5 table.
const (
	RoleOwner     Role = "owner"
	RoleImplement Role = "implement"
	RoleVerify    Role = "verify"
	RoleTiebreak  Role = "tiebreak"
)

// Entry maps a collision-free SessionKey (with human LogicalName) to provider session ID
// and live invocation ownership state (GR-50, GR-52).
type Entry struct {
	Key               string           `json:"key"`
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
	InvocationID      string           `json:"invocation_id,omitzero"`
	SlotID            string           `json:"slot_id,omitzero"`
	ActivePID         int              `json:"active_pid,omitzero"`
	ChildPID          int              `json:"child_pid,omitzero"`
	ActiveStartedNs   int64            `json:"active_started_ns,omitzero"`
	UpdatedAtNs       int64            `json:"updated_at_ns"`
	// Launch is the tier, model and effort resolved for this wake. It is not persisted.
	Launch LaunchOptions `json:"-"`
}

// CapacitySlot tracks one live execution slot shared across all wake-worker processes (GR-51, GR-71).
type CapacitySlot struct {
	InvocationID string         `json:"invocation_id"`
	Family       model.FamilyID `json:"family"`
	PID          int            `json:"pid"`
	ChildPID     int            `json:"child_pid,omitzero"`
	LockFile     string         `json:"lock_file,omitzero"`
	OwnerTag     string         `json:"owner_tag,omitzero"`
	StartedNs    int64          `json:"started_ns"`
}

// SlotGuard holds an exclusive per-slot lock file passed to the provider child via ExtraFiles
// so capacity stays protected even if the wrapper dies before ChildPID is durably saved (GR-71).
type SlotGuard struct {
	file *os.File
	name string
}

// File returns the underlying lock file for cmd.ExtraFiles.
func (g *SlotGuard) File() *os.File {
	if g == nil {
		return nil
	}
	return g.file
}

// Close releases the parent process's handle to the slot lock file.
func (g *SlotGuard) Close() error {
	if g == nil || g.file == nil {
		return nil
	}
	err := g.file.Close()
	g.file = nil
	return err
}

// CanonicalRepoPath resolves symlinks and cleans repoPath so path aliases share one
// session key while independent forks stay separate (GR-70).
func CanonicalRepoPath(repoPath string) (string, error) {
	abs, err := filepath.Abs(repoPath)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return filepath.Clean(abs), nil
	}
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

// Key builds a collision-free exact identity key so H-1 and H_1 never collide and
// symlink aliases to the same repository resolve to one key (GR-52, GR-70).
func Key(repoPath string, family model.FamilyID, stm model.StimulusID, role Role, hid model.HandoffID) string {
	canon, err := CanonicalRepoPath(repoPath)
	if err != nil {
		canon = filepath.Clean(repoPath)
	}
	hidStr := string(hid)
	if role == RoleOwner {
		hidStr = ""
	}
	raw, _ := json.Marshal([5]string{canon, string(family), string(stm), string(role), hidStr})
	return string(raw)
}

// LogicalName returns the human-readable display name for a session (never used as the storage key, GR-52):
//   - Owner:       <family>-<repo>-<stm>-owner
//   - Implementer: <family>-<repo>-<stm>-implement-<handoff>
//   - Verifier:    <family>-<repo>-<stm>-verify-<handoff>
//   - Tiebreaker:  <family>-<repo>-<stm>-tiebreak-<handoff>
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

// Registry persists session mappings and cross-process capacity slots under <primaryRepo>/.kvasir/sessions/.
type Registry struct {
	repoPath string
	root     *os.Root
	pidFn    func() int
	aliveFn  func(int) bool
}

// OpenRegistry opens or creates <primaryRepo>/.kvasir/sessions/ using the canonical repository path (GR-65, GR-70).
func OpenRegistry(primaryRepo string) (*Registry, error) {
	canonRepo, err := CanonicalRepoPath(primaryRepo)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(canonRepo, ".kvasir", "sessions")
	if err := ensurePrivateSessionsDir(dir); err != nil {
		return nil, fmt.Errorf("create sessions dir: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open sessions root: %w", err)
	}
	// Pre-create sessions.lock with ENOENT retry for Darwin APFS first-use concurrency (GR-65).
	lf, err := openLockFile(root, sessionLockName)
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("init sessions lock: %w", err)
	}
	_ = lf.Close()
	return &Registry{
		repoPath: canonRepo,
		root:     root,
		pidFn:    os.Getpid,
		aliveFn:  pidAlive,
	}, nil
}

// ensurePrivateSessionsDir creates dir readable by its owner only: registry.json and
// capacity.json hold provider session IDs that let anyone who reads them resume a session.
// A directory left 0755 by an earlier version is tightened in place.
func ensurePrivateSessionsDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// Close releases the underlying *os.Root handle.
func (r *Registry) Close() error {
	return r.root.Close()
}

// RepoPath returns the absolute primary repository path scoping this registry.
func (r *Registry) RepoPath() string { return r.repoPath }

// ReserveSlot reserves one cross-process family execution slot after reconciling registry.json
// and capacity.json under sessions.lock and checking startup slot locks (GR-51, GR-71).
func (r *Registry) ReserveSlot(family model.FamilyID, maxWIP int, invocationID, ownerTag string) error {
	if maxWIP < 1 {
		maxWIP = 1
	}
	return r.withFileLock(func() error {
		entries, err := r.loadRegistryLocked()
		if err != nil {
			return err
		}
		slots, err := r.loadCapacityLocked()
		if err != nil {
			return err
		}
		slots, changed := r.reconcileCapacityLocked(entries, slots)
		kept := make([]CapacitySlot, 0, len(slots)+1)
		inUse := 0
		for _, s := range slots {
			if !r.slotIsAlive(s) {
				if s.LockFile != "" {
					_ = r.root.Remove(s.LockFile)
				}
				changed = true
				continue
			}
			kept = append(kept, s)
			if s.Family == family {
				inUse++
			}
		}
		if inUse >= maxWIP {
			if changed {
				_ = r.saveJSONLocked(capacityFileName, kept)
			}
			return fmt.Errorf("%w: family %q (%d/%d)", ErrCapacityFull, family, inUse, maxWIP)
		}
		kept = append(kept, CapacitySlot{
			InvocationID: invocationID,
			Family:       family,
			PID:          r.pidFn(),
			OwnerTag:     ownerTag,
			StartedNs:    time.Now().UTC().UnixNano(),
		})
		return r.saveJSONLocked(capacityFileName, kept)
	})
}

// AcquireSlotLock acquires an exclusive kernel flock for slotID and records LockFile on the slot
// before spawning the provider subprocess so SIGKILL before SetChildPID cannot free capacity (GR-71).
func (r *Registry) AcquireSlotLock(slotID string) (*SlotGuard, error) {
	if err := validateSlotID(slotID); err != nil {
		return nil, err
	}
	lockName := slotLockName(slotID)
	var guard *SlotGuard
	err := r.withFileLock(func() error {
		slots, err := r.loadCapacityLocked()
		if err != nil {
			return err
		}
		idx := slices.IndexFunc(slots, func(s CapacitySlot) bool { return s.InvocationID == slotID })
		if idx < 0 {
			return fmt.Errorf("capacity slot %q not found", slotID)
		}
		f, err := openAndLockSlotFile(r.root, lockName)
		if err != nil {
			return err
		}
		if slots[idx].ChildPID != 0 && r.aliveFn(slots[idx].ChildPID) {
			_ = unlockFile(f)
			_ = f.Close()
			return fmt.Errorf("%w: previous child %d still alive on slot %s", ErrCapacityFull, slots[idx].ChildPID, slotID)
		}
		// GR-71: clear any exited prior attempt's PID before starting a new guarded attempt
		// so a crash before durable SetChildPID falls back to probeSlotLockAlive.
		slots[idx].ChildPID = 0
		slots[idx].LockFile = lockName
		if err := r.saveJSONLocked(capacityFileName, slots); err != nil {
			_ = unlockFile(f)
			_ = f.Close()
			return err
		}
		guard = &SlotGuard{file: f, name: lockName}
		return nil
	})
	return guard, err
}

func slotLockName(id string) string { return "slot-" + id + ".lock" }

func validateSlotID(slotID string) error {
	if slotID == "" || strings.ContainsAny(slotID, "/\\\x00") || slotID == "." || slotID == ".." {
		return fmt.Errorf("invalid slot id %q", slotID)
	}
	return nil
}

func openAndLockSlotFile(root *os.Root, lockName string) (*os.File, error) {
	f, err := openLockFile(root, lockName)
	if err != nil {
		return nil, err
	}
	locked, err := tryLockFile(f)
	if err == nil && locked {
		return f, nil
	}
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%w: slot lock %s already held", ErrCapacityFull, lockName)
}

// ReleaseSlot frees the cross-process execution slot held by invocationID while reconciling
// other entries and protecting any surviving children (GR-51, GR-71).
func (r *Registry) ReleaseSlot(invocationID string) error {
	if invocationID == "" {
		return nil
	}
	return r.withFileLock(func() error {
		entries, err := r.loadRegistryLocked()
		if err != nil {
			return err
		}
		slots, err := r.loadCapacityLocked()
		if err != nil {
			return err
		}
		slots, _ = r.reconcileCapacityLocked(entries, slots)
		kept := make([]CapacitySlot, 0, len(slots))
		for _, s := range slots {
			if s.InvocationID == invocationID {
				if s.LockFile != "" {
					_ = r.root.Remove(s.LockFile)
				}
				continue
			}
			if !r.slotIsAlive(s) {
				if s.LockFile != "" {
					_ = r.root.Remove(s.LockFile)
				}
				continue
			}
			kept = append(kept, s)
		}
		return r.saveJSONLocked(capacityFileName, kept)
	})
}

func (r *Registry) reconcileCapacityLocked(entries map[string]Entry, slots []CapacitySlot) ([]CapacitySlot, bool) {
	changed := false
	for _, cur := range entries {
		if cur.ChildPID == 0 || !r.aliveFn(cur.ChildPID) {
			continue
		}
		if idx := matchCapacitySlotIndex(slots, cur); idx >= 0 {
			if slots[idx].ChildPID != cur.ChildPID {
				slots[idx].ChildPID = cur.ChildPID
				changed = true
			}
			continue
		}
		tag := cur.SlotID
		if tag == "" {
			tag = cur.InvocationID
		}
		slots = append(slots, CapacitySlot{
			InvocationID: tag,
			Family:       cur.Family,
			PID:          cur.ActivePID,
			ChildPID:     cur.ChildPID,
			OwnerTag:     "reconciled:" + cur.LogicalName,
			StartedNs:    cur.ActiveStartedNs,
		})
		changed = true
	}
	return slots, changed
}

// Acquire claims exclusive execution of the exact SessionKey with a unique InvocationID token (GR-50, GR-52).
// Refuses with ErrSessionBusy if either ActivePID or a surviving ChildPID is still alive.
func (r *Registry) Acquire(meta Entry) (Entry, error) {
	if meta.Key == "" {
		meta.Key = Key(r.repoPath, meta.Family, meta.Stm, meta.Role, meta.HandoffID)
	}
	tok, err := newUUIDv4()
	if err != nil {
		return Entry{}, err
	}
	var out Entry
	err = r.withRegistryLock(func(entries map[string]Entry) error {
		cur, exists := entries[meta.Key]
		if exists && r.entryHasLiveProcess(cur) {
			return fmt.Errorf("%w: %s (active_pid=%d, child_pid=%d)", ErrSessionBusy, meta.LogicalName, cur.ActivePID, cur.ChildPID)
		}
		now := time.Now().UTC().UnixNano()
		if exists {
			meta.ProviderSessionID = cur.ProviderSessionID
		}
		meta.RepoPath = r.repoPath
		meta.InvocationID = tok
		meta.ActivePID = r.pidFn()
		meta.ChildPID = 0
		meta.ActiveStartedNs = now
		meta.UpdatedAtNs = now
		entries[meta.Key] = meta
		out = meta
		return nil
	})
	return out, err
}

func (r *Registry) slotIsAlive(s CapacitySlot) bool {
	if s.PID != 0 && r.aliveFn(s.PID) {
		return true
	}
	if s.ChildPID != 0 && r.aliveFn(s.ChildPID) {
		return true
	}
	// Startup window before durable ChildPID write: probe the child-inherited flock (GR-71).
	if s.ChildPID == 0 && s.LockFile != "" {
		return probeSlotLockAlive(r.root, s.LockFile)
	}
	return false
}

func probeSlotLockAlive(root *os.Root, lockName string) bool {
	f, err := root.OpenFile(lockName, os.O_RDWR, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		return true // fail closed if lock file cannot be probed
	}
	defer func() { _ = f.Close() }()
	locked, err := tryLockFile(f)
	if err != nil || !locked {
		return true
	}
	_ = unlockFile(f)
	return false
}

func (r *Registry) entryHasLiveProcess(e Entry) bool {
	slot := CapacitySlot{PID: e.ActivePID, ChildPID: e.ChildPID}
	if e.SlotID != "" {
		if validateSlotID(e.SlotID) != nil {
			return true
		}
		slot.LockFile = slotLockName(e.SlotID)
	}
	return r.slotIsAlive(slot)
}

// BindWorktree updates worktree and epoch on the session owned by invocationID (GR-50).
func (r *Registry) BindWorktree(key, invocationID, worktreeDir string, epoch model.ClaimEpoch) error {
	return r.mutateOwned(key, invocationID, func(cur *Entry) {
		cur.WorktreeDir = worktreeDir
		cur.Epoch = epoch
	})
}

// SetChildPID atomically records childPID on both the session entry and its capacity slot
// so surviving provider children keep capacity after adapter death (GR-50, GR-71).
func (r *Registry) SetChildPID(key, invocationID string, childPID int) error {
	return r.setChildPIDLocked(key, invocationID, childPID)
}

// ClearChildPID clears a prior exited attempt's ChildPID from both registry.json and
// capacity.json under sessions.lock before launching an authorized rebuild (GR-71).
// Refuses with ErrSessionBusy if the prior child is still alive.
func (r *Registry) ClearChildPID(key, invocationID string) error {
	return r.setChildPIDLocked(key, invocationID, 0)
}

func (r *Registry) setChildPIDLocked(key, invocationID string, childPID int) error {
	return r.withFileLock(func() error {
		entries, err := r.loadRegistryLocked()
		if err != nil {
			return err
		}
		cur, ok := entries[key]
		if !ok {
			return fmt.Errorf("session %q not found", key)
		}
		if cur.InvocationID != invocationID {
			return fmt.Errorf("%w: %s", ErrStaleInvocation, key)
		}
		if childPID == 0 && cur.ChildPID != 0 && r.aliveFn(cur.ChildPID) {
			return fmt.Errorf("%w: previous child %d still alive for %s", ErrSessionBusy, cur.ChildPID, cur.LogicalName)
		}
		cur.ChildPID = childPID
		cur.UpdatedAtNs = time.Now().UTC().UnixNano()
		entries[key] = cur
		if err := r.saveJSONLocked(registryFileName, entries); err != nil {
			return err
		}
		return r.attachSlotChildLocked(cur, childPID)
	})
}

func (r *Registry) attachSlotChildLocked(cur Entry, childPID int) error {
	slots, err := r.loadCapacityLocked()
	if err != nil || len(slots) == 0 {
		return err
	}
	idx := matchCapacitySlotIndex(slots, cur)
	if idx < 0 {
		return nil
	}
	slots[idx].ChildPID = childPID
	return r.saveJSONLocked(capacityFileName, slots)
}

func matchCapacitySlotIndex(slots []CapacitySlot, cur Entry) int {
	if cur.SlotID != "" {
		if idx := slices.IndexFunc(slots, func(s CapacitySlot) bool { return s.InvocationID == cur.SlotID }); idx >= 0 {
			return idx
		}
	}
	if idx := slices.IndexFunc(slots, func(s CapacitySlot) bool { return s.InvocationID == cur.InvocationID }); idx >= 0 {
		return idx
	}
	return slices.IndexFunc(slots, func(s CapacitySlot) bool {
		return s.Family == cur.Family && s.PID == cur.ActivePID && cur.ActivePID != 0 && s.ChildPID == 0
	})
}

// Release releases the active invocation owned by invocationID and stores providerSessionID if non-empty (GR-50).
func (r *Registry) Release(key, invocationID, providerSessionID string) error {
	return r.withRegistryLock(func(entries map[string]Entry) error {
		cur, ok := entries[key]
		if !ok {
			return nil
		}
		if cur.InvocationID != invocationID {
			return fmt.Errorf("%w: %s", ErrStaleInvocation, key)
		}
		if providerSessionID != "" {
			cur.ProviderSessionID = providerSessionID
		}
		cur.InvocationID = ""
		cur.SlotID = ""
		cur.ActivePID = 0
		cur.ChildPID = 0
		cur.ActiveStartedNs = 0
		cur.UpdatedAtNs = time.Now().UTC().UnixNano()
		entries[key] = cur
		return nil
	})
}

// ResetProviderID clears a lost/expired provider session ID if owned by invocationID (or if idle when invocationID == "").
func (r *Registry) ResetProviderID(key, invocationID string) error {
	return r.withRegistryLock(func(entries map[string]Entry) error {
		resolvedKey, err := resolveKeyLocked(entries, key)
		if err != nil {
			return err
		}
		cur := entries[resolvedKey]
		if invocationID != "" && cur.InvocationID != invocationID {
			return fmt.Errorf("%w: %s", ErrStaleInvocation, resolvedKey)
		}
		if invocationID == "" && r.entryHasLiveProcess(cur) {
			return fmt.Errorf("%w: %s (active_pid=%d, child_pid=%d)", ErrSessionBusy, cur.LogicalName, cur.ActivePID, cur.ChildPID)
		}
		cur.ProviderSessionID = ""
		cur.UpdatedAtNs = time.Now().UTC().UnixNano()
		entries[resolvedKey] = cur
		return nil
	})
}

// Clear clears dead invocation metadata for manual takeover.
// Always refuses if ActivePID or ChildPID is still alive (GR-50).
func (r *Registry) Clear(keyOrName string) error {
	return r.withRegistryLock(func(entries map[string]Entry) error {
		resolvedKey, err := resolveKeyLocked(entries, keyOrName)
		if err != nil {
			return err
		}
		cur := entries[resolvedKey]
		if r.entryHasLiveProcess(cur) {
			return fmt.Errorf("%w: %s (active_pid=%d, child_pid=%d); stop running process before takeover",
				ErrSessionBusy, cur.LogicalName, cur.ActivePID, cur.ChildPID)
		}
		cur.InvocationID = ""
		cur.ActivePID = 0
		cur.ChildPID = 0
		cur.ActiveStartedNs = 0
		cur.UpdatedAtNs = time.Now().UTC().UnixNano()
		entries[resolvedKey] = cur
		return nil
	})
}

// List returns all registered sessions sorted deterministically by Key.
func (r *Registry) List() ([]Entry, error) {
	var out []Entry
	err := r.withFileLock(func() error {
		entries, err := r.loadRegistryLocked()
		if err != nil {
			return err
		}
		keys := slices.Sorted(maps.Keys(entries))
		out = make([]Entry, 0, len(keys))
		for _, k := range keys {
			out = append(out, entries[k])
		}
		return nil
	})
	return out, err
}

func (r *Registry) mutateOwned(key, invocationID string, fn func(*Entry)) error {
	return r.withRegistryLock(func(entries map[string]Entry) error {
		cur, ok := entries[key]
		if !ok {
			return fmt.Errorf("session %q not found", key)
		}
		if cur.InvocationID != invocationID {
			return fmt.Errorf("%w: %s", ErrStaleInvocation, key)
		}
		fn(&cur)
		cur.UpdatedAtNs = time.Now().UTC().UnixNano()
		entries[key] = cur
		return nil
	})
}

func resolveKeyLocked(entries map[string]Entry, keyOrName string) (string, error) {
	if _, ok := entries[keyOrName]; ok {
		return keyOrName, nil
	}
	var matches []string
	for k, e := range entries {
		if e.LogicalName == keyOrName {
			matches = append(matches, k)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("ambiguous display name %q matches %d sessions; pass exact --key", keyOrName, len(matches))
	}
	return "", fmt.Errorf("session %q not found", keyOrName)
}

func (r *Registry) withRegistryLock(fn func(map[string]Entry) error) error {
	return r.withFileLock(func() error {
		entries, err := r.loadRegistryLocked()
		if err != nil {
			return err
		}
		if err := fn(entries); err != nil {
			return err
		}
		return r.saveJSONLocked(registryFileName, entries)
	})
}

func (r *Registry) withFileLock(fn func() error) error {
	lf, err := openLockFile(r.root, sessionLockName)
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
	return fn()
}

// openLockFile retries transient fs.ErrNotExist errors from concurrent
// openat(O_CREAT|O_NOFOLLOW) races on Darwin APFS while propagating all other errors immediately (GR-65).
func openLockFile(root *os.Root, rel string) (*os.File, error) {
	var lastErr error
	for range 16 {
		f, err := root.OpenFile(rel, os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil {
			return f, nil
		}
		lastErr = err
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		time.Sleep(time.Millisecond)
	}
	return nil, lastErr
}

func (r *Registry) loadRegistryLocked() (map[string]Entry, error) {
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

func (r *Registry) loadCapacityLocked() ([]CapacitySlot, error) {
	data, err := r.root.ReadFile(capacityFileName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var slots []CapacitySlot
	if err := json.Unmarshal(data, &slots); err != nil {
		return nil, fmt.Errorf("parse capacity table: %w", err)
	}
	return slots, nil
}

func (r *Registry) saveJSONLocked(name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf(".%s.%d.tmp", name, time.Now().UnixNano())
	f, err := r.root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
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
	if err := r.root.Rename(tmp, name); err != nil {
		_ = r.root.Remove(tmp)
		return err
	}
	return syncDir(r.root)
}

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
