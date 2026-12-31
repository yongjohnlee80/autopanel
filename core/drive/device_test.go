package drive_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/drive"
)

// device makes a device of a member's, and answers it with its secret.
func (r *rig) device(as string, ask drive.NewDevice) (drive.Device, string) {
	r.t.Helper()
	if ask.Name == "" {
		ask.Name = "laptop"
	}
	v, _, secret, err := r.d.AddDevice(r.ctx, r.who(as), ask)
	if err != nil {
		r.t.Fatalf("a device %+v: %v", ask, err)
	}
	return v, secret
}

// sending is an upload a device has begun and is sending: the row its begin
// will make, written here.
func (r *rig) sending(as string, v drive.Device, to drive.Target, size int64) drive.Claimed {
	r.t.Helper()
	var c drive.Content
	who := r.who(as)
	r.must(r.drives().Change(r.ctx, who, r.limits().Quota, func(tx drive.Tx) error {
		n := byte(len(tx.Previous(0, 0, 0, 0, 1))) + byte(tx.Quota().Reserved)
		c = tx.AddContent(drive.Content{Owner: who, By: who, Object: "object-" + to.Name + string(rune('a'+n%20)), Format: drive.Format, Size: size,
			Chunk: r.limits().Chunk, State: drive.Pending, For: to, Ticket: hashOf("a ticket nobody has " + to.Name), Device: v.ID, Begun: r.now()})
		c.State, c.Attempt, c.Lease = drive.Sending, []byte("0123456789abcdef"), r.now()+int64(r.limits().Lease/time.Second)
		tx.SetContent(c)
		q := tx.Quota()
		q.Reserved += size
		tx.SetQuota(q)
		return nil
	}))
	return drive.Claimed{Content: c.ID, Attempt: c.Attempt, Size: size}
}

func TestADeviceSignsInWithItsOwnSecret(t *testing.T) {
	for engine, r := range rigs(t, small()) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann := r.who("ann")
			r.who("bob")
			v, secret := r.device("ann", drive.NewDevice{Name: " Ann's laptop ", Write: true})
			if v.Name != "Ann's laptop" || len(strings.ReplaceAll(secret, "-", "")) != 52 {
				t.Fatalf("made %+v, a secret of %d characters", v, len(secret))
			}
			for what, given := range map[string]string{
				"as shown": secret, "with no dashes": strings.ReplaceAll(secret, "-", ""), "in capitals": strings.ToUpper(secret), "with spaces": strings.ReplaceAll(secret, "-", " "),
			} {
				who, by, err := r.d.SignIn(r.ctx, "ann", given)
				if err != nil || who != ann || by.Device != v.ID || by.Session != nil {
					t.Errorf("%s: %d, %+v, %v", what, who, by, err)
				}
			}
			refused := func(what, name, given string) {
				t.Helper()
				if who, by, err := r.d.SignIn(r.ctx, name, given); !errors.Is(err, drive.ErrNotMember) || who != 0 || by.Device != 0 {
					t.Errorf("%s: %d, %+v, %v", what, who, by, err)
				}
			}
			last := "a"
			if strings.HasPrefix(secret, "a") {
				last = "b"
			}
			refused("another secret", "ann", last+secret[1:])
			refused("no secret", "ann", "")
			refused("a passphrase", "ann", "correct horse battery staple")
			refused("a long one", "ann", strings.Repeat("a", 4000))
			refused("another member's name", "bob", secret)
			refused("no name", "", secret)

			r.disable("ann", true)
			refused("a disabled member", "ann", secret)
			r.disable("ann", false)
			r.must2(second2(r.d.SignIn(r.ctx, "ann", secret)))
			r.must(r.d.RevokeDevice(r.ctx, ann, v.ID))
			refused("a revoked device", "ann", secret)
		})
	}
}

func second2(_ int64, by drive.Credential, err error) (drive.Credential, error) { return by, err }

