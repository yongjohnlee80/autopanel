package drive_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// TestAnUploadFromItsBeginToItsFile: asked for, claimed once, renewed,
// committed. Until the commit there is no file; its bytes are reserved from
// the begin and used from the commit, and counted once whatever is said
// again.
func TestAnUploadFromItsBeginToItsFile(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		ticket, err := r.begin("ann", drive.Upload{Name: "report.pdf", Size: 500})
		r.must(err)
		r.holds("ann", 0, 500)
		if got := r.names("ann", 0); len(got) != 0 {
			t.Fatalf("a file before its commit: %v", got)
		}
		c, err := r.d.Claim(r.ctx, ticket, ann, r.session("ann"))
		r.must(err)
		row, _ := r.content(c.Content)
		if c.Size != 500 || c.Format != drive.Format || c.Chunk != r.limits().Chunk || len(c.Attempt) != 16 || len(c.Object) != 52 ||
			c.Object != strings.ToLower(c.Object) || strings.Contains(c.Object, "report") ||
			row.State != drive.Sending || row.Lease != r.now()+120 || len(row.Key) != 0 {
			t.Fatalf("what the sender was told: %+v; the row: %+v", c, row)
		}
		// The ticket is spent: a second claim is refused, from the same session too.
		if _, err := r.d.Claim(r.ctx, ticket, ann, r.session("ann")); !errors.Is(err, drive.ErrNoUpload) {
			t.Fatalf("a second claim of one ticket: %v", err)
		}
		r.pass(30 * time.Second)
		r.must(r.d.Renew(r.ctx, c.Content, c.Attempt))
		if row, _ := r.content(c.Content); row.Lease != r.now()+120 {
			t.Fatalf("the lease after a renewal: %d, want %d", row.Lease, r.now()+120)
		}
		r.holds("ann", 0, 500)

		f, err := r.commit(c)
		if err != nil || f.Name != "report.pdf" || f.Size != 500 || f.ID == 0 {
			t.Fatalf("the commit: %+v, %v", f, err)
		}
		r.holds("ann", 500, 0)
		row, _ = r.content(c.Content)
		if row.State != drive.Whole || row.Node != f.ID || len(row.Key) != drive.WrappedKey || row.KeyGen != 1 || row.Whole != r.now() {
			t.Fatalf("the content once whole: %+v", row)
		}
		l, _ := r.d.List(r.ctx, ann, drive.ListFolder, 0, "")
		if len(l.Nodes) != 1 || l.Nodes[0].Size != 500 || l.Nodes[0].Kind != drive.KindFile || l.Nodes[0].AddedBy != "" {
			t.Fatalf("the file in its folder: %+v", l.Nodes)
		}

		// An answer that was lost is asked for again: the same answer, nothing
		// counted twice. An abort, a renewal or an expiry after the commit
		// finds the content whole and changes nothing.
		again, err := r.commit(c)
		if err != nil || again != f {
			t.Fatalf("the commit said again: %+v, %v", again, err)
		}
		if err := r.d.Abort(r.ctx, c.Content, c.Attempt); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("an abort after the commit: %v", err)
		}
		if err := r.d.Renew(r.ctx, c.Content, c.Attempt); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("a renewal after the commit: %v", err)
		}
		r.pass(24 * time.Hour)
		if n, err := r.d.Expire(r.ctx); err != nil || n != 0 {
			t.Fatalf("an expiry after the commit ended %d: %v", n, err)
		}
		if err := r.d.Gone(r.ctx, c.Content); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("a whole content asked to go: %v", err)
		}
		r.holds("ann", 500, 0)
		if got := r.names("ann", 0); !equal(got, []string{"report.pdf"}) {
			t.Fatalf("the root holds %v", got)
		}
	})
}

