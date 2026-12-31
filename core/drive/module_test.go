package drive_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

// callers are the test's users, by the principal the context carries.
type callers map[string]drive.Caller

func (c callers) Caller(ctx context.Context) (drive.Caller, error) {
	if who, ok := c[module.Principal(ctx)]; ok {
		return who, nil
	}
	return drive.Caller{}, drive.ErrNotMember
}

// Confirm takes one passphrase from everyone, and makes "again" wait.
func (c callers) Confirm(_ context.Context, passphrase string) error {
	switch passphrase {
	case "a passphrase":
		return nil
	case "again":
		return drive.ErrWait
	}
	return drive.ErrPassphrase
}

// lever is the drive's switch in memory.
type lever struct {
	on  bool
	err error
}

func (l *lever) On(context.Context) (bool, error) { return l.on, l.err }
func (l *lever) Set(_ context.Context, on bool) error {
	l.on = on
	return l.err
}

func call[R any](t *testing.T, m *drive.Module, as, verb string, param any) (R, error) {
	t.Helper()
	var out R
	for _, v := range m.Verbs() {
		if v.Verb != verb {
			continue
		}
		raw, err := module.Wire(param)
		if err != nil {
			t.Fatal(err)
		}
		res, err := v.Call(module.WithPrincipal(context.Background(), as), []any{raw})
		if err == nil {
			w, _ := module.Wire(res)
			if derr := module.Decode(w, &out); derr != nil {
				t.Fatalf("%s answered %v: %v", verb, w, derr)
			}
		}
		return out, err
	}
	t.Fatalf("no verb %s", verb)
	return out, nil
}

type params = map[string]any

