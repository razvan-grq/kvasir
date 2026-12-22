package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"

	"github.com/razvan-grq/kvasir/internal/model"
	"github.com/razvan-grq/kvasir/internal/platform"
)

const (
	continuationsDirName      = "continuations"
	continuationSchemaVersion = 1
)

// continuationRecord binds the interrupted execution to its one continuation.
// It holds no provider session ID, path, prompt or output.
type continuationRecord struct {
	SchemaVersion     int               `json:"schema_version"`
	Stm               model.StimulusID  `json:"stm"`
	HandoffID         model.HandoffID   `json:"handoff_id"`
	Kind              model.HandoffKind `json:"kind"`
	Family            model.FamilyID    `json:"family"`
	Round             int               `json:"round"`
	Epoch             model.ClaimEpoch  `json:"epoch"`
	Commit            model.CommitHash  `json:"commit"`
	PriorInvocationID string            `json:"prior_invocation_id"`
	InvocationID      string            `json:"invocation_id"`
	CreatedAtNs       int64             `json:"created_at_ns"`
}

// continuationFileName keys the record by the exact claim only, so no other
// prior invocation or commit can continue it again. Hashing keeps identifiers
// out of the path and cannot collide on case-insensitive filesystems.
func continuationFileName(stm model.StimulusID, hid model.HandoffID, round int, epoch model.ClaimEpoch) (string, error) {
	raw, err := json.Marshal([]any{stm, hid, round, epoch})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]) + ".json", nil
}

// openContinuationsRoot confines access to <repo>/.kvasir/continuations and
// refuses a symlink at either level.
func openContinuationsRoot(repo string) (*os.Root, error) {
	repoRoot, err := os.OpenRoot(repo)
	if err != nil {
		return nil, err
	}
	defer func() { _ = repoRoot.Close() }()
	kvasirRoot, err := openRealSubdir(repoRoot, ".kvasir")
	if err != nil {
		return nil, err
	}
	defer func() { _ = kvasirRoot.Close() }()
	if err := kvasirRoot.Mkdir(continuationsDirName, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	if err := platform.SyncDir(kvasirRoot, "."); err != nil {
		return nil, err
	}
	return openRealSubdir(kvasirRoot, continuationsDirName)
}

func openRealSubdir(parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, refuseContinuation("%s must be a directory, not a link or file", name)
	}
	return parent.OpenRoot(name)
}

// ensureNotContinued refuses if anything occupies the claim's record name.
func ensureNotContinued(repo string, h model.Handoff) error {
	name, err := continuationFileName(h.Stm, h.ID, h.Round, h.ClaimEpoch)
	if err != nil {
		return refuseContinuation("name continuation record: %w", err)
	}
	root, err := openContinuationsRoot(repo)
	if err != nil {
		return refuseContinuation("open continuation records: %w", err)
	}
	defer func() { _ = root.Close() }()
	_, err = root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return refuseContinuation("inspect continuation record: %w", err)
	default:
		return ErrContinuationUsed
	}
}

// writeContinuationRecord publishes rec exclusively. Like execution records it
// hard-links a synced temporary file, so an existing record is never replaced
// and a partial one is never visible.
func writeContinuationRecord(repo string, rec continuationRecord) error {
	name, err := continuationFileName(rec.Stm, rec.HandoffID, rec.Round, rec.Epoch)
	if err != nil {
		return refuseContinuation("name continuation record: %w", err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return refuseContinuation("encode continuation record: %w", err)
	}
	root, err := openContinuationsRoot(repo)
	if err != nil {
		return refuseContinuation("open continuation records: %w", err)
	}
	defer func() { _ = root.Close() }()
	tmp := "." + name + "." + rec.InvocationID + ".tmp"
	defer func() { _ = root.Remove(tmp) }()
	if err := writeSyncedFile(root, tmp, data); err != nil {
		return refuseContinuation("write continuation record: %w", err)
	}
	if err := root.Link(tmp, name); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ErrContinuationUsed
		}
		return refuseContinuation("publish continuation record: %w", err)
	}
	if err := platform.SyncDir(root, "."); err != nil {
		return refuseContinuation("sync continuation records: %w", err)
	}
	return nil
}

func writeSyncedFile(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = platform.Sync(f)
	}
	return errors.Join(err, f.Close())
}
