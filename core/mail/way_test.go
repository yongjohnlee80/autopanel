package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	"github.com/yongjohnlee80/autopanel/core/mail/provider/memory"
)

// tripwire stops the core at one of its acts: the calls to the mail server,
// the vault and the joins' rows are counted, and at the at-th everything
// fails from there on, that act done or not done.
type tripwire struct {
	hold  func(act string) // when set, called as each act begins
	mu    sync.Mutex
	n, at int
	done  bool // the act that trips takes effect first
	dead  bool
	where string
}

var errStopped = errors.New("the core stopped here")

func (w *tripwire) act(name string, f func() error) error {
	if w.hold != nil {
		w.hold(name)
	}
	w.mu.Lock()
	w.n++
	dead, trips := w.dead, w.n == w.at
	if trips {
		w.where = name
	}
	w.mu.Unlock()
	if dead {
		return errStopped
	}
	if !trips {
		return f()
	}
	if w.done {
		_ = f()
	}
	w.mu.Lock()
	w.dead = true
	w.mu.Unlock()
	return errStopped
}

type tripServer struct {
	provider.Server
	w *tripwire
}

func (s tripServer) Account(ctx context.Context, id string) (a provider.Account, err error) {
	err = s.w.act("Account", func() (e error) { a, e = s.Server.Account(ctx, id); return })
	return
}
func (s tripServer) AppPasswords(ctx context.Context, id string) (ps []provider.AppPassword, err error) {
	err = s.w.act("AppPasswords", func() (e error) { ps, e = s.Server.AppPasswords(ctx, id); return })
	return
}
func (s tripServer) AddScopedAppPassword(ctx context.Context, id, n string, sc provider.Scope, e time.Time, room int) (p provider.AppPassword, secret string, err error) {
	err = s.w.act("AddScopedAppPassword", func() (x error) { p, secret, x = s.Server.AddScopedAppPassword(ctx, id, n, sc, e, room); return })
	return
}
func (s tripServer) RevokeAppPassword(ctx context.Context, a, id string) error {
	return s.w.act("RevokeAppPassword", func() error { return s.Server.RevokeAppPassword(ctx, a, id) })
}

type tripProduct struct {
	*memory.Product
	w *tripwire
}

func (p tripProduct) Client(base string, key func(context.Context) (string, error)) provider.Server {
	return tripServer{p.Product.Client(base, key), p.w}
}

type tripStore struct {
	*fakeStore
	w *tripwire
}

func (s tripStore) BoxJoin(ctx context.Context, b Box) (out Box, err error) {
	err = s.w.act("BoxJoin", func() (e error) { out, e = s.fakeStore.BoxJoin(ctx, b); return })
	return
}
func (s tripStore) BoxStep(ctx context.Context, was Box, state, id string, made int64) (ok bool, err error) {
	err = s.w.act("BoxStep "+state, func() (e error) { ok, e = s.fakeStore.BoxStep(ctx, was, state, id, made); return })
	return
}
func (s tripStore) BoxEnd(ctx context.Context, was Box) (ok bool, err error) {
	err = s.w.act("BoxEnd", func() (e error) { ok, e = s.fakeStore.BoxEnd(ctx, was); return })
	return
}

type tripVault struct {
	*fakeVault
	w *tripwire
}

func (v tripVault) Put(ctx context.Context, n string, b []byte) error {
	return v.w.act("vault.Put", func() error { return v.fakeVault.Put(ctx, n, b) })
}
func (v tripVault) Delete(ctx context.Context, n string) error {
	return v.w.act("vault.Delete", func() error { return v.fakeVault.Delete(ctx, n) })
}

// wayBench is mail with two mailboxes and two users, on a clock of the test's.
type wayBench struct {
	t     *testing.T
	m     *Module
	st    *fakeStore
	v     *fakeVault
	srv   *memory.Server
	w     *tripwire
	clock time.Time
}

