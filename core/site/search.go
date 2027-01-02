package site

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"unicode/utf8"
)

// WHAT A SEARCH READS — one file of a site's public documents, as plain words: a
// reader's browser fetches it once and looks through it there. It is made by a job
// of its own (Pipeline.Index), which is given the public documents and no theme,
// and the core puts it into the pages' output after both are checked. So no theme
// has a hand in it, and the server answers no search.
//
// Decision: docs/decisions/site.md#a-search-reads-a-file-that-no-theme-had-a-hand-in

// SearchDoc is one public document in the index.
type SearchDoc struct {
	Path     string   `json:"path"` // its address, InputDoc.Path
	Title    string   `json:"title"`
	Headings []string `json:"headings,omitempty"`
	Text     string   `json:"text,omitempty"` // plain words; none for a document that runs its scripts
	Cut      bool     `json:"cut,omitempty"`  // it has more words than are here
}

// SearchIndex is the file.
type SearchIndex struct {
	Docs []SearchDoc `json:"docs"`           // in the build's order
	Left int         `json:"left,omitempty"` // the public documents that did not fit
}

const (
	// SearchIndexPath is where the core puts the index in a site's pages. It is in
	// no plan, so a build that writes there is refused.
	SearchIndexPath = "_kit/search.json"
	// SearchPath is the search page's address. No folder and no document can be
	// there, public or held: a slug begins with a letter or a digit.
	SearchPath = "_search"
	// SearchIndexFile is the one file the index's job writes.
	SearchIndexFile = "search.json"
	// SearchDocText is the most of one document's words that the index holds, and
	// SearchIndexMax the most of the whole file, in bytes.
	SearchDocText  = 64 << 10
	SearchIndexMax = 4 << 20

	searchTitleMax    = 1 << 10
	searchHeadingsMax = 500
)

// searchPage is the search page's file in the output of the build that is given
// in, "" for none.
func searchPage(in BuildInput) string {
	if in.Search == "" {
		return ""
	}
	return PagePath(in.Search)
}

// CheckIndex reads the output of an index's job, and answers the index as the core
// writes it. It is one file, of that shape and within its bounds, and each of its
// documents is one of docs, the public documents of the build, and is there once.
func CheckIndex(dir string, docs []InputDoc) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Name() != SearchIndexFile || !e.Type().IsRegular() {
			return nil, refuse(e.Name(), "the index's job writes %s alone", SearchIndexFile)
		}
	}
	f, err := root.OpenFile(SearchIndexFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, refuse(SearchIndexFile, "the index's job did not write it")
	} else if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, SearchIndexMax+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > SearchIndexMax {
		return nil, refuse(SearchIndexFile, "it is larger than %d bytes", SearchIndexMax)
	}
	var idx SearchIndex
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&idx); err != nil {
		return nil, refuse(SearchIndexFile, "it is no index: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, refuse(SearchIndexFile, "there is something after the index")
	}
	public := map[string]bool{}
	for _, doc := range docs {
		public[doc.Path] = true
	}
	for _, doc := range idx.Docs {
		if !public[doc.Path] {
			return nil, refuse(SearchIndexFile, "%q is no public document of the build, or is there twice", doc.Path)
		}
		delete(public, doc.Path)
		if err := doc.bounded(); err != nil {
			return nil, refuse(SearchIndexFile, "%s: %v", doc.Path, err)
		}
	}
	if idx.Left != len(public) {
		return nil, refuse(SearchIndexFile, "it leaves out %d documents and says %d", len(public), idx.Left)
	}
	out, err := idx.JSON()
	if err == nil && len(out) > SearchIndexMax { // an escape is six bytes of one
		return nil, refuse(SearchIndexFile, "it is larger than %d bytes once its <, > and & are written as escapes", SearchIndexMax)
	}
	return out, err
}

func (d SearchDoc) bounded() error {
	if len(d.Title) > searchTitleMax || len(d.Headings) > searchHeadingsMax || len(d.Text) > SearchDocText {
		return fmt.Errorf("more than the index holds of a document")
	}
	for _, s := range append([]string{d.Title, d.Text}, d.Headings...) {
		if !utf8.ValidString(s) {
			return fmt.Errorf("it is no text")
		}
	}
	for _, h := range d.Headings {
		if len(h) > searchTitleMax {
			return fmt.Errorf("a heading is too long")
		}
	}
	return nil
}

// JSON is the index as the file holds it: with every <, > and & as an escape, so
// that it is no markup wherever it is put.
func (x SearchIndex) JSON() ([]byte, error) {
	if x.Docs == nil {
		x.Docs = []SearchDoc{}
	}
	return json.Marshal(x)
}