// TestWhatABeginRefuses: who may not write there, a name that is taken and
// not asked to be replaced, a file too large, a drive too full (saying what
// could be purged), too many uploads at once, and a caller with no session.
// Each refusal leaves no row and reserves nothing.
func TestWhatABeginRefuses(t *testing.T) {
	each(t, small(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		l := r.limits() // a file 1000 bytes, a drive 3000
		in := r.mkdir("ann", 0, "in")
		r.put("ann", in, "there.txt", 10)
		for what, c := range map[string]struct {
			ask  drive.Upload
			want error
		}{
			"a file one byte too large":           {drive.Upload{Name: "x", Size: l.File + 1}, drive.ErrTooLarge},
			"a size below nothing":                {drive.Upload{Name: "x", Size: -1}, drive.ErrTooLarge},
			"a name that may not be":              {drive.Upload{Name: "a/b", Size: 1}, drive.ErrBadName},
			"a name that is taken":                {drive.Upload{Folder: in, Name: "THERE.txt", Size: 1}, drive.ErrNameTaken},
			"a folder's name, even to replace it": {drive.Upload{Name: "IN", Size: 1, Replace: true}, drive.ErrNameTaken},
			"a folder that is not there":          {drive.Upload{Folder: 31337, Name: "x", Size: 1}, drive.ErrNotFound},
			"a file to replace that is not there": {drive.Upload{File: 31337, Size: 1}, drive.ErrNotFound},
			"a folder to replace, by its number":  {drive.Upload{File: in, Size: 1}, drive.ErrNotFound},
		} {
			if _, err := r.begin("ann", c.ask); !errors.Is(err, c.want) {
				t.Errorf("%s: %v", what, err)
			}
		}
		// No session, another member's, one of the admin host, one that is over.
		ask := drive.Upload{Name: "x", Size: 1}
		for what, session := range map[string][]byte{
			"no session":                  nil,
			"another member's session":    r.session("bob"),
			"a session of the other host": r.sessionOn("ann", "ann's admin cookie", auth.HostAdmin),
		} {
			if _, err := r.d.Begin(r.ctx, ann, session, ask); !errors.Is(err, drive.ErrNotMember) {
				t.Errorf("a begin with %s: %v", what, err)
			}
		}
		r.holds("ann", 10, 0)

		// The quota: what is used and what is reserved count, and the refusal
		// says what the member could purge.
		old := r.put("ann", in, "big.bin", 1000)
		r.must(r.d.Trash(r.ctx, ann, old.ID))
		if _, err := r.commit(r.sent("ann", drive.Upload{Folder: in, Name: "there.txt", Size: 900, Replace: true})); err != nil {
			t.Fatal(err)
		}
		if _, err := r.begin("ann", drive.Upload{Folder: in, Name: "p.bin", Size: 1000}); err != nil {
			t.Fatal(err)
		}
		r.holds("ann", 1910, 1000)
		_, err := r.begin("ann", drive.Upload{Folder: in, Name: "q.bin", Size: 91})
		var said interface{ PublicDetail() string }
		if !errors.Is(err, drive.ErrQuotaFull) || !errors.As(err, &said) ||
			said.PublicDetail() != "90 bytes are free; the trash holds 1000 bytes and replaced files' old contents 10" {
			t.Fatalf("one byte more than the drive may hold: %v", err)
		}
		if _, err := r.begin("ann", drive.Upload{Folder: in, Name: "q.bin", Size: 90}); err != nil {
			t.Fatalf("exactly what is left: %v", err)
		}
		r.holds("ann", 1910, 1090)
		// Two uploads of one member are under way: no third.
		if _, err := r.begin("ann", drive.Upload{Folder: in, Name: "r.bin", Size: 0}); !errors.Is(err, drive.ErrBusy) {
			t.Fatalf("a third upload at once: %v", err)
		}
		r.holds("ann", 1910, 1090)
	})
}

