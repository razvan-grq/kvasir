//go:build nosync

package platform

// Durable is false in builds made with -tags nosync. Tests use that tag because
// each flush on macOS waits for the whole drive. Never run real work with it:
// a power loss can corrupt .kvasir/.
const Durable = false
