package worktree

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
)

// CheckCommandSHA256 returns the lowercase hex SHA-256 of argv, hashing each
// argument's bytes followed by a NUL, including the last one.
func CheckCommandSHA256(argv []string) string {
	h := sha256.New()
	for _, arg := range argv {
		// hash.Hash writes never fail.
		_, _ = io.WriteString(h, arg)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// streamDigest fingerprints and counts a byte stream without retaining it.
type streamDigest struct {
	hash hash.Hash
	size int64
}

func newStreamDigest() streamDigest {
	return streamDigest{hash: sha256.New()}
}

func (d *streamDigest) Write(p []byte) (int, error) {
	d.size += int64(len(p))
	return d.hash.Write(p)
}

func (d *streamDigest) sum() string {
	return hex.EncodeToString(d.hash.Sum(nil))
}