// TestUploadsAtOnce: so many a member and so many in all, across drives; an
// upload that ended, whichever way, makes room.
func TestUploadsAtOnce(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		shared := r.mkdir("ann", 0, "shared")
		r.share("ann", shared, "bob", drive.AccessWrite)
		// bob has one upload in his own drive and one in ann's: two.
		own := r.sent("bob", drive.Upload{Name: "one", Size: 1})
		_, err := r.begin("bob", drive.Upload{Folder: shared, Name: "two", Size: 1})
		r.must(err)
		if _, err := r.begin("bob", drive.Upload{Name: "three", Size: 1}); !errors.Is(err, drive.ErrBusy) {
			t.Fatalf("a member's third upload, counted across drives: %v", err)
		}
		a := r.sent("ann", drive.Upload{Name: "three", Size: 1})
		_, err = r.begin("cat", drive.Upload{Name: "four", Size: 1})
		r.must(err)
		if _, err := r.begin("dan", drive.Upload{Name: "five", Size: 1}); !errors.Is(err, drive.ErrBusy) {
			t.Fatalf("a fifth upload in all: %v", err)
		}
		// One committed, one aborted: two places.
		if _, err := r.commit(own); err != nil {
			t.Fatal(err)
		}
		r.must(r.d.Abort(r.ctx, a.Content, a.Attempt))
		for _, who := range []string{"dan", "eve"} {
			if _, err := r.begin(who, drive.Upload{Name: "more", Size: 1}); err != nil {
				t.Fatalf("%s, after two uploads ended: %v", who, err)
			}
		}
		if _, err := r.begin("fay", drive.Upload{Name: "more", Size: 1}); !errors.Is(err, drive.ErrBusy) {
			t.Fatalf("a fifth upload in all, again: %v", err)
		}
		// The rest expire unclaimed: every place is free.
		r.pass(16 * time.Minute)
		if n, err := r.d.Expire(r.ctx); err != nil || n != 4 {
			t.Fatalf("the expiry ended %d uploads, want 4: %v", n, err)
		}
		if _, err := r.begin("fay", drive.Upload{Name: "more", Size: 1}); err != nil {
			t.Fatal(err)
		}
		for _, who := range []string{"ann", "bob", "cat", "dan", "eve"} {
			r.figures(who)
		}
	})
}

// TestATicketHasOneSender: it is good once, in the session that asked for
// it, for as long as a ticket may wait; and of several requests with one
// ticket at once, one claims it.
func TestATicketHasOneSender(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann, bob := r.who("ann"), r.who("bob")
		ask := drive.Upload{Name: "x", Size: 10}
		ticket, err := r.begin("ann", ask)
		r.must(err)
		other := r.sessionOn("ann", "ann's other browser", auth.HostApp)
		for what, claim := range map[string]func() (drive.Claimed, error){
			"no such ticket":             func() (drive.Claimed, error) { return r.d.Claim(r.ctx, "no such ticket", ann, r.session("ann")) },
			"another member":             func() (drive.Claimed, error) { return r.d.Claim(r.ctx, ticket, bob, r.session("bob")) },
			"another member's session":   func() (drive.Claimed, error) { return r.d.Claim(r.ctx, ticket, ann, r.session("bob")) },
			"the member's other session": func() (drive.Claimed, error) { return r.d.Claim(r.ctx, ticket, ann, other) },
			"no session":                 func() (drive.Claimed, error) { return r.d.Claim(r.ctx, ticket, ann, nil) },
		} {
			if _, err := claim(); !errors.Is(err, drive.ErrNoUpload) {
				t.Errorf("a claim with %s: %v", what, err)
			}
		}
		// Refused claims spend nothing: the ticket is still good, to its last second.
		r.pass(15 * time.Minute)
		if _, err := r.d.Claim(r.ctx, ticket, ann, r.session("ann")); err != nil {
			t.Fatalf("a claim at the ticket's last second: %v", err)
		}
	})
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		ask := drive.Upload{Name: "x", Size: 10}
		// One second past its time, a ticket is refused.
		late, err := r.begin("ann", ask)
		r.must(err)
		r.pass(15*time.Minute + time.Second)
		if _, err := r.d.Claim(r.ctx, late, ann, r.session("ann")); !errors.Is(err, drive.ErrNoUpload) {
			t.Fatalf("a claim one second late: %v", err)
		}
		// A member disabled, or signed out, after the begin claims nothing.
		for what, undo := range map[string]func(){
			"disabled":   func() { r.disable("bob", true) },
			"signed out": func() { r.signOut("bob") },
		} {
			ticket, err := r.begin("bob", ask)
			r.must(err)
			session := r.session("bob")
			undo()
			if _, err := r.d.Claim(r.ctx, ticket, r.who("bob"), session); !errors.Is(err, drive.ErrNoUpload) {
				t.Errorf("a claim by a member %s since the begin: %v", what, err)
			}
			r.disable("bob", false)
			r.pass(16 * time.Minute)
			if _, err := r.d.Expire(r.ctx); err != nil {
				t.Fatal(err)
			}
		}
		// Twelve requests with one ticket at once: one claims it.
		ticket, err := r.begin("cat", ask)
		r.must(err)
		cat, session := r.who("cat"), r.session("cat")
		var wg sync.WaitGroup
		var mu sync.Mutex
		won, refused := 0, 0
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := r.d.Claim(r.ctx, ticket, cat, session)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					won++
				case errors.Is(err, drive.ErrNoUpload):
					refused++
				default:
					t.Errorf("a claim among twelve: %v", err)
				}
			}()
		}
		wg.Wait()
		if won != 1 || refused != 11 {
			t.Fatalf("of twelve claims of one ticket, %d won and %d were refused", won, refused)
		}
		r.holds("cat", 0, 10)
	})
}

