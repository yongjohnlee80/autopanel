package services

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/internal/module"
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

// TestAnImportIsUndoneWhenItsPlanCannotBeWritten: the definition is written
// when its review is accepted, just before the stack's row, its source's
// record and its plan, which are written together. If they cannot be, the
// definition is taken out again, the store holds nothing of the attempt, and
// the name is free.
func TestAnImportIsUndoneWhenItsPlanCannotBeWritten(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	r, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: shopFolder}})
	if err != nil {
		t.Fatal(err)
	}
	down := errors.New("the store is down")
	f.s.fail = map[string]error{"Accept": down}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: r.SHA256, Origin: Origin{From: shopFolder}}); !errors.Is(err, down) {
		t.Fatalf("an add whose plan cannot be written = %v", err)
	}
	if def, has := f.h.defs["shop"]; has {
		t.Fatalf("the definition of a stack that has no row was left: %v", def)
	}
	if _, has, _ := f.s.Source(ctx, "shop"); has {
		t.Error("a source is recorded for a stack that was not added")
	}
	if _, err := f.s.Get(ctx, "shop"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the stack's row after an add that failed: %v; want none", err)
	}
	if len(f.h.users) != 0 {
		t.Error("a user was made for a stack that has no row")
	}
	if left, _ := f.h.Unsettled(ctx); len(left) != 0 {
		t.Errorf("an adoption is left begun: %v", left)
	}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: r.SHA256, Origin: Origin{From: shopFolder}}); err != nil {
		t.Fatalf("the same add, the store back: %v", err)
	}
	if len(f.h.defs["shop"]) != 3 {
		t.Fatalf("the definition written = %v", f.h.defs["shop"])
	}
}

// TestAnImportWhoseDefinitionCannotBeWrittenLeavesNothing: the write of the
// definition itself can fail, after the adoption was written down. Nothing of
// it is left then either: no definition, no adoption begun, nothing in the
// store.
func TestAnImportWhoseDefinitionCannotBeWrittenLeavesNothing(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	r, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: shopFolder}})
	if err != nil {
		t.Fatal(err)
	}
	full := errors.New("the disk is full")
	f.h.fail["Adopt"] = full
	ask := Accept{Name: "shop", Accept: r.SHA256, Origin: Origin{From: shopFolder}}
	if _, err := f.m.add(ctx, ask); !errors.Is(err, full) {
		t.Fatalf("an add whose definition cannot be written = %v", err)
	}
	_, has := f.h.defs["shop"]
	_, sourced, _ := f.s.Source(ctx, "shop")
	left, _ := f.h.Unsettled(ctx)
	if _, err := f.s.Get(ctx, "shop"); has || sourced || len(left) != 0 || !errors.Is(err, ErrNotFound) {
		t.Fatalf("after it: definition %v, source %v, adoptions begun %v, row %v; want none of them", has, sourced, left, err)
	}
	if _, err := f.m.add(ctx, ask); err != nil {
		t.Fatalf("the same add, the disk no longer full: %v", err)
	}
}

// reimporting is a fixture whose stack shop was imported and added, and whose
// source has changed since: first is the review it runs by, and next the
// review of its source as it is now.
func reimporting(t *testing.T) (f fixture, first, next Review) {
	t.Helper()
	f = imported(t)
	ctx := context.Background()
	first, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: shopFolder}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: first.SHA256, Origin: Origin{From: shopFolder}}); err != nil {
		t.Fatal(err)
	}
	f.h.src[shopFolder]["web.conf"] = "listen 9090\n"
	if next, err = f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{Source: true}}); err != nil {
		t.Fatal(err)
	}
	return f, first, next
}

