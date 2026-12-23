// Package docs embeds the public integration documentation so the server can
// serve it at /docs/integration (rendered HTML) and /docs/integration.md
// (raw Markdown) without depending on files on disk.
package docs

import _ "embed"

//go:embed integration.md
var integrationMD []byte

// Integration returns the raw Markdown of docs/integration.md. Callers must
// not modify the returned slice.
func Integration() []byte { return integrationMD }
