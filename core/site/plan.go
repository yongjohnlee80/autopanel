package site

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"path"
	"slices"
	"strings"
)

// WHAT A BUILD WRITES — said by the core before the build runs, from what it
// gives it, and held to what came out. The serving process answers any file
// that is there, before it asks the core about a held document: so a page more
// than the site has, at a held document's address say, is one a theme wrote,
// and would stand in its place. And a page that is missing is a site with a
// hole in it.
//
// Decision: docs/decisions/site.md#a-build-writes-what-the-core-said-and-no-more

// Plan is every file of a build of a site's public pages, but for the two
// folders a bundler and a theme name files in themselves.
type Plan struct {
	// files are the files there must be: each with its content's SHA-256 in
	// hex where the core holds the content, "" where the build lays it out.
	files map[string]string
	dirs  map[string]bool // the folders above them, and the two that are free
}

// The two folders a build may put files of its own names in, flat, and the
// types each may hold: the bundler's stylesheets, and a theme's images and
// fonts.
var freeDirs = map[string]string{
	"_astro": ".css",
	ThemeDir: ".png .jpg .jpeg .webp .gif .woff .woff2",
}

// kitFiles are what the kit writes for every site: its look, its feed, its
// sitemap, and its word to crawlers (site/src/pages). A kit that writes one
// more names it here.
var kitFiles = []string{"look.css", "feed.xml", "sitemap.xml", "robots.txt"}

// planOf is the plan of the build that is given in, made of docs in the same
// order, with the kit's scripts.
func planOf(in BuildInput, docs []SnapDoc, kit Kit) *Plan {
	p := &Plan{files: map[string]string{}, dirs: map[string]bool{".": true}}
	for dir := range freeDirs {
		p.dirs[dir] = true
	}
	p.add("index.html", "")
	for _, f := range in.Folders {
		p.add(f.Page, "")
	}
	for i, d := range in.Docs {
		p.add(d.Page, "")
		switch {
		case d.Active:
			p.add(activeFile(d.Path), d.sha)
		case d.Format == HTML:
			p.add(path.Dir(d.Page)+"/"+InertPage, d.inert)
		}
		for _, r := range docs[i].Resources {
			if !r.Attachment() { // a diagram, a chart or a table is the build's input alone
				p.add(path.Dir(d.Page)+"/"+r.Name, r.SHA256)
			}
		}
	}
	for _, name := range kitFiles {
		p.add(name, "")
	}
	for _, k := range kit.Scripts {
		p.add(strings.TrimPrefix(k.Path, "/"), "")
	}
	if page := searchPage(in); page != "" {
		p.add(page, "")
		p.add(strings.TrimPrefix(kit.Search.Path, "/"), "")
	}
	return p
}

func (p *Plan) add(file, sha string) {
	p.files[file] = sha
	for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
		p.dirs[dir] = true
	}
}

// holds refuses files and folders, a build's whole output by name, when they
// are not the plan's: one it does not have, or one that is missing. A folder
// is looked at too, an empty one as well: the serving process knows a page by
// its folder.
func (p *Plan) holds(files map[string]int64, dirs []string) error {
	for _, dir := range slices.Sorted(slices.Values(dirs)) {
		if !p.dirs[dir] {
			return refuse(dir, "a folder that no page of the site is in")
		}
	}
	// in their order, so that a build that is refused twice is so for one reason
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if _, ok := p.files[file]; ok {
			continue
		}
		dir, ext := path.Dir(file), strings.ToLower(path.Ext(file))
		types, free := freeDirs[dir]
		if !free {
			return refuse(file, "a file the site does not have")
		}
		if !contains(strings.Fields(types), ext) {
			return refuse(file, "%s holds %s alone", dir, strings.ReplaceAll(types, " ", ", "))
		}
	}
	for _, file := range slices.Sorted(maps.Keys(p.files)) {
		if _, ok := files[file]; !ok {
			return refuse(file, "a file of the site that the build did not write")
		}
	}
	return nil
}

// is refuses a file whose content the core holds when it is another.
func (p *Plan) is(file string, data []byte) error {
	want := p.files[file]
	if sum := sha256.Sum256(data); want != "" && hex.EncodeToString(sum[:]) != want {
		return refuse(file, "not what was published")
	}
	return nil
}
