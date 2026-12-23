// Package web embeds the built SPA (web/dist, produced by `npm run build`
// in the Dockerfile's node stage) and serves it with an index.html fallback
// for client-side routes.
//
// The all: prefix also embeds dot-files, so the committed web/dist/.gitkeep
// placeholder keeps `go build` working when the SPA has not been built
// (host-side tooling); the handler then answers 404 for every page.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed all:dist
var distFS embed.FS

// Handler serves the embedded SPA. Static assets are served as-is (hashed
// files under assets/ get immutable cache headers); any other GET/HEAD path
// falls back to index.html so client-side routes survive a refresh.
func Handler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic(err) // unreachable: "dist" is embedded above
	}
	fileServer := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name != "" && name != "index.html" {
			if f, err := sub.Open(name); err == nil {
				_ = f.Close()
				if strings.HasPrefix(name, "assets/") {
					// Vite emits content-hashed filenames under assets/.
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		index, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.Error(w, "web UI not built into this binary", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
}