// TestALeaseSaysAnUploadIsAlive: the 15 minutes are for starting; after the
// claim the sender renews, and an upload of any age that renews is left
// alone by the expiry, up to the time an upload may take in all. A sender
// that stops renewing is dead once its lease is over. The lease's time is
// the expiry's to read: a renewal or a commit with the right attempt is
// accepted after the lease's time and before the expiry, and refused after.
func TestALeaseSaysAnUploadIsAlive(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		moving := r.sent("ann", drive.Upload{Name: "moving", Size: 100})
		stalled := r.sent("ann", drive.Upload{Name: "stalled", Size: 50})
		unclaimed, err := r.begin("bob", drive.Upload{Name: "unclaimed", Size: 25})
		r.must(err)
		// 90 minutes of renewals every 30 seconds for one, none for the other,
		// with an expiry every 10 minutes.
		for s := 30; s <= 90*60; s += 30 {
			r.pass(30 * time.Second)
			r.must(r.d.Renew(r.ctx, moving.Content, moving.Attempt))
			if s%600 == 0 {
				if _, err := r.d.Expire(r.ctx); err != nil {
					t.Fatal(err)
				}
			}
		}
		if r.state(moving.Content) != drive.Sending || r.state(stalled.Content) != drive.Dead {
			t.Fatalf("after 90 minutes: the moving upload is %q, the stalled one %q", r.state(moving.Content), r.state(stalled.Content))
		}
		if _, err := r.d.Claim(r.ctx, unclaimed, r.who("bob"), r.session("bob")); !errors.Is(err, drive.ErrNoUpload) {
			t.Fatalf("a ticket that expired: %v", err)
		}
		r.holds("ann", 0, 100)
		r.holds("bob", 0, 0)
		// The session that uploads was kept alive by the renewals: it would
		// have gone idle after 30 minutes.
		if f, err := r.commit(moving); err != nil || f.Name != "moving" {
			t.Fatalf("the commit of an upload 90 minutes long: %+v, %v", f, err)
		}
		// The sender of a dead content is told so at its next word.
		if err := r.d.Renew(r.ctx, stalled.Content, stalled.Attempt); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("a renewal of a dead content: %v", err)
		}
		if _, err := r.commit(stalled); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("a commit of a dead content: %v", err)
		}
		r.must(r.d.Abort(r.ctx, stalled.Content, stalled.Attempt)) // done: it is dead already
		r.holds("ann", 100, 0)
	})
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		// After the lease's time and before the expiry: still sending, so a
		// renewal and a commit are accepted. After the expiry: refused.
		late := r.sent("ann", drive.Upload{Name: "late", Size: 10})
		gone := r.sent("ann", drive.Upload{Name: "gone", Size: 10})
		r.pass(5 * time.Minute)
		r.must(r.d.Renew(r.ctx, late.Content, late.Attempt))
		r.pass(5 * time.Minute)
		if _, err := r.commit(late); err != nil {
			t.Fatalf("a commit after the lease's time and before the expiry: %v", err)
		}
		if n, err := r.d.Expire(r.ctx); err != nil || n != 1 {
			t.Fatalf("the expiry ended %d, want 1: %v", n, err)
		}
		if _, err := r.commit(gone); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("a commit after the expiry: %v", err)
		}
		r.holds("ann", 10, 0)
		// A wrong attempt changes nothing, whatever it asks.
		up := r.sent("ann", drive.Upload{Name: "live", Size: 10})
		wrong := make([]byte, 16)
		for what, err := range map[string]error{
			"a renewal":               r.d.Renew(r.ctx, up.Content, wrong),
			"an abort":                r.d.Abort(r.ctx, up.Content, wrong),
			"a commit":                second(r.d.Commit(r.ctx, up.Content, wrong, key(1), 1)),
			"a renewal with none":     r.d.Renew(r.ctx, up.Content, nil),
			"a renewal of no content": r.d.Renew(r.ctx, 999999, up.Attempt),
		} {
			if !errors.Is(err, drive.ErrStopped) {
				t.Errorf("%s with a wrong attempt: %v", what, err)
			}
		}
		if r.state(up.Content) != drive.Sending {
			t.Fatalf("a wrong attempt changed the content to %q", r.state(up.Content))
		}
		// A key that is none is no commit, and ends nothing.
		for what, err := range map[string]error{
			"a short key":       second(r.d.Commit(r.ctx, up.Content, up.Attempt, key(1)[:59], 1)),
			"no key":            second(r.d.Commit(r.ctx, up.Content, up.Attempt, nil, 1)),
			"no key generation": second(r.d.Commit(r.ctx, up.Content, up.Attempt, key(1), 0)),
		} {
			if !errors.Is(err, drive.ErrBadKey) {
				t.Errorf("a commit with %s: %v", what, err)
			}
		}
		// An upload ends after the time one may take, whatever moves.
		for s := 0; s < 6*3600; s += 60 {
			r.pass(time.Minute)
			r.must(r.d.Renew(r.ctx, up.Content, up.Attempt))
		}
		if n, err := r.d.Expire(r.ctx); err != nil || n != 0 {
			t.Fatalf("an upload at exactly the time it may take was ended (%d): %v", n, err)
		}
		r.pass(time.Second)
		if n, err := r.d.Expire(r.ctx); err != nil || n != 1 || r.state(up.Content) != drive.Dead {
			t.Fatalf("an upload one second older than it may be: ended %d, state %q: %v", n, r.state(up.Content), err)
		}
		r.holds("ann", 10, 0)
	})
}

