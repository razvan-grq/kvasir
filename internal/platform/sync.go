// Package platform holds the operating-system primitives shared by the stores.
// It imports only the standard library and knows nothing about the domain.
package platform

import (
	"errors"
	"fmt"
	"os"
	"runtime"
)

// Sync flushes f to disk so its contents survive a power loss.
// It does nothing in a nosync build.
func Sync(f *os.File) error {
	if !Durable {
		return nil
	}
	return f.Sync()
}

// SyncDir persists directory entries after a rename, link or removal.
func SyncDir(root *os.Root, dir string) error {
	if runtime.GOOS == "windows" || !Durable {
		return nil
	}
	f, err := root.Open(dir)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("sync directory %s: %w", dir, err)
	}
	return nil
}
