//go:build linux

package site

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

// TestTheApplicationsFilesAreServed: the gate's paths answer the bundle's
// files with the applications' policy, and its first page for the page's own
// addresses; never a page for a missing file, a hidden name, a type the
// bundle does not hold, a link out of it, or another kind's. A site's own
// host never answers them.
func TestTheApplicationsFilesAreServed(t *testing.T) {
	s, _ := served(t)
	s.Apps = filepath.Join(t.TempDir(), "apps")
	for name, data := range map[string]string{
		"app/index.html":         "<title>app</title>",
		"app/assets/m-1a2b.js":   "run()",
		"app/assets/s-3c4d.css":  "body{}",
		"app/assets/notes.md":    "# not a type of the bundle",
		"app/.secret.html":       "hidden",
		"app/assets/.hid/x.html": "hidden",
		"outside.html":           "outside the bundle",
		"../index.html":          "above every bundle: hidden",
	} {
		p := filepath.Join(s.Apps, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../outside.html", filepath.Join(s.Apps, "app", "link.html")); err != nil {
		t.Fatal(err)
	}
	const host, page = "web.example.com", "<title>app</title>"
	at := func(p string) string { return coresite.AppFilesPrefix + p }
	for _, c := range []struct {
		path, body, ctype, cache string // body "": 404
	}{
		{"app/", page, "text/html; charset=utf-8", "no-cache"},
		{"app/index.html", page, "text/html; charset=utf-8", "no-cache"},
		{"app/drive/12", page, "text/html; charset=utf-8", "no-cache"},
		{"app/drive/", page, "text/html; charset=utf-8", "no-cache"},
		{"app/assets/m-1a2b.js", "run()", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
		{"app/assets/s-3c4d.css", "body{}", "text/css; charset=utf-8", "public, max-age=31536000, immutable"},
		{"app/assets/m-gone.js", "", "", ""}, // never the page: the browser would run HTML
		{"app/assets/notes.md", "", "", ""},
		{"app/.secret.html", "", "", ""},
		{"app/assets/.hid/x.html", "", "", ""},
		{"app/link.html", "", "", ""},
		{"app/../outside.html", "", "", ""},
		{"app//index.html", "", "", ""},
		{"app/a\\b", "", "", ""},
		{"app", "", "", ""},
		{"admin/", "", "", ""}, // this release has none
		{"../", "", "", ""},
		{"../app/", "", "", ""},
		{"App/", "", "", ""},
		{"", "", "", ""},
	} {
		res := getPath(s, host, at(c.path))
		b, _ := io.ReadAll(res.Body)
		h := res.Header
		if c.body == "" {
			if res.StatusCode != 404 || strings.Contains(string(b), "app</title>") || strings.Contains(string(b), "hidden") {
				t.Errorf("%q: %d %q, want 404", c.path, res.StatusCode, b)
			}
			continue
		}
		if res.StatusCode != 200 || string(b) != c.body || h.Get("Content-Type") != c.ctype || h.Get("Cache-Control") != c.cache {
			t.Errorf("%q: %d %q, %s, %s", c.path, res.StatusCode, b, h.Get("Content-Type"), h.Get("Cache-Control"))
		}
		p := h.Get("Content-Security-Policy")
		if p != appPolicy || strings.Contains(p, "unsafe") || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%q: policy %q, headers %v", c.path, p, h)
		}
	}
	// A site's host has pages of its own and no application's.
	if res := getPath(s, "blog.example.com", at("app/")); res.StatusCode == 200 {
		t.Error("a site's host answered an application's page")
	}
	s.Apps = ""
	if res := getPath(s, host, at("app/")); res.StatusCode != 404 {
		t.Errorf("with no bundle: %d", res.StatusCode)
	}
}

// getPath asks for a path exactly as it is written.
func getPath(s Server, host, p string) *http.Response {
	r := httptest.NewRequest("GET", "/", nil)
	r.Host, r.URL = host, &url.URL{Path: p}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Result()
}
