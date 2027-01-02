package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

// linksOf renders Markdown documents, by path and in order, and answers their links
// and their bodies.
func linksOf(t *testing.T, docs [][2]string) (map[string]docLinks, kitPaths) {
	t.Helper()
	p := kitPaths{Content: t.TempDir(), Fragments: t.TempDir()}
	in := coresite.BuildInput{Host: "blog.example.com"}
	for i, d := range docs {
		src := fmt.Sprintf("%d.md", i)
		meta, _ := json.Marshal(map[string]string{"title": "Title of " + d[0]})
		in.Docs = append(in.Docs, coresite.InputDoc{Slug: filepath.Base(d[0]), Path: d[0], Format: coresite.Markdown, Meta: meta, Source: src, Page: coresite.PagePath(d[0])})
		if err := os.WriteFile(filepath.Join(p.Content, src), []byte(d[1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(in)
	if err := os.WriteFile(filepath.Join(p.Content, "build.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := renderFragments(p); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(p.Fragments, linksFile))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]docLinks{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out, p
}

// TestADocumentsLinks: what counts as a link from one document to another.
func TestADocumentsLinks(t *testing.T) {
	got, p := linksOf(t, [][2]string{
		{"start", "[there](/guides/install/) [its relative](guides/../../guides/use/) [a place in it](/guides/install/#two) [no slash](/guides/last) [by the whole address](https://blog.example.com/whole/)\n"},
		{"guides/install", "[back](/start/) [beside it](../use/)\n"},
		{"guides/use", "[here](#top) [itself](/guides/use/#end)\n"},
		{"guides/last", "nothing\n"},
		{"whole", "nothing\n"},
		{"alone", "[another host](https://other.example.com/start/) [not https](http://blog.example.com/start/) [held](/diary/secret/) [no page](/nowhere/) [a trap](//blog.example.com/start/)\n\n![a picture](/start/)\n\n`[code](/start/)`\n"},
	})
	for path, want := range map[string]docLinks{
		"start":          {Links: []string{"guides/install", "guides/use", "guides/last", "whole"}, Backlinks: []string{"guides/install"}},
		"guides/install": {Links: []string{"start", "guides/use"}, Backlinks: []string{"start"}},
		"guides/use":     {Backlinks: []string{"start", "guides/install"}},
		"guides/last":    {Backlinks: []string{"start"}},
		"whole":          {Backlinks: []string{"start"}},
	} {
		if g := got[path]; !slices.Equal(g.Links, want.Links) || !slices.Equal(g.Backlinks, want.Backlinks) || g.Picture == "" {
			t.Errorf("%s: %+v", path, g)
		}
	}
	if l, ok := got["alone"]; ok || len(got) != 5 {
		t.Errorf("a document with no link to another has %+v; %d have some", l, len(got))
	}
	raw, _ := os.ReadFile(filepath.Join(p.Fragments, linksFile))
	if strings.Contains(string(raw), "diary") || strings.Contains(string(raw), "nowhere") {
		t.Errorf("what is no page of this build is in the links: %s", raw)
	}
	if body, _ := os.ReadFile(filepath.Join(p.Fragments, "alone.html")); !strings.Contains(string(body), `href="/diary/secret/"`) {
		t.Errorf("the link that the author wrote has gone: %s", body)
	}
}

// TestManyLinks: the lists and the picture have bounds, and the page that holds the
// picture passes the output check.
func TestManyLinks(t *testing.T) {
	docs := [][2]string{{"hub", "a hub\n"}}
	for i := range linksShown + 1 {
		docs = append(docs, [2]string{fmt.Sprintf("p%d", i), "[hub](/hub/)\n"})
	}
	got, _ := linksOf(t, docs)
	hub := got["hub"]
	if len(hub.Backlinks) != linksShown || hub.BacklinksMore != 1 || hub.Backlinks[0] != "p0" || hub.LinksMore != 0 {
		t.Errorf("%d listed, %d more, first %q", len(hub.Backlinks), hub.BacklinksMore, hub.Backlinks[0])
	}
	if n := strings.Count(hub.Picture, "<line "); n != linksDrawn {
		t.Errorf("%d drawn", n)
	}
	out := t.TempDir()
	page := "<!DOCTYPE html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>x</title></head><body><aside class=\"links\"><div class=\"links-picture\" aria-hidden=\"true\">" +
		hub.Picture + got["p0"].Picture + "</div></aside></body></html>\n"
	if err := os.WriteFile(filepath.Join(out, "index.html"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := coresite.CheckOutput(out, coresite.CheckOptions{MaxBytes: 1 << 20}); err != nil {
		t.Errorf("the output check: %v", err)
	}
}

func TestAPicturesLabel(t *testing.T) {
	for title, want := range map[string]string{
		"Short":                  "Short",
		"no text \xff\xff\xff":   "no text \xff…",
		"ten letter":             "ten letter",
		"eleven lett":            "eleven le…",
		"한국어제목":                  "한국어제목",
		"한국어제목은":                 "한국어제…",
		" <b>&\n\"x\" ":          "&lt;b&gt;&amp; &#34;x&#34;",
		"a word and then spaces": "a word an…",
	} {
		if got := label(title, 10); got != want {
			t.Errorf("label(%q) = %q, want %q", title, got, want)
		}
	}
}