// listedThen is a store where something happens between the expiry's list of
// the uploads that are due and its first change.
type listedThen struct {
	drive.Store
	then func()
}

func (s listedThen) Due(ctx context.Context, begun, lease, oldest, after int64, limit int) ([]int64, error) {
	ids, err := s.Store.Due(ctx, begun, lease, oldest, after, limit)
	s.then()
	return ids, err
}

// TestAnExpiryReadsTheContentAgain: the expiry lists what is due without
// holding any drive, so a sender can be heard from before its content is
// ended. What ends a content is what is true once the expiry holds its drive:
// one that was renewed, committed or aborted meanwhile is left as it is.
func TestAnExpiryReadsTheContentAgain(t *testing.T) {
	for how, c := range map[string]struct {
		then           func(r *rig, up drive.Claimed) error
		ended          int
		state          string
		used, reserved int64
	}{
		"nothing":   {func(*rig, drive.Claimed) error { return nil }, 1, drive.Dead, 0, 0}, // the control: it was due
		"renewed":   {func(r *rig, up drive.Claimed) error { return r.d.Renew(r.ctx, up.Content, up.Attempt) }, 0, drive.Sending, 0, 10},
		"committed": {func(r *rig, up drive.Claimed) error { return second(r.commit(up)) }, 0, drive.Whole, 10, 0},
		"aborted":   {func(r *rig, up drive.Claimed) error { return r.d.Abort(r.ctx, up.Content, up.Attempt) }, 0, drive.Dead, 0, 0},
	} {
		each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
			up := r.sent("ann", drive.Upload{Name: "x", Size: 10})
			// Older than a ticket may be, so that its age alone would end it
			// if the ticket's time were still asked about; then its lease runs out.
			for range 20 {
				r.pass(time.Minute)
				r.must(r.d.Renew(r.ctx, up.Content, up.Attempt))
			}
			r.pass(3 * time.Minute)
			listed := 0
			d := drive.New(listedThen{r.drives(), func() { listed++; r.must(c.then(r, up)) }}, r.limits(), live)
			d.SetNow(func() time.Time { return time.Unix(r.now(), 0) })
			n, err := d.Expire(r.ctx)
			if err != nil || n != c.ended || listed != 1 || r.state(up.Content) != c.state {
				t.Fatalf("%s meanwhile: ended %d (listed %d times), the content is %q: %v", how, n, listed, r.state(up.Content), err)
			}
			r.holds("ann", c.used, c.reserved)
		})
	}
}

