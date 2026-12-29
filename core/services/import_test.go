package services

import (
	"context"
	"errors"
	"testing"
)

const shopFolder = "/home/admin/services/shop"

// imported is a fixture whose stack shop is not in the stacks' directory: its
// definition is a folder of the host, to be imported.
func imported(t *testing.T) fixture {
	t.Helper()
	f := setup(t)
	delete(f.h.defs, "shop")
	f.h.src[shopFolder] = map[string]string{"compose.yaml": site, ".env": "TOKEN=t0ken\n", "web.conf": "listen 8080\n", "notes.txt": "not part of it"}
	return f
}

// TestAnImportThatIsQuitLeavesNothing: an import is reviewed before anything
// of it is written. Left at its review, it leaves no definition in the stacks'
// directory and no record of a source, and the name is free: importing it
// again is not refused.
func TestAnImportThatIsQuitLeavesNothing(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	if _, err := f.m.importVerb(ctx, Import{From: shopFolder}); err != nil {
		t.Fatal(err)
	}
	if def, has := f.h.defs["shop"]; has {
		t.Errorf("an import left at its review wrote a definition: %v", def)
	}
	if _, has, _ := f.s.Source(ctx, "shop"); has {
		t.Error("an import left at its review recorded a source")
	}
	if av, _ := f.m.available(ctx, struct{}{}); len(av) != 0 {
		t.Errorf("an import left at its review is offered as a stack to add: %+v", av)
	}
	if _, err := f.m.importVerb(ctx, Import{From: shopFolder}); err != nil {
		t.Errorf("importing the folder again after its review was left: %v; want it reviewed again", err)
	}
}

// TestAReimportKeepsTheDefinitionUntilItsReviewIsAccepted: a stack's source
// changed. Asking for it again writes nothing, and neither does its review:
// the definition in the stacks' directory is still the one that runs,
// whatever is done or not done next. Left there, a review of the stack is of
// its definition as written, not of its source.
func TestAReimportKeepsTheDefinitionUntilItsReviewIsAccepted(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	f.h.defs["shop"] = map[string]string{"compose.yaml": site, ".env": "TOKEN=t0ken\n", "web.conf": "listen 8080\n"}
	f.add("shop")
	written := f.accept("shop")
	if err := f.s.SetSource(ctx, "shop", Source{Path: shopFolder, SHA256: written}); err != nil {
		t.Fatal(err)
	}
	f.h.src[shopFolder]["web.conf"] = "listen 9090\n"

	if _, err := f.m.reimport(ctx, Ref{Name: "shop"}); err != nil {
		t.Fatal(err)
	}
	if got := f.h.defs["shop"]["web.conf"]; got != "listen 8080\n" {
		t.Fatalf("asking for the source again replaced the definition before its review: web.conf is %q", got)
	}
	r, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{Source: true}})
	if err != nil || r.SHA256 == written {
		t.Fatalf("the review of the source = %s, %v; want the changed source's", r.SHA256, err)
	}
	if got := f.h.defs["shop"]["web.conf"]; got != "listen 8080\n" {
		t.Fatalf("a review of the source replaced the definition: web.conf is %q", got)
	}
	// The review is left. Nothing remembers it: the stack's review is its definition's.
	if got := f.accept("shop"); got != written {
		t.Fatalf("after a review of its source was left, the stack's own review is %s, not its definition's %s", got, written)
	}
	if src, _, _ := f.s.Source(ctx, "shop"); src.SHA256 != written {
		t.Fatalf("a review that was left changed the source's record: %+v", src)
	}
	if _, err := f.m.reimport(ctx, Ref{Name: "nothing"}); !errors.Is(err, ErrNoSource) {
		t.Errorf("a reimport of a stack never imported = %v", err)
	}
}

// TestWhatIsWrittenIsWhatWasReviewed: the folder is read again when its review
// is accepted, and a folder that changed since is refused with nothing
// written. What is written is the copy that was held to the review, so a
// change made after that reading is not in it.
func TestWhatIsWrittenIsWhatWasReviewed(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	r, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: shopFolder}})
	if err != nil {
		t.Fatal(err)
	}
	f.h.src[shopFolder]["web.conf"] = "listen 6666\n"
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: r.SHA256, Origin: Origin{From: shopFolder}}); !errors.Is(err, ErrChanged) {
		t.Fatalf("an add of a folder that changed since its review = %v; want ErrChanged", err)
	}
	if _, has := f.h.defs["shop"]; has || len(f.s.all) != 0 {
		t.Fatalf("a refused add wrote something: definition %v, rows %v", f.h.defs["shop"], f.s.all)
	}
	if _, has, _ := f.s.Source(ctx, "shop"); has {
		t.Error("a refused add recorded a source")
	}
	if got := f.h.calls("adopt"); len(got) != 0 {
		t.Errorf("a refused add reached the stacks' directory: %v", got)
	}
}

