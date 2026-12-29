package mail

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// twoDomains is mail set up and bootstrapped, receiving for example.net and
// example.org, their zone in memory. The zone begins with one record at
// example.org that AutoPanel did not write.
func twoDomains(t *testing.T) (*Module, *fakeStore, *fakeDNS, State) {
	t.Helper()
	m, st, v, _, _, _ := newTestModule(t)
	state := State{Host: "mail.example.net", CreatedAt: 1, Bootstrapped: 1}
	st.state = &state
	st.domains = []string{"example.net", "example.org"}
	v.m[sealedKey] = []byte(prod(m).Key)
	for _, d := range st.domains {
		if _, err := mem(m).AddDomain(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	zone := newFakeDNS(Record{Name: "example.org", Type: "TXT", Value: "google-site-verification=abc"})
	m.SetDNS(zone)
	return m, st, zone, state
}

// keysOf are the selectors of the DKIM keys the mail server holds for a domain.
func keysOf(t *testing.T, m *Module, domain string) []string {
	t.Helper()
	ctx := context.Background()
	ds, err := mem(m).Domains(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ks, err := mem(m).DKIMKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range ds {
		if d.Name != domain {
			continue
		}
		for _, k := range ks {
			if k.DomainID == d.ID {
				out = append(out, k.Selector)
			}
		}
	}
	slices.Sort(out)
	return out
}

// TestARemovedDomainsRecordsAreWithdrawnByALaterPass: the DNS provider failing
// does not keep a domain from being removed, and does not leave its records
// published for good either. The store names each until it is withdrawn, and
// a pass withdraws what the removal could not: those records and no others.
func TestARemovedDomainsRecordsAreWithdrawnByALaterPass(t *testing.T) {
	m, st, zone, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	if zone.published("example.org") == 0 || zone.published("example.net") == 0 {
		t.Fatal("the first pass published nothing")
	}

	zone.fails(errors.New("the DNS provider is down"))
	if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatalf("a removal while the DNS provider fails: %v; want the domain removed, its records left for a pass", err)
	}
	if ds, _ := st.Domains(ctx); slices.Contains(ds, "example.org") {
		t.Fatal("the domain still receives mail")
	}
	if zone.published("example.org") == 0 {
		t.Fatal("the records went though the provider refused: the test proves nothing")
	}
	about := func(out Sync) bool {
		return slices.ContainsFunc(out.Errors, func(e string) bool { return strings.Contains(e, "example.org") })
	}
	if out := m.syncAll(ctx, state); !about(out) {
		t.Errorf("a pass that could not withdraw a removed domain's records does not say so: %v", out.Errors)
	}

	zone.fails(nil)
	out := m.syncAll(ctx, state)
	if n := zone.published("example.org"); n != 0 {
		t.Fatalf("%d records of a removed domain are published still, a pass after the provider came back", n)
	}
	if about(out) {
		t.Errorf("the pass that withdrew them reports: %v", out.Errors)
	}
	if owners, _ := st.Owners(ctx); slices.Contains(owners, "example.org") {
		t.Error("the store still names records of the removed domain")
	}
	if got := zone.has("TXT", "example.org"); len(got) != 1 || got[0] != "google-site-verification=abc" {
		t.Errorf("the record AutoPanel did not write: %v; want it left", got)
	}
	if zone.published("example.net") == 0 {
		t.Error("the domain that stays lost its records")
	}
}

// TestAPassThatCannotReadTheDomainsWithdrawsNothing: a domain is taken for
// removed only when the store answered which domains are mail's. A pass that
// could not read them must not take every domain's records for a removed
// one's.
func TestAPassThatCannotReadTheDomainsWithdrawsNothing(t *testing.T) {
	m, st, zone, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	net, org := zone.published("example.net"), zone.published("example.org")
	if net == 0 || org == 0 {
		t.Fatal("the first pass published nothing")
	}
	st.mu.Lock()
	st.domainsErr = errors.New("the store is busy")
	st.mu.Unlock()
	out := m.syncAll(ctx, state)
	if zone.published("example.net") != net || zone.published("example.org") != org {
		t.Fatalf("a pass that could not read the domains withdrew records: example.net %d of %d, example.org %d of %d",
			zone.published("example.net"), net, zone.published("example.org"), org)
	}
	if !slices.ContainsFunc(out.Errors, func(e string) bool { return strings.Contains(e, "the store is busy") }) {
		t.Errorf("the pass does not say it could not read the domains: %v", out.Errors)
	}
}

// TestADomainAddedAgainStartsItsKeysAfresh: a removed domain's keys go at the
// mail server and its rows in the store with it, so the domain added again
// gets a new pair, each row a key the server holds. A row left behind would
// stand for a key that is gone, and the domain would never sign.
func TestADomainAddedAgainStartsItsKeysAfresh(t *testing.T) {
	m, st, _, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	selectors := func() []string {
		rows, err := st.DKIM(ctx, "example.org")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Selector)
		}
		return out
	}
	if first := selectors(); len(first) != 2 || !slices.Equal(first, keysOf(t, m, "example.org")) {
		t.Fatalf("the first pair: rows %v, keys %v", first, keysOf(t, m, "example.org"))
	}
	kept := keysOf(t, m, "example.net")

	if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatal(err)
	}
	if rows := selectors(); len(rows) != 0 {
		t.Fatalf("a removed domain's DKIM rows: %v", rows)
	}
	ks, _ := mem(m).DKIMKeys(ctx)
	ds, _ := mem(m).Domains(ctx)
	for _, k := range ks {
		if !slices.ContainsFunc(ds, func(d provider.Domain) bool { return d.ID == k.DomainID }) {
			t.Fatalf("the mail server holds a key of no domain: %+v", k)
		}
	}
	if got := keysOf(t, m, "example.net"); !slices.Equal(got, kept) {
		t.Fatalf("the keys of the domain that stays: %v, were %v", got, kept)
	}

	if _, err := m.domainAdd(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatal(err)
	}
	m.syncAll(ctx, state)
	if again := selectors(); len(again) != 2 || !slices.Equal(again, keysOf(t, m, "example.org")) {
		t.Fatalf("added again: rows %v, keys %v; want a pair, each row a key the server holds", again, keysOf(t, m, "example.org"))
	}
}