// TestAnAbortAndAnExpiryInBothOrders: the reservation is given back once.
func TestAnAbortAndAnExpiryInBothOrders(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		first := r.sent("ann", drive.Upload{Name: "first", Size: 300})
		other := r.sent("ann", drive.Upload{Name: "second", Size: 200})
		r.holds("ann", 0, 500) // the control: both were reserved
		// The abort, then the expiry.
		r.must(r.d.Abort(r.ctx, first.Content, first.Attempt))
		r.holds("ann", 0, 200)
		r.must(r.d.Abort(r.ctx, first.Content, first.Attempt)) // said again: done
		r.pass(3 * time.Minute)
		// The expiry, then the abort.
		if n, err := r.d.Expire(r.ctx); err != nil || n != 1 {
			t.Fatalf("the expiry ended %d, want only the one not yet dead: %v", n, err)
		}
		r.holds("ann", 0, 0)
		r.must(r.d.Abort(r.ctx, other.Content, other.Attempt))
		if n, err := r.d.Expire(r.ctx); err != nil || n != 0 {
			t.Fatalf("a second expiry ended %d: %v", n, err)
		}
		r.holds("ann", 0, 0)
		for _, c := range []drive.Claimed{first, other} {
			row, ok := r.content(c.Content)
			if !ok || row.State != drive.Dead || row.Owner != 0 || row.Node != 0 || len(row.Key) != 0 || row.Died == 0 {
				t.Fatalf("a dead content: %+v", row)
			}
		}
		// An abort of a content that has no row is done too.
		r.must(r.d.Abort(r.ctx, 999999, first.Attempt))
	})
}

// TestADeadContentsRowWaits: it is a marker that stays for a grace, counted
// from its death or from its lease's end, whichever is later. Asked to go
// sooner it is refused and stays; after the grace it goes; asked again, it
// is done.
func TestADeadContentsRowWaits(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		// Aborted 10 seconds after its claim: its lease ends 110 seconds
		// after its death, so the grace counts from the lease's end.
		c := r.sent("ann", drive.Upload{Name: "x", Size: 10})
		r.pass(10 * time.Second)
		r.must(r.d.Abort(r.ctx, c.Content, c.Attempt))
		r.pass(time.Hour)
		if err := r.d.Gone(r.ctx, c.Content); !errors.Is(err, drive.ErrNotYet) {
			t.Fatalf("an hour after its death, before an hour after its lease's end: %v", err)
		}
		r.pass(109 * time.Second)
		if err := r.d.Gone(r.ctx, c.Content); !errors.Is(err, drive.ErrNotYet) || r.state(c.Content) != drive.Dead {
			t.Fatalf("one second before its grace is over: %v, state %q", err, r.state(c.Content))
		}
		r.pass(time.Second)
		r.must(r.d.Gone(r.ctx, c.Content))
		if _, ok := r.content(c.Content); ok {
			t.Fatal("the row is still there after its grace")
		}
		r.must(r.d.Gone(r.ctx, c.Content)) // no row: done
		// Expired after its lease: the grace counts from its death.
		e := r.sent("ann", drive.Upload{Name: "y", Size: 10})
		r.pass(10 * time.Minute)
		if n, _ := r.d.Expire(r.ctx); n != 1 {
			t.Fatalf("the expiry ended %d", n)
		}
		r.pass(time.Hour - time.Second)
		if err := r.d.Gone(r.ctx, e.Content); !errors.Is(err, drive.ErrNotYet) {
			t.Fatalf("one second before an hour after its death: %v", err)
		}
		r.pass(time.Second)
		r.must(r.d.Gone(r.ctx, e.Content))
		// A content that is not dead never goes this way.
		w := r.sent("ann", drive.Upload{Name: "z", Size: 10})
		if err := r.d.Gone(r.ctx, w.Content); !errors.Is(err, drive.ErrStopped) || r.state(w.Content) != drive.Sending {
			t.Fatalf("a content being sent asked to go: %v", err)
		}
		r.holds("ann", 0, 10)
	})
}