// TestAnImportIsUndoneWhenItsRowCannotBeWritten: the definition is written
// when its review is accepted, just before the stack's row. If the row cannot
// be written, the definition is taken out again and the name is free.
func TestAnImportIsUndoneWhenItsRowCannotBeWritten(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	r, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: shopFolder}})
	if err != nil {
		t.Fatal(err)
	}
	down := errors.New("the store is down")
	f.s.fail = map[string]error{"Add": down}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: r.SHA256, Origin: Origin{From: shopFolder}}); !errors.Is(err, down) {
		t.Fatalf("an add whose row cannot be written = %v", err)
	}
	if def, has := f.h.defs["shop"]; has {
		t.Fatalf("the definition of a stack that has no row was left: %v", def)
	}
	if len(f.h.users) != 0 {
		t.Error("a user was made for a stack that has no row")
	}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: r.SHA256, Origin: Origin{From: shopFolder}}); err != nil {
		t.Fatalf("the same add, the store back: %v", err)
	}
	if len(f.h.defs["shop"]) != 3 {
		t.Fatalf("the definition written = %v", f.h.defs["shop"])
	}
}

// TestASourceIsPutBackWhenItsPlanCannotBeWritten: a source written over a
// stack's definition is kept beside the one it replaced until the stack's row
// holds the new plan. If that cannot be written, the old definition is back,
// and so is the source's record.
func TestASourceIsPutBackWhenItsPlanCannotBeWritten(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	first, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: shopFolder}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: first.SHA256, Origin: Origin{From: shopFolder}}); err != nil {
		t.Fatal(err)
	}
	before, _, _ := f.s.Source(ctx, "shop")
	f.h.src[shopFolder]["web.conf"] = "listen 9090\n"
	r, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{Source: true}})
	if err != nil {
		t.Fatal(err)
	}
	down := errors.New("the store is down")
	f.s.fail = map[string]error{"SetPending": down}
	if _, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: r.SHA256, Origin: Origin{Source: true}}); !errors.Is(err, down) {
		t.Fatalf("an apply whose plan cannot be written = %v", err)
	}
	if got := f.h.defs["shop"]["web.conf"]; got != "listen 8080\n" {
		t.Fatalf("the definition after an apply that wrote no plan: web.conf is %q; want the one that runs", got)
	}
	if after, _, _ := f.s.Source(ctx, "shop"); after != before {
		t.Fatalf("the source's record after it: %+v, was %+v", after, before)
	}
	if got := f.accept("shop"); got != first.SHA256 {
		t.Fatalf("the stack's review after it is %s, not its definition's %s", got, first.SHA256)
	}
}

// TestAFolderIsTakenOnlyForANameThatIsFree: importing never writes over a
// definition, under a registered stack's name, or under a name that is
// AutoPanel's own; a registered stack's source is the one recorded, and a
// call says only that it means it.
func TestAFolderIsTakenOnlyForANameThatIsFree(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	from := Origin{From: shopFolder}

	f.h.defs["shop"] = map[string]string{"compose.yaml": site, ".env": "TOKEN=by-hand\n", "web.conf": "by hand\n"}
	if _, err := f.m.importVerb(ctx, Import{From: shopFolder}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("an import under the name of a definition written by hand = %v; want ErrDuplicate", err)
	}
	if _, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: from}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("a review of a folder under that name = %v; want ErrDuplicate", err)
	}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: "any", Origin: from}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("an add of a folder under that name = %v; want ErrDuplicate", err)
	}
	if f.h.defs["shop"]["web.conf"] != "by hand\n" {
		t.Fatal("a definition written by hand was written over")
	}
	if _, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{Source: true}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("the source of a stack that is not registered = %v; want ErrNotFound", err)
	}

	f.add("shop") // registered now, from the stacks' directory: never imported
	if _, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: from}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("a review of a folder under a registered stack's name = %v; want ErrDuplicate", err)
	}
	if _, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: "any", Origin: from}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("an apply of a folder under a registered stack's name = %v; want ErrDuplicate", err)
	}
	if _, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{Source: true}}); !errors.Is(err, ErrNoSource) {
		t.Errorf("the source of a stack that was not imported = %v; want ErrNoSource", err)
	}
	if _, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: shopFolder, Source: true}}); !errors.Is(err, ErrBadPath) {
		t.Errorf("a folder and the recorded source at once = %v; want ErrBadPath", err)
	}
	if _, err := f.m.importVerb(ctx, Import{From: shopFolder, Name: "site"}); !errors.Is(err, ErrReserved) {
		t.Errorf("an import under a name that is AutoPanel's own = %v; want ErrReserved", err)
	}
}