const mia, ana = int64(7), "ana@example.net"

func newWayBench(t *testing.T) *wayBench {
	t.Helper()
	m, st := joinable(t)
	b := &wayBench{t: t, m: m, st: st, v: m.vault.(*fakeVault), srv: mem(m), w: &tripwire{}, clock: time.Now().Truncate(time.Second)}
	m.now = func() time.Time { return b.clock }
	b.srv.Now = m.now
	m.product, m.store, m.vault = tripProduct{prod(m), b.w}, tripStore{st, b.w}, tripVault{b.v, b.w}
	return b
}

func (b *wayBench) join() error {
	_, err := b.m.join(context.Background(), JoinAsk{Address: ana, User: "mia"})
	return err
}
func (b *wayBench) unjoin() error {
	_, err := b.m.unjoin(context.Background(), UnjoinAsk{User: "mia"})
	return err
}

// pass is an hour and a pass over the joins; what it says could not be done.
func (b *wayBench) pass() (said []string) {
	b.clock = b.clock.Add(time.Hour)
	b.m.passBoxes(context.Background(), b.m.client(), func(what string, err error) { said = append(said, what+": "+err.Error()) })
	return said
}

func (b *wayBench) row() (Box, bool) {
	r, ok, _ := b.st.BoxOf(context.Background(), mia)
	return r, ok
}

// ways are the app passwords made here that the mail server holds for ana.
func (b *wayBench) ways() (ids []string) {
	as, _ := b.srv.Accounts(context.Background())
	for _, a := range as {
		if a.Address == ana {
			ps, _ := b.srv.AppPasswords(context.Background(), a.ID)
			for _, p := range ps {
				if isWay(p) {
					ids = append(ids, p.ID)
				}
			}
		}
	}
	return ids
}

func (b *wayBench) sealed() bool {
	b.v.mu.Lock()
	defer b.v.mu.Unlock()
	return b.v.m[waySecret(mia)] != nil
}

// handOver asks the way in, and fails the test when what is handed over is not
// the app password the row names, taken by the mail server now.
func (b *wayBench) handOver(when string) string {
	b.t.Helper()
	got := b.m.WayIn(context.Background(), mia)
	if got.Status != WayOK {
		if got.Secret != "" {
			b.t.Errorf("%s: %s, with a secret", when, got.Status)
		}
		return got.Status
	}
	r, _ := b.row()
	var way sealedWay
	b.v.mu.Lock()
	_ = json.Unmarshal(b.v.m[waySecret(mia)], &way)
	b.v.mu.Unlock()
	if r.State != BoxJoined || way.ID != r.WayID || way.Secret != got.Secret || !slices.Contains(b.ways(), r.WayID) || !b.srv.WebSignIn(ana, got.Secret) {
		b.t.Errorf("%s: a secret is handed over that the row does not name or the mail server does not take: %+v", when, r)
	}
	return WayOK
}

// revive starts the core again after it was stopped.
func (b *wayBench) revive() { b.w.n, b.w.at, b.w.dead = 0, 0, false }

// atEveryStop runs op on a bench made ready by before, stopping the core at
// its first act, its second, and so on, each done and not done, until op has
// no more acts; and calls after for each.
func atEveryStop(t *testing.T, before func(*wayBench), op func(*wayBench) error, after func(t *testing.T, b *wayBench)) {
	t.Helper()
	for _, done := range []bool{false, true} {
		for at := 1; ; at++ {
			b := newWayBench(t)
			before(b)
			b.w.n, b.w.at, b.w.done = 0, at, done
			err := op(b)
			if !b.w.dead {
				if at < 4 {
					t.Fatalf("the operation has %d acts: the test stops it nowhere", at-1)
				}
				break
			}
			name := fmt.Sprintf("act %d (%s), done %v", at, b.w.where, done)
			_ = err
			t.Run(name, func(t *testing.T) {
				b.t = t
				b.handOver("stopped")
				b.revive()
				b.handOver("started again")
				after(t, b)
			})
		}
	}
}