func TestADevicesEndAndItsLastUse(t *testing.T) {
	for engine, r := range rigs(t, small()) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann := r.who("ann")
			_, secret := r.device("ann", drive.NewDevice{Ends: start + 100})
			seen := func() int64 {
				list, err := r.d.Devices(r.ctx, ann)
				r.must(err)
				return list[0].Seen
			}
			if seen() != 0 {
				t.Fatal("used before it was")
			}
			r.at(10 * time.Second)
			r.must2(second2(r.d.SignIn(r.ctx, "ann", secret)))
			r.at(69 * time.Second)
			r.must2(second2(r.d.SignIn(r.ctx, "ann", secret)))
			if seen() != start+10 {
				t.Errorf("written again within a minute: %d", seen()-start)
			}
			r.at(99 * time.Second)
			r.must2(second2(r.d.SignIn(r.ctx, "ann", secret)))
			if seen() != start+99 {
				t.Errorf("last used at %d", seen()-start)
			}
			r.at(100 * time.Second)
			if _, _, err := r.d.SignIn(r.ctx, "ann", secret); !errors.Is(err, drive.ErrNotMember) {
				t.Errorf("a device past its end: %v", err)
			}
		})
	}
}

func TestWhatADeviceMayNotBe(t *testing.T) {
	limits := small()
	limits.Devices = 2
	for engine, r := range rigs(t, limits) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann, bob := r.who("ann"), r.who("bob")
			docs, theirs := r.mkdir("ann", 0, "Docs"), r.mkdir("bob", 0, "Theirs")
			f := r.put("ann", 0, "a.txt", 3)
			gone := r.mkdir("ann", 0, "Gone")
			r.must(r.d.Trash(r.ctx, ann, gone))
			for what, c := range map[string]struct {
				ask  drive.NewDevice
				want error
			}{
				"no name":                  {drive.NewDevice{Name: "  "}, drive.ErrBadDevice},
				"a long name":              {drive.NewDevice{Name: strings.Repeat("n", 65)}, drive.ErrBadDevice},
				"a name of two lines":      {drive.NewDevice{Name: "a\nb"}, drive.ErrBadDevice},
				"an end that is over":      {drive.NewDevice{Name: "a", Ends: start}, drive.ErrBadDevice},
				"another member's folder":  {drive.NewDevice{Name: "a", Folder: theirs}, drive.ErrNotFound},
				"a folder not there":       {drive.NewDevice{Name: "a", Folder: 999999}, drive.ErrNotFound},
				"a file":                   {drive.NewDevice{Name: "a", Folder: f.ID}, drive.ErrNotAFolder},
				"a folder in the trash":    {drive.NewDevice{Name: "a", Folder: gone}, drive.ErrTrashed},
				"a folder below the first": {drive.NewDevice{Name: "a", Folder: -1}, drive.ErrBadDevice},
			} {
				if _, _, secret, err := r.d.AddDevice(r.ctx, ann, c.ask); !errors.Is(err, c.want) || secret != "" {
					t.Errorf("%s: %v, want %v", what, err, c.want)
				}
			}
			v, _ := r.device("ann", drive.NewDevice{Folder: docs})
			r.device("ann", drive.NewDevice{})
			if _, _, _, err := r.d.AddDevice(r.ctx, ann, drive.NewDevice{Name: "a third"}); !errors.Is(err, drive.ErrTooManyDevices) {
				t.Errorf("a third device: %v", err)
			}
			r.device("bob", drive.NewDevice{}) // each member's are counted apart
			r.is(r.d.RevokeDevice(r.ctx, bob, v.ID), drive.ErrNoDevice)
			r.must(r.d.RevokeDevice(r.ctx, ann, v.ID))
			r.is(r.d.RevokeDevice(r.ctx, ann, v.ID), drive.ErrNoDevice)
			if list, err := r.d.Devices(r.ctx, ann); err != nil || len(list) != 1 {
				t.Errorf("%d devices, %v", len(list), err)
			}
		})
	}
}

