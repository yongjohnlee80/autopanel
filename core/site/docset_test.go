package site_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/site"
)

// between is a store that runs first before its next Update: a call that
// lands between a verb's read of a document and its change of it.
type between struct {
	site.Store
	first func()
}

func (b *between) Update(ctx context.Context, id int64, change func(site.Doc) (site.Doc, *site.Source, error)) (site.Doc, bool, error) {
	if first := b.first; first != nil {
		b.first = nil
		first()
	}
	return b.Store.Update(ctx, id, change)
}

// late is a module on f's store and builds, as ann, whose next change of a
// document is preceded by first.
func (f *buildFixture) late(t *testing.T, folder, slug string, first func()) *site.Module {
	t.Helper()
	at := mustRoot(t, f)
	for _, part := range []string{folder, slug} {
		if part == "" {
			continue
		}
		next, err := f.st.Sites().Child(f.ctx, at.ID, part)
		if err != nil {
			t.Fatal(err)
		}
		at = next
	}
	m := site.NewModule(&between{Store: f.st.Sites(), first: first}, people{"user:ann": {ID: at.Owner, Name: "ann"}})
	m.SetBuilds(f.b)
	return m
}

func (f *treeFixture) set(t *testing.T, as string, p site.DocSet) (site.NodeView, error) {
	t.Helper()
	p.Site = "docs.example.com"
	return call[site.NodeView](t, f.m, as, "site.doc.set", p)
}

func (f *treeFixture) source(t *testing.T, as, folder, slug string) site.SourceView {
	t.Helper()
	v, err := call[site.SourceView](t, f.m, as, "site.doc.get", site.DocAsk{Site: "docs.example.com", Folder: folder, Slug: slug})
	if err != nil {
		t.Fatalf("%s reading %s/%s: %v", as, folder, slug, err)
	}
	return v
}