// clean fails unless nothing of the join is left anywhere.
func (b *wayBench) clean(t *testing.T, when string) {
	t.Helper()
	if r, ok := b.row(); ok || b.sealed() || len(b.ways()) != 0 {
		t.Errorf("%s: row %v %+v, sealed %v, at the mail server %v; want nothing left", when, ok, r, b.sealed(), b.ways())
	}
}

// whole fails unless the mailbox is joined, by one app password that works.
func (b *wayBench) whole(t *testing.T, when string) {
	t.Helper()
	r, _ := b.row()
	if got := b.handOver(when); got != WayOK || len(b.ways()) != 1 || b.ways()[0] != r.WayID {
		t.Errorf("%s: %s, row %+v, at the mail server %v; want one app password, in use", when, got, r, b.ways())
	}
}

// TestAJoinStoppedAnywhere: the core stops at each act of a join. No pass
// makes an app password for what is left; an administrator ends it, nothing
// of it is left, and the mailbox is joined anew.
func TestAJoinStoppedAnywhere(t *testing.T) {
	atEveryStop(t, func(*wayBench) {}, (*wayBench).join, func(t *testing.T, b *wayBench) {
		had, left := b.ways(), BoxBroken
		if r, _ := b.row(); r.State == BoxJoined { // stopped after its last write
			left = BoxJoined
		}
		b.pass()
		r, ok := b.row()
		if !ok {
			b.clean(t, "after the pass, no row")
			return
		}
		if left == BoxJoined {
			b.whole(t, "after the pass")
		} else {
			if r.State != BoxBroken || !slices.Equal(b.ways(), had) || b.handOver("after the pass") != WayBroken {
				t.Errorf("after the pass: %+v, app passwords %v, %v before; want it broken and nothing made", r, b.ways(), had)
			}
		}
		if err := b.unjoin(); err != nil {
			t.Fatal(err)
		}
		b.clean(t, "after the end")
		if err := b.join(); err != nil {
			t.Fatal(err)
		}
		b.whole(t, "joined anew")
	})
}

// TestAReplacementStoppedAnywhere: the core stops at each act of the pass that
// replaces a mailbox's app password. The next pass finds its proof and leaves
// one app password, the one in use.
func TestAReplacementStoppedAnywhere(t *testing.T) {
	due := func(b *wayBench) {
		if err := b.join(); err != nil {
			b.t.Fatal(err)
		}
		b.clock = b.clock.Add(wayRenew)
	}
	atEveryStop(t, due, func(b *wayBench) error {
		b.m.passBoxes(context.Background(), b.m.client(), func(string, error) {})
		return nil
	}, func(t *testing.T, b *wayBench) {
		b.pass()
		b.whole(t, "after the next pass")
		if r, _ := b.row(); b.clock.Sub(time.Unix(r.WayMade, 0)) > 2*time.Hour {
			t.Errorf("the app password was not replaced: %+v", r)
		}
		if said := b.pass(); len(said) != 0 {
			t.Errorf("a pass with nothing to do says %v", said)
		}
		b.whole(t, "a pass later")
	})
}

// TestAnEndStoppedAnywhere: the core stops at each act of an end. Once the row
// was written nothing is handed over, and a pass leaves nothing of the join;
// before that the join is as it was.
func TestAnEndStoppedAnywhere(t *testing.T) {
	joined := func(b *wayBench) {
		if err := b.join(); err != nil {
			b.t.Fatal(err)
		}
	}
	atEveryStop(t, joined, (*wayBench).unjoin, func(t *testing.T, b *wayBench) {
		r, ok := b.row()
		if ok && r.State == BoxJoined {
			b.whole(t, "stopped before its first write")
			return
		}
		if got := b.handOver("after the end began"); got == WayOK {
			t.Error("a mailbox whose join is being ended is entered")
		}
		b.pass()
		b.clean(t, "after the pass")
	})
}

