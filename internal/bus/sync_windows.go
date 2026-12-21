//go:build windows

package bus

import "os"

// syncDir is a no-op on Windows where directory fsync is not supported (GR-37).
func syncDir(*os.Root, string) error { return nil }