// TestASourceIsPutBackWhenItsPlanCannotBeWritten: a source written over a
// stack's definition is kept beside the one it replaced until the stack's row
// holds the new plan. If that cannot be written, the old definition is back,
// and the source's record was never changed.
func TestASourceIsPutBackWhenItsPlanCannotBeWritten(t *testing.T) {
	f, first, next := reimporting(t)
	ctx := context.Background()
	before, _, _ := f.s.Source(ctx, "shop")
	down := errors.New("the store is down")
	f.s.fail = map[string]error{"Accept": down}
	if _, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: next.SHA256, Origin: Origin{Source: true}}); !errors.Is(err, down) {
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

// restarted is the core started again over the same host and store: a new
// module, which settles what the one before left as the core does at its
// start.
func (f fixture) restarted() fixture {
	f.t.Helper()
	f.m = NewModule(f.s, f.h)
	if err := f.m.Settle(context.Background()); err != nil {
		f.t.Fatalf("settling at the start: %v", err)
	}
	return f
}

// TestAnImportTheCoreStoppedInIsEndedAtItsNextStart: an adoption is several
// steps, and the core can stop after any. The plan is where it turns: stopped
// before the plan is written, the definition is as it was, the store holds
// nothing of the attempt, and the import can be asked again; stopped after,
// the definition is the new one and asking again finishes its apply. Neither
// leaves a definition missing or one the stack's row does not go with.
func TestAnImportTheCoreStoppedInIsEndedAtItsNextStart(t *testing.T) {
	ctx := context.Background()
	for _, at := range []string{"Adopt:recorded", "Adopt:aside", "Accept:before", "Accept:after"} {
		t.Run("a first import, stopped at "+at, func(t *testing.T) {
			f := imported(t)
			r, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: shopFolder}})
			if err != nil {
				t.Fatal(err)
			}
			ask := Accept{Name: "shop", Accept: r.SHA256, Origin: Origin{From: shopFolder}}
			f.h.die, f.s.die = at, at
			if got := stopped(func() { _, _ = f.m.add(ctx, ask) }); got != at {
				t.Fatalf("the add stopped at %q; want %q", got, at)
			}
			f = f.restarted()
			if left, _ := f.h.Unsettled(ctx); len(left) != 0 || len(f.h.aside) != 0 {
				t.Fatalf("after the start: adoptions begun %v, kept aside %v", left, f.h.aside)
			}
			_, has := f.h.defs["shop"]
			_, sourced, _ := f.s.Source(ctx, "shop")
			svc, err := f.s.Get(ctx, "shop")
			if at == "Accept:after" {
				if !has || !sourced || err != nil || svc.Pending == nil {
					t.Fatalf("stopped after the plan was written: definition %v, source %v, row %v with plan %v", has, sourced, err, svc.Pending != nil)
				}
				if _, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: r.SHA256}); err != nil {
					t.Fatalf("asking again: %v", err)
				}
				return
			}
			if has || sourced || !errors.Is(err, ErrNotFound) {
				t.Fatalf("stopped before the plan was written: definition %v, source %v, row %v; want none of them", has, sourced, err)
			}
			if _, err := f.m.add(ctx, ask); err != nil {
				t.Fatalf("the same add after the start: %v", err)
			}
		})
		t.Run("a source applied over its definition, stopped at "+at, func(t *testing.T) {
			f, first, next := reimporting(t)
			before, _, _ := f.s.Source(ctx, "shop")
			ask := Accept{Name: "shop", Accept: next.SHA256, Origin: Origin{Source: true}}
			f.h.die, f.s.die = at, at
			if got := stopped(func() { _, _ = f.m.applyVerb(ctx, ask) }); got != at {
				t.Fatalf("the apply stopped at %q; want %q", got, at)
			}
			f = f.restarted()
			if left, _ := f.h.Unsettled(ctx); len(left) != 0 || len(f.h.aside) != 0 {
				t.Fatalf("after the start: adoptions begun %v, kept aside %v", left, f.h.aside)
			}
			conf := f.h.defs["shop"]["web.conf"]
			after, _, _ := f.s.Source(ctx, "shop")
			if at == "Accept:after" {
				if conf != "listen 9090\n" || after.SHA256 != next.SHA256 {
					t.Fatalf("stopped after the plan was written: web.conf %q, source %s; want the new definition and its record", conf, after.SHA256)
				}
				if _, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: next.SHA256}); err != nil {
					t.Fatalf("asking again: %v", err)
				}
				return
			}
			if conf != "listen 8080\n" || after != before {
				t.Fatalf("stopped before the plan was written: web.conf %q, source %+v; want the definition that runs and %+v", conf, after, before)
			}
			if got := f.accept("shop"); got != first.SHA256 {
				t.Fatalf("the stack's review after the start is %s, not its definition's %s", got, first.SHA256)
			}
			if _, err := f.m.applyVerb(ctx, ask); err != nil {
				t.Fatalf("the same apply after the start: %v", err)
			}
			if got := f.h.defs["shop"]["web.conf"]; got != "listen 9090\n" {
				t.Fatalf("after it web.conf is %q", got)
			}
		})
	}
}