// TestTheWayInOverADay: a mailbox's app password is left alone until it is 18
// hours old, replaced then, and never two at rest. What is handed over works
// at every hour.
func TestTheWayInOverADay(t *testing.T) {
	b := newWayBench(t)
	if err := b.join(); err != nil {
		t.Fatal(err)
	}
	first, _ := b.row()
	for h := 1; h <= 60; h++ {
		if said := b.pass(); len(said) != 0 {
			t.Fatalf("hour %d: the pass says %v", h, said)
		}
		b.whole(t, fmt.Sprintf("hour %d", h))
		if r, _ := b.row(); (r.WayID == first.WayID) != (h < 18) {
			t.Fatalf("hour %d: replaced %v", h, r.WayID != first.WayID)
		}
	}
}

// TestALateReplacementIsSaid: the mail server takes no new app password. From
// the 18th hour each pass says so, with the hours left; at the 24th the page
// is unavailable, and that is said; and once the server takes one again the
// mailbox is entered, by the proof of the one that ended.
func TestALateReplacementIsSaid(t *testing.T) {
	b := newWayBench(t)
	if err := b.join(); err != nil {
		t.Fatal(err)
	}
	b.srv.Fail = func(method string) error {
		if method == "AddScopedAppPassword" {
			return errors.New("it takes no more")
		}
		return nil
	}
	for h := 1; h <= 30; h++ {
		said := strings.Join(b.pass(), " / ")
		want := map[bool]string{true: "", false: fmt.Sprintf("it ends in %d hours", 24-h)}[h < 18]
		if h >= 24 {
			want = "has ended and could not be replaced"
		}
		if want == "" && said != "" || !strings.Contains(said, want) || want != "" && !strings.Contains(said, ana) {
			t.Errorf("hour %d: the pass says %q; want %q", h, said, want)
		}
		if got := b.handOver(fmt.Sprintf("hour %d", h)); (got == WayOK) != (h < 24) {
			t.Errorf("hour %d: %s", h, got)
		}
	}
	b.srv.Fail = nil
	if said := b.pass(); len(said) != 0 {
		t.Errorf("the pass that replaced it says %v", said)
	}
	b.whole(t, "replaced after its end")
}

// TestAJoinWithoutItsProofIsBroken: an account that is gone, has another
// address, or no longer holds the app password the row names, opens nothing,
// and nothing is made for it, though the mail server has an account there. A
// server that does not answer breaks nothing.
func TestAJoinWithoutItsProofIsBroken(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(b *wayBench, r Box){
		"gone":                  func(b *wayBench, r Box) { _ = b.srv.RemoveAccount(ctx, r.Account) },
		"its app password gone": func(b *wayBench, r Box) { _ = b.srv.RevokeAppPassword(ctx, r.Account, r.WayID) },
		"a join older than its app password": func(b *wayBench, r Box) {
			b.st.mu.Lock()
			b.st.boxes[0].WayID, b.st.boxes[0].WayMade = "", 0
			b.st.mu.Unlock()
		},
		"another join's app password": func(b *wayBench, r Box) {
			b.st.mu.Lock()
			b.st.boxes[0].ID = fmt.Sprintf("%032x", 99)
			b.st.mu.Unlock()
		},
		"another address": func(b *wayBench, r Box) {
			b.st.mu.Lock()
			b.st.boxes[0].Address = "other@example.net"
			b.st.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newWayBench(t)
			if err := b.join(); err != nil {
				t.Fatal(err)
			}
			r, _ := b.row()
			change(b, r)
			if got := b.m.WayIn(ctx, mia); got.Status == WayOK && name != "its app password gone" && name != "another join's app password" {
				t.Errorf("it is entered at once: %+v", got.Status)
			}
			had := len(b.ways())
			b.pass()
			if r, _ := b.row(); r.State != BoxBroken || len(b.ways()) > had || b.handOver("after the pass") != WayBroken {
				t.Errorf("after the pass: %+v, %v", r, b.ways())
			}
			b.pass()
			if r, _ := b.row(); r.State != BoxBroken {
				t.Errorf("a pass took a broken join up again: %+v", r)
			}
			if err := b.unjoin(); err != nil {
				t.Fatal(err)
			}
			b.clean(t, "after the end")
		})
	}
	b := newWayBench(t)
	if err := b.join(); err != nil {
		t.Fatal(err)
	}
	b.srv.Fail = func(string) error { return errors.New("the mail server does not answer") }
	b.pass()
	if got := b.handOver("the server down"); got != WayUnavailable {
		t.Errorf("with the mail server down: %s", got)
	}
	b.srv.Fail = nil
	b.whole(t, "the server back")
}