// TestAReplacedFile: it keeps its old content until the new one is whole; a
// failed upload over it changes nothing; the old content is kept and still
// counted after; two replacements each replace what is there; a commit said
// again after its content was replaced is answered as before, and refused
// once that content is purged.
func TestAReplacedFile(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		v1 := r.sent("ann", drive.Upload{Name: "doc.txt", Size: 100})
		f, err := r.commit(v1)
		r.must(err)

		// A replacement that fails: aborted, and one that expires.
		failed := r.sent("ann", drive.Upload{Name: "doc.txt", Size: 60, Replace: true})
		r.holds("ann", 100, 60)
		r.must(r.d.Abort(r.ctx, failed.Content, failed.Attempt))
		if n, _ := r.node(f.ID); n.Content != v1.Content || n.Size != 100 {
			t.Fatalf("the file after a failed replacement: %+v", n)
		}
		r.holds("ann", 100, 0)

		// Two replacements begun, by name and by the file's number.
		v2 := r.sent("ann", drive.Upload{Name: "DOC.TXT", Size: 70, Replace: true})
		v3 := r.sent("ann", drive.Upload{File: f.ID, Size: 80})
		if n, _ := r.node(f.ID); n.Content != v1.Content {
			t.Fatalf("the file before either is whole: %+v", n)
		}
		g, err := r.commit(v2)
		if err != nil || g.ID != f.ID || g.Name != "doc.txt" || g.Size != 70 {
			t.Fatalf("the first replacement: %+v, %v", g, err)
		}
		if n, _ := r.node(f.ID); n.Content != v2.Content || n.Size != 70 {
			t.Fatalf("the file after the first replacement: %+v", n)
		}
		if row, _ := r.content(v1.Content); row.State != drive.Kept || row.Node != f.ID || row.Kept != r.now() || len(row.Key) == 0 {
			t.Fatalf("the content it had before: %+v", row)
		}
		r.holds("ann", 170, 80)
		h, err := r.commit(v3)
		if err != nil || h.ID != f.ID || h.Size != 80 {
			t.Fatalf("the second replacement: %+v, %v", h, err)
		}
		if r.state(v1.Content) != drive.Kept || r.state(v2.Content) != drive.Kept || r.state(v3.Content) != drive.Whole {
			t.Fatalf("after two replacements: %q, %q, %q", r.state(v1.Content), r.state(v2.Content), r.state(v3.Content))
		}
		r.holds("ann", 250, 0)
		if got := r.names("ann", 0); !equal(got, []string{"doc.txt"}) {
			t.Fatalf("the root holds %v", got)
		}
		if u, _ := r.d.QuotaOf(r.ctx, ann); u.Kept != 170 || u.Trash != 0 {
			t.Fatalf("what could be purged: %+v", u)
		}

		// The commit of a content that was since replaced is answered again.
		if again, err := r.commit(v2); err != nil || again.ID != f.ID || again.Size != 70 {
			t.Fatalf("a commit said again after its content was replaced: %+v, %v", again, err)
		}
		// Purging the old contents gives their bytes back, erases their keys,
		// and leaves the file as it is.
		r.must(r.d.Purge(r.ctx, ann, f.ID, true))
		r.holds("ann", 80, 0)
		for _, id := range []int64{v1.Content, v2.Content} {
			if row, _ := r.content(id); row.State != drive.Dead || len(row.Key) != 0 || row.Node != 0 {
				t.Fatalf("an old content after its purge: %+v", row)
			}
		}
		if n, _ := r.node(f.ID); n.Content != v3.Content || n.Size != 80 {
			t.Fatalf("the file after its old contents were purged: %+v", n)
		}
		if _, err := r.commit(v2); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("a commit said again after its content was purged: %v", err)
		}
		// The whole drive's old contents at once.
		v4 := r.sent("ann", drive.Upload{File: f.ID, Size: 5})
		if _, err := r.commit(v4); err != nil {
			t.Fatal(err)
		}
		r.must(r.d.Purge(r.ctx, ann, 0, true))
		r.holds("ann", 5, 0)
		// Purging the file itself makes its content dead in that transaction.
		r.must(r.d.Trash(r.ctx, ann, f.ID))
		r.must(r.d.Purge(r.ctx, ann, f.ID, false))
		if row, _ := r.content(v4.Content); row.State != drive.Dead || len(row.Key) != 0 || row.Died != r.now() {
			t.Fatalf("a purged file's content: %+v", row)
		}
		if _, err := r.commit(v4); !errors.Is(err, drive.ErrStopped) {
			t.Fatalf("a commit said again after its file was purged: %v", err)
		}
		r.holds("ann", 0, 0)
	})
}