// TestTheDrivesVerbs: each verb once, as the page calls it; off until it is
// turned on; and a token, or nobody, reaches none of a member's verbs.
func TestTheDrivesVerbs(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		sw := &lever{}
		m := drive.NewModule(r.d, callers{"ann": {ID: r.who("ann")}, "bob": {ID: r.who("bob")}, "adm": {ID: r.admin("adm")}}, sw)
		m.SetBuckets(r.buckets(sw, &prober{}))
		if _, err := call[drive.State](t, m, "adm", "drive.set", params{"on": true}); !errors.Is(err, drive.ErrNoBucket) || sw.on {
			t.Fatalf("turned on with no bucket: %v, on: %v", err, sw.on)
		}
		if _, err := call[drive.Bucket](t, m, "adm", "drive.bucket.set", params{"endpoint": "https://s3.example.com", "region": "auto", "bucket": "files", "key_id": "id", "secret": "a-secret"}); err != nil {
			t.Fatalf("drive.bucket.set: %v", err)
		}
		// Off: every member's verb says so, before anything else.
		for _, v := range m.Verbs() {
			if v.AreaOf() != "drive" {
				continue
			}
			if _, err := v.Call(module.WithPrincipal(context.Background(), "ann"), []any{params{}}); !errors.Is(err, drive.ErrOff) {
				t.Errorf("%s with the drive off: %v", v.Verb, err)
			}
		}
		if s, err := call[drive.State](t, m, "adm", "drive.get", nil); err != nil || s.On {
			t.Fatalf("drive.get: %+v, %v", s, err)
		}
		if s, err := call[drive.State](t, m, "adm", "drive.set", params{"on": true}); err != nil || !s.On || !sw.on {
			t.Fatalf("drive.set: %+v, %v", s, err)
		}
		// A token, and nobody: no member's verb.
		for _, v := range m.Verbs() {
			if v.AreaOf() != "drive" {
				continue
			}
			if _, err := v.Call(module.WithPrincipal(context.Background(), "token:7"), []any{params{}}); !errors.Is(err, drive.ErrNotMember) {
				t.Errorf("%s by a token: %v", v.Verb, err)
			}
		}

		docs, err := call[drive.NodeView](t, m, "ann", "drive.folder.add", params{"name": "Docs"})
		if err != nil || docs.ID == 0 || docs.Kind != drive.KindFolder || docs.Name != "Docs" {
			t.Fatalf("drive.folder.add: %+v, %v", docs, err)
		}
		in, err := call[drive.NodeView](t, m, "ann", "drive.folder.add", params{"folder": docs.ID, "name": "2026"})
		r.must(err)
		f := r.put("ann", in.ID, "tax.pdf", 40)
		if n, err := call[drive.NodeView](t, m, "ann", "drive.node.rename", params{"id": f.ID, "name": "taxes.pdf"}); err != nil || n.Name != "taxes.pdf" || n.Size != 40 {
			t.Fatalf("drive.node.rename: %+v, %v", n, err)
		}
		if n, err := call[drive.NodeView](t, m, "ann", "drive.node.move", params{"id": f.ID, "to": docs.ID}); err != nil || n.ID != f.ID {
			t.Fatalf("drive.node.move: %+v, %v", n, err)
		}
		if n, err := call[drive.NodeView](t, m, "ann", "drive.node.move", params{"id": in.ID}); err != nil || n.ID != in.ID {
			t.Fatalf("drive.node.move to the root: %+v, %v", n, err)
		}
		l, err := call[drive.Listing](t, m, "ann", "drive.list", params{"folder": docs.ID})
		if err != nil || len(l.Nodes) != 1 || l.Nodes[0].Name != "taxes.pdf" || len(l.Path) != 1 || l.Path[0].Name != "Docs" {
			t.Fatalf("drive.list: %+v, %v", l, err)
		}
		if l, err := call[drive.Listing](t, m, "ann", "drive.list", nil); err != nil || len(l.Nodes) != 2 {
			t.Fatalf("drive.list of the root: %+v, %v", l, err)
		}

		// Shared with bob, who finds it listed; a hidden node and none are one answer.
		if _, err := call[struct{}](t, m, "ann", "drive.share.set", params{"id": docs.ID, "member": "bob", "access": "read"}); err != nil {
			t.Fatal(err)
		}
		if s, err := call[[]drive.Shared](t, m, "ann", "drive.share.list", params{"id": docs.ID}); err != nil || len(s) != 1 || s[0] != (drive.Shared{Member: "bob", Access: "read"}) {
			t.Fatalf("drive.share.list: %+v, %v", s, err)
		}
		if l, err := call[drive.Listing](t, m, "bob", "drive.list", params{"of": "shared"}); err != nil || len(l.Nodes) != 1 || l.Nodes[0].Owner != "ann" {
			t.Fatalf("drive.list of what is shared: %+v, %v", l, err)
		}
		_, hidden := call[drive.Listing](t, m, "bob", "drive.list", params{"folder": in.ID})
		_, none := call[drive.Listing](t, m, "bob", "drive.list", params{"folder": 31337})
		pub := func(err error) module.PublicError { p, _ := module.Public(err, m.Errors()); return p }
		if hidden == nil || none == nil || pub(hidden).Code != pub(none).Code || pub(hidden).Message != "no such file" || hidden.Error() != none.Error() {
			t.Fatalf("a hidden folder and none: %v and %v", hidden, none)
		}

		// The trash, and the figures.
		if _, err := call[struct{}](t, m, "ann", "drive.node.trash", params{"id": f.ID}); err != nil {
			t.Fatal(err)
		}
		if l, err := call[drive.Listing](t, m, "ann", "drive.list", params{"of": "trash"}); err != nil || len(l.Nodes) != 1 || l.Nodes[0].ID != f.ID {
			t.Fatalf("drive.list of the trash: %+v, %v", l, err)
		}
		if u, err := call[drive.OwnUsage](t, m, "ann", "drive.quota", nil); err != nil || u.Used != 40 || u.Trash != 40 || u.Allowed != r.limits().Quota || u.Nodes != 3 {
			t.Fatalf("drive.quota: %+v, %v", u, err)
		}
		if n, err := call[drive.NodeView](t, m, "ann", "drive.node.restore", params{"id": f.ID}); err != nil || n.ID != f.ID {
			t.Fatalf("drive.node.restore: %+v, %v", n, err)
		}
		if _, err := call[struct{}](t, m, "ann", "drive.node.purge", params{"id": f.ID}); !errors.Is(err, drive.ErrNotTrashed) {
			t.Fatalf("drive.node.purge of what is not in the trash: %v", err)
		}
		if _, err := call[struct{}](t, m, "ann", "drive.node.purge", params{"old": true}); err != nil {
			t.Fatalf("drive.node.purge of the old contents: %v", err)
		}
		if _, err := call[struct{}](t, m, "ann", "drive.node.trash", params{"id": f.ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := call[struct{}](t, m, "ann", "drive.node.purge", params{"id": f.ID}); err != nil {
			t.Fatal(err)
		}
		if u, _ := call[drive.OwnUsage](t, m, "ann", "drive.quota", nil); u.Used != 0 || u.Nodes != 2 {
			t.Fatalf("drive.quota after the purge: %+v", u)
		}
		// bob never used his drive: its figures are what a new drive is allowed.
		if u, err := call[drive.OwnUsage](t, m, "bob", "drive.quota", nil); err != nil || u.Allowed != r.limits().Quota || u.Used != 0 {
			t.Fatalf("drive.quota of a drive never used: %+v, %v", u, err)
		}

		// The administrator's part.
		if u, err := call[drive.Usage](t, m, "adm", "drive.quota.set", params{"name": "ann", "allowed": 1 << 20}); err != nil || u.Allowed != 1<<20 || u.Member != "ann" {
			t.Fatalf("drive.quota.set: %+v, %v", u, err)
		}
		if _, err := call[drive.Usage](t, m, "adm", "drive.quota.set", params{"name": "ann", "allowed": -1}); !errors.Is(err, module.ErrInvalidParams) {
			t.Fatalf("drive.quota.set below nothing: %v", err)
		}
		if us, err := call[[]drive.Usage](t, m, "adm", "drive.usage", nil); err != nil || len(us) != 1 || us[0].Member != "ann" || us[0].Allowed != 1<<20 {
			t.Fatalf("drive.usage: %+v, %v", us, err)
		}
		if _, err := call[struct{}](t, m, "adm", "drive.remove", params{"name": "ann"}); err != nil {
			t.Fatal(err)
		}
		if l, err := call[drive.Listing](t, m, "ann", "drive.list", nil); err != nil || len(l.Nodes) != 0 {
			t.Fatalf("drive.list after the drive was removed: %+v, %v", l, err)
		}
		for _, verb := range []string{"drive.quota.set", "drive.remove"} {
			if _, err := call[struct{}](t, m, "token:7", verb, params{"name": "ann"}); !errors.Is(err, drive.ErrNotMember) {
				t.Errorf("%s by a token: %v", verb, err)
			}
		}
		// A switch that cannot be read stops a member's verb.
		sw.err = errors.New("the settings are away")
		if _, err := call[drive.Listing](t, m, "ann", "drive.list", nil); err == nil || errors.Is(err, drive.ErrOff) {
			t.Fatalf("a verb when the switch cannot be read: %v", err)
		}
	})
}

