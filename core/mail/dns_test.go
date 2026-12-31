package mail

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	"github.com/yongjohnlee80/autopanel/core/mail/provider/memory"
)

// zoneText is the zone file Stalwart v1.1 wrote for a new manual domain with
// one Ed25519 and one RSA key, names replaced with example ones.
const zoneText = `ap202611e._domainkey.example.net. IN TXT "v=DKIM1; k=ed25519; h=sha256; p=ngDxdFbJhp/xG2VDhZWD902hEYEKfkS7KrpJ7od6Uk4="
ap202611r._domainkey.example.net. IN TXT (
    "v=DKIM1; k=rsa; h=sha256; p=MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAqT/k+6O5UOJPw0QEkDaSI0dEjXfMN0pkQDGBhIWmDT09QlfnpkYpvxTGZ2natMD4um6VMPlFZvqYHbvaNQCGsOIjCsViGPk6LYOZ2mGJYoKG6SSKSlf7DV97QtZ2XDdcIfTez/PdJE7SSVY2nyOhWhChyIjQSTI1XAWyNLyK56BGuHSW9dkTU2E"
    "XAn1p3pki11U3UfvGw9cdQrwFn2H6ADfWGIODwl/UgrGO3QfvGFFWQeZDKqVJWe2xV4z6uqMMDKkjHULlwsbQd5hl0X6fuOoyysdQenm0tA8Ga9P556afDY8xi71lyxl0lYHuNS5a/lSnsTW0UvOW4xsAtPC2JwIDAQAB"
)
mail.example.net. IN TXT "v=spf1 a -all"
example.net. IN TXT "v=spf1 mx -all"
example.net. IN MX 10 mail.example.net.
_dmarc.example.net. IN TXT "v=DMARC1; p=reject; rua=mailto:postmaster@example.net"
_caldavs._tcp.example.net. IN SRV 0 1 443 mail.example.net.
_imaps._tcp.example.net. IN SRV 0 1 993 mail.example.net.
_jmap._tcp.example.net. IN SRV 0 1 443 mail.example.net.
_pop3s._tcp.example.net. IN SRV 0 1 995 mail.example.net.
_submissions._tcp.example.net. IN SRV 0 1 465 mail.example.net.
mta-sts.example.net. IN CNAME mail.example.net.
_mta-sts.example.net. IN TXT "v=STSv1; id=5056112494975757486"
_smtp._tls.example.net. IN TXT "v=TLSRPTv1; rua=mailto:postmaster@example.net"
autoconfig.example.net. IN CNAME mail.example.net.
`

func TestServedIsWhatThisHostServes(t *testing.T) {
	got := served(testZone(zoneText), "example.net", "mail.example.net", "quarantine")
	var names []string
	for _, r := range got {
		names = append(names, r.Type+" "+r.Name+" "+r.Value)
	}
	want := []string{
		"TXT _dmarc.example.net v=DMARC1; p=quarantine; rua=mailto:postmaster@example.net",
		"SRV _imaps._tcp.example.net 0 1 993 mail.example.net",
		"TXT _smtp._tls.example.net v=TLSRPTv1; rua=mailto:postmaster@example.net",
		"SRV _submission._tcp.example.net 0 1 587 mail.example.net",
		"SRV _submissions._tcp.example.net 0 1 465 mail.example.net",
		"MX example.net 10 mail.example.net",
		"TXT example.net v=spf1 a:mail.example.net -all",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("served:\n%s\nwant:\n%s", strings.Join(names, "\n"), strings.Join(want, "\n"))
	}
	for _, r := range got {
		if strings.Contains(r.Name, "_domainkey") {
			t.Fatal("DKIM never comes from the zone file's own list (M1)")
		}
	}
	if d := dkimFromZone(testZone(zoneText), "example.net", []string{"ap202611e"}); len(d) != 1 || !strings.Contains(d[0].Value, "k=ed25519") {
		t.Fatalf("a named selector's record: %+v", d)
	}
}

