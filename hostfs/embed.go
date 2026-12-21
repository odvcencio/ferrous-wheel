package hostfs

import "embed"

// EmbeddedFiles contains the source files used to implement hostfs.
//
//go:embed hostfs.go lock.go lock_unix.go lock_other.go disk_usage_unix.go disk_usage_other.go
var EmbeddedFiles embed.FS