// TestTheDrivesContracts: a member's verbs are a session's and no token's,
// in the area every role holds, and nothing of their params is recorded; the
// administration is its own area; each error a verb may answer is declared
// once.
func TestTheDrivesContracts(t *testing.T) {
	m := drive.NewModule(nil, nil, nil)
	if m.Name() != "drive" {
		t.Fatal(m.Name())
	}
	admin := map[string]bool{"drive.bucket.get": true, "drive.bucket.set": true, "drive.bucket.leave": true, "drive.get": true, "drive.sweep.get": true, "drive.set": true, "drive.usage": true, "drive.quota.set": true, "drive.remove": true, "drive.member.devices": true, "drive.member.device.revoke": true}
	seen := 0
	for _, v := range m.Verbs() {
		seen++
		if !strings.HasPrefix(v.Verb, "drive.") || v.Since != map[bool]int64{true: 15, false: 13}[strings.Contains(v.Verb, "device")] || v.Session == (v.Verb == "drive.bucket.set" || v.Verb == "drive.bucket.leave") || v.Public || v.Open || v.Login || v.Doc == "" {
			t.Errorf("%s: %+v", v.Verb, v.Contract)
		}
		if want := map[bool]string{true: "drive.admin", false: "drive"}[admin[v.Verb]]; v.AreaOf() != want {
			t.Errorf("%s is in the area %q, want %q", v.Verb, v.AreaOf(), want)
		}
		if v.Personal == admin[v.Verb] {
			t.Errorf("%s: personal %v", v.Verb, v.Personal)
		}
	}
	if seen != 29 {
		t.Fatalf("%d verbs, want 29", seen)
	}
	codes, names := map[int64]bool{}, map[string]bool{}
	for _, e := range m.Errors() {
		if codes[e.Code] || names[e.Name] || e.Message == "" || !strings.HasPrefix(e.Name, "drive.") {
			t.Errorf("the declared error %+v", e)
		}
		codes[e.Code], names[e.Name] = true, true
	}
	for _, err := range []error{drive.ErrNotFound, drive.ErrNotYours, drive.ErrBadName, drive.ErrNameTaken, drive.ErrNotAFolder, drive.ErrTrashed,
		drive.ErrNotTrashed, drive.ErrFolderTrashed, drive.ErrCycle, drive.ErrTooDeep, drive.ErrFolderFull, drive.ErrTooManyNodes, drive.ErrOtherDrive,
		drive.ErrNoMember, drive.ErrBadShare, drive.ErrTooManyShares, drive.ErrQuotaFull, drive.ErrTooLarge, drive.ErrBusy, drive.ErrQuotaInUse,
		drive.ErrOff, drive.ErrNotMember, drive.ErrLocked, drive.ErrNoBucket, drive.ErrBadBucket, drive.ErrBucketInUse, drive.ErrBucketOn, drive.ErrProbe, drive.ErrNotAsKept,
		drive.ErrNoDevice, drive.ErrBadDevice, drive.ErrTooManyDevices, drive.ErrPassphrase, drive.ErrWait} {
		if _, ok := module.Public(err, m.Errors()); !ok {
			t.Errorf("%v is declared nowhere", err)
		}
	}
}

