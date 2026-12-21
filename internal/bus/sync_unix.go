//go:build unix

package bus

import (
	"errors"
	"fmt"
	"os"
)

// syncDir persists directory entries after rename or removal.
func syncDir(root *os.Root, dir string) error {
	f, err := root.Open(dir)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("sync directory %s: %w", dir, err)
	}
	return nil
}
