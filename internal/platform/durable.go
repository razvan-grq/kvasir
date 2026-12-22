//go:build !nosync

package platform

// Durable reports whether writes are flushed to disk.
const Durable = true
