package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/razvan-grq/kvasir/internal/model"
)

// Clock provides UTC Unix nanoseconds for KV-04 clamped timestamps.
type Clock interface {
	NowNs() int64
}

// SystemClock implements Clock using time.Now().UTC().UnixNano().
type SystemClock struct{}

// NowNs returns the current UTC Unix timestamp in nanoseconds.
func (SystemClock) NowNs() int64 {
	return time.Now().UTC().UnixNano()
}

// ConfigLoader loads and validates kvasir.toml from refs/heads/<targetBranch> HEAD (KV-06).
type ConfigLoader interface {
	Load(ctx context.Context, targetBranch string) (model.Config, error)
}

// HoldoutProvider returns the optional owner-authored holdout_cmd stored outside the repo (KV-06).
type HoldoutProvider interface {
	HoldoutCmd() ([]string, bool)
}

// DiffSummary contains bus-computed git diff metrics for KV-17 and KV-25.
type DiffSummary struct {
	TouchedWrite    []string
	TouchedRead     []string
	AddedOnly       bool
	SliceFiles      int
	SliceLOC        int
	HasBinary       bool
	AllChangedFiles []string
}

// MergeResult reports the outcome of creating a merge commit in an integration worktree (KV-19).
type MergeResult struct {
	Commit   model.CommitHash
	Conflict bool
}

// GitRepo is the narrow consumer-owned port for git ref, diff, and worktree operations (KV-05, KV-17, KV-19).
type GitRepo interface {
	Head(ctx context.Context, ref string) (model.CommitHash, error)
	IsAncestor(ctx context.Context, ancestor, descendant model.CommitHash) (bool, error)
	Diff(ctx context.Context, base, tip model.CommitHash) (DiffSummary, error)
	MergeInWorktree(ctx context.Context, base model.CommitHash, others []model.CommitHash) (MergeResult, error)
	UpdateRef(ctx context.Context, ref string, commit model.CommitHash) error
	PrepareCASUpdateRef(ctx context.Context, ref string, expected, next model.CommitHash) (func() error, error)
	WorktreesWithRef(ctx context.Context, ref string) ([]string, error)
	CreateWorktree(ctx context.Context, branch string, base model.CommitHash) error
	RemoveWorktree(ctx context.Context, branch string) error
	DeleteRef(ctx context.Context, ref string, expected model.CommitHash) error
}

// ErrCheckFailed marks a verification command that ran and failed or timed out.
// Any other Runner error means the command never produced a result.
var ErrCheckFailed = errors.New("check failed")

// Runner executes external integration_cmd and holdout_cmd subprocesses (KV-19).
type Runner interface {
	Run(ctx context.Context, cmd []string, timeout time.Duration, discardOutput bool) error
}

// RefUpdateRefusedError signals that CASUpdateRef refused to advance Ref BEFORE
// launching git update-ref. Callers may clear a newly persisted pending_head
// only when errors.As matches this type.
type RefUpdateRefusedError struct {
	Ref     string
	Holders []string
	Err     error
}

func (e *RefUpdateRefusedError) Error() string {
	if len(e.Holders) > 0 {
		return fmt.Sprintf("refusing to advance %s: checked out in worktree(s): %s", e.Ref, strings.Join(e.Holders, ", "))
	}
	return fmt.Sprintf("refusing to advance %s: failed to inspect git worktrees: %v", e.Ref, e.Err)
}

func (e *RefUpdateRefusedError) Unwrap() error { return e.Err }

// LockWaitNotifier receives progress updates when waiting for merge.lock (§13.5, better-cli #13).
type LockWaitNotifier func(lockName string, waited time.Duration)