// TestAnApplyEndsTheAdoptionBeforeItBeforeItBeginsAnother: a stack's add or
// apply settles what an adoption of it left before it reads the definition,
// so one asked again does not depend on a start having come between. The
// definition the stopped one moved aside is the one put back when the second
// writes no plan either: it is not forgotten for the second's sake.
func TestAnApplyEndsTheAdoptionBeforeItBeforeItBeginsAnother(t *testing.T) {
	f, _, next := reimporting(t)
	ctx := context.Background()
	ask := Accept{Name: "shop", Accept: next.SHA256, Origin: Origin{Source: true}}
	f.h.die = "Adopt:aside"
	if got := stopped(func() { _, _ = f.m.applyVerb(ctx, ask) }); got != "Adopt:aside" {
		t.Fatalf("the apply stopped at %q", got)
	}
	if _, has := f.h.defs["shop"]; has {
		t.Fatal("the fixture is wrong: the definition is in place though the adoption stopped with it aside")
	}
	f.m = NewModule(f.s, f.h) // the core again, and nothing settled at its start

	down := errors.New("the store is down")
	f.s.fail = map[string]error{"Accept": down}
	if _, err := f.m.applyVerb(ctx, ask); !errors.Is(err, down) {
		t.Fatalf("the apply asked again, its plan not written: %v", err)
	}
	if got := f.h.defs["shop"]["web.conf"]; got != "listen 8080\n" {
		t.Fatalf("after two adoptions that wrote no plan web.conf is %q; want the definition that runs", got)
	}
	if _, err := f.m.applyVerb(ctx, ask); err != nil {
		t.Fatalf("the apply, the store back: %v", err)
	}
	if got := f.h.defs["shop"]["web.conf"]; got != "listen 9090\n" {
		t.Fatalf("after it web.conf is %q", got)
	}
}

// TestAPlanWrittenIsNotUndoneBecauseItsAnswerWasLost: which way an adoption
// goes is read from the store, not taken from the answer of the write. A plan
// that was written though the write answered an error is the stack's: the new
// definition stays, and asking again finishes the apply.
func TestAPlanWrittenIsNotUndoneBecauseItsAnswerWasLost(t *testing.T) {
	f, _, next := reimporting(t)
	ctx := context.Background()
	lost := errors.New("the connection to the store was lost")
	f.s.fail = map[string]error{"Accept:lost": lost}
	if _, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: next.SHA256, Origin: Origin{Source: true}}); !errors.Is(err, lost) {
		t.Fatalf("an apply whose plan's answer was lost = %v", err)
	}
	if got := f.h.defs["shop"]["web.conf"]; got != "listen 9090\n" {
		t.Fatalf("web.conf is %q: the definition was put back under a plan that was written", got)
	}
	if left, _ := f.h.Unsettled(ctx); len(left) != 0 {
		t.Errorf("an adoption is left begun: %v", left)
	}
	if _, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: next.SHA256}); err != nil {
		t.Fatalf("asking again: %v", err)
	}
}