// TestARefusalSaysItsFigure: a bound that is reached says what the bound is,
// and a full drive what could be purged: figures of the caller's own drive.
func TestARefusalSaysItsFigure(t *testing.T) {
	each(t, small(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		detail := func(err error) string {
			var d module.Detailed
			if !errors.As(err, &d) {
				t.Fatalf("%v says no figure", err)
			}
			if !strings.Contains(err.Error(), d.PublicDetail()) {
				t.Fatalf("%q does not hold its detail %q", err, d.PublicDetail())
			}
			return d.PublicDetail()
		}
		_, err := r.begin("ann", drive.Upload{Name: "x", Size: 1001})
		if got := detail(err); got != "at most 1000 bytes a file" {
			t.Errorf("a file too large: %q", got)
		}
		at := int64(0)
		for i := 0; i < 4; i++ {
			at = r.mkdir("ann", at, "d")
		}
		_, err = r.d.AddFolder(r.ctx, ann, at, "d")
		if got := detail(err); got != "at most 4 folders deep" {
			t.Errorf("too deep: %q", got)
		}
		for _, n := range []string{"a", "b", "c", "e"} {
			r.mkdir("ann", 0, n)
		}
		_, err = r.d.AddFolder(r.ctx, ann, 0, "f")
		if got := detail(err); got != "at most 5 folders and files in a folder" {
			t.Errorf("a full folder: %q", got)
		}
		_, err = r.d.SetQuota(r.ctx, r.admin("adm"), "ann", 0)
		if !errors.Is(err, nil) {
			t.Fatalf("a quota of nothing for an empty drive: %v", err)
		}
		_, err = r.begin("ann", drive.Upload{Folder: at, Name: "x", Size: 1})
		if got := detail(err); got != "0 bytes are free; the trash holds 0 bytes and replaced files' old contents 0" {
			t.Errorf("a full drive: %q", got)
		}
	})
}

