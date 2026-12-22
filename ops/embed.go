package ops

import "embed"

// EmbeddedFiles contains the source files used to implement ops.
//
//go:embed ops.go file.go io.go json.go remote.go step.go process_unix.go process_windows.go
var EmbeddedFiles embed.FS