// TestADefinitionThatCannotBePutBackIsSaidAndPutBackLater: when the plan is
// not written and the definition cannot be put back either, the answer says
// both, the adoption stays begun, and the next add or apply of the stack puts
// the definition back before it does anything else.
func TestADefinitionThatCannotBePutBackIsSaidAndPutBackLater(t *testing.T) {
	f, first, next := reimporting(t)
	ctx := context.Background()
	down, full := errors.New("the store is down"), errors.New("the disk is full")
	f.s.fail = map[string]error{"Accept": down}
	f.h.fail["Restore"] = full
	_, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: next.SHA256, Origin: Origin{Source: true}})
	if !errors.Is(err, down) || !strings.Contains(err.Error(), full.Error()) {
		t.Fatalf("an apply that wrote no plan and could not put the definition back = %v; want both said", err)
	}
	if left, _ := f.h.Unsettled(ctx); len(left) != 1 {
		t.Fatalf("adoptions begun after it: %v; want the stack's, for a later settle", left)
	}
	if _, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: first.SHA256}); err != nil {
		t.Fatalf("an apply of the stack as it runs, after it: %v", err)
	}
	if got := f.h.defs["shop"]["web.conf"]; got != "listen 8080\n" {
		t.Fatalf("web.conf is %q; want the definition that runs, put back", got)
	}
	if left, _ := f.h.Unsettled(ctx); len(left) != 0 {
		t.Errorf("an adoption is left begun: %v", left)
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

// TestAnImportOfTheSameFilesInTheSameSecondIsNotTakenForTheOneBefore: a
// stack's source is recorded with the manifest and a time, and an adoption is
// told by the same two. An import of the same files in the second its
// source was recorded in would be told by the same two as the import before
// it, and a stop in it taken for an adoption whose plan was written: what it
// had moved aside would be forgotten, and the stack left with no definition.
// So an attempt's time is never the recorded one: it goes back, as any
// adoption that wrote no plan, and one that does write its plan is recorded a
// second later.
func TestAnImportOfTheSameFilesInTheSameSecondIsNotTakenForTheOneBefore(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	second := time.Unix(1_800_000_000, 0)
	f.m.now = func() time.Time { return second } // the clock stands still
	first, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: shopFolder}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: first.SHA256, Origin: Origin{From: shopFolder}}); err != nil {
		t.Fatal(err)
	}
	recorded, _, _ := f.s.Source(ctx, "shop")
	planned, _ := f.s.Get(ctx, "shop")
	again, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{Source: true}})
	if err != nil || again.SHA256 != recorded.SHA256 || recorded.ImportedAt != second {
		t.Fatalf("the fixture is wrong: the source reviews as %s (%v), recorded as %s at %v", again.SHA256, err, recorded.SHA256, recorded.ImportedAt)
	}
	ask := Accept{Name: "shop", Accept: again.SHA256, Origin: Origin{Source: true}}

	f.h.die = "Adopt:aside"
	if got := stopped(func() { _, _ = f.m.applyVerb(ctx, ask) }); got != "Adopt:aside" {
		t.Fatalf("the apply stopped at %q", got)
	}
	if a, _, _ := f.h.Adopting(ctx, "shop"); a.SHA256 != recorded.SHA256 || a.At == recorded.ImportedAt.Unix() {
		t.Fatalf("the adoption is written down as %+v: the time the store records for the import before it, %d", a, recorded.ImportedAt.Unix())
	}
	f.h.calls("")
	f = f.restarted()
	if got := f.h.calls(""); len(got) != 1 || got[0] != "restore shop" {
		t.Fatalf("at the start the adoption was ended by %v; want it put back, for its plan was never written", got)
	}
	if len(f.h.defs["shop"]) != 3 {
		t.Fatalf("the definition after the start: %v; want the one that ran, whole", f.h.defs["shop"])
	}
	after, _, _ := f.s.Source(ctx, "shop")
	now, _ := f.s.Get(ctx, "shop")
	if after != recorded || !reflect.DeepEqual(now, planned) {
		t.Fatalf("the store after the start: source %+v, was %+v; the stack's row changed: %v", after, recorded, !reflect.DeepEqual(now, planned))
	}

	f.m.now = func() time.Time { return second } // and still it stands
	if _, err := f.m.applyVerb(ctx, ask); err != nil {
		t.Fatalf("the same apply after the start: %v", err)
	}
	if got, _, _ := f.s.Source(ctx, "shop"); got.ImportedAt.Unix() != second.Unix()+1 {
		t.Fatalf("a second import in the same second is recorded at %d; want %d, a second after the first", got.ImportedAt.Unix(), second.Unix()+1)
	}
	if left, _ := f.h.Unsettled(ctx); len(left) != 0 {
		t.Errorf("an adoption is left begun: %v", left)
	}
}

