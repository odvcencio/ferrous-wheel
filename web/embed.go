package web

import _ "embed"

// EmbeddedSource contains web.go so standalone .fw scripts compiled outside any
// Go module can materialize m31labs.dev/ferrous-wheel/web completely offline.
//
//go:embed web.go
var EmbeddedSource string