// TestAStepBetweenTheTwoReadingsRefuses: the row is written after a hand-over
// first read it, and before its last look: by an end, a break or a
// replacement. Nothing is handed over.
func TestAStepBetweenTheTwoReadingsRefuses(t *testing.T) {
	for _, state := range []string{BoxEnding, BoxBroken, BoxJoined} {
		b := newWayBench(t)
		if err := b.join(); err != nil {
			t.Fatal(err)
		}
		reads := 0
		b.st.onBoxOf = func() { // under the store's lock, as a row is read
			if reads++; reads == 2 {
				b.st.boxes[0].State, b.st.boxes[0].Gen = state, b.st.boxes[0].Gen+1
			}
		}
		if got := b.m.WayIn(context.Background(), mia); got.Status != WayUnavailable || got.Secret != "" {
			t.Errorf("a step to %s between the readings: %s, a secret %v", state, got.Status, got.Secret != "")
		}
		if reads != 2 {
			t.Errorf("the row was read %d times", reads)
		}
	}
}

// TestWhoseMailboxIsEntered: a user without a mailbox, a disabled mailbox, a
// locked vault, and a secret sealed for another generation.
func TestWhoseMailboxIsEntered(t *testing.T) {
	ctx := context.Background()
	b := newWayBench(t)
	if got := b.m.WayIn(ctx, mia); got.Status != WayNoMailbox {
		t.Errorf("a user with no mailbox: %+v", got)
	}
	if err := b.join(); err != nil {
		t.Fatal(err)
	}
	if got := b.m.WayIn(ctx, 8); got.Status != WayNoMailbox {
		t.Errorf("another user: %+v", got)
	}
	r, _ := b.row()
	if err := b.srv.SetDisabled(ctx, r.Account, true); err != nil {
		t.Fatal(err)
	}
	if got := b.m.WayIn(ctx, mia); got.Status != WayDisabled || got.Secret != "" {
		t.Errorf("a disabled mailbox: %s", got.Status)
	}
	_ = b.srv.SetDisabled(ctx, r.Account, false)
	b.v.mu.Lock()
	b.v.locked = true
	b.v.mu.Unlock()
	if got := b.m.WayIn(ctx, mia); got.Status != WayUnavailable || got.Secret != "" {
		t.Errorf("the vault locked: %s", got.Status)
	}
	b.pass() // cannot say whether the secret is there: it breaks and replaces nothing
	b.v.mu.Lock()
	b.v.locked = false
	b.v.mu.Unlock()
	b.whole(t, "the vault open again")
	if again, _ := b.row(); again.WayID != r.WayID {
		t.Error("a pass with the vault locked replaced the app password")
	}
	// Locked as the check asks for the secret: nothing is made that could not
	// be sealed.
	b.v.mu.Lock()
	b.v.onGet = func(name string) {
		if name == waySecret(mia) {
			b.v.mu.Lock()
			b.v.locked = true
			b.v.mu.Unlock()
		}
	}
	b.v.mu.Unlock()
	b.pass()
	b.v.mu.Lock()
	b.v.locked, b.v.onGet = false, nil
	b.v.mu.Unlock()
	b.whole(t, "the vault locked during a check")
	b.v.mu.Lock()
	b.v.m[waySecret(mia)] = []byte(`{"gen":99,"id":"` + r.WayID + `","secret":"app_x"}`)
	b.v.mu.Unlock()
	if got := b.m.WayIn(ctx, mia); got.Status != WayUnavailable || got.Secret != "" {
		t.Errorf("a secret of another generation: %s", got.Status)
	}
	b.pass()
	b.whole(t, "a pass later")
}

