package drive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A DEVICE'S WAY IN — a laptop or a phone opens its member's drive by
// itself, with a secret made for it alone and shown once. It has no browser
// session, so what it began is bound to the device, and every step asks the
// device's row again: one that was revoked, has ended, was made read-only or
// is bound to a folder is held to that at the next step, whatever was true
// when it began.
//
// Decision: docs/decisions/drive.md#a-devices-way-in

// Device is one of a member's devices.
type Device struct {
	ID     int64
	Member int64
	Name   string // what the member called it: "Ana's laptop"
	Hash   []byte // the SHA-256 of its secret, which is kept nowhere
	Folder int64  // the one folder it may open; 0: all its member may
	In     string // that folder's name, in a list of a member's devices; "" when they can't open it now. Not kept
	Write  bool
	Made   int64
	Seen   int64 // when it was last used; 0: never
	Ends   int64 // when it stops working; 0: when it is revoked
}

// Credential is who began a content, or reads one: a browser session, by the
// SHA-256 of its cookie, or a device. Exactly one is set.
type Credential struct {
	Session []byte
	Device  int64
}

// began is the credential a content was begun by.
func (c Content) began() Credential { return Credential{Session: c.Session, Device: c.Device} }

// Scope is how far a credential reaches within what its member may do. It
// never gives a right: May is asked as well.
type Scope struct {
	Folder int64 // only this folder and what is under it; 0: no such bound
	Write  bool
}

// Holds reports whether a place is within the scope.
func (s Scope) Holds(at Place) bool {
	if s.Folder == 0 {
		return true
	}
	for _, n := range at.Chain {
		if n.ID == s.Folder {
			return true
		}
	}
	return false
}

// stands reports whether who still holds the credential, as the transaction
// sees it, and how far it reaches. A session is who's, on the application
// host, and not over; it reaches all that who may do. A device is who's and
// has not ended, and who has no passphrase to change: a member who must
// change it is let in nowhere else either.
func (d *Drive) stands(r Reads, who int64, c Credential) (Scope, bool) {
	if who == 0 || (len(c.Session) == 0) == (c.Device == 0) {
		return Scope{}, false
	}
	m, ok := r.Member(who)
	if !ok || m.Disabled {
		return Scope{}, false
	}
	if c.Device == 0 {
		s, ok := r.Session(c.Session)
		return Scope{Write: true}, ok && s.User == who && d.live(s, d.now())
	}
	v, ok := r.Device(c.Device)
	if !ok || v.Member != who || m.MustChange || v.over(d.at()) {
		return Scope{}, false
	}
	return Scope{Folder: v.Folder, Write: v.Write}, true
}

// over reports whether a device's time has ended.
func (v Device) over(now int64) bool { return v.Ends != 0 && now >= v.Ends }

// deviceName is the longest name of a device, in letters of any script.
const deviceName = 64

// secrets writes a device's secret: 32 bytes as 52 letters and digits, in
// groups of four that a person can copy.
var secrets = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

func writeSecret(b []byte) string {
	var out strings.Builder
	for i, c := range secrets.EncodeToString(b) {
		if i > 0 && i%4 == 0 {
			out.WriteByte('-')
		}
		out.WriteRune(c)
	}
	return out.String()
}

// secretHash is what the store keeps of a device's secret, as a person or a
// program gives it: its case, its dashes and spaces count for nothing. ok is
// false for what no secret looks like.
func secretHash(given string) (hash []byte, ok bool) {
	if len(given) > 128 {
		return nil, false
	}
	b, err := secrets.DecodeString(strings.NewReplacer("-", "", " ", "").Replace(strings.ToLower(given)))
	if err != nil || len(b) != 32 {
		return nil, false
	}
	sum := sha256.Sum256(b)
	return sum[:], true
}

// NewDevice is what a member asks a device to be.
type NewDevice struct {
	Name   string
	Folder int64 // 0: all the member may
	Write  bool
	Ends   int64 // 0: until it is revoked
}