func TestMergeSPF(t *testing.T) {
	for in, want := range map[string]string{
		"v=spf1 include:_spf.example.org ~all": "v=spf1 include:_spf.example.org a:mail.example.net ~all",
		"v=spf1 mx -all":                       "v=spf1 mx a:mail.example.net -all",
		"v=spf1 a:mail.example.net -all":       "v=spf1 a:mail.example.net -all",
		"v=spf1 ip4:192.0.2.1":                 "v=spf1 ip4:192.0.2.1 a:mail.example.net",
	} {
		got, err := mergeSPF(in, "mail.example.net")
		if err != nil || got != want {
			t.Errorf("mergeSPF(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	ten := "v=spf1"
	for i := 0; i < 10; i++ {
		ten += fmt.Sprintf(" include:s%d.example.org", i)
	}
	if _, err := mergeSPF(ten+" -all", "mail.example.net"); err == nil {
		t.Error("a merge past 10 lookups should be refused")
	}
	if _, err := mergeSPF("not spf", "mail.example.net"); err == nil {
		t.Error("only an SPF record merges")
	}
}

// fakeDNS is a zone in memory.
type fakeDNS struct {
	mu        sync.Mutex
	records   map[string]Remote
	next      int
	creates   int
	deleteErr error  // what Delete answers, when set: the provider failing
	failAt    string // when set, Delete fails only for records at this domain's name or beneath it
	failName  string // when set, Delete fails only for the records of exactly this name

	// A barrier: the first Zone asked for holdAt waits for release, after
	// closing held. A test stops a pass there, between two of its steps.
	holdAt  string
	held    chan struct{}
	release chan struct{}
	holdOne sync.Once

	// A second barrier: the next Create waits for letMake, after closing
	// making. A test stops a pass there, with a record it is about to publish.
	making  chan struct{}
	letMake chan struct{}
	// A third, the same for the next Update: a test stops a takeover there.
	changing  chan struct{}
	letChange chan struct{}
	// And a fourth for the next Delete: a test stops a withdrawal there, after
	// it read the rows and before it forgets any.
	deleting  chan struct{}
	letDelete chan struct{}

	// No token: Zone answers ErrNoDNS, as the provider's client does with none
	// sealed. tokenFor, when above 0, is how many Zones are answered first.
	tokenless bool
	tokenFor  int
	lostAt    string // when set, Zone fails for this owner: its zone is out of the token's reach
	lost      error
}

func newFakeDNS(rs ...Record) *fakeDNS {
	d := &fakeDNS{records: map[string]Remote{}}
	for _, r := range rs {
		d.next++
		id := fmt.Sprintf("foreign%d", d.next)
		d.records[id] = Remote{ID: id, Record: r}
	}
	return d
}
func (d *fakeDNS) Zone(_ context.Context, owner string) (string, error) {
	d.mu.Lock()
	at, held, release := d.holdAt, d.held, d.release
	tokenless := d.tokenless
	if tokenless && d.tokenFor > 0 {
		d.tokenFor--
		tokenless = false
	}
	lostAt, lost := d.lostAt, d.lost
	d.mu.Unlock()
	if tokenless {
		return "", ErrNoDNS
	}
	if lostAt != "" && owner == lostAt {
		return "", lost
	}
	if at != "" && owner == at {
		d.holdOne.Do(func() {
			close(held)
			<-release
		})
	}
	return "z", nil
}

// holdsAt arms the barrier: the first Zone asked for owner waits. It answers
// what is closed when a caller is waiting there, and what lets it go on.
func (d *fakeDNS) holdsAt(owner string) (held <-chan struct{}, release func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.holdAt, d.held, d.release = owner, make(chan struct{}), make(chan struct{})
	rel := d.release
	return d.held, func() { close(rel) }
}
func (d *fakeDNS) Records(context.Context, string) ([]Remote, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []Remote
	for _, r := range d.records {
		out = append(out, r)
	}
	return out, nil
}
func (d *fakeDNS) Create(_ context.Context, _ string, r Record) (string, error) {
	d.mu.Lock()
	making, let := d.making, d.letMake
	d.making, d.letMake = nil, nil
	d.mu.Unlock()
	if making != nil { // the barrier of holdsCreate: this one record waits, half made
		close(making)
		<-let
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.next++
	d.creates++
	id := fmt.Sprintf("r%d", d.next)
	d.records[id] = Remote{ID: id, Record: r}
	return id, nil
}
func (d *fakeDNS) Update(_ context.Context, _ string, id string, r Record) error {
	d.mu.Lock()
	changing, let := d.changing, d.letChange
	d.changing, d.letChange = nil, nil
	d.mu.Unlock()
	if changing != nil { // the barrier of holdsUpdate: this one change waits, not yet made
		close(changing)
		<-let
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.records[id] = Remote{ID: id, Record: r}
	return nil
}
func (d *fakeDNS) Delete(_ context.Context, _ string, id string) error {
	d.mu.Lock()
	deleting, let := d.deleting, d.letDelete
	d.deleting, d.letDelete = nil, nil
	d.mu.Unlock()
	if deleting != nil { // the barrier of holdsDelete: this one deletion waits, not yet made
		close(deleting)
		<-let
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.records[id]
	switch {
	case d.deleteErr == nil:
	case d.failName != "":
		if r.Name == d.failName {
			return d.deleteErr
		}
	case d.failAt == "" || r.Name == d.failAt || strings.HasSuffix(r.Name, "."+d.failAt):
		return d.deleteErr
	}
	delete(d.records, id)
	return nil
}

// holdsCreate arms the second barrier: the next record to be made waits. It
// answers a channel closed once a Create is waiting, and what lets it go on.
// Like the two after it, what lets it go on may be called twice: a test
// defers it, so that a test that fails early leaves nothing waiting here.
func (d *fakeDNS) holdsCreate() (making <-chan struct{}, release func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.making, d.letMake = make(chan struct{}), make(chan struct{})
	let := d.letMake
	return d.making, sync.OnceFunc(func() { close(let) })
}

// holdsUpdate arms the third barrier: the next record to be changed waits.
func (d *fakeDNS) holdsUpdate() (changing <-chan struct{}, release func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.changing, d.letChange = make(chan struct{}), make(chan struct{})
	let := d.letChange
	return d.changing, sync.OnceFunc(func() { close(let) })
}

// holdsDelete arms the fourth barrier: the next record to be deleted waits.
func (d *fakeDNS) holdsDelete() (deleting <-chan struct{}, release func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deleting, d.letDelete = make(chan struct{}), make(chan struct{})
	let := d.letDelete
	return d.deleting, sync.OnceFunc(func() { close(let) })
}

// made is how many records were made in the zone so far.
func (d *fakeDNS) made() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.creates
}

// forgets takes a record out of the zone, as someone does at the provider:
// the next pass finds it gone and publishes it again.
func (d *fakeDNS) forgets(typ, name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	gone := false
	for id, r := range d.records {
		if r.Type == typ && r.Name == name {
			delete(d.records, id)
			gone = true
		}
	}
	return gone
}

// changed edits a record of the zone in place, as someone does at the
// provider: the record keeps its id, and holds another value.
func (d *fakeDNS) changed(typ, name, value string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, r := range d.records {
		if r.Type == typ && r.Name == name {
			r.Value = value
			d.records[id] = r
			return true
		}
	}
	return false
}

// fails makes every Delete answer err, until it is nil again.
func (d *fakeDNS) fails(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deleteErr, d.failAt, d.failName = err, "", ""
}

// failsFor makes Delete answer err for the records of one name alone.
func (d *fakeDNS) failsFor(name string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deleteErr, d.failAt, d.failName = err, "", name
}

// failsAt makes Delete answer err for one domain's records alone.
func (d *fakeDNS) failsAt(domain string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deleteErr, d.failAt, d.failName = err, domain, ""
}

// noToken takes the token away, or gives it back.
func (d *fakeDNS) noToken(gone bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tokenless, d.tokenFor = gone, 0
}

// noTokenAfter takes the token away once n more Zones have been answered.
func (d *fakeDNS) noTokenAfter(n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tokenless, d.tokenFor = true, n
}

// losesZone makes Zone answer err for one owner: the token does not reach
// its zone.
func (d *fakeDNS) losesZone(owner string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lostAt, d.lost = owner, err
}

// published counts the records AutoPanel made (not the ones the zone began
// with) at a domain's name or beneath it.
func (d *fakeDNS) published(domain string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for id, r := range d.records {
		if strings.HasPrefix(id, "r") && (r.Name == domain || strings.HasSuffix(r.Name, "."+domain)) {
			n++
		}
	}
	return n
}
func (d *fakeDNS) has(typ, name string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, r := range d.records {
		if r.Type == typ && r.Name == name {
			out = append(out, r.Value)
		}
	}
	slices.Sort(out)
	return out
}

func states(vs []RecordView) map[string]string {
	out := map[string]string{}
	for _, v := range vs {
		out[v.Type+" "+v.Name] = v.State
	}
	return out
}

func TestKeepPublishesThenHolds(t *testing.T) {
	m, _, _, _, _, _ := newTestModule(t)
	ctx := context.Background()
	d := newFakeDNS(Record{Name: "example.net", Type: "TXT", Value: "google-site-verification=abc"})
	m.SetDNS(d)
	want := served(testZone(zoneText), "example.net", "mail.example.net", "quarantine")
	vs, err := m.keep(ctx, "example.net", want)
	if err != nil || d.creates != len(want) {
		t.Fatalf("first pass: %d created of %d, %v", d.creates, len(want), err)
	}
	for k, s := range states(vs) {
		if s != "publishing" {
			t.Errorf("%s: %s, want publishing", k, s)
		}
	}
	vs, _ = m.keep(ctx, "example.net", want)
	for k, s := range states(vs) {
		if s != "ok" {
			t.Errorf("second pass %s: %s, want ok", k, s)
		}
	}
	if d.creates != len(want) {
		t.Fatal("a second pass created records again")
	}
	if got := d.has("TXT", "example.net"); len(got) != 2 {
		t.Fatalf("the verification TXT beside the SPF is untouched: %v", got)
	}
	// A wanted record that changes is updated in place; one no longer wanted goes.
	want2 := slices.Clone(want)
	for i := range want2 {
		if want2[i].Name == "_dmarc.example.net" {
			want2[i].Value = "v=DMARC1; p=reject; rua=mailto:postmaster@example.net"
		}
	}
	want2 = slices.DeleteFunc(want2, func(r Record) bool { return r.Name == "_smtp._tls.example.net" })
	if _, err := m.keep(ctx, "example.net", want2); err != nil {
		t.Fatal(err)
	}
	if got := d.has("TXT", "_dmarc.example.net"); len(got) != 1 || !strings.Contains(got[0], "p=reject") {
		t.Fatalf("DMARC updated in place: %v", got)
	}
	if got := d.has("TXT", "_smtp._tls.example.net"); len(got) != 0 {
		t.Fatalf("a record no longer wanted is deleted: %v", got)
	}
	// Removing the domain removes AutoPanel's records, and only them.
	if _, err := m.keep(ctx, "example.net", nil); err != nil {
		t.Fatal(err)
	}
	if left, _ := d.Records(ctx, "z"); len(left) != 1 || left[0].Value != "google-site-verification=abc" {
		t.Fatalf("after removal: %+v", left)
	}
}

func TestKeepNeverBesideAForeignRecord(t *testing.T) {
	m, _, _, _, _, _ := newTestModule(t)
	ctx := context.Background()
	d := newFakeDNS(
		Record{Name: "example.net", Type: "MX", Value: "10 mx.other.example"},
		Record{Name: "_dmarc.example.net", Type: "TXT", Value: "v=DMARC1; p=none"},
		Record{Name: "example.net", Type: "TXT", Value: "v=spf1 include:_spf.other.example ~all"},
	)
	m.SetDNS(d)
	want := served(testZone(zoneText), "example.net", "mail.example.net", "quarantine")
	vs, err := m.keep(ctx, "example.net", want)
	if err != nil {
		t.Fatal(err)
	}
	st := states(vs)
	for _, k := range []string{"MX example.net", "TXT _dmarc.example.net", "TXT example.net"} {
		if st[k] != "different" {
			t.Errorf("%s: %s, want different", k, st[k])
		}
	}
	if got := d.has("MX", "example.net"); len(got) != 1 {
		t.Fatalf("no MX added beside another provider's (H2): %v", got)
	}
	if got := d.has("TXT", "_dmarc.example.net"); len(got) != 1 {
		t.Fatalf("no second DMARC record (H2): %v", got)
	}
	// Taking over: SPF merges, DMARC is replaced.
	if err := m.takeover(ctx, "example.net", "mail.example.net", Record{Name: "example.net", Type: "TXT", Value: "v=spf1 a:mail.example.net -all"}); err != nil {
		t.Fatal(err)
	}
	if err := m.takeover(ctx, "example.net", "mail.example.net", Record{Name: "_dmarc.example.net", Type: "TXT", Value: "v=DMARC1; p=quarantine"}); err != nil {
		t.Fatal(err)
	}
	vs, _ = m.keep(ctx, "example.net", want)
	st = states(vs)
	if st["TXT example.net"] != "ok" || st["TXT _dmarc.example.net"] != "publishing" || st["MX example.net"] != "different" {
		t.Fatalf("after taking SPF and DMARC over: %v", st)
	}
	if got := d.has("TXT", "example.net"); len(got) != 1 || got[0] != "v=spf1 include:_spf.other.example a:mail.example.net ~all" {
		t.Fatalf("the merged SPF: %v", got)
	}
	vs, _ = m.keep(ctx, "example.net", want) // a merged SPF stays merged
	if states(vs)["TXT example.net"] != "ok" {
		t.Fatal("a merged SPF was rewritten")
	}
}

func TestKeepWithoutDNSIsManual(t *testing.T) {
	m, _, _, _, _, _ := newTestModule(t)
	vs, err := m.keep(context.Background(), "example.net", served(testZone(zoneText), "example.net", "mail.example.net", ""))
	if err != ErrNoDNS {
		t.Fatalf("err = %v", err)
	}
	for _, v := range vs {
		if v.State != "manual" || v.Why == "" {
			t.Fatalf("%+v: want manual, with why", v)
		}
	}
}

func TestDKIMRotation(t *testing.T) {
	m, st, _, _, h, _ := newTestModule(t)
	ctx := context.Background()
	fake := memory.New()
	c := fake
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	h.txt = map[string][]string{}

	// The server's records list a DKIM record for each key.
	zoneFor := func() []Record {
		var z []Record
		for sel := range fake.Stages() {
			z = append(z, Record{Name: sel + "._domainkey.example.net", Type: "TXT", Value: "v=DKIM1; k=x; p=KEY" + sel})
		}
		return z
	}

	sels, err := m.rotate(ctx, c, "example.net", "b", nil)
	if err != nil || len(sels) != 2 || !slices.Equal(sels, []string{"ap202611e", "ap202611r"}) {
		t.Fatalf("the first pair: %v, %v", sels, err)
	}
	for sel, stage := range fake.Stages() {
		if stage != "pending" {
			t.Fatalf("%s is %s before its record resolves; want pending (M1)", sel, stage)
		}
	}
	rows, _ := st.DKIM(ctx, "example.net")
	if rows[0].Step != stepPublished {
		t.Fatalf("after its first pass a new key is published: %+v", rows)
	}

	// Settled, but not resolving: still pending.
	now = now.Add(settleBefore + time.Minute)
	if _, err := m.rotate(ctx, c, "example.net", "b", zoneFor()); err != nil {
		t.Fatal(err)
	}
	if fake.Stages()["ap202611e"] != "pending" {
		t.Fatal("a key switched before its record resolved")
	}
	// Resolving: both switch to signing.
	for _, sel := range []string{"ap202611e", "ap202611r"} {
		h.txt[sel+"._domainkey.example.net"] = []string{"v=DKIM1; k=x; p=KEY" + sel}
	}
	if _, err := m.rotate(ctx, c, "example.net", "b", zoneFor()); err != nil {
		t.Fatal(err)
	}
	if s := fake.Stages(); s["ap202611e"] != "active" || s["ap202611r"] != "active" {
		t.Fatalf("after resolving: %v", s)
	}

	// 90 days on: a new pair, and once it resolves the old one retires.
	now = now.Add(rotateAfter + time.Hour)
	if _, err := m.rotate(ctx, c, "example.net", "b", zoneFor()); err != nil {
		t.Fatal(err)
	}
	if len(fake.Stages()) != 4 {
		t.Fatalf("a second pair after 90 days: %v", fake.Stages())
	}
	for sel := range fake.Stages() {
		h.txt[sel+"._domainkey.example.net"] = []string{"v=DKIM1; k=x; p=KEY" + sel}
	}
	now = now.Add(settleBefore + time.Minute)
	if _, err := m.rotate(ctx, c, "example.net", "b", zoneFor()); err != nil {
		t.Fatal(err)
	}
	s := fake.Stages()
	second := "ap" + now.Format("200601") + "e"
	if s["ap202611e"] != "retiring" || s[second] != "active" {
		t.Fatalf("after the second pair resolved: %v", s)
	}
	// Retired keys stay published a week, then go.
	sels, _ = m.rotate(ctx, c, "example.net", "b", zoneFor())
	if len(sels) != 4 {
		t.Fatalf("retired keys are still published: %v", sels)
	}
	now = now.Add(retireAfter + time.Hour)
	sels, _ = m.rotate(ctx, c, "example.net", "b", zoneFor())
	if len(sels) != 2 || len(fake.Stages()) != 2 {
		t.Fatalf("after a week the old pair is gone: %v, %v", sels, fake.Stages())
	}
}

// fakeCerts hands out a certificate it makes.
type fakeCerts struct {
	cert  *tls.Certificate
	asked int
}

func (f *fakeCerts) For(context.Context, string) (*tls.Certificate, error) {
	f.asked++
	return f.cert, nil
}

func selfSigned(t *testing.T, host string, notAfter time.Time) *tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: host},
		DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

func parsePEMLeaf(p string) *x509.Certificate {
	b, _ := pem.Decode([]byte(p))
	if b == nil {
		return nil
	}
	c, _ := x509.ParseCertificate(b.Bytes)
	return c
}

func TestTheCertificateIsHandedOver(t *testing.T) {
	m, _, _, stacks, _, _ := newTestModule(t)
	ctx := context.Background()
	c := memory.New()
	held := func() int { cs, _ := c.Certificates(ctx); return len(cs) }
	first := selfSigned(t, "mail.example.net", time.Now().Add(60*24*time.Hour).Truncate(time.Second))
	certs := &fakeCerts{cert: first}
	m.SetCerts(certs)
	stacks.since = time.Now().Unix()

	state, err := m.syncCertificate(ctx, c, "mail.example.net")
	if err != nil || !strings.HasPrefix(state, "ok until") || stacks.restarts != 1 || held() != 1 {
		t.Fatalf("the first: %q, %v; restarts %d, certificates %d", state, err, stacks.restarts, held())
	}
	// The same certificate: nothing to do.
	if _, err := m.syncCertificate(ctx, c, "mail.example.net"); err != nil || stacks.restarts != 1 || held() != 1 {
		t.Fatalf("an unchanged certificate: restarts %d, certificates %d, %v", stacks.restarts, held(), err)
	}
	// A renewal updates in place, with no restart.
	certs.cert = selfSigned(t, "mail.example.net", time.Now().Add(90*24*time.Hour).Truncate(time.Second))
	if _, err := m.syncCertificate(ctx, c, "mail.example.net"); err != nil || stacks.restarts != 1 || held() != 1 {
		t.Fatalf("a renewal: restarts %d, certificates %d, %v", stacks.restarts, held(), err)
	}
}

// TestAKeyMadeLateSettlesBeforeItsPairSigns: a key published alone (a pair
// left half made) has its mate made passes later. The pair switches only
// once the mate's own record has settled, not when the first key's has.
func TestAKeyMadeLateSettlesBeforeItsPairSigns(t *testing.T) {
	m, st, _, _, h, _ := newTestModule(t)
	ctx := context.Background()
	fake := memory.New()
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	h.txt = map[string][]string{}
	pemKey, err := newKey(provider.Ed25519)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fake.AddDKIMKey(ctx, "b", "ap202611e", provider.Ed25519, pemKey); err != nil {
		t.Fatal(err)
	}
	long := now.Add(-24 * time.Hour).Unix()
	if err := st.PutDKIM(ctx, "example.net", DKIMRow{Selector: "ap202611e", Step: stepPublished, Since: long}); err != nil {
		t.Fatal(err)
	}
	zoneFor := func() []Record {
		var z []Record
		for sel := range fake.Stages() {
			z = append(z, Record{Name: sel + "._domainkey.example.net", Type: "TXT", Value: "v=DKIM1; k=x; p=KEY" + sel})
			h.txt[sel+"._domainkey.example.net"] = []string{"v=DKIM1; k=x; p=KEY" + sel}
		}
		return z
	}
	sels, err := m.rotate(ctx, fake, "example.net", "b", zoneFor())
	if err != nil || len(sels) != 2 {
		t.Fatalf("the pair made whole: %v, %v", sels, err)
	}
	now = now.Add(time.Minute) // the mate's record resolves, and has not settled
	if _, err := m.rotate(ctx, fake, "example.net", "b", zoneFor()); err != nil {
		t.Fatal(err)
	}
	for sel, stage := range fake.Stages() {
		if stage != "pending" {
			t.Fatalf("%s is %s a minute after its mate was made; want pending", sel, stage)
		}
	}
	now = now.Add(settleBefore)
	if _, err := m.rotate(ctx, fake, "example.net", "b", zoneFor()); err != nil {
		t.Fatal(err)
	}
	for sel, stage := range fake.Stages() {
		if stage != "active" {
			t.Fatalf("%s is %s once both have settled: %v", sel, stage, fake.Stages())
		}
	}
}

// TestASwitchThatStopsHalfWayEndsWithAWholePair: the store refuses the
// second key's write as signing, in the pass that switches a new pair in.
// The old pair is retiring and the first new key signs, while the second's
// row still says published. The next pass made that one key the pair and
// retired its mate, which had just begun to sign: the domain signed with one
// algorithm until the next rotation. Now the pass makes the lacking key
// again, and the pair it makes is the one that signs.
func TestASwitchThatStopsHalfWayEndsWithAWholePair(t *testing.T) {
	m, st, _, _, h, _ := newTestModule(t)
	ctx := context.Background()
	fake := memory.New()
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	h.txt = map[string][]string{}
	zoneFor := func() []Record {
		var z []Record
		for sel := range fake.Stages() {
			z = append(z, Record{Name: sel + "._domainkey.example.net", Type: "TXT", Value: "v=DKIM1; k=x; p=KEY" + sel})
			h.txt[sel+"._domainkey.example.net"] = []string{"v=DKIM1; k=x; p=KEY" + sel}
		}
		return z
	}
	pass := func() ([]string, error) { return m.rotate(ctx, fake, "example.net", "b", zoneFor()) }
	for _, step := range []time.Duration{0, settleBefore + time.Minute, rotateAfter + time.Hour, settleBefore + time.Minute} {
		now = now.Add(step)
		if step == settleBefore+time.Minute && len(fake.Stages()) == 4 { // the second pair's switch
			signing := 0
			st.mu.Lock()
			st.putHook = func(_ string, r DKIMRow) error {
				if r.Step == stepSigning {
					if signing++; signing == 2 {
						return errors.New("the store does not answer")
					}
				}
				return nil
			}
			st.mu.Unlock()
		}
		if _, err := pass(); err != nil && len(fake.Stages()) != 4 {
			t.Fatal(err)
		}
	}
	st.mu.Lock()
	st.putHook = nil
	st.mu.Unlock()
	for range 3 { // the pass after, its key settled, and one more
		now = now.Add(settleBefore + time.Minute)
		if _, err := pass(); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := st.DKIM(ctx, "example.net")
	if err != nil {
		t.Fatal(err)
	}
	letters := map[string]int{}
	for _, r := range rows {
		if r.Step == stepSigning {
			letters[algorithmOf(r.Selector)]++
			if fake.Stages()[r.Selector] != "active" {
				t.Fatalf("%s is signing in the store and %s at the server", r.Selector, fake.Stages()[r.Selector])
			}
		}
	}
	if letters["e"] != 1 || letters["r"] != 1 {
		t.Fatalf("the keys signing after a switch that stopped half way: %+v; want one of each algorithm", rows)
	}
}
