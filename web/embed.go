package web

import (
	"embed"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// DistFS embeds the built SPA assets under web/dist for serving from the Go binary.
//
//go:embed all:dist
var DistFS embed.FS

// SPAHandler serves static frontend assets from distFS and falls back to index.html
// for client-side React Router deep links while never intercepting /api/* or /healthz.
func SPAHandler(distFS fs.FS) http.Handler {
	if distFS == nil {
		return http.NotFoundHandler()
	}

	rootFS := unwrapDistRoot(distFS)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}

		cleanPath := path.Clean("/" + r.URL.Path)
		if cleanPath == "/healthz" || cleanPath == "/api" || strings.HasPrefix(cleanPath, "/api/") {
			http.NotFound(w, r)
			return
		}

		rel := strings.TrimPrefix(cleanPath, "/")
		if rel != "" && hasHiddenSegment(rel) {
			http.NotFound(w, r)
			return
		}

		if rel != "" && rel != "index.html" {
			info, err := fs.Stat(rootFS, rel)
			if err == nil && !info.IsDir() {
				if strings.HasPrefix(rel, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "no-cache")
				}
				http.ServeFileFS(w, r, rootFS, rel)
				return
			}
			// Missing hashed bundle files under /assets must 404 instead of returning HTML.
			if strings.HasPrefix(rel, "assets/") {
				http.NotFound(w, r)
				return
			}
		}

		serveIndexHTML(w, r, rootFS)
	})
}

func unwrapDistRoot(distFS fs.FS) fs.FS {
	if _, err := fs.Stat(distFS, "index.html"); err == nil {
		return distFS
	}
	if info, err := fs.Stat(distFS, "dist"); err == nil && info.IsDir() {
		if sub, subErr := fs.Sub(distFS, "dist"); subErr == nil {
			return sub
		}
	}
	return distFS
}

func hasHiddenSegment(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func serveIndexHTML(w http.ResponseWriter, r *http.Request, rootFS fs.FS) {
	f, err := rootFS.Open("index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")

	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, "index.html", info.ModTime(), rs)
		return
	}

	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, f)
	}
}
