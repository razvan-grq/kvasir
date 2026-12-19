//go:build unix

package bus

import "os"

// syncDir fsyncs the root directory so txn.json rename/remove metadata is durable (GR-37).
func syncDir(root *os.Root) {
	f, err := root.Open(".")
	if err != nil {
		return
	}
	_ = f.Sync()
	_ = f.Close()
}
