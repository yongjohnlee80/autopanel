package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
)

// TestTheDrivesHostChecks: from real sweeps, through the socket: nothing on a
// drive that is well or was not looked at, an object of nobody's, a bucket
// that keeps old versions, and a removal that has failed for a day. Each goes
// when it is over.
func TestTheDrivesHostChecks(t *testing.T) {
	p, r := sweeper(t, 0)
	ctx, vera := context.Background(), p.member("vera")
	later := &aheadStore{Store: p.st.Drives()}
	checks := driveChecks(coredrive.New(later, p.drive.Limits(), driveSessionLive), p.keep, slog.New(slog.DiscardHandler))
	is := func(what string, want ...string) {
		t.Helper()
		var got []string
		for _, c := range checks(ctx) {
			got = append(got, c.ID+"/"+c.Severity+"/"+c.Detail)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	is("not looked at")
	nobodys := strings.Repeat("2a", 26)
	for _, o := range []string{nobodys, "notes.txt"} {
		if err := p.bucket.Put(ctx, o, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	p.sweep(true)
	is("an object of nobody's", "drive-unknown/notice/1")
	if f, err := p.keep.Found(ctx); err != nil || !slices.Equal(f.Names, []string{nobodys}) || f.Others != 1 || f.Whole == 0 || f.Tried == 0 || f.Why != "" {
		t.Errorf("what it found: %+v, %v", f, err)
	}

	object := p.dead(vera, "gone.txt")
	r.set(func() { r.object = object })
	p.sweep(false)
	if f, _ := p.keep.Found(ctx); f.Why != coredrive.WhyBucket || f.Failed != 1 || f.Unknown != 1 {
		t.Errorf("a removal refused: %+v", f)
	}
	is("a removal refused, not yet a day", "drive-unknown/notice/1")
	later.by = 25 * time.Hour
	is("for a day", "drive-late/alert/1", "drive-unknown/notice/1")

	r.set(func() { r.object, r.keepsOld = "", true })
	p.sweep(false)
	is("old versions", "drive-keeps-old/alert/", "drive-unknown/notice/1")
	r.set(func() { r.keepsOld = false })
	p.sweep(true)
	is("removed after all", "drive-unknown/notice/1")
	if p.owing() {
		t.Error("the row is still there")
	}
}

// TestHostChecksNameNoMember: what a viewer's token reads of a drive whose
// figures are off, through the verb itself, is how many there are.
func TestHostChecksNameNoMember(t *testing.T) {
	p, _ := sweeper(t, 0)
	vera := p.member("vera")
	p.kept(vera, "f", noise(10))
	if err := p.st.Drives().Change(context.Background(), p.ids[vera.name], 0, func(tx coredrive.Tx) error {
		q := tx.Quota()
		q.Used++
		tx.SetQuota(q)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fakeHostReads(t, nil, nil)
	m := checkModule(sysinfo.Firewall{Manager: "ufw", Active: true, Default: "deny", Limits: []string{}}, nil, nil)
	m.driveChecks = driveChecks(p.drive, p.keep, slog.New(slog.DiscardHandler))
	for _, v := range m.checkVerbs() {
		if v.Verb != "sys.checks" {
			continue
		}
		got, err := v.Call(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var said []Check
		if err := json.Unmarshal(raw, &said); err != nil {
			t.Fatal(err)
		}
		if !v.Public || !slices.Contains(said, Check{ID: "drive-figures", Severity: alert, Detail: "1"}) || strings.Contains(string(raw), vera.name) {
			t.Errorf("public %v: %s", v.Public, raw)
		}
		return
	}
	t.Fatal("no sys.checks")
}

// TestAReportOfOlderSettingsIsRefused, and one the core can't place: neither is
// answered as taken, so the process lists the bucket again.
func TestAReportOfOlderSettingsIsRefused(t *testing.T) {
	d := newDriveAsks(t)
	ctx := context.Background()
	now, err := d.keep.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	q := hostdrive.Swept{Whole: true, Listing: &hostdrive.Listing{Unknown: 3}}
	for _, c := range []struct {
		generation int64
		want       hostdrive.Status
		unknown    int
	}{{now.Generation - 1, hostdrive.Stopped, 0}, {now.Generation + 1, hostdrive.Stopped, 0}, {now.Generation, hostdrive.OK, 3}} {
		q.Generation = c.generation
		st, err := d.ask.Swept(ctx, q)
		f, ferr := d.keep.Found(ctx)
		if err != nil || ferr != nil || st != c.want || f.Unknown != c.unknown {
			t.Errorf("generation %d: %q, %v; found %+v, %v; want %q", c.generation, st, err, f, ferr, c.want)
		}
	}
	locked := driveCore{keep: coredrive.NewBuckets(driveVault{st: d.st, vault: &keyslot.Vault{}}, d.st.Drives(), anyBucket{}, d.sw), log: slog.New(slog.DiscardHandler)}
	if st := locked.Swept(ctx, q); st != hostdrive.Unavailable {
		t.Errorf("the vault locked: %q", st)
	}
}

// TestADriveWithNoBucketHasNoFindings: a drive never set up is not a fault.
func TestADriveWithNoBucketHasNoFindings(t *testing.T) {
	p, _ := sweeper(t, 0)
	none := coredrive.NewBuckets(noSecrets{}, p.st.Drives(), anyBucket{}, p.sw)
	if got := driveChecks(p.drive, none, slog.New(slog.DiscardHandler))(context.Background()); len(got) != 0 {
		t.Errorf("no bucket: %+v", got)
	}
}

type noSecrets struct{}

func (noSecrets) Put(context.Context, string, []byte) error { return errors.New("not here") }
func (noSecrets) Get(context.Context, string) ([]byte, error) {
	return nil, coredrive.ErrNoSecret
}

// aheadStore counts the late as they will be after a while.
type aheadStore struct {
	coredrive.Store
	by time.Duration
}

func (s *aheadStore) DeadSince(ctx context.Context, before int64) (int64, error) {
	return s.Store.DeadSince(ctx, before+int64(s.by.Seconds()))
}