// TestAnUploadIsAskedForByAVerb: the ticket it answers is the one its sender
// claims, in the session that asked; a console, which has no session, gets
// none; and a size that is not said is no size.
func TestAnUploadIsAskedForByAVerb(t *testing.T) {
	each(t, drive.DefaultLimits(), func(t *testing.T, r *rig) {
		ann := r.who("ann")
		m := drive.NewModule(r.d, callers{"ann": {ID: ann, Session: r.session("ann")}, "console": {ID: ann}, "bob": {ID: r.who("bob")}}, &lever{on: true})
		got, err := call[drive.Ticket](t, m, "ann", "drive.upload.begin", params{"name": "a.txt", "size": 0})
		r.must(err)
		c, err := r.d.Claim(r.ctx, got.Ticket, ann, r.session("ann"))
		r.must(err)
		f, err := r.commit(c)
		r.must(err)
		if f.Name != "a.txt" || f.Size != 0 {
			t.Fatalf("the upload became %+v", f)
		}
		if _, err := call[drive.Ticket](t, m, "ann", "drive.upload.begin", params{"name": "a.txt", "size": 1}); !errors.Is(err, drive.ErrNameTaken) {
			t.Errorf("a name that is taken: %v", err)
		}
		for _, p := range []params{{"name": "a.txt", "size": 1, "replace": true}, {"file": f.ID, "size": 1}} {
			if got, err := call[drive.Ticket](t, m, "ann", "drive.upload.begin", p); err != nil || got.Ticket == "" {
				t.Errorf("%v: %q, %v", p, got.Ticket, err)
			}
		}
		for _, p := range []params{{"name": "b"}, {"name": "b", "size": -1}, {"file": f.ID, "name": "b", "size": 1}, {"file": f.ID, "folder": 1, "size": 1}, {"file": f.ID, "replace": true, "size": 1}, {"file": f.ID, "number": true, "size": 1}, {"name": "b", "replace": true, "number": true, "size": 1}} {
			if _, err := call[drive.Ticket](t, m, "ann", "drive.upload.begin", p); !errors.Is(err, module.ErrInvalidParams) {
				t.Errorf("%v: %v", p, err)
			}
		}
		if o, err := call[drive.Outcome](t, m, "ann", "drive.upload.get", params{"ticket": got.Ticket}); err != nil || o != (drive.Outcome{State: drive.OutcomeKept, Now: drive.NowFile, ID: f.ID, Name: "a.txt"}) {
			t.Errorf("drive.upload.get: %+v, %v", o, err)
		}
		if o, err := call[drive.Outcome](t, m, "ann", "drive.upload.cancel", params{"ticket": got.Ticket}); err != nil || o.State != drive.OutcomeKept {
			t.Errorf("drive.upload.cancel: %+v, %v", o, err)
		}
		f = r.put("bob", 0, "versions", 1) // ann has as many uploads begun as she may
		r.save("bob", f.ID, 2)
		v, err := call[drive.PreviousPage](t, m, "bob", "drive.node.previous.list", params{"id": f.ID})
		if err != nil || len(v.Versions) != 1 {
			t.Fatalf("drive.node.previous.list: %+v, %v", v, err)
		}
		if e, err := call[drive.Entry](t, m, "bob", "drive.node.previous.restore", params{"id": f.ID, "content": v.Versions[0].Content}); err != nil || e.Size != 1 {
			t.Errorf("drive.node.previous.restore: %+v, %v", e, err)
		}
		if _, err := call[drive.Ticket](t, m, "console", "drive.upload.begin", params{"name": "c", "size": 1}); !errors.Is(err, drive.ErrNotMember) {
			t.Errorf("a console with no session: %v", err)
		}
	})
}
