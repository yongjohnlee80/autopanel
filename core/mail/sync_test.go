package mail

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// passFixture is mail set up and signed in, with two domains the mail server
// holds and an empty zone at the DNS provider: what a pass of the loop is
// given (Run).
func passFixture(t *testing.T) (*Module, *fakeStore, *fakeDNS, State) {
	t.Helper()
	m, st, v, _, h, on := newTestModule(t)
	h.definition = []byte("the mail stack")
	on.Store(true)
	state := State{Host: "mail.example.net", CreatedAt: 1, Bootstrapped: 1}
	st.state = &state
	st.domains = []string{"example.net", "example.org"}
	v.m[sealedKey] = []byte(prod(m).Key)
	for _, d := range st.domains {
		if _, err := mem(m).AddDomain(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	zone := newFakeDNS()
	m.SetDNS(zone)
	return m, st, zone, state
}

// underDomain is how many records the zone holds at a domain's name or
// beneath it.
func underDomain(d *fakeDNS, domain string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, r := range d.records {
		if r.Name == domain || strings.HasSuffix(r.Name, "."+domain) {
			n++
		}
	}
	return n
}

// dropped takes a record out of the zone, as someone does at the provider: a
// pass that keeps the domain's records publishes it again.
func dropped(d *fakeDNS, typ, name string) bool {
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

// keysAt are the selectors of the keys the mail server holds for a domain.
func keysAt(t *testing.T, m *Module, domain string) []string {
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
		for _, k := range ks {
			if d.Name == domain && k.DomainID == d.ID {
				out = append(out, k.Selector)
			}
		}
	}
	slices.Sort(out)
	return out
}

func saidOf(out Sync, prefix string) bool {
	return slices.ContainsFunc(out.Errors, func(e string) bool { return strings.HasPrefix(e, prefix) })
}

// TestAPassWhoseRotationFailsLeavesTheDomainsKeysPublished: the rotation of a
// domain's DKIM keys answers the selectors whose records the zone must hold,
// and none when it stops on an error. A pass took that for "the domain has
// no keys" and withdrew the record of every key the domain has, until a pass
// whose rotation went through published them again: until then, mail the
// domain sent could not be verified.
//
// The mail server does not answer for its keys. Then the store cannot name
// the domain's keys either. Then the store cannot say what was published.
// Each pass says what failed, and no key's record is withdrawn. The first
// two still keep the domain's other records, as any pass does: a record
// taken out of the zone meanwhile is published again.
func TestAPassWhoseRotationFailsLeavesTheDomainsKeysPublished(t *testing.T) {
	m, st, zone, state := passFixture(t)
	ctx := context.Background()
	first := m.syncAll(ctx, state)
	sels := keysAt(t, m, "example.org")
	if len(sels) == 0 {
		t.Fatal("the first pass gave the domain no keys")
	}
	keysPublished := func(when string) {
		t.Helper()
		for _, sel := range sels {
			if got := zone.has("TXT", sel+"._domainkey.example.org"); len(got) != 1 {
				t.Fatalf("%s: the record of the key %s is published %d times, want once: mail signed with it cannot be verified", when, sel, len(got))
			}
		}
	}
	keysPublished("after the first pass")
	all := underDomain(zone, "example.org")
	if len(first.DKIM["example.org"]) != len(sels) {
		t.Fatalf("the first pass answers %d keys of the domain, and the mail server holds %d", len(first.DKIM["example.org"]), len(sels))
	}
	mxBack := func(when string) {
		t.Helper()
		if got := zone.has("MX", "example.org"); len(got) != 1 {
			t.Fatalf("%s: the domain's MX, taken out of the zone before the pass, is published %d times: the pass did not keep the domain's records", when, len(got))
		}
		if n := underDomain(zone, "example.org"); n != all {
			t.Fatalf("%s: %d of the domain's records are published, of %d", when, n, all)
		}
	}

	// The mail server does not answer for its keys; the store names them.
	down := errors.New("the mail server does not answer for its keys")
	mem(m).Fail = func(method string) error {
		if method == "DKIMKeys" {
			return down
		}
		return nil
	}
	if !dropped(zone, "MX", "example.org") {
		t.Fatal("the domain has no MX in the zone")
	}
	out := m.syncAll(ctx, state)
	if !saidOf(out, "example.org DKIM") {
		t.Fatalf("the pass did not say the rotation failed: %v", out.Errors)
	}
	keysPublished("after a pass whose rotation failed")
	mxBack("after a pass whose rotation failed")
	if len(out.DKIM["example.org"]) != len(sels) || len(out.Records["example.org"]) == 0 {
		t.Fatalf("a pass whose rotation failed answers %d keys and %d records of the domain", len(out.DKIM["example.org"]), len(out.Records["example.org"]))
	}

	// The store cannot name the domain's keys either.
	st.mu.Lock()
	st.dkimErr = errors.New("the store does not answer for the keys")
	st.mu.Unlock()
	if !dropped(zone, "MX", "example.org") {
		t.Fatal("the domain has no MX in the zone")
	}
	out = m.syncAll(ctx, state)
	if !saidOf(out, "example.org DKIM: ") || !saidOf(out, "example.org DKIM keys: ") {
		t.Fatalf("the pass did not say that the rotation failed and that the keys could not be read: %v", out.Errors)
	}
	keysPublished("after a pass that could not read the domain's keys at all")
	mxBack("after a pass that could not read the domain's keys at all")
	if len(out.Records["example.org"]) == 0 {
		t.Fatal("the pass answers no records for the domain, and it kept them")
	}

	// Nor what AutoPanel published: the domain is left alone, and the pass says so.
	st.mu.Lock()
	st.ownErr = errors.New("the store does not answer for the records")
	st.mu.Unlock()
	if !dropped(zone, "MX", "example.org") {
		t.Fatal("the domain has no MX in the zone")
	}
	out = m.syncAll(ctx, state)
	if !saidOf(out, "example.org DNS: ") {
		t.Fatalf("the pass did not say that the domain's records were not kept: %v", out.Errors)
	}
	keysPublished("after a pass that could read nothing of the domain")
	if n := underDomain(zone, "example.org"); n != all-1 {
		t.Fatalf("a pass that could read nothing of the domain left %d of its records, want the %d it found", n, all-1)
	}

	// And once everything answers again, a pass finds the domain as it should be.
	st.mu.Lock()
	st.dkimErr, st.ownErr = nil, nil
	st.mu.Unlock()
	mem(m).Fail = nil
	out = m.syncAll(ctx, state)
	if saidOf(out, "example.org") {
		t.Fatalf("a pass with everything answering: %v", out.Errors)
	}
	keysPublished("after a pass with everything answering")
	mxBack("after a pass with everything answering")
	if underDomain(zone, "example.net") == 0 {
		t.Fatal("the other domain's records are gone")
	}
}

// TestAZoneAnsweredShortWithdrawsNoKeyOnAFailedRotation: the mail server's
// zone and its keys are two answers. With the keys' answer failing, a zone
// that leaves one key's record out, with no error, said nothing of that key:
// the pass took the store's selectors and still withdrew the record of the
// one the zone did not list. A record AutoPanel published stays while the
// rotation cannot run.
func TestAZoneAnsweredShortWithdrawsNoKeyOnAFailedRotation(t *testing.T) {
	m, _, zone, state := passFixture(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	sels := keysAt(t, m, "example.org")
	if len(sels) < 2 {
		t.Fatalf("the domain has %d keys, want a pair", len(sels))
	}
	short := sels[0] + "._domainkey.example.org"
	mem(m).Fail = func(method string) error {
		if method == "DKIMKeys" {
			return errors.New("the mail server does not answer for its keys")
		}
		return nil
	}
	mem(m).Zone = without(short)
	out := m.syncAll(ctx, state)
	mem(m).Fail, mem(m).Zone = nil, nil
	if !saidOf(out, "example.org DKIM") {
		t.Fatalf("the pass did not say the rotation failed: %v", out.Errors)
	}
	for _, sel := range sels {
		if got := zone.has("TXT", sel+"._domainkey.example.org"); len(got) != 1 {
			t.Fatalf("the record of the key %s is published %d times after a pass whose rotation failed and whose zone left it out: want once", sel, len(got))
		}
	}
}

// without answers a zone with the records of that name left out.
func without(name string) func([]provider.Record) []provider.Record {
	return func(rs []provider.Record) []provider.Record {
		var out []provider.Record
		for _, r := range rs {
			if r.Name != name {
				out = append(out, r)
			}
		}
		return out
	}
}

// TestAKeyIsWithdrawnOnlyWhenARotationThatEndedWellNamesItNoMore: one rule,
// in every pass, failed or not. In one pass whose rotation ends well, one
// key is retired (the mail server and the store hold it no more) and another
// is named by the rotation but left out of the zone the mail server answers.
// The retired key's record is withdrawn. The other's is kept as it was
// published, and the pass says so: a zone that leaves a key out is no word
// that the key is gone.
func TestAKeyIsWithdrawnOnlyWhenARotationThatEndedWellNamesItNoMore(t *testing.T) {
	m, st, zone, state := passFixture(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	sels := keysAt(t, m, "example.org")
	if len(sels) != 2 {
		t.Fatalf("the domain has %d keys, want a pair", len(sels))
	}
	live := sels[0]
	ks, err := mem(m).DKIMKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A key of the pair before, retiring: at the server, its row, and its
	// record published by a pass.
	const retired = "ap202608r"
	domainID := domainIDOf(t, m, "example.org") // by name: both domains hold keys of the same selectors
	pemKey, err := newKey(provider.RSA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mem(m).AddDKIMKey(ctx, domainID, retired, provider.RSA, pemKey); err != nil {
		t.Fatal(err)
	}
	if err := st.PutDKIM(ctx, "example.org", DKIMRow{Selector: retired, Step: stepRetired, Since: m.now().Unix()}); err != nil {
		t.Fatal(err)
	}
	m.syncAll(ctx, state)
	if got := zone.has("TXT", retired+"._domainkey.example.org"); len(got) != 1 {
		t.Fatalf("the retiring key %s's record is published %d times before its end: want once", retired, len(got))
	}
	if ks, err = mem(m).DKIMKeys(ctx); err != nil {
		t.Fatal(err)
	}
	for _, k := range ks { // retired as a rotation that ended well retires a key: at the server, then its row
		if k.Selector == retired {
			if err := mem(m).RemoveDKIMKey(ctx, k.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := st.DeleteDKIM(ctx, "example.org", retired); err != nil {
		t.Fatal(err)
	}
	mem(m).Zone = without(live + "._domainkey.example.org")
	out := m.syncAll(ctx, state)
	mem(m).Zone = nil
	if saidOf(out, "example.org DKIM: the mail server") || !slices.ContainsFunc(out.Errors, func(e string) bool {
		return strings.Contains(e, "example.org DKIM") && strings.Contains(e, live)
	}) {
		t.Fatalf("the pass did not say that the key %s's record was kept: %v", live, out.Errors)
	}
	if got := zone.has("TXT", live+"._domainkey.example.org"); len(got) != 1 {
		t.Fatalf("the record of the key %s, named and left out of the zone, is published %d times: want once", live, len(got))
	}
	if got := zone.has("TXT", retired+"._domainkey.example.org"); len(got) != 0 {
		t.Fatalf("the record of the retired key %s is published %d times: want it withdrawn", retired, len(got))
	}
}

// TestATextRecordAtAKeysNameIsNoKeysRecord: the zone the mail server answers
// may hold, at a key's name, a TXT that is no DKIM key (another program's
// note). keep tells records apart by their kind, so that record could not
// stand for the key's: on a pass whose rotation failed it let the key's own
// record be withdrawn, and AutoPanel published the note as if it were its
// own. The key's record is kept, alone.
func TestATextRecordAtAKeysNameIsNoKeysRecord(t *testing.T) {
	m, _, zone, state := passFixture(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	sels := keysAt(t, m, "example.org")
	name := sels[0] + "._domainkey.example.org"
	before := zone.has("TXT", name)
	if len(before) != 1 {
		t.Fatalf("the key's record is published %d times", len(before))
	}
	mem(m).Fail = func(method string) error {
		if method == "DKIMKeys" {
			return errors.New("the mail server does not answer for its keys")
		}
		return nil
	}
	mem(m).Zone = func(rs []provider.Record) []provider.Record {
		out := make([]provider.Record, 0, len(rs))
		for _, r := range rs {
			if r.Name == name {
				r.Value = "a note another program left here"
			}
			out = append(out, r)
		}
		return out
	}
	m.syncAll(ctx, state)
	mem(m).Fail, mem(m).Zone = nil, nil
	if got := zone.has("TXT", name); len(got) != 1 || got[0] != before[0] {
		t.Fatalf("the zone holds %v at the key's name, want the key's record alone: the note is no key's, and AutoPanel does not publish it", got)
	}
}

// TestAMailHostThatIsAMailDomainIsKeptAsOne: a mail host may be named as one
// of mail's domains (example.org for both). The domain's records and the
// host's are then one owner's. Kept in two calls, the host's wanted only the
// host's address and SPF, and withdrew the domain's MX, DMARC and keys.
func TestAMailHostThatIsAMailDomainIsKeptAsOne(t *testing.T) {
	m, st, zone, _ := passFixture(t)
	ctx := context.Background()
	state := State{Host: "example.org", CreatedAt: 1, Bootstrapped: 1}
	st.mu.Lock()
	st.state = &state
	st.mu.Unlock()
	for range 2 { // and again: a second pass changes nothing
		out := m.syncAll(ctx, state)
		if saidOf(out, "example.org") {
			t.Fatalf("the pass says of example.org: %v", out.Errors)
		}
	}
	if got := zone.has("A", "example.org"); len(got) != 1 {
		t.Fatalf("the host's address at example.org: %v", got)
	}
	if got := zone.has("MX", "example.org"); len(got) != 1 {
		t.Fatalf("the domain's MX at example.org: %v: the host's keep withdrew it", got)
	}
	for _, sel := range keysAt(t, m, "example.org") {
		if got := zone.has("TXT", sel+"._domainkey.example.org"); len(got) != 1 {
			t.Fatalf("the key %s's record: %v", sel, got)
		}
	}
	var spf int
	for _, v := range zone.has("TXT", "example.org") {
		if strings.HasPrefix(v, "v=spf1") {
			spf++
		}
	}
	if spf != 1 {
		t.Fatalf("example.org has %d SPF records, want one", spf)
	}
}

// TestAPassWithdrawsOnlyWhatItIsToldTo: one rule for every owner and every
// record. A pass withdraws a DKIM record whose key a rotation that ended well
// no longer names, and a record of a kind this build no longer publishes;
// nothing else. A record the pass did not give for another reason is kept as
// it was published, and the pass says so in a line of its own, which goes
// when the reason does. Until now an export short of the domain's MX cost the
// domain its MX, and with it its incoming mail.
func TestAPassWithdrawsOnlyWhatItIsToldTo(t *testing.T) {
	type cell struct {
		name string
		cut  func(m *Module, st *fakeStore, h *fakeHost) (undo func())
		typ  string // the record that must stay
		at   string
		said string // the owner a line is said under
	}
	short := func(typ, name string) func(*Module, *fakeStore, *fakeHost) func() {
		return func(m *Module, _ *fakeStore, _ *fakeHost) func() {
			mem(m).Zone = func(rs []provider.Record) []provider.Record {
				var out []provider.Record
				for _, r := range rs {
					if !(r.Type == typ && r.Name == name && (typ != "TXT" || strings.HasPrefix(r.Value, "v=spf1"))) {
						out = append(out, r)
					}
				}
				return out
			}
			return func() { mem(m).Zone = nil }
		}
	}
	for _, c := range []cell{
		{"an export short of the MX", short("MX", "example.org"), "MX", "example.org", "example.org DNS"},
		{"an export short of the SPF", short("TXT", "example.org"), "TXT", "example.org", "example.org DNS"},
		{"the host's address not read", func(_ *Module, _ *fakeStore, h *fakeHost) func() {
			h.ipErr = errors.New("no address")
			return func() { h.ipErr = nil }
		}, "A", "mail.example.net", "mail.example.net DNS"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, st, zone, state := passFixture(t)
			h := m.host.(*fakeHost)
			ctx := context.Background()
			m.syncAll(ctx, state)
			before := zone.has(c.typ, c.at)
			if len(before) == 0 {
				t.Fatalf("no %s at %s after the first pass", c.typ, c.at)
			}
			undo := c.cut(m, st, h)
			out := m.syncAll(ctx, state)
			undo()
			if got := zone.has(c.typ, c.at); !slices.Equal(got, before) {
				t.Fatalf("%s at %s: %v after the pass, %v before: it was to be kept", c.typ, c.at, got, before)
			}
			if !slices.ContainsFunc(out.Errors, func(e string) bool {
				return strings.HasPrefix(e, c.said) && strings.Contains(e, "kept as it was published")
			}) {
				t.Fatalf("the pass did not say the record was kept: %v", out.Errors)
			}
			// The reason gone, the line goes.
			out = m.syncAll(ctx, state)
			if slices.ContainsFunc(out.Errors, func(e string) bool { return strings.Contains(e, "kept as it was published") }) {
				t.Fatalf("a pass with nothing short still says a record was kept: %v", out.Errors)
			}
		})
	}

	t.Run("a kind this build no longer publishes", func(t *testing.T) {
		m, _, zone, state := passFixture(t)
		ctx := context.Background()
		m.syncAll(ctx, state)
		if len(zone.has("MX", "example.org")) == 0 {
			t.Fatal("no MX after the first pass")
		}
		noLongerPublished["MX"] = true
		defer delete(noLongerPublished, "MX")
		mem(m).Zone = without("example.org") // the export no longer lists the kind either
		defer func() { mem(m).Zone = nil }()
		m.syncAll(ctx, state)
		if got := zone.has("MX", "example.org"); len(got) != 0 {
			t.Fatalf("an MX of a kind this build no longer publishes is still published: %v", got)
		}
	})

	t.Run("a merged SPF kept as it was, merged", func(t *testing.T) {
		m, st, _, state := passFixture(t)
		ctx := context.Background()
		zone := newFakeDNS(Record{Name: "example.org", Type: "TXT", Value: "v=spf1 include:_spf.other.example ~all"})
		m.SetDNS(zone)
		m.syncAll(ctx, state)
		if err := m.takeover(ctx, "example.org", state.Host, Record{Name: "example.org", Type: "TXT", Value: "v=spf1 a:" + state.Host + " -all"}); err != nil {
			t.Fatal(err)
		}
		m.syncAll(ctx, state)
		merged := zone.has("TXT", "example.org")
		if len(merged) != 1 || !strings.Contains(merged[0], "include:_spf.other.example") {
			t.Fatalf("the merged SPF: %v", merged)
		}
		undo := short("TXT", "example.org")(m, st, nil)
		m.syncAll(ctx, state)
		undo()
		if got := zone.has("TXT", "example.org"); !slices.Equal(got, merged) {
			t.Fatalf("the merged SPF after an export short of it: %v, want %v", got, merged)
		}
		owned, _ := st.Owned(ctx, "example.org")
		for _, o := range owned {
			if o.Type == "TXT" && o.Name == "example.org" && !o.Merged {
				t.Fatal("the SPF is AutoPanel's own now: it was the owner's, merged")
			}
		}
	})

	t.Run("a kept record changed at the provider is treated as any other", func(t *testing.T) {
		m, _, zone, state := passFixture(t)
		ctx := context.Background()
		m.syncAll(ctx, state)
		if !dropped(zone, "MX", "example.org") {
			t.Fatal("no MX to take away")
		}
		zone.mu.Lock()
		zone.next++
		zone.records["foreign-mx"] = Remote{ID: "foreign-mx", Record: Record{Name: "example.org", Type: "MX", Value: "10 mx.other.example"}}
		zone.mu.Unlock()
		undo := short("MX", "example.org")(m, nil, nil)
		m.syncAll(ctx, state)
		undo()
		if got := zone.has("MX", "example.org"); !slices.Equal(got, []string{"10 mx.other.example"}) {
			t.Fatalf("the MX at example.org: %v; want the foreign one alone, left as it is", got)
		}
	})

	t.Run("the domains not read, with a host that is a domain", func(t *testing.T) {
		m, st, zone, _ := passFixture(t)
		ctx := context.Background()
		state := State{Host: "example.org", CreatedAt: 1, Bootstrapped: 1}
		st.mu.Lock()
		st.state = &state
		st.mu.Unlock()
		m.syncAll(ctx, state)
		mx, keys := zone.has("MX", "example.org"), keysAt(t, m, "example.org")
		st.mu.Lock()
		st.domsErr = errors.New("the store does not answer for the domains")
		st.mu.Unlock()
		out := m.syncAll(ctx, state)
		if !saidOf(out, "the domains") {
			t.Fatalf("the pass did not say the domains could not be read: %v", out.Errors)
		}
		if got := zone.has("MX", "example.org"); !slices.Equal(got, mx) {
			t.Fatalf("the MX at the shared name: %v, want %v", got, mx)
		}
		if got := zone.has("TXT", "example.org"); !slices.Contains(got, "v=spf1 a:example.org -all") || slices.Contains(got, "v=spf1 a -all") {
			t.Fatalf("the SPF at the shared name: %v; want the domain's, unchanged", got)
		}
		for _, sel := range keys {
			if len(zone.has("TXT", sel+"._domainkey.example.org")) != 1 {
				t.Fatalf("the key %s's record is gone", sel)
			}
		}
	})
}

// TestARotationThatStopsHalfWayWithdrawsNothing: a rotation can stop after it
// has made one key of a pair and written its row. The pass then wants the
// record of the key the store names, and publishes it, as the pass after
// would have: nothing the domain had is withdrawn for it.
func TestARotationThatStopsHalfWayWithdrawsNothing(t *testing.T) {
	m, _, zone, state := passFixture(t)
	ctx := context.Background()
	added := 0
	refused := errors.New("the mail server would not take the key")
	mem(m).Fail = func(method string) error {
		if method != "AddDKIMKey" {
			return nil
		}
		if added++; added == 2 { // the second key of the first domain's pair
			return refused
		}
		return nil
	}
	out := m.syncAll(ctx, state)
	mem(m).Fail = nil
	var half string
	for _, d := range []string{"example.net", "example.org"} {
		if saidOf(out, d+" DKIM") {
			half = d
		}
	}
	if half == "" {
		t.Fatalf("no domain's rotation is said to have failed: %v", out.Errors)
	}
	sels := keysAt(t, m, half)
	if len(sels) != 1 {
		t.Fatalf("the mail server holds %d keys of %s, want the one made before the rotation stopped", len(sels), half)
	}
	if got := zone.has("TXT", sels[0]+"._domainkey."+half); len(got) != 1 {
		t.Fatalf("the record of the one key the store names is published %d times, want once", len(got))
	}
	if len(zone.has("MX", half)) != 1 {
		t.Fatalf("the pass whose rotation stopped half way did not keep %s's other records", half)
	}
	if len(out.DKIM[half]) != 1 {
		t.Fatalf("the pass answers %d keys of %s, want the one row", len(out.DKIM[half]), half)
	}
}

// TestWantedKeepsEveryKindItWasNotToldToWithdraw: the rule over every kind
// of record a pass keeps for an owner, with no mail server: what AutoPanel
// published and this pass did not give is kept, but for a key a rotation
// that ended well no longer names, and a kind this build no longer
// publishes. The stand-in mail server lists no SRV and no TLS report record;
// this is where those kinds are held to the rule.
func TestWantedKeepsEveryKindItWasNotToldToWithdraw(t *testing.T) {
	const d = "example.org"
	published := []Record{
		{Name: d, Type: "MX", Value: "10 mail.example.net"},
		{Name: d, Type: "TXT", Value: "v=spf1 a:mail.example.net -all"},
		{Name: "_dmarc." + d, Type: "TXT", Value: "v=DMARC1; p=quarantine"},
		{Name: "_imaps._tcp." + d, Type: "SRV", Value: "0 1 993 mail.example.net"},
		{Name: "_submissions._tcp." + d, Type: "SRV", Value: "0 1 465 mail.example.net"},
		{Name: "_submission._tcp." + d, Type: "SRV", Value: "0 1 587 mail.example.net"},
		{Name: "_smtp._tls." + d, Type: "TXT", Value: "v=TLSRPTv1; rua=mailto:postmaster@" + d},
		{Name: d, Type: "A", Value: "192.0.2.10"},
		{Name: "live._domainkey." + d, Type: "TXT", Value: "v=DKIM1; k=ed25519; p=LIVE"},
		{Name: "gone._domainkey." + d, Type: "TXT", Value: "v=DKIM1; k=rsa; p=GONE"},
	}
	var owned []Owned
	for _, r := range published {
		owned = append(owned, Owned{Record: r, RemoteID: "id-" + r.Name + "-" + r.Type})
	}
	has := func(want []Record, r Record) bool {
		return slices.ContainsFunc(want, func(w Record) bool { return fqdn(w.Name) == fqdn(r.Name) && kind(w) == kind(r) })
	}
	for _, c := range []struct {
		name  string
		named []string
		sure  bool
		zone  []Record
		gone  []string // names of the records withdrawn; every other published one is kept
	}{
		{"nothing given, a rotation that ended well naming the live key", []string{"live"}, true, nil, []string{"gone._domainkey." + d}},
		{"nothing given, a rotation that failed", nil, false, nil, nil},
		{"nothing given, the host's keep (no word on keys)", nil, false, nil, nil},
		{"a note at the live key's name in the zone", []string{"live"}, true,
			[]Record{{Name: "live._domainkey." + d, Type: "TXT", Value: "a note another program left here"}}, []string{"gone._domainkey." + d}},
	} {
		t.Run(c.name, func(t *testing.T) {
			want, kept := wanted(d, nil, c.zone, c.named, c.sure, owned)
			for _, r := range published {
				withdrawn := slices.Contains(c.gone, r.Name)
				if has(want, r) == withdrawn {
					t.Errorf("%s %s: wanted %v, want %v", r.Type, r.Name, has(want, r), !withdrawn)
				}
			}
			if len(kept) != len(published)-len(c.gone) {
				t.Errorf("%d records said kept, want %d", len(kept), len(published)-len(c.gone))
			}
			if slices.ContainsFunc(want, func(w Record) bool { return strings.HasPrefix(w.Value, "a note") }) {
				t.Error("another program's note is wanted as if it were AutoPanel's")
			}
		})
	}
	t.Run("a kind this build no longer publishes", func(t *testing.T) {
		noLongerPublished["SRV"] = true
		defer delete(noLongerPublished, "SRV")
		want, _ := wanted(d, nil, nil, []string{"live", "gone"}, true, owned)
		for _, r := range published {
			if has(want, r) == (r.Type == "SRV") {
				t.Errorf("%s %s: wanted %v", r.Type, r.Name, has(want, r))
			}
		}
	})
}

// spfAt are the SPF records published at name.
func spfAt(zone *fakeDNS, name string) []string {
	var out []string
	for _, v := range zone.has("TXT", name) {
		if strings.HasPrefix(v, "v=spf1") {
			out = append(out, v)
		}
	}
	return out
}

// TestAZoneFileWithTheHostsSPFAtItsDomainsNamePublishesOne: Stalwart's zone
// file lists the mail host's SPF and its domain's, and when the host is the
// domain the two are at one name. Each became the domain's SPF in what the
// pass wanted, and keep published both: two SPF records, which every
// receiver takes for an error.
func TestAZoneFileWithTheHostsSPFAtItsDomainsNamePublishesOne(t *testing.T) {
	m, st, zone, _ := passFixture(t)
	ctx := context.Background()
	state := State{Host: "example.org", CreatedAt: 1, Bootstrapped: 1}
	st.mu.Lock()
	st.state = &state
	st.mu.Unlock()
	mem(m).Zone = func(rs []provider.Record) []provider.Record { // as Stalwart writes it for a host that is a domain
		return append(rs, provider.Record{Name: "example.org", Type: "TXT", Value: "v=spf1 a -all"})
	}
	for range 2 {
		m.syncAll(ctx, state)
	}
	if got := spfAt(zone, "example.org"); !slices.Equal(got, []string{"v=spf1 a:example.org -all"}) {
		t.Fatalf("the SPF records at example.org: %v; want the domain's, once", got)
	}
}

// TestAHostWithNoAddressToGiveHandsItsAOver: the host's address was read and
// there is none to give (no global IPv4, or several). Its A record is left
// where it is, as it is, and AutoPanel no longer keeps it: said once, and an
// edit of it afterwards stands. Carried forward, it was rewritten at every
// pass over any edit.
func TestAHostWithNoAddressToGiveHandsItsAOver(t *testing.T) {
	for _, host := range []string{"mail.example.net", "example.org"} {
		t.Run(host, func(t *testing.T) {
			m, st, zone, _ := passFixture(t)
			ctx := context.Background()
			state := State{Host: host, CreatedAt: 1, Bootstrapped: 1}
			st.mu.Lock()
			st.state = &state
			st.mu.Unlock()
			h := m.host.(*fakeHost)
			m.syncAll(ctx, state)
			if got := zone.has("A", host); len(got) != 1 {
				t.Fatalf("the host's A after the first pass: %v", got)
			}
			h.noIP = true
			out := m.syncAll(ctx, state)
			if !slices.ContainsFunc(out.Errors, func(e string) bool { return strings.Contains(e, "left to the administrator") }) {
				t.Fatalf("the pass did not say the A was left to the administrator: %v", out.Errors)
			}
			if got := zone.has("A", host); len(got) != 1 {
				t.Fatalf("the host's A once handed over: %v; want it left where it is", got)
			}
			zone.mu.Lock()
			for id, r := range zone.records {
				if r.Type == "A" && r.Name == host {
					r.Value = "198.51.100.7" // its owner's edit
					zone.records[id] = r
				}
			}
			zone.mu.Unlock()
			out = m.syncAll(ctx, state)
			if got := zone.has("A", host); !slices.Equal(got, []string{"198.51.100.7"}) {
				t.Fatalf("the host's A after its owner's edit and a pass: %v", got)
			}
			if saidOf(out, host+" DNS") {
				t.Fatalf("a pass after the hand-over still says of the host's records: %v", out.Errors)
			}
		})
	}
}

// TestARemovedDomainOfTheHostsNameLeavesTheHostsOwn: a mail domain that is
// the mail host's name, removed. Its records went, the host's A and SPF with
// them; and when that removal left any behind, every pass after kept them
// under the host's name for good. Now the host keeps its own two and nothing
// else there.
func TestARemovedDomainOfTheHostsNameLeavesTheHostsOwn(t *testing.T) {
	m, st, zone, _ := passFixture(t)
	ctx := context.Background()
	state := State{Host: "example.org", CreatedAt: 1, Bootstrapped: 1}
	st.mu.Lock()
	st.state = &state
	st.mu.Unlock()
	m.syncAll(ctx, state)
	keys := keysAt(t, m, "example.org")
	if len(zone.has("MX", "example.org")) != 1 || len(keys) == 0 {
		t.Fatal("the domain's records were not published")
	}
	if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		if got := zone.has("A", "example.org"); len(got) != 1 {
			t.Fatalf("%s: the host's A: %v", when, got)
		}
		if got := spfAt(zone, "example.org"); !slices.Equal(got, []string{"v=spf1 a -all"}) {
			t.Fatalf("%s: the SPF at the host's name: %v; want the host's own", when, got)
		}
		if got := zone.has("MX", "example.org"); len(got) != 0 {
			t.Fatalf("%s: the removed domain's MX: %v", when, got)
		}
		if got := zone.has("TXT", "_dmarc.example.org"); len(got) != 0 {
			t.Fatalf("%s: the removed domain's DMARC: %v", when, got)
		}
		for _, sel := range keys {
			if got := zone.has("TXT", sel+"._domainkey.example.org"); len(got) != 0 {
				t.Fatalf("%s: the removed domain's key %s: %v", when, sel, got)
			}
		}
	}
	check("after the removal")
	// A record of the domain's the removal left behind (its DNS did not answer):
	// the next pass withdraws it.
	id, err := zone.Create(ctx, "z", Record{Name: "example.org", Type: "MX", Value: "10 example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutOwned(ctx, "example.org", Owned{Record: Record{Name: "example.org", Type: "MX", Value: "10 example.org"}, RemoteID: id}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		m.syncAll(ctx, state)
	}
	check("after two passes")
}

// TestAPairLeftHalfMadeIsMadeWhole: a rotation that stops between the two
// keys of a pair (the mail server refuses the second) leaves one key in
// flight. A new pair is made only when none is in flight, so no later pass
// made the missing one, and the domain signed with the one algorithm until
// the next rotation, 90 days on. The next pass makes the missing key.
func TestAPairLeftHalfMadeIsMadeWhole(t *testing.T) {
	m, _, _, state := passFixture(t)
	ctx := context.Background()
	added := 0
	mem(m).Fail = func(method string) error {
		if method != "AddDKIMKey" {
			return nil
		}
		if added++; added == 2 { // the second key of the first domain's pair
			return errors.New("the mail server would not take the key")
		}
		return nil
	}
	m.syncAll(ctx, state)
	mem(m).Fail = nil
	half := ""
	for _, d := range []string{"example.net", "example.org"} {
		if len(keysAt(t, m, d)) == 1 {
			half = d
		}
	}
	if half == "" {
		t.Fatal("no domain was left with half a pair")
	}
	out := m.syncAll(ctx, state)
	if saidOf(out, half+" DKIM") {
		t.Fatalf("the pass after says of %s's keys: %v", half, out.Errors)
	}
	sels := keysAt(t, m, half)
	letters := map[string]bool{}
	for _, sel := range sels {
		letters[algorithmOf(sel)] = true
	}
	if len(sels) != 2 || !letters["e"] || !letters["r"] {
		t.Fatalf("%s's keys after the pass: %v; want one of each algorithm", half, sels)
	}
}

// TestAKeyTheStoreDidNotNoteIsNoNameToTakeAgain: the mail server took a key,
// and the store did not write its row. The next pass made the pair afresh
// and asked for that key's selector again, as the taken selectors were read
// from the rows alone: a second key of one name, which a mail server may
// refuse at every pass. The selectors the server holds are taken too.
func TestAKeyTheStoreDidNotNoteIsNoNameToTakeAgain(t *testing.T) {
	m, st, _, state := passFixture(t)
	ctx := context.Background()
	refused := false
	st.mu.Lock()
	st.putHook = func(_ string, r DKIMRow) error { // the first key's row after its intent
		if r.Step == stepCreated && !refused {
			refused = true
			return errors.New("the store does not answer")
		}
		return nil
	}
	st.mu.Unlock()
	m.syncAll(ctx, state) // the first domain's first key: made at the server, its row still the intent
	out := m.syncAll(ctx, state)
	for _, d := range []string{"example.net", "example.org"} {
		if saidOf(out, d+" DKIM") {
			t.Fatalf("the pass after says of %s's keys: %v", d, out.Errors)
		}
		sels := keysAt(t, m, d)
		seen := map[string]bool{}
		for _, sel := range sels {
			if seen[sel] {
				t.Fatalf("%s holds two keys named %s: %v", d, sel, sels)
			}
			seen[sel] = true
		}
		if len(sels) != 2 {
			t.Fatalf("%s holds the keys %v: want one pair, the key the store did not note among them", d, sels)
		}
	}
}

// TestAStoreThatKeepsRefusingAKeysRowGrowsNoKeys: the mail server takes each
// key and the store refuses its row, pass after pass. Each pass made a key
// afresh under a new name, as the one before had no row: the server's keys
// grew by one a pass. The key it holds is taken as the rotation's, and once
// the store takes rows the pair is made whole from it.
func TestAStoreThatKeepsRefusingAKeysRowGrowsNoKeys(t *testing.T) {
	m, st, _, state := passFixture(t)
	ctx := context.Background()
	st.mu.Lock()
	st.putHook = func(_ string, r DKIMRow) error { // every row after a key's intent
		if r.Step == stepCreated {
			return errors.New("the store does not answer")
		}
		return nil
	}
	st.mu.Unlock()
	for pass := 1; pass <= 5; pass++ {
		m.syncAll(ctx, state)
		for _, d := range []string{"example.net", "example.org"} {
			if sels := keysAt(t, m, d); len(sels) != 1 {
				t.Fatalf("after pass %d with the store refusing, %s holds the keys %v: want the one first made", pass, d, sels)
			}
		}
	}
	first := keysAt(t, m, "example.net")[0]
	st.mu.Lock()
	st.putHook = nil
	st.mu.Unlock()
	out := m.syncAll(ctx, state)
	for _, d := range []string{"example.net", "example.org"} {
		if saidOf(out, d+" DKIM") {
			t.Fatalf("the pass once the store answers says of %s's keys: %v", d, out.Errors)
		}
		sels := keysAt(t, m, d)
		rows, err := st.DKIM(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		letters := map[string]bool{}
		for _, sel := range sels {
			letters[algorithmOf(sel)] = true
		}
		if len(sels) != 2 || !letters["e"] || !letters["r"] || len(rows) != 2 {
			t.Fatalf("%s once the store answers: keys %v, rows %+v; want one pair, each with its row", d, sels, rows)
		}
	}
	if !slices.Contains(keysAt(t, m, "example.net"), first) {
		t.Fatalf("the key the server took first, %s, was not the pair's", first)
	}
}

// TestAKeyMadeByHandIsNeverTheRotations: a pending key at the server under a
// name of AutoPanel's form, with no intent of AutoPanel's for it, is someone
// else's. The rotation makes its pair under other names and never makes that
// key sign, retires it or publishes its record.
func TestAKeyMadeByHandIsNeverTheRotations(t *testing.T) {
	m, st, _, state := passFixture(t)
	ctx := context.Background()
	byHand := selectorFor(m.now(), "e", nil)
	pemKey, err := newKey(provider.Ed25519)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mem(m).AddDKIMKey(ctx, domainIDOf(t, m, "example.net"), byHand, provider.Ed25519, pemKey); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		m.syncAll(ctx, state)
	}
	if stage := mem(m).Stages()[byHand]; stage != provider.Pending {
		t.Fatalf("the key made by hand, %s, is %s", byHand, stage)
	}
	rows, err := st.DKIM(ctx, "example.net")
	if err != nil {
		t.Fatal(err)
	}
	letters := map[string]bool{}
	for _, r := range rows {
		if r.Selector == byHand {
			t.Fatalf("the key made by hand has a row of the rotation's: %+v", r)
		}
		letters[algorithmOf(r.Selector)] = true
	}
	if len(rows) != 2 || !letters["e"] || !letters["r"] {
		t.Fatalf("the rotation's keys beside the one made by hand: %+v", rows)
	}
}

// TestAnIntentsNameHeldAsAnotherAlgorithmIsNotTaken: the server holds the
// name of a key AutoPanel meant to make, as another algorithm. It is not
// taken for the key meant: the pass says so, names it, and makes it no
// part of a pair.
func TestAnIntentsNameHeldAsAnotherAlgorithmIsNotTaken(t *testing.T) {
	m, st, _, state := passFixture(t)
	ctx := context.Background()
	sel := selectorFor(m.now(), "e", nil)
	if err := st.PutDKIM(ctx, "example.net", DKIMRow{Selector: sel, Step: stepIntended, Since: m.now().Unix()}); err != nil {
		t.Fatal(err)
	}
	pemKey, err := newKey(provider.RSA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mem(m).AddDKIMKey(ctx, domainIDOf(t, m, "example.net"), sel, provider.RSA, pemKey); err != nil {
		t.Fatal(err)
	}
	out := m.syncAll(ctx, state)
	if !slices.ContainsFunc(out.Errors, func(e string) bool { return strings.Contains(e, "example.net DKIM") && strings.Contains(e, sel) }) {
		t.Fatalf("the pass did not say that %s is held as another algorithm: %v", sel, out.Errors)
	}
	if stage := mem(m).Stages()[sel]; stage != provider.Pending {
		t.Fatalf("the key of another algorithm, %s, is %s", sel, stage)
	}
	rows, err := st.DKIM(ctx, "example.net")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Selector == sel && r.Step != stepIntended {
			t.Fatalf("the key of another algorithm was taken: %+v", r)
		}
	}
}

// TestARemovalWhoseStateCannotBeReadKeepsTheHostsRecords: whether the domain
// removed is the mail host's name is read before anything is removed. A read
// after the removal that failed took the domain for no host's, and withdrew
// the host's A and SPF with the domain's records.
func TestARemovalWhoseStateCannotBeReadKeepsTheHostsRecords(t *testing.T) {
	setup := func(t *testing.T) (*Module, *fakeStore, *fakeDNS) {
		m, st, zone, _ := passFixture(t)
		state := State{Host: "example.org", CreatedAt: 1, Bootstrapped: 1}
		st.mu.Lock()
		st.state = &state
		st.mu.Unlock()
		m.syncAll(context.Background(), state)
		return m, st, zone
	}
	hostKept := func(t *testing.T, zone *fakeDNS) {
		t.Helper()
		if got := zone.has("A", "example.org"); len(got) != 1 {
			t.Fatalf("the host's A: %v", got)
		}
		if got := spfAt(zone, "example.org"); len(got) != 1 {
			t.Fatalf("the SPF at the host's name: %v", got)
		}
	}
	t.Run("every read after the removal fails", func(t *testing.T) {
		m, st, zone := setup(t)
		st.mu.Lock()
		st.stateErr = func() error {
			if st.removed {
				return errors.New("the store does not answer")
			}
			return nil
		}
		st.mu.Unlock()
		if _, err := m.domainRemove(context.Background(), Name{Name: "example.org"}); err != nil {
			t.Fatal(err)
		}
		hostKept(t, zone)
		if got := zone.has("MX", "example.org"); len(got) != 0 {
			t.Fatalf("the removed domain's MX: %v", got)
		}
	})
	t.Run("the read before the removal fails once", func(t *testing.T) {
		m, st, zone := setup(t)
		mx := zone.has("MX", "example.org")
		reads := 0
		st.mu.Lock()
		st.stateErr = func() error { // the first read is ready's; the second is the removal's own
			if reads++; reads == 2 {
				return errors.New("the store does not answer")
			}
			return nil
		}
		st.mu.Unlock()
		ctx := context.Background()
		if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err == nil {
			t.Fatal("a removal whose state could not be read went on")
		}
		hostKept(t, zone)
		if got := zone.has("MX", "example.org"); !slices.Equal(got, mx) {
			t.Fatalf("the domain's MX after a refused removal: %v, want %v", got, mx)
		}
		if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
			t.Fatalf("the removal asked again: %v", err)
		}
		hostKept(t, zone)
		if got := zone.has("MX", "example.org"); len(got) != 0 {
			t.Fatalf("the removed domain's MX: %v", got)
		}
	})
}

// TestWhatAnOlderVersionWithdrewIsPublishedAgain: v0.2.19 could withdraw a
// domain's records that were in use, and forget that they were AutoPanel's.
// The first pass of this version publishes each of them again.
func TestWhatAnOlderVersionWithdrewIsPublishedAgain(t *testing.T) {
	m, st, zone, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	m.syncAll(ctx, state) // the keys' records too
	// The zone as whole records, sorted: two may share a name and a type.
	published := func() []string {
		zone.mu.Lock()
		defer zone.mu.Unlock()
		var out []string
		for _, r := range zone.records {
			out = append(out, r.Type+" "+r.Name+" "+r.Value)
		}
		slices.Sort(out)
		return out
	}
	before := published()

	// Its records gone at the provider, by the ids AutoPanel knew them by, and
	// the rows with them.
	const domain, theirs = "example.org", "TXT example.org google-site-verification=abc"
	rows, err := st.Owned(ctx, domain)
	if err != nil {
		t.Fatal(err)
	}
	var withdrawn []string
	for _, r := range rows {
		zone.mu.Lock()
		at, ok := zone.records[r.RemoteID]
		delete(zone.records, r.RemoteID)
		zone.mu.Unlock()
		if !ok || r.Merged {
			t.Fatalf("%s %s is not a record of its own at the provider", r.Type, r.Name)
		}
		withdrawn = append(withdrawn, at.Type+" "+at.Name+" "+at.Value)
		if err := st.DeleteOwned(ctx, domain, r.Name, r.Type, r.RemoteID); err != nil {
			t.Fatal(err)
		}
	}
	keys := keysOf(t, m, domain)
	for _, want := range []string{"MX " + domain + " ", "TXT " + domain + " v=spf1 ", "TXT _dmarc." + domain + " ",
		"TXT " + keys[0] + "._domainkey." + domain + " ", "TXT " + keys[1] + "._domainkey." + domain + " "} {
		if !slices.ContainsFunc(withdrawn, func(r string) bool { return strings.HasPrefix(r, want) }) {
			t.Fatalf("no %q was withdrawn: the test did not make its state: %v", want, withdrawn)
		}
	}
	if left := published(); len(left) != len(before)-len(withdrawn) || !slices.Contains(left, theirs) {
		t.Fatalf("after the withdrawal the zone holds %v", left)
	}

	m.syncAll(ctx, state)
	if after := published(); !slices.Equal(after, before) {
		t.Errorf("after the pass the zone holds\n%s\nwant\n%s", strings.Join(after, "\n"), strings.Join(before, "\n"))
	}
	// Published by one pass, they read "ok" from the next, which finds them.
	views := m.syncAll(ctx, state).Records[domain]
	for _, want := range withdrawn {
		at := slices.IndexFunc(views, func(v RecordView) bool { return v.Type+" "+v.Name+" "+v.Value == want })
		if at < 0 {
			t.Errorf("the next pass does not answer %q", want)
		} else if views[at].State != "ok" {
			t.Errorf("%q is %q at the next pass", want, views[at].State)
		}
	}
}
