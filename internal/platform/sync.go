// Package platform holds the operating-system primitives shared by the stores.
// It imports only the standard library and knows nothing about the domain.
package platform

import (
	"errors"
	"fmt"
	"os"
	"path"
	"time"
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
	if !Durable {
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

// WriteFile creates name with data synced to disk. It fails if name exists, and leaves no
// partial file behind.
func WriteFile(root *os.Root, name string, data []byte, perm os.FileMode) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = Sync(f)
	}
	if err = errors.Join(err, f.Close()); err != nil {
		_ = root.Remove(name)
	}
	return err
}

// ReplaceFile swaps in new contents for name. After a crash name holds the old or the new
// contents, never a mix.
func ReplaceFile(root *os.Root, name string, data []byte, perm os.FileMode) error {
	dir := path.Dir(name)
	tmp := path.Join(dir, fmt.Sprintf(".%s.%d.tmp", path.Base(name), time.Now().UnixNano()))
	if err := WriteFile(root, tmp, data, perm); err != nil {
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return SyncDir(root, dir)
}