// AddDevice makes a device of who's and answers what it signs in with: who's
// name, and a secret that nothing can show again. All of it is known before
// the device is kept, so no failure leaves one whose secret nobody saw. The
// caller has been asked for their passphrase.
func (d *Drive) AddDevice(ctx context.Context, who int64, ask NewDevice) (made Device, user, secret string, err error) {
	name := strings.TrimSpace(ask.Name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > deviceName || strings.ContainsFunc(name, unicode.IsControl) || ask.Folder < 0 || ask.Ends < 0 {
		return Device{}, "", "", ErrBadDevice
	}
	raw := make([]byte, 32)
	if err := d.random(raw); err != nil {
		return Device{}, "", "", err
	}
	secret = writeSecret(raw)
	hash, _ := secretHash(secret)
	// The member's own drive is held, whatever folder it is bound to: a
	// member's devices are counted one at a time.
	err = d.change(ctx, who, who, func(tx Tx) error {
		if ask.Ends != 0 && ask.Ends <= d.at() {
			return ErrBadDevice
		}
		if ask.Folder != 0 {
			at, err := find(tx, who, ask.Folder)
			switch {
			case err != nil:
				return err
			case !at.node().IsFolder():
				return ErrNotAFolder
			case at.InTrash():
				return ErrTrashed
			}
		}
		if len(tx.Devices(who)) >= d.limits.Devices {
			return limit{ErrTooManyDevices, int64(d.limits.Devices), "devices a member"}
		}
		m, _ := tx.Member(who)
		user = m.Name
		made = tx.AddDevice(Device{Member: who, Name: name, Hash: hash, Folder: ask.Folder, Write: ask.Write, Made: d.at(), Ends: ask.Ends})
		tx.Audit("drive.device.add", "device "+strconv.FormatInt(made.ID, 10), "")
		return nil
	})
	if err != nil {
		return Device{}, "", "", err
	}
	return made, user, secret, nil
}

// Devices are who's devices, the oldest first, those that have ended among
// them.
func (d *Drive) Devices(ctx context.Context, who int64) (out []Device, err error) {
	err = d.view(ctx, who, func(r Reads) error {
		out = r.Devices(who)
		for i, v := range out {
			if v.Folder == 0 {
				continue
			}
			if at, err := find(r, who, v.Folder); err == nil && !at.InTrash() {
				out[i].In = at.node().Name
			}
		}
		return nil
	})
	return out, err
}

// RevokeDevice ends a device of who's. What it is sending or reading ends at
// its next step; what it uploaded stays.
func (d *Drive) RevokeDevice(ctx context.Context, who, id int64) error {
	return d.revoke(ctx, who, who, id, "")
}

// RevokeMemberDevice is RevokeDevice of a device of the member of that name,
// by an administrator, on or off as the drive is.
func (d *Drive) RevokeMemberDevice(ctx context.Context, who int64, member string, id int64) error {
	of, err := d.memberID(ctx, member)
	if err != nil {
		return err
	}
	return d.revoke(ctx, who, of, id, "of user "+member)
}

func (d *Drive) revoke(ctx context.Context, who, of, id int64, detail string) error {
	return d.change(ctx, who, of, func(tx Tx) error {
		if v, ok := tx.Device(id); !ok || v.Member != of {
			return ErrNoDevice
		}
		tx.RemoveDevice(id)
		tx.Audit("drive.device.revoke", "device "+strconv.FormatInt(id, 10), detail)
		return nil
	})
}

// MemberDevices are the devices of the member of that name.
func (d *Drive) MemberDevices(ctx context.Context, who int64, member string) (out []Device, err error) {
	of, err := d.memberID(ctx, member)
	if err != nil {
		return nil, err
	}
	err = d.view(ctx, who, func(r Reads) error {
		out = r.Devices(of)
		return nil
	})
	return out, err
}

// SignIn is the device a name and a secret are for, and its member. Every
// refusal is the same: nothing tells a wrong name from a wrong secret, a
// revoked device or a disabled member.
func (d *Drive) SignIn(ctx context.Context, name, secret string) (who int64, by Credential, err error) {
	hash, ok := secretHash(secret)
	if !ok {
		return 0, Credential{}, ErrNotMember
	}
	seen := false
	err = d.store.View(ctx, func(r Reads) error {
		v, ok := r.DeviceByHash(hash)
		if !ok || !bytes.Equal(v.Hash, hash) {
			return ErrNotMember
		}
		m, ok := r.Member(v.Member)
		if !ok || m.Name != name {
			return ErrNotMember
		}
		by = Credential{Device: v.ID}
		if _, ok := d.stands(r, m.ID, by); !ok {
			return ErrNotMember
		}
		who, seen = m.ID, d.at()-v.Seen < 60
		return nil
	})
	if err != nil {
		return 0, Credential{}, err
	}
	if !seen {
		// Once a minute at most: a client asks for every file it shows. Several
		// that found it due wait for one another here, so it is looked at
		// again: the first writes, and a device that was ended meanwhile is
		// refused.
		err = d.store.Change(ctx, who, d.limits.Quota, func(tx Tx) error {
			if _, ok := d.stands(tx, who, by); !ok {
				return ErrNotMember
			}
			if v, _ := tx.Device(by.Device); d.at()-v.Seen >= 60 {
				tx.TouchDevice(by.Device, d.at())
			}
			return nil
		})
	}
	if err != nil {
		return 0, Credential{}, err
	}
	return who, by, nil
}