// What a device sends and reads is asked of its row again at every step.
func TestADeviceIsAskedAgainAtEveryStep(t *testing.T) {
	for engine, r := range rigs(t, small()) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann := r.who("ann")
			for what, c := range map[string]struct {
				ask   drive.NewDevice
				then  func(v drive.Device)
				renew bool // the sending may go on
				read  bool
			}{
				"nothing":         {drive.NewDevice{Write: true}, func(drive.Device) {}, true, true},
				"read-only":       {drive.NewDevice{}, func(drive.Device) {}, false, true},
				"revoked":         {drive.NewDevice{Write: true}, func(v drive.Device) { r.must(r.d.RevokeDevice(r.ctx, ann, v.ID)) }, false, false},
				"ended":           {drive.NewDevice{Write: true, Ends: r.now() + 30}, func(drive.Device) { r.pass(30 * time.Second) }, false, false},
				"member disabled": {drive.NewDevice{Write: true}, func(drive.Device) { r.disable("ann", true) }, false, false},
			} {
				name := strings.ReplaceAll(what, " ", "-")
				f := r.put("ann", 0, "read", 3)
				v, _ := r.device("ann", c.ask)
				up := r.sending("ann", v, drive.Target{Name: name}, 5)
				c.then(v)
				if err := r.d.Renew(r.ctx, up.Content, up.Attempt); (err == nil) != c.renew || err != nil && !errors.Is(err, drive.ErrStopped) {
					t.Errorf("%s: renewed: %v", what, err)
				}
				if _, err := r.d.Read(r.ctx, ann, drive.Credential{Device: v.ID}, f.ID, 0); (err == nil) != c.read {
					t.Errorf("%s: read: %v", what, err)
				}
				out, err := r.commit(up)
				if (err == nil) != c.renew || err != nil && !errors.Is(err, drive.ErrStopped) {
					t.Errorf("%s: committed: %v", what, err)
				}
				r.disable("ann", false)
				if c.renew {
					r.must(r.d.RevokeDevice(r.ctx, ann, v.ID)) // what it uploaded stays
					if n, ok := r.node(out.ID); !ok || n.Name != name || n.Size != 5 {
						t.Errorf("%s: the file is %+v", what, n)
					}
					r.must(r.d.Trash(r.ctx, ann, out.ID))
					r.must(r.d.Purge(r.ctx, ann, out.ID, false))
				} else if s := r.state(up.Content); s != drive.Dead {
					t.Errorf("%s: the refused upload is %s", what, s)
				}
				r.must(r.d.Trash(r.ctx, ann, f.ID))
				r.must(r.d.Purge(r.ctx, ann, f.ID, false))
				if q := r.figures("ann"); q.Used != 0 || q.Reserved != 0 {
					t.Errorf("%s: the drive holds %+v", what, q)
				}
			}
		})
	}
}

// A device bound to a folder reaches nothing outside it, and learns nothing
// of what is there.
func TestADeviceOfOneFolder(t *testing.T) {
	for engine, r := range rigs(t, small()) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann := r.who("ann")
			docs := r.mkdir("ann", 0, "Docs")
			deep := r.mkdir("ann", docs, "Deep")
			in, out := r.put("ann", deep, "in", 3), r.put("ann", 0, "out", 3)
			v, _ := r.device("ann", drive.NewDevice{Folder: docs, Write: true})
			by := drive.Credential{Device: v.ID}
			r.must2(r.d.Read(r.ctx, ann, by, in.ID, 0))
			_, err := r.d.Read(r.ctx, ann, by, out.ID, 0)
			r.is(err, drive.ErrNotFound)

			r.must2(r.commit(r.sending("ann", v, drive.Target{Parent: deep, Name: "new"}, 1)))
			_, err = r.commit(r.sending("ann", v, drive.Target{Name: "root"}, 1))
			r.is(err, drive.ErrStopped)
			_, err = r.commit(r.sending("ann", v, drive.Target{Name: "out", File: out.ID}, 1))
			r.is(err, drive.ErrStopped)

			// the file it reads is moved out: the next question refuses it
			r.must2(r.d.Move(r.ctx, ann, in.ID, 0))
			_, err = r.d.Read(r.ctx, ann, by, in.ID, 0)
			r.is(err, drive.ErrNotFound)

			// its folder is purged, and the device goes with it
			r.must(r.d.Trash(r.ctx, ann, docs))
			r.must(r.d.Purge(r.ctx, ann, docs, false))
			if list, err := r.d.Devices(r.ctx, ann); err != nil || len(list) != 0 {
				t.Errorf("%d devices, %v", len(list), err)
			}
		})
	}
}

