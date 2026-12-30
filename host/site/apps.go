//go:build linux

package site

import (
	"fmt"
	"net/http"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

// THE APPLICATIONS' FILES — the pages of mail, the drive and the admin
// application: static files the release installs, root's and read-only, one
// directory for each kind of application host. The gate asks for them under a
// path of its own making; which host may be reached at all, and everything a
// page then asks for, is decided elsewhere. They are the same for everyone.
//
// Decision: docs/decisions/site.md#the-applications-files

// appPolicy is the applications' pages': their own scripts and styles, calls
// to their own host, and a frame of their own host alone (a mail message's,
// which carries a policy of its own). No inline script runs, and nothing is
// loaded from elsewhere.
const appPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; font-src 'self'; connect-src 'self'; " +
	"frame-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// appTypes are the types an application's bundle may hold.
var appTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".webp":  "image/webp",
	".ico":   "image/x-icon",
	".woff2": "font/woff2",
	".txt":   "text/plain; charset=utf-8", // the licences of what is bundled
}

// appAssets is the bundle's directory of files whose names carry their
// content's sum: a changed file has another name, so one is kept for good.
const appAssets = "assets/"

// serveApps answers /.autopanel-apps/<kind>/<path>: the bundle's file of that
// path, or its first page when the path names no file, since the page has
// addresses of its own that it reads when it is opened or reloaded. A path
// that does look like a file's is not answered with a page: a browser would
// be given HTML for a script an upgrade has replaced.
func (s Server) serveApps(w http.ResponseWriter, r *http.Request) {
	kind, name, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, coresite.AppFilesPrefix), "/")
	if s.Apps == "" || !ok || !appKind(kind) {
		s.refuse(w, http.StatusNotFound)
		return
	}
	root, err := os.OpenRoot(path.Join(s.Apps, kind))
	if err != nil {
		s.refuse(w, http.StatusNotFound) // this release has no such application
		return
	}
	defer root.Close()
	switch {
	case !plainPath(name):
		s.refuse(w, http.StatusNotFound)
		return
	case name == "", !strings.Contains(path.Base(name), "."):
		name = "index.html"
	}
	ctype, ok := appTypes[path.Ext(name)]
	if !ok {
		s.refuse(w, http.StatusNotFound)
		return
	}
	f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		s.refuse(w, http.StatusNotFound)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		s.refuse(w, http.StatusNotFound)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", appPolicy)
	h.Set("Content-Type", ctype)
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	if strings.HasPrefix(name, appAssets) {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache") // asked again each time: after an upgrade it names other files
		h.Set("ETag", fmt.Sprintf(`"%x-%x"`, info.Size(), info.ModTime().UnixNano()))
	}
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// appKind reports whether kind has the form of one: small letters, no more.
func appKind(kind string) bool {
	return kind != "" && len(kind) <= 16 && !strings.ContainsFunc(kind, func(c rune) bool { return c < 'a' || c > 'z' })
}

// plainPath reports whether name is a path as the bundle has them, or as the
// page's own addresses are: no empty, hidden or upward part, and nothing a
// file name of the bundle does not hold.
func plainPath(name string) bool {
	if len(name) > 512 || strings.ContainsAny(name, "\\\x00") {
		return false
	}
	name = strings.TrimSuffix(name, "/")
	if name == "" {
		return true // the first page
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}