// TestAFolderOutsideIsReviewedByAVerbOfItsOwn: services.check reviews a
// stack's own definition, and any role may read it. It takes no folder: asked
// with one, it refuses the param. The review of a folder outside the stacks'
// directory is services.source.check, whose answer is not for the read-only
// roles and which needs what an import needs: the core reads a folder of the
// host for it. Before, a viewer could have any folder read by asking for its
// review.
func TestAFolderOutsideIsReviewedByAVerbOfItsOwn(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	verbs := map[string]module.Verb{}
	for _, v := range f.m.Verbs() {
		verbs[v.Verb] = v
	}
	own, outside := verbs["services.check"], verbs["services.source.check"]
	if own.Call == nil || outside.Call == nil {
		t.Fatalf("the two verbs: %v, %v", own.Call != nil, outside.Call != nil)
	}
	if own.Discloses != module.Plain || own.Mutates {
		t.Errorf("services.check is no longer a plain read: %+v", own.Contract)
	}
	if outside.Discloses == module.Plain || outside.Right != deploy {
		t.Errorf("services.source.check is open to the read-only roles, or asks no right: %+v", outside.Contract)
	}
	f.h.calls("") // what the fixture had the host do is not this test's
	for what, param := range map[string]map[string]any{
		"a folder":            {"name": "shop", "from": shopFolder},
		"its recorded source": {"name": "shop", "source": true},
	} {
		if _, err := own.Call(ctx, []any{param}); !errors.Is(err, module.ErrInvalidParams) {
			t.Errorf("services.check asked with %s = %v; want the param refused", what, err)
		}
	}
	if got := f.h.calls(""); len(got) != 0 {
		t.Errorf("services.check asked with a folder had the host do %v", got)
	}
	if _, err := outside.Call(ctx, []any{map[string]any{"name": "shop"}}); !errors.Is(err, ErrNoOrigin) {
		t.Errorf("services.source.check with no folder and no source = %v; want ErrNoOrigin", err)
	}
	got, err := outside.Call(ctx, []any{map[string]any{"name": "shop", "from": shopFolder}})
	if err != nil {
		t.Fatalf("services.source.check with a folder: %v", err)
	}
	want, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: shopFolder}})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(got); !strings.Contains(string(b), want.SHA256) {
		t.Errorf("its answer %s is not the review of that folder (%s)", b, want.SHA256)
	}
}

// TestWhatAnOlderImportMovedAsideIsSaidAtTheStartAndLeft: a definition that an
// import of an older AutoPanel moved aside and never removed is not an
// adoption to end, and nothing removes it. The start says where it is, each
// time, until a person has dealt with it.
func TestWhatAnOlderImportMovedAsideIsSaidAtTheStartAndLeft(t *testing.T) {
	f := imported(t)
	ctx := context.Background()
	if err := f.m.Settle(ctx); err != nil {
		t.Fatalf("a start with nothing left: %v", err)
	}
	f.h.calls("")
	f.h.leftAside = []string{"/var/lib/autopanel-stacks/.import/shop.kx1.old"}
	for range 2 {
		err := f.m.Settle(ctx)
		if err == nil || !strings.Contains(err.Error(), "shop.kx1.old") {
			t.Fatalf("a start beside a definition an older import moved aside = %v; want it named", err)
		}
	}
	if got := f.h.calls(""); len(got) != 0 {
		t.Errorf("it was taken for something to end: the host was asked %v", got)
	}
}