// TestAWayInIsNoPersonsAppPassword: Mail › Accounts neither lists, keeps nor
// revokes it, a person's may not take its name, and the sweep of ended app
// passwords passes over it. A mailbox with a person's twenty is joined.
func TestAWayInIsNoPersonsAppPassword(t *testing.T) {
	ctx := context.Background()
	b := newWayBench(t)
	for i := range AppPasswordLimit {
		got, err := b.m.appPasswordAdd(ctx, AppPasswordAsk{Address: ana, Description: fmt.Sprintf("device %d", i)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.m.appPasswordKeep(ctx, AppPasswordAsk{Address: ana, ID: got.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.join(); err != nil {
		t.Fatalf("joining a mailbox with %d app passwords: %v", AppPasswordLimit, err)
	}
	r, _ := b.row()
	list, err := b.m.appPasswordList(ctx, AppPasswordAsk{Address: ana})
	if err != nil || len(list) != AppPasswordLimit || slices.ContainsFunc(list, func(v AppPasswordView) bool { return v.ID == r.WayID }) {
		t.Errorf("listed: %d, %v", len(list), err)
	}
	if _, err := b.m.appPasswordKeep(ctx, AppPasswordAsk{Address: ana, ID: r.WayID}); !errors.Is(err, ErrNoAppPassword) {
		t.Errorf("keeping it: %v", err)
	}
	if _, err := b.m.appPasswordRevoke(ctx, AppPasswordAsk{Address: ana, ID: r.WayID}); !errors.Is(err, ErrNoAppPassword) {
		t.Errorf("revoking it: %v", err)
	}
	if _, err := b.m.appPasswordAdd(ctx, AppPasswordAsk{Address: ana, Description: wayPrefix + "mine"}); !errors.Is(err, ErrBadDescription) {
		t.Errorf("a person's by its name: %v", err)
	}
	b.clock = b.clock.Add(wayLife + time.Hour)
	if err := b.m.sweepAppPasswords(ctx, b.m.client()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.ways(), r.WayID) {
		t.Error("the sweep destroyed the proof the next check needs")
	}
	b.pass()
	b.whole(t, "after the sweep and a pass")
	if b.srv.SignIn(ana, b.m.WayIn(ctx, mia).Secret) {
		t.Error("a mail app signs in with it")
	}
}

// TestTwoStepsThatMeet: the first step is held at a call to the mail server,
// and the second begun. The second waits, then finds the row as the first
// left it.
func TestTwoStepsThatMeet(t *testing.T) {
	ctx := context.Background()
	pass := func(b *wayBench) error {
		var err error
		b.m.passBoxes(ctx, b.m.client(), func(what string, e error) { err = errors.Join(err, fmt.Errorf("%s: %w", what, e)) })
		return err
	}
	removal := func(b *wayBench) error {
		_, err := b.m.accountRemove(ctx, AccountAsk{Address: ana})
		return err
	}
	none := func(t *testing.T, b *wayBench) { b.clean(t, "after both") }
	one := func(t *testing.T, b *wayBench) { b.whole(t, "after both") }
	for name, c := range map[string]struct {
		joined        bool
		held          string // the first step's call it is held at
		first, second func(*wayBench) error
		refused       error // what the second answers
		made          int   // the app passwords made by both
		after         func(*testing.T, *wayBench)
	}{
		"a replacement and an unjoin":      {true, "AddScopedAppPassword", pass, (*wayBench).unjoin, nil, 1, none},
		"an old one's end and an unjoin":   {true, "RevokeAppPassword", pass, (*wayBench).unjoin, nil, 1, none},
		"two replacements":                 {true, "AddScopedAppPassword", pass, pass, nil, 1, one},
		"an unjoin and a replacement":      {true, "RevokeAppPassword", (*wayBench).unjoin, pass, nil, 0, none},
		"a check and an unjoin":            {true, "AppPasswords", pass, (*wayBench).unjoin, nil, 1, none},
		"a join and a pass":                {false, "AddScopedAppPassword", (*wayBench).join, pass, nil, 1, one},
		"a join and its account's removal": {false, "AddScopedAppPassword", (*wayBench).join, removal, ErrAccountJoined, 1, one},
		"a join and mail's removal": {false, "AddScopedAppPassword", (*wayBench).join, func(b *wayBench) error {
			_, err := b.m.remove(ctx, RemoveAsk{})
			return err
		}, ErrHasJoins, 1, one},
	} {
		t.Run(name, func(t *testing.T) {
			b := newWayBench(t)
			if c.joined {
				if err := b.join(); err != nil {
					t.Fatal(err)
				}
				b.clock = b.clock.Add(wayRenew)
			}
			reached, let := make(chan struct{}), make(chan struct{})
			var once sync.Once
			var made atomic.Int32
			b.w.hold = func(act string) {
				if act == "AddScopedAppPassword" {
					made.Add(1)
				}
				if act == c.held {
					once.Do(func() { close(reached); <-let })
				}
			}
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- c.first(b) }()
			<-reached
			go func() { second <- c.second(b) }()
			select {
			case err := <-second:
				t.Errorf("the second did not wait: %v", err)
				second <- err
			case <-time.After(30 * time.Millisecond):
			}
			close(let)
			if err := <-first; err != nil {
				t.Errorf("the first: %v", err)
			}
			if err := <-second; !errors.Is(err, c.refused) {
				t.Errorf("the second: %v; want %v", err, c.refused)
			}
			if int(made.Load()) != c.made {
				t.Errorf("%d app passwords made; want %d", made.Load(), c.made)
			}
			c.after(t, b)
		})
	}
}

// TestAHandOverMetByAStep: a hand-over is held after it read the row and
// before its last look, as it asks for the secret. An unjoin begun meanwhile,
// whose destroy the mail server refuses, leaves the secret sealed and working;
// a replacement leaves another. Neither is handed over.
func TestAHandOverMetByAStep(t *testing.T) {
	for name, step := range map[string]func(*wayBench){
		"an unjoin": func(b *wayBench) {
			b.srv.Fail = func(method string) error {
				if method == "RevokeAppPassword" {
					return errors.New("it does not destroy")
				}
				return nil
			}
			if err := b.unjoin(); !errors.Is(err, ErrBoxEnding) {
				b.t.Errorf("the unjoin: %v; want ErrBoxEnding", err)
			}
			b.srv.Fail = nil
			if !b.sealed() || len(b.ways()) != 1 {
				b.t.Error("the secret was to be still sealed, and its app password there")
			}
		},
		"a replacement": func(b *wayBench) { b.clock = b.clock.Add(wayRenew); b.pass() },
	} {
		t.Run(name, func(t *testing.T) {
			b := newWayBench(t)
			if err := b.join(); err != nil {
				t.Fatal(err)
			}
			met := false
			b.v.mu.Lock()
			b.v.onGet = func(n string) {
				if n == waySecret(mia) && !met {
					met = true
					step(b)
				}
			}
			b.v.mu.Unlock()
			got := b.m.WayIn(context.Background(), mia)
			if !met || got.Status != WayUnavailable || got.Secret != "" {
				t.Errorf("met %v: %s, a secret %v; want it refused", met, got.Status, got.Secret != "")
			}
		})
	}
}

// TestAPersonsAppPasswordByTheWayInsNameIsAPersons: before the name was kept
// for the way in, a person could give a device any. One that begins as the way
// in's does, or is a join's own to the letter, is listed, kept and revoked as
// any other, and no join, check, end or sweep takes it away.
func TestAPersonsAppPasswordByTheWayInsNameIsAPersons(t *testing.T) {
	ctx := context.Background()
	b := newWayBench(t)
	as, _ := b.srv.Accounts(ctx)
	id := as[slices.IndexFunc(as, func(a provider.Account) bool { return a.Address == ana })].ID
	var theirs []string
	for _, name := range []string{wayPrefix + "at home", wayPrefix + fmt.Sprintf("%032x", 1)} {
		p, _, err := b.srv.AddAppPassword(ctx, id, name, b.clock.Add(365*24*time.Hour), AppPasswordLimit)
		if err != nil {
			t.Fatal(err)
		}
		theirs = append(theirs, p.ID)
	}
	there := func(when string) {
		t.Helper()
		list, err := b.m.appPasswordList(ctx, AppPasswordAsk{Address: ana})
		if err != nil || len(list) != 2 || !slices.Contains(theirs, list[0].ID) || !slices.Contains(theirs, list[1].ID) {
			t.Fatalf("%s: %+v, %v; want the person's two", when, list, err)
		}
	}
	there("at first")
	if err := b.join(); err != nil {
		t.Fatal(err)
	}
	there("joined")
	b.whole(t, "joined")
	b.clock = b.clock.Add(wayRenew)
	b.pass()
	there("replaced")
	b.whole(t, "replaced")
	if err := b.unjoin(); err != nil {
		t.Fatal(err)
	}
	there("ended")
	if _, err := b.m.appPasswordRevoke(ctx, AppPasswordAsk{Address: ana, ID: theirs[0]}); err != nil {
		t.Errorf("its person revoking it: %v", err)
	}
}

// TestAPersonsAppPasswordsLeaveTheReplacementItsRoom: a person has twenty app
// passwords and no more, joined or not, though the mail server has room for
// the way in's two beside them; and the way in is replaced beside twenty, and
// beside more, given by another hand.
func TestAPersonsAppPasswordsLeaveTheReplacementItsRoom(t *testing.T) {
	ctx := context.Background()
	b := newWayBench(t)
	add := func() error {
		got, err := b.m.appPasswordAdd(ctx, AppPasswordAsk{Address: ana, Description: "device"})
		if err == nil {
			_, err = b.m.appPasswordKeep(ctx, AppPasswordAsk{Address: ana, ID: got.ID})
		}
		return err
	}
	for i := range AppPasswordLimit - 1 {
		if err := add(); err != nil {
			t.Fatalf("app password %d: %v", i+1, err)
		}
	}
	if err := b.join(); err != nil {
		t.Fatal(err)
	}
	if err := add(); err != nil {
		t.Fatalf("the twentieth, after the join: %v", err)
	}
	replaced := func(when string) {
		t.Helper()
		was, _ := b.row()
		b.clock = b.clock.Add(wayRenew)
		said := b.pass()
		if now, _ := b.row(); len(said) != 0 || now.WayID == was.WayID {
			t.Errorf("%s: replaced %v, the pass says %v", when, now.WayID != was.WayID, said)
		}
		b.whole(t, when)
	}
	for range 2 {
		if err := add(); !errors.Is(err, ErrServer) {
			t.Errorf("one more than a person's twenty: %v; want it refused", err)
		}
		replaced("beside twenty")
	}
	r, _ := b.row()
	for range 5 {
		if _, _, err := b.srv.AddAppPassword(ctx, r.Account, "by another hand", b.clock.Add(365*24*time.Hour), AppPasswordLimit+5); err != nil {
			break // as many as the server has room for
		}
	}
	replaced("beside more than twenty")
}
