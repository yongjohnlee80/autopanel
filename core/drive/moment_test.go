package drive_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/yongjohnlee80/golib/dao"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

// On PostgreSQL a transaction's statements run beside other transactions'.
// The tests below put a change between two statements of one, from another
// connection. On SQLite nothing can come between them: the store opens every
// transaction as the only writer, and the change would wait for its end.

// betweenReads is a store where something happens in a view, after the
// access was read and before a folder's nodes are.
type betweenReads struct {
	drive.Store
	then func()
}

func (s betweenReads) View(ctx context.Context, fn func(drive.Reads) error) error {
	return s.Store.View(ctx, func(rd drive.Reads) error { return fn(thenChildren{rd, s.then}) })
}

type thenChildren struct {
	drive.Reads
	then func()
}

func (r thenChildren) Children(owner, parent int64, after string, limit int) []drive.Node {
	r.then()
	return r.Reads.Children(owner, parent, after, limit)
}

// TestAListIsOneMoment: a share is ended and a folder its reader never had a
// right to is moved in, between a list's read of the right and its read of
// the nodes. The list is of the moment it began: it does not show the folder.
func TestAListIsOneMoment(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		if r.engine != dao.DialectPostgres {
			t.Skip("SQLite: no change comes between two statements")
		}
		ann := r.who("ann")
		team, hidden := r.mkdir("ann", 0, "team"), r.mkdir("ann", 0, "hidden")
		secret := r.mkdir("ann", hidden, "never shared")
		r.mkdir("ann", team, "shared")
		r.share("ann", team, "wim", drive.AccessRead)
		between := 0
		d := drive.New(betweenReads{r.drives(), func() {
			between++
			r.share("ann", team, "wim", drive.AccessNone)
			_, err := r.d.Move(r.ctx, ann, secret, team)
			r.must(err)
		}}, r.limits(), live)
		got, err := d.List(r.ctx, r.who("wim"), drive.ListFolder, team, "")
		if err != nil || between != 1 || len(got.Nodes) != 1 || got.Nodes[0].Name != "shared" {
			t.Fatalf("the list (the change ran %d times): %+v, %v", between, got.Nodes, err)
		}
		// The controls: the change was committed, and the next list is refused.
		if now := r.names("ann", team); !equal(now, []string{"never shared", "shared"}) {
			t.Fatalf("the folder holds %v", now)
		}
		if _, err := r.d.List(r.ctx, r.who("wim"), drive.ListFolder, team, ""); !errors.Is(err, drive.ErrNotFound) {
			t.Fatalf("a list after the share ended: %v", err)
		}
	})
}

// TestAViewIsOneMoment: the store's side of it. A node renamed and committed
// between two reads of one view is read the same twice.
func TestAViewIsOneMoment(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		if r.engine != dao.DialectPostgres {
			t.Skip("SQLite: no change comes between two statements")
		}
		ann, id := r.who("ann"), r.mkdir("ann", 0, "before")
		r.must(r.drives().View(r.ctx, func(rd drive.Reads) error {
			first, _ := rd.Node(id)
			_, err := r.d.Rename(r.ctx, ann, id, "after")
			r.must(err)
			if now, _ := r.node(id); now.Name != "after" { // the control: another view sees it
				t.Fatalf("the rename was not committed: %+v", now)
			}
			if again, _ := rd.Node(id); first.Name != "before" || again.Name != "before" {
				t.Errorf("one view read %q, then %q", first.Name, again.Name)
			}
			return nil
		}))
	})
}

// TestTwoBeginsForTheLastPlace: the count of uploads at once spans drives, so
// no drive's row makes it exact. Two begins in two drives wait for the
// count's own lock, and one of them gets the last place.
func TestTwoBeginsForTheLastPlace(t *testing.T) { lastPlace(t, func(*rig) {}) }

// TestTwoBeginsOnASnapshotByDefault: the same on a database whose
// transactions take one snapshot unless they ask otherwise. There the count
// would be the one from before the wait, and both would begin: the store
// asks for what is committed at each statement, whatever the default is.
func TestTwoBeginsOnASnapshotByDefault(t *testing.T) { lastPlace(t, (*rig).snapshotByDefault) }

func lastPlace(t *testing.T, on func(*rig)) {
	limits := drive.DefaultLimits()
	limits.UploadsAll = 1
	each(t, limits, func(t *testing.T, r *rig) {
		if r.engine != dao.DialectPostgres {
			t.Skip("SQLite: one writer at a time")
		}
		on(r)
		holder := r.who("holder")
		members := map[int64][]byte{r.who("ann"): r.session("ann"), r.who("bob"): r.session("bob")}
		holding, release, held := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		var once sync.Once
		free := func() { once.Do(func() { close(release) }) }
		defer free() // a failed check must not leave the lock held
		go func() {
			held <- r.drives().Change(r.ctx, holder, limits.Quota, func(tx drive.Tx) error {
				tx.LockUploads()
				close(holding)
				<-release
				return nil
			})
		}()
		<-holding
		done := make(chan error, len(members))
		for id, session := range members {
			go func() {
				_, err := r.d.Begin(r.ctx, id, session, drive.Upload{Name: "x", Size: 1})
				done <- err
			}()
		}
		r.waiting(2) // both, for the count: each has its own drive
		free()
		r.must(<-held)
		begun, busy := 0, 0
		for range members {
			switch err := <-done; {
			case err == nil:
				begun++
			case errors.Is(err, drive.ErrBusy):
				busy++
			default:
				t.Fatal(err)
			}
		}
		if begun != 1 || busy != 1 {
			t.Fatalf("the last place: %d began, %d were refused", begun, busy)
		}
	})
}