// Exactly one of the two is a credential, and a device's upload is no
// session's to claim.
func TestACredentialIsASessionOrADevice(t *testing.T) {
	for engine, r := range rigs(t, small()) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann := r.who("ann")
			f := r.put("ann", 0, "a", 3)
			v, _ := r.device("ann", drive.NewDevice{Write: true})
			bobs, _ := r.device("bob", drive.NewDevice{Write: true})
			for what, by := range map[string]drive.Credential{
				"neither":                 {},
				"both":                    {Session: r.session("ann"), Device: v.ID},
				"another member's device": {Device: bobs.ID},
				"a device not there":      {Device: 999999},
			} {
				if _, err := r.d.Read(r.ctx, ann, by, f.ID, 0); !errors.Is(err, drive.ErrNotMember) {
					t.Errorf("%s: %v", what, err)
				}
			}
			r.sending("ann", v, drive.Target{Name: "b"}, 1)
			for _, session := range [][]byte{nil, r.session("ann")} {
				if _, err := r.d.Claim(r.ctx, "a ticket nobody has b", ann, session); !errors.Is(err, drive.ErrNoUpload) {
					t.Errorf("a device's upload claimed: %v", err)
				}
			}
		})
	}
}

// Several requests of one device find its last use due at once: the first
// writes it and the others find it written.
func TestADevicesLastUseIsWrittenOnce(t *testing.T) {
	for engine, r := range rigs(t, small()) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			r.who("ann")
			_, secret := r.device("ann", drive.NewDevice{})
			const n = 8
			held := &touches{Store: r.drives(), looked: make(chan struct{}, n), gate: make(chan struct{})}
			d := drive.New(held, r.limits(), live)
			d.SetNow(func() time.Time { return time.Unix(r.clock.Load(), 0) })
			errs := make(chan error, n)
			for range n {
				go func() { _, _, err := d.SignIn(r.ctx, "ann", secret); errs <- err }()
			}
			for range n {
				<-held.looked // each has found it due
			}
			close(held.gate)
			for range n {
				r.must(<-errs)
			}
			if w := held.wrote.Load(); w != 1 {
				t.Errorf("the last use was written %d times", w)
			}
		})
	}
}

// A device revoked between the look and the write is refused.
func TestADeviceRevokedAsItSignsIn(t *testing.T) {
	for engine, r := range rigs(t, small()) {
		t.Run(engine, func(t *testing.T) {
			r.t = t
			ann := r.who("ann")
			v, secret := r.device("ann", drive.NewDevice{})
			held := &touches{Store: r.drives(), looked: make(chan struct{}, 1), gate: make(chan struct{})}
			d := drive.New(held, r.limits(), live)
			d.SetNow(func() time.Time { return time.Unix(r.clock.Load(), 0) })
			type answer struct {
				who int64
				by  drive.Credential
				err error
			}
			got := make(chan answer, 1)
			go func() { who, by, err := d.SignIn(r.ctx, "ann", secret); got <- answer{who, by, err} }()
			<-held.looked
			r.must(r.d.RevokeDevice(r.ctx, ann, v.ID))
			close(held.gate)
			if a := <-got; !errors.Is(a.err, drive.ErrNotMember) || a.who != 0 || a.by.Device != 0 {
				t.Errorf("signed in as it was revoked: %+v", a)
			}
		})
	}
}

// touches is a store that holds every change until its gate opens, and counts
// how often a device's last use is written.
type touches struct {
	drive.Store
	looked chan struct{}
	gate   chan struct{}
	wrote  atomic.Int64
}

func (s *touches) Change(ctx context.Context, owner, allowed int64, fn func(drive.Tx) error) error {
	s.looked <- struct{}{}
	<-s.gate
	return s.Store.Change(ctx, owner, allowed, func(tx drive.Tx) error { return fn(countingTx{tx, &s.wrote}) })
}

type countingTx struct {
	drive.Tx
	wrote *atomic.Int64
}

func (t countingTx) TouchDevice(id, at int64) { t.wrote.Add(1); t.Tx.TouchDevice(id, at) }
