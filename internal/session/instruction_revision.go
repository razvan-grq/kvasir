package session

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"syscall"
)

const maxInstructionBytes = 1 << 20

// instructionRevisions fingerprints the inputs available to one launch. Each
// field is the lower-case SHA-256 hex of exact bytes, or "" when unknown. The
// file digests are snapshots of shared instructions that were available, not
// proof that a provider read them.
type instructionRevisions struct {
	PromptSHA256 string
	AgentsSHA256 string
	GuideSHA256  string
}

// captureInstructionRevisions hashes prompt and the AGENTS.md and GUIDE.md at
// the root of worktree. It is read-only, and each input fails independently.
func captureInstructionRevisions(worktree, prompt string) instructionRevisions {
	var out instructionRevisions
	if prompt != "" {
		sum := sha256.Sum256([]byte(prompt))
		out.PromptSHA256 = hex.EncodeToString(sum[:])
	}
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return out
	}
	defer func() { _ = root.Close() }()
	out.AgentsSHA256 = instructionFileSHA256(root, "AGENTS.md")
	out.GuideSHA256 = instructionFileSHA256(root, "GUIDE.md")
	return out
}

// instructionFileSHA256 hashes name only if it is a regular file, never a link,
// of at most maxInstructionBytes.
func instructionFileSHA256(root *os.Root, name string) string {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxInstructionBytes {
		return ""
	}
	return openedInstructionSHA256(root, name, info)
}

// openedInstructionSHA256 hashes name only if opening it yields the file that
// approved describes. os.Root follows in-root links, so this refuses one that
// replaced the file after Lstat and points elsewhere.
func openedInstructionSHA256(root *os.Root, name string, approved fs.FileInfo) string {
	// O_NONBLOCK keeps a FIFO swapped in after Lstat from blocking the open.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(approved, info) {
		return ""
	}
	return boundedSHA256(f)
}

// boundedSHA256 returns "" on a read error or if r holds more than
// maxInstructionBytes, so a file that grows after Lstat stays bounded.
func boundedSHA256(r io.Reader) string {
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, maxInstructionBytes+1))
	if err != nil || n > maxInstructionBytes {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}