// TestADocumentsLevelIsSetWithoutPublishingAgain: site.doc.set changes a
// document's level, share list and order and keeps what was published: the
// body, and its version. It is the owner's alone, as a publish is: another
// member who may see the document is told it is not theirs, one who may not
// is told there is none, and an administrator may not change it either. A
// share list belongs to a private document; a level the tree forbids is
// refused; and a document that runs its scripts stays public.
func TestADocumentsLevelIsSetWithoutPublishingAgain(t *testing.T) {
	f := treeSetup(t)
	if _, err := f.doc(t, "user:ann", "", "notes", ""); err != nil {
		t.Fatal(err)
	}
	if got := f.source(t, "user:ann", "", "notes"); got.Visibility != site.Private || got.Version != 1 {
		t.Fatalf("as published: %+v", got)
	}

	// Private to public: the level changes, nothing else.
	v, err := f.set(t, "user:ann", site.DocSet{Slug: "notes", Visibility: site.Public})
	if err != nil || v.Visibility != site.Public || v.Path != "notes" || v.Kind != site.KindDoc || v.Format != site.Markdown || v.Owner != "ann" || v.Version != 1 {
		t.Fatalf("made public: %+v, %v", v, err)
	}
	if got := f.source(t, "user:ann", "", "notes"); got.Visibility != site.Public || got.Version != 1 || got.Body != "# notes" {
		t.Fatalf("what was published changed: %+v", got)
	}
	if list, _ := f.list(t, "user:bob", ""); len(list) != 1 || list[0] != "doc:notes" {
		t.Fatalf("bob's list of a public document: %v", list)
	}

	// Naming nothing keeps everything.
	if v, err := f.set(t, "user:ann", site.DocSet{Slug: "notes"}); err != nil || v.Visibility != site.Public || v.Version != 1 {
		t.Fatalf("a call that names nothing: %+v, %v", v, err)
	}
	// Its order, alone.
	seven := 7
	if v, err := f.set(t, "user:ann", site.DocSet{Slug: "notes", Order: &seven}); err != nil || v.Order != 7 || v.Visibility != site.Public {
		t.Fatalf("its order: %+v, %v", v, err)
	}

	// Who may: another member who sees it, one who may not see it, an administrator.
	if _, err := f.set(t, "user:bob", site.DocSet{Slug: "notes", Visibility: site.Private}); !errors.Is(err, site.ErrNotYours) {
		t.Fatalf("bob changing ann's public document: %v", err)
	}
	if _, err := f.set(t, "user:root", site.DocSet{Slug: "notes", Visibility: site.Private}); !errors.Is(err, site.ErrNotYours) {
		t.Fatalf("an administrator changing ann's document: %v", err)
	}
	if _, err := f.set(t, "user:ann", site.DocSet{Slug: "notes", Visibility: site.Private}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.set(t, "user:bob", site.DocSet{Slug: "notes", Visibility: site.Public}); !errors.Is(err, site.ErrNotFound) {
		t.Fatalf("bob changing a document he may not know of: %v", err)
	}
	if got := f.source(t, "user:ann", "", "notes"); got.Visibility != site.Private || got.Version != 1 {
		t.Fatalf("after the refusals: %+v", got)
	}

	// A share list: a private document's. Bob then sees it listed; another level drops the list.
	if _, err := f.set(t, "user:ann", site.DocSet{Slug: "notes", Share: &[]string{"bob"}}); err != nil {
		t.Fatal(err)
	}
	if got := f.source(t, "user:ann", "", "notes"); len(got.Share) != 1 || got.Share[0] != "bob" {
		t.Fatalf("shared with bob: %+v", got.Share)
	}
	if list, _ := f.list(t, "user:bob", ""); len(list) != 1 {
		t.Fatalf("bob's list of a document shared with him: %v", list)
	}
	if _, err := f.set(t, "user:ann", site.DocSet{Slug: "notes", Visibility: site.Public, Share: &[]string{"bob"}}); !errors.Is(err, site.ErrBadShare) {
		t.Fatalf("a share list on a public document: %v", err)
	}
	if _, err := f.set(t, "user:ann", site.DocSet{Slug: "notes", Share: &[]string{"nobody"}}); !errors.Is(err, site.ErrNoUser) {
		t.Fatalf("a share list naming no user: %v", err)
	}
	if _, err := f.set(t, "user:ann", site.DocSet{Slug: "notes", Visibility: site.Internal}); err != nil {
		t.Fatal(err)
	}
	if got := f.source(t, "user:ann", "", "notes"); got.Visibility != site.Internal || len(got.Share) != 0 {
		t.Fatalf("made internal, its share list kept: %+v", got)
	}

	// What is refused whoever asks.
	if _, err := f.set(t, "user:ann", site.DocSet{Slug: "notes", Visibility: "secret"}); !errors.Is(err, site.ErrBadLevel) {
		t.Fatalf("an unknown level: %v", err)
	}
	if _, err := f.set(t, "user:ann", site.DocSet{Slug: "nothing", Visibility: site.Public}); !errors.Is(err, site.ErrNotFound) {
		t.Fatalf("no such document: %v", err)
	}
	f.folder(t, "user:ann", "locked", site.Protected)
	if _, err := f.set(t, "user:ann", site.DocSet{Slug: "locked", Visibility: site.Public}); !errors.Is(err, site.ErrNotFound) {
		t.Fatalf("a folder named as a document: %v", err)
	}
	// Under a protected folder nothing is internal or private.
	if _, err := f.doc(t, "user:ann", "locked", "inside", site.Public); err != nil {
		t.Fatal(err)
	}
	if _, err := f.set(t, "user:ann", site.DocSet{Folder: "locked", Slug: "inside", Visibility: site.Private}); !errors.Is(err, site.ErrMixedLevels) {
		t.Fatalf("a private document under a protected folder: %v", err)
	}
	if got := f.source(t, "user:ann", "locked", "inside"); got.Visibility != site.Public {
		t.Fatalf("after the refusal: %+v", got)
	}

	// A document that runs its scripts is public, and stays so.
	host := "content.example.com"
	if _, err := call[site.SiteConfigView](t, f.m, "user:root", "site.set", site.SiteSet{Host: "docs.example.com", ContentHost: &host}); err != nil {
		t.Fatal(err)
	}
	if _, err := call[site.Published](t, f.m, "user:ann", "site.doc.put", site.Put{Site: "docs.example.com", Slug: "demo", Format: site.HTML,
		Body: "<p>demo</p>", Visibility: site.Public, Active: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.set(t, "user:ann", site.DocSet{Slug: "demo", Visibility: site.Internal}); !errors.Is(err, site.ErrActiveHeld) {
		t.Fatalf("a document that runs its scripts, made internal: %v", err)
	}
}

// TestSettingALevelBuildsAsAPublishDoes: a public document made private has
// the pages taken down before the call answers, as when it is published so;
// one made public asks for a build and takes nothing down; and a call that
// changes nothing asks for none.
func TestSettingALevelBuildsAsAPublishDoes(t *testing.T) {
	f := buildSetup(t)
	f.put(t, "hello", "public", "# Hello")
	f.put(t, "notes", "public", "# Notes")
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err != nil {
		t.Fatal(err)
	}
	set := func(level string) site.NodeView {
		t.Helper()
		v, err := call[site.NodeView](t, f.m, "user:ann", "site.doc.set", site.DocSet{Site: "blog.example.com", Slug: "notes", Visibility: level})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := f.status(t)
	if v := set("public"); v.Build != 0 || f.status(t).Build != before.Build || len(f.pipe.downs) != 0 {
		t.Fatalf("a call that changes nothing: %+v, %+v, downs %v", v, f.status(t), f.pipe.downs)
	}
	if v := set("private"); v.Build <= before.Build || len(f.pipe.downs) != 1 || f.status(t).State != site.BuildWaiting {
		t.Fatalf("made private: %+v, downs %v, %+v", v, f.pipe.downs, f.status(t))
	}
	if err := f.b.BuildOnce(f.ctx, f.blog.ID); err != nil {
		t.Fatal(err)
	}
	waiting := f.status(t).Build
	if v := set("public"); v.Build <= waiting || len(f.pipe.downs) != 1 {
		t.Fatalf("made public again: %+v, downs %v", v, f.pipe.downs)
	}
}

// TestADocumentThatLeavesProtectedLosesItsGrants: by site.doc.set as by a
// publish. Its passphrase is kept: it opens the document again once it is
// protected again, and the grant from before does not.
func TestADocumentThatLeavesProtectedLosesItsGrants(t *testing.T) {
	f := protSetup(t)
	f.folder("locked", "public")
	f.doc("locked", "a", "protected")
	if err := f.protect("locked/a", goodPass); err != nil {
		t.Fatal(err)
	}
	f.build()
	g := f.grant("/locked/a/", goodPass)
	if a := f.read("/locked/a/", "", g); a.Status != site.ReadFile {
		t.Fatalf("the grant: %+v", a)
	}
	for _, level := range []string{"public", "protected"} {
		if _, err := call[site.NodeView](t, f.m, "user:ann", "site.doc.set", site.DocSet{Site: blogHost, Folder: "locked", Slug: "a", Visibility: level}); err != nil {
			t.Fatal(err)
		}
	}
	f.build()
	if a := f.read("/locked/a/", "", g); a.Status == site.ReadFile {
		t.Fatal("a grant outlived the document's leaving protected")
	}
	g = f.grant("/locked/a/", goodPass)
	if a := f.read("/locked/a/", "", g); a.Status != site.ReadFile {
		t.Fatalf("the passphrase kept, a new grant: %+v", a)
	}
}

// TestALevelIsSetOnTheDocumentAsItIsThen: site.doc.set reads the document
// and then changes it, and its owner may have published it again in
// between. What the change did is told from the document as the change
// found it, never from the read before.
//
// A private document made public and built in between, then set private:
// the pages are taken down before the call answers, though by the first read
// the call changes nothing. A public document made protected and opened in
// between, then set public: the grant given in between ends, though by the
// first read it never left protected.
func TestALevelIsSetOnTheDocumentAsItIsThen(t *testing.T) {
	f := buildSetup(t)
	f.put(t, "notes", "private", "# Notes")
	m := f.late(t, "", "notes", func() {
		f.put(t, "notes", "public", "# Notes")
		if err := f.b.BuildOnce(f.ctx, f.blog.ID); err != nil {
			t.Fatal(err)
		}
		if st := f.status(t); st.State != site.BuildLive || !strings.Contains(f.pipe.public["build.json"], "notes") || len(f.pipe.published) != 1 {
			t.Fatalf("in between, the document was not published for all to read: %+v, %s", st, f.pipe.public["build.json"])
		}
	})
	v, err := call[site.NodeView](t, m, "user:ann", "site.doc.set", site.DocSet{Site: blogHost, Slug: "notes", Visibility: site.Private})
	if err != nil || v.Visibility != site.Private || v.Build == 0 || len(f.pipe.downs) != 1 || f.status(t).State != site.BuildWaiting {
		t.Fatalf("set private after it was made public in between: %+v, %v, downs %v, %+v", v, err, f.pipe.downs, f.status(t))
	}

	p := protSetup(t)
	p.folder("locked", "public")
	p.doc("locked", "a", "public")
	p.build()
	set := func(m *site.Module, level string) {
		t.Helper()
		if _, err := call[site.NodeView](t, m, "user:ann", "site.doc.set", site.DocSet{Site: blogHost, Folder: "locked", Slug: "a", Visibility: level}); err != nil {
			t.Fatal(err)
		}
	}
	var g string
	m = p.late(t, "locked", "a", func() {
		set(p.m, site.Protected)
		if err := p.protect("locked/a", goodPass); err != nil {
			t.Fatal(err)
		}
		p.build()
		g = p.grant("/locked/a/", goodPass)
		if a := p.read("/locked/a/", "", g); a.Status != site.ReadFile {
			t.Fatalf("in between, the grant did not open the document: %+v", a)
		}
	})
	site.SetClock(m, func() time.Time { return p.now })
	set(m, site.Public)
	set(p.m, site.Protected)
	p.build()
	if a := p.read("/locked/a/", "", g); a.Status == site.ReadFile {
		t.Fatal("a grant given in between outlived the document's leaving protected")
	}
}

// TestACallThatChangesNothingWritesNothing: site.doc.set that names nothing,
// or names what the document already has (its level, its order, its share
// list in another order), changes nothing: no update is recorded and the
// document keeps its generation. One that changes its order is recorded.
func TestACallThatChangesNothingWritesNothing(t *testing.T) {
	f := treeSetup(t)
	if _, err := f.doc(t, "user:ann", "", "notes", ""); err != nil {
		t.Fatal(err)
	}
	three := 3
	made, err := f.set(t, "user:ann", site.DocSet{Slug: "notes", Share: &[]string{"bob", "root"}, Order: &three})
	if err != nil || made.Visibility != site.Private {
		t.Fatalf("shared and ordered: %+v, %v", made, err)
	}
	// stored is the document's row: its generation rises with any change of its level or its share list.
	stored := func() site.Doc {
		t.Helper()
		ctx := context.Background()
		docs, err := f.st.Sites().SiteByHost(ctx, "docs.example.com")
		if err != nil {
			t.Fatal(err)
		}
		root, err := f.st.Sites().Root(ctx, docs.ID)
		if err != nil {
			t.Fatal(err)
		}
		d, err := f.st.Sites().Child(ctx, root.ID, "notes")
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	was := stored()
	recorded := auditCount(t, f.st, "site.doc.update")
	for name, p := range map[string]site.DocSet{
		"naming nothing":                  {Slug: "notes"},
		"its own level":                   {Slug: "notes", Visibility: site.Private},
		"its own order":                   {Slug: "notes", Order: &three},
		"its share list in another order": {Slug: "notes", Share: &[]string{"root", "bob"}},
		"all it has, at once":             {Slug: "notes", Visibility: site.Private, Order: &three, Share: &[]string{"bob", "root"}},
	} {
		v, err := f.set(t, "user:ann", p)
		if err != nil || v.Visibility != site.Private || v.Order != 3 || v.Version != made.Version {
			t.Fatalf("%s: %+v, %v (as made: %+v)", name, v, err, made)
		}
		if got := stored(); got.Generation != was.Generation || len(got.Share) != 2 {
			t.Fatalf("%s: the row is %+v, and was %+v", name, got, was)
		}
		if n := auditCount(t, f.st, "site.doc.update"); n != recorded {
			t.Fatalf("%s: %d updates recorded, %d before it", name, n, recorded)
		}
	}
	four := 4
	if v, err := f.set(t, "user:ann", site.DocSet{Slug: "notes", Order: &four}); err != nil || v.Order != 4 || auditCount(t, f.st, "site.doc.update") != recorded+1 {
		t.Fatalf("its order changed: %+v, %v, %d updates recorded", v, err, auditCount(t, f.st, "site.doc.update"))
	}
}
