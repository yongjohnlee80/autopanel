package mail

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// twoDomains is mail set up and bootstrapped, receiving for example.net and
// example.org, their zone in memory. The zone begins with one record at
// example.org that AutoPanel did not write.
func twoDomains(t *testing.T) (*Module, *fakeStore, *fakeDNS, State) {
	t.Helper()
	m, st, zone, state, _, _ := twoDomainsUp(t)
	return m, st, zone, state
}

// twoDomainsUp is twoDomains with what a removal of mail takes down first: the
// stack's definition on the host, and the gate's mail streams.
func twoDomainsUp(t *testing.T) (*Module, *fakeStore, *fakeDNS, State, *fakeHost, *atomic.Bool) {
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
	zone := newFakeDNS(Record{Name: "example.org", Type: "TXT", Value: "google-site-verification=abc"})
	m.SetDNS(zone)
	return m, st, zone, state, h, on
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

// TestOneRecordTheProviderKeepsDoesNotKeepTheOthersPublished: a removed
// domain's records are withdrawn one by one, and one the provider will not
// delete does not stop the rest. They go at once, the removal's pass says
// which it could not delete, and the store names that one alone until it
// goes too.
func TestOneRecordTheProviderKeepsDoesNotKeepTheOthersPublished(t *testing.T) {
	m, st, zone, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	if n := zone.published("example.org"); n < 3 {
		t.Fatalf("the first pass published %d records of the domain; this needs three or more", n)
	}
	const stuck = "_dmarc.example.org"
	if got := zone.has("TXT", stuck); len(got) != 1 {
		t.Fatalf("the record the provider is to keep: %v; want the domain's one DMARC record", got)
	}
	zone.failsFor(stuck, errors.New("the provider refuses this record"))
	if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatalf("a removal while the provider keeps one record: %v; want the domain removed", err)
	}
	left := func() []string {
		t.Helper()
		owned, err := st.Owned(ctx, "example.org")
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, o := range owned {
			names = append(names, o.Type+" "+o.Name)
		}
		return names
	}
	if n := zone.published("example.org"); n != 1 {
		t.Fatalf("%d records of the removed domain are published after its removal; want the one the provider kept", n)
	}
	if got := left(); len(got) != 1 || got[0] != "TXT "+stuck {
		t.Fatalf("the store names %v; want the one record that was not deleted", got)
	}
	out := m.syncAll(ctx, state)
	if !slices.ContainsFunc(out.Errors, func(e string) bool { return strings.Contains(e, "TXT "+stuck) }) {
		t.Errorf("a pass that could not delete it does not name it: %v", out.Errors)
	}

	zone.fails(nil)
	m.syncAll(ctx, state)
	if n := zone.published("example.org"); n != 0 {
		t.Fatalf("%d records of the removed domain are published once the provider deletes again", n)
	}
	if got := left(); len(got) != 0 {
		t.Fatalf("the store still names %v", got)
	}
	if zone.published("example.net") == 0 {
		t.Error("the domain that stays lost its records")
	}
}

// TestARecordChangedSinceItWasPublishedIsLeft: a removed domain's records are
// withdrawn when there is a token to withdraw them with, which may be long
// after the removal. Meanwhile the domain may have gone to another mail
// provider, by its MX being edited in place: the DNS provider keeps the
// record's id. That record is someone's now. A pass withdraws the records that
// still hold what AutoPanel published, leaves that one as it is, forgets it,
// and says so once. Before, it was deleted by its id whatever it held.
func TestARecordChangedSinceItWasPublishedIsLeft(t *testing.T) {
	m, st, zone, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	zone.noToken(true) // the token cleared: the removal withdraws nothing
	if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatal(err)
	}
	before := zone.published("example.org")
	if before < 3 {
		t.Fatalf("%d records of the removed domain are left to withdraw; this needs three or more", before)
	}
	const elsewhere = "10 mx.another-provider.example"
	if !zone.changed("MX", "example.org", elsewhere) {
		t.Fatal("the removed domain has no MX to edit")
	}
	about := func(out Sync) []string {
		var lines []string
		for _, e := range out.Errors {
			if strings.Contains(e, "example.org") {
				lines = append(lines, e)
			}
		}
		return lines
	}

	zone.noToken(false) // months later, a token again
	out := m.syncAll(ctx, state)
	if got := zone.has("MX", "example.org"); len(got) != 1 || got[0] != elsewhere {
		t.Fatalf("the MX someone pointed elsewhere: %v; want it left as it is", got)
	}
	if n := zone.published("example.org"); n != 1 {
		t.Fatalf("%d records of the removed domain are in the zone; want the one that was changed, and the rest withdrawn", n)
	}
	if owners, _ := st.Owners(ctx); slices.Contains(owners, "example.org") {
		t.Error("the store still names records of the removed domain: the changed one is to be forgotten")
	}
	if lines := about(out); len(lines) != 1 || !strings.Contains(lines[0], "MX example.org") || !strings.Contains(lines[0], "changed since") {
		t.Errorf("the pass that left it says: %v; want one line that names the record and says it was changed since", lines)
	}
	if lines := about(m.syncAll(ctx, state)); len(lines) != 0 {
		t.Errorf("the pass after says it again: %v", lines)
	}
	if zone.published("example.net") == 0 {
		t.Error("the domain that stays lost its records")
	}
}

// TestRemovingMailAnswersTheRecordsThatWereChangedSince: removing mail drops
// every row that names a record, so a record it leaves because it was changed
// since is in its answer, as it is now: with leave_records and without.
func TestRemovingMailAnswersTheRecordsThatWereChangedSince(t *testing.T) {
	for _, leave := range []bool{false, true} {
		m, st, zone, state, _, _ := twoDomainsUp(t)
		ctx := context.Background()
		m.syncAll(ctx, state)
		const elsewhere = "10 mx.another-provider.example"
		if !zone.changed("MX", "example.net", elsewhere) {
			t.Fatal("the domain has no MX to edit")
		}
		out, err := m.remove(ctx, RemoveAsk{LeaveRecords: leave})
		if err != nil {
			t.Fatalf("leave_records %v: removing mail: %v", leave, err)
		}
		if len(out.Left) != 1 || out.Left[0].Type != "MX" || out.Left[0].Name != "example.net" || out.Left[0].Value != elsewhere {
			t.Errorf("leave_records %v: left %+v; want the one record that was changed, as it is now", leave, out.Left)
		}
		if got := zone.has("MX", "example.net"); len(got) != 1 || got[0] != elsewhere {
			t.Errorf("leave_records %v: the changed MX: %v; want it left as it is", leave, got)
		}
		if n := zone.published("example.net") + zone.published("example.org"); n != 1 {
			t.Errorf("leave_records %v: %d records are in the zone; want the changed one alone", leave, n)
		}
		if _, ok, _ := st.State(ctx); ok {
			t.Errorf("leave_records %v: mail's record is left", leave)
		}
	}
}

// TestAPassDoesNotPublishForMailThatIsRemoved: a pass reads what is mail's
// when it begins, and a removal of mail withdraws every record and then
// forgets them all. A pass that reached an owner's records between the two
// published them again, and the removal forgot them: records left published
// with nothing that names them.
//
// The pass is held as it publishes a record: one of the mail host's, and one
// of a domain's, which are two calls in the pass. A removal asked then waits
// for the pass to be through with that owner, and withdraws what it
// published. And a pass that begins after the removal, with the state it read
// before, publishes nothing: mail is gone.
func TestAPassDoesNotPublishForMailThatIsRemoved(t *testing.T) {
	for _, held := range []struct{ what, typ, name string }{
		{"the mail host's address", "A", "mail.example.net"},
		{"a domain's MX", "MX", "example.org"},
	} {
		t.Run(held.what, func(t *testing.T) {
			m, st, zone, state, _, on := twoDomainsUp(t)
			ctx := context.Background()
			m.syncAll(ctx, state)
			all := func() int {
				return zone.published("example.net") + zone.published("example.org") // the mail host is under example.net
			}
			if all() == 0 {
				t.Fatal("the first pass published nothing")
			}
			if !zone.forgets(held.typ, held.name) {
				t.Fatalf("there is no %s record of %s for a pass to publish again", held.typ, held.name)
			}

			making, release := zone.holdsCreate()
			defer release()
			passed := make(chan Sync, 1)
			go func() { passed <- m.syncAll(ctx, state) }()
			select {
			case <-making:
			case <-time.After(10 * time.Second):
				t.Fatalf("the pass never came to publish %s again", held.what)
			}
			removed := make(chan error, 1)
			go func() {
				_, err := m.remove(ctx, RemoveAsk{})
				removed <- err
			}()
			select {
			case err := <-removed:
				t.Fatalf("mail was removed while a pass was publishing %s (%v): the record it is making would outlive mail", held.what, err)
			case <-time.After(300 * time.Millisecond):
			}
			if !on.Load() {
				t.Fatal("the removal took mail's streams down while it waited for the pass: it is to wait before it takes anything down")
			}
			release()
			select {
			case <-passed:
			case <-time.After(10 * time.Second):
				t.Fatal("the pass never ended")
			}
			select {
			case err := <-removed:
				if err != nil {
					t.Fatalf("removing mail, once the pass was through: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the removal never ended")
			}
			if _, ok, _ := st.State(ctx); ok {
				t.Fatal("mail's record is left")
			}
			if n := all(); n != 0 {
				t.Fatalf("%d records are published after mail was removed beside a pass", n)
			}

			// A pass that read the state before the removal and reaches the records after it.
			m.syncAll(ctx, state)
			if n := all(); n != 0 {
				t.Fatalf("a pass after the removal published %d records for mail that is gone", n)
			}

		})
	}
}

// TestAPassIsForTheMailItBeganFor: a pass that is under way while mail is
// removed and set up again is the old mail's, and publishes nothing under
// the new one. It is known by a count of mail's removals, not by what the
// new mail looks like: here the new mail has the same host and was made in
// the same second, which a time in seconds and a name cannot tell apart.
//
// The pass is held between two owners, under no lock, as it asks for the
// host's address. Mail is removed and set up again meanwhile.
func TestAPassIsForTheMailItBeganFor(t *testing.T) {
	m, st, zone, state, h, _ := twoDomainsUp(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	all := func() int { return zone.published("example.net") + zone.published("example.org") }
	if all() == 0 {
		t.Fatal("the first pass published nothing")
	}

	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h.onIP = func() {
		once.Do(func() {
			close(reached)
			<-release
		})
	}
	let := sync.OnceFunc(func() { close(release) })
	defer let()
	passed := make(chan Sync, 1)
	go func() { passed <- m.syncAll(ctx, state) }()
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never came to the mail host's address")
	}
	if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
		t.Fatalf("removing mail beside a pass that holds no lock: %v", err)
	}
	if n := all(); n != 0 {
		t.Fatalf("%d records are published after mail was removed", n)
	}
	// Set up again, as mail.setup and its first sign-in leave it: the same host, the same second.
	if err := m.vault.Put(ctx, sealedKey, []byte(prod(m).Key)); err != nil {
		t.Fatal(err)
	}
	again := State{Host: state.Host, CreatedAt: state.CreatedAt, Bootstrapped: 1}
	st.mu.Lock()
	st.state, st.domains = &again, []string{"example.net", "example.org"}
	st.mu.Unlock()
	let()
	select {
	case <-passed:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never ended")
	}
	if n := all(); n != 0 {
		t.Fatalf("a pass of the mail before published %d records under the mail set up since", n)
	}
	m.syncAll(ctx, again)
	if all() == 0 {
		t.Fatal("a pass of the mail set up since published nothing")
	}
}

// TestTheLoopsPassIsForTheMailItRead: the loop reads mail's state, and a
// pass of that state follows. Mail removed and set up again in between, on
// another host, is another mail. The loop read the count of removals apart
// from the state, and the pass read it again as it began: a pass of the old
// state then carried the new mail's count, and published the old host's
// records, and the old host in the new domains' SPF.
//
// The loop is held after it read the state, as it asks the vault for the
// sealed key. Mail is removed and set up again on mail2.example.net, and
// what the held pass did is read before any other pass runs.
func TestTheLoopsPassIsForTheMailItRead(t *testing.T) {
	m, st, zone, state, _, _ := twoDomainsUp(t)
	v := m.vault.(*fakeVault)
	reached, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool // the loop's own read only: the removal reads the vault too, and must not wait here
	v.mu.Lock()
	v.onGet = func(name string) {
		if name != sealedKey || !first.CompareAndSwap(false, true) {
			return
		}
		close(reached)
		<-release
	}
	v.mu.Unlock()
	let := sync.OnceFunc(func() { close(release) })
	defer let()
	// One pass only: the next would be the new mail's, and would withdraw what
	// the held pass left (withdrawRemoved). What is looked at is the held one.
	defer func(d time.Duration) { tick = d }(tick)
	tick = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		_ = m.Run(ctx)
		close(ended)
	}()
	defer func() { // on every way out: the held read let go first, then the loop ended and joined
		let()
		cancel()
		<-ended
	}()
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the loop never came to its pass")
	}
	if _, err := m.remove(context.Background(), RemoveAsk{}); err != nil {
		t.Fatalf("removing mail while the loop is between its read and its pass: %v", err)
	}
	again := State{Host: "mail2.example.net", CreatedAt: state.CreatedAt + 1, Bootstrapped: 1}
	st.mu.Lock()
	st.state, st.domains = &again, []string{"example.net", "example.org"}
	st.mu.Unlock()
	if err := v.Put(context.Background(), sealedKey, []byte(prod(m).Key)); err != nil {
		t.Fatal(err)
	}
	let()
	for deadline := time.Now().Add(5 * time.Second); m.lastSync().At == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the held pass never ended")
		}
	}
	cancel()
	<-ended
	if got := zone.has("A", state.Host); len(got) != 0 {
		t.Fatalf("the old host's address is published again (%v): a pass of the mail before published under the mail after", got)
	}
	for _, d := range []string{"example.net", "example.org"} {
		for _, v := range zone.has("TXT", d) {
			if strings.Contains(v, state.Host) {
				t.Fatalf("%s's SPF names the old host: %q", d, v)
			}
		}
	}
}

// TestARemovalGivenUpWhileItWaitsTakesNothingDown: a removal of mail waits for
// a pass that is publishing, before it takes anything down, and that wait
// cannot be given up. When whoever asked has gone by the time the pass is
// through, the removal ends there: mail is as it was, and asking again
// removes it.
func TestARemovalGivenUpWhileItWaitsTakesNothingDown(t *testing.T) {
	m, st, zone, state, _, on := twoDomainsUp(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	if !zone.forgets("A", state.Host) {
		t.Fatal("the mail host has no address record for a pass to publish again")
	}
	making, release := zone.holdsCreate()
	defer release()
	passed := make(chan Sync, 1)
	go func() { passed <- m.syncAll(ctx, state) }()
	select {
	case <-making:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never came to publish the mail host's address again")
	}
	asked, gone := context.WithCancel(ctx)
	defer gone()
	removed := make(chan error, 1)
	go func() {
		_, err := m.remove(asked, RemoveAsk{})
		removed <- err
	}()
	select {
	case err := <-removed:
		t.Fatalf("the removal did not wait for the pass (%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	gone()
	release()
	select {
	case <-passed:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never ended")
	}
	select {
	case err := <-removed:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a removal whose asker went while it waited: %v, want %v", err, context.Canceled)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the removal never ended")
	}
	if _, ok, _ := st.State(ctx); !ok {
		t.Fatal("mail was removed for someone who had gone")
	}
	if !on.Load() {
		t.Fatal("mail's streams were taken down by a removal that was given up")
	}
	if len(zone.has("A", state.Host)) != 1 {
		t.Fatal("the mail host's address is not published: the pass that was waited for made it")
	}
	if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
		t.Fatalf("asking again: %v", err)
	}
	if n := zone.published("example.net") + zone.published("example.org"); n != 0 {
		t.Fatalf("%d records are published after mail was removed", n)
	}
}

// TestAPassThatPublishesForADomainRemovedMeanwhileIsUndone: the removal of
// one domain is not ordered with a pass's publishing, as the removal of mail
// is (keepIfOurs), and need not be. What a pass publishes is named in the
// store whether its domain is still mail's or not, and mail goes on: a pass
// finds the records' owner no domain of mail's and withdraws them: the pass
// that published them, when it comes to that step after, or the next. The
// pass is held as it makes a record of the domain's, and the domain is
// removed meanwhile: here the whole removal runs before the record is made.
// The other order, with the record made inside the removal's withdrawal, is
// TestARowIsForgottenOnlyWhileItNamesTheRecordWithdrawn.
func TestAPassThatPublishesForADomainRemovedMeanwhileIsUndone(t *testing.T) {
	m, st, zone, state, _, _ := twoDomainsUp(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	if !zone.forgets("MX", "example.org") {
		t.Fatal("the domain has no MX record for a pass to publish again")
	}

	before := zone.made()
	making, release := zone.holdsCreate()
	defer release()
	passed := make(chan Sync, 1)
	go func() { passed <- m.syncAll(ctx, state) }()
	select {
	case <-making:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never came to publish the domain's record again")
	}
	gone := make(chan error, 1)
	go func() {
		_, err := m.domainRemove(ctx, Name{Name: "example.org"})
		gone <- err
	}()
	select {
	case err := <-gone:
		if err != nil {
			t.Fatalf("removing the domain while a pass publishes for it: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the domain's removal waited for the pass: it is not to")
	}
	if n := zone.published("example.org"); n != 0 {
		t.Fatalf("the removal left %d of the domain's records published", n)
	}
	release()
	select {
	case <-passed:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never ended")
	}
	if ds, _ := st.Domains(ctx); slices.Contains(ds, "example.org") {
		t.Fatal("the domain is still mail's")
	}
	if zone.made() == before {
		t.Fatal("the pass made no record after the domain's removal: this test shows nothing")
	}

	m.syncAll(ctx, state)
	if n := zone.published("example.org"); n != 0 {
		t.Fatalf("%d records of the removed domain are published after the pass that followed", n)
	}
	if owners, _ := st.Owners(ctx); slices.Contains(owners, "example.org") {
		t.Fatal("the store still names records of the removed domain")
	}
	if got := zone.has("TXT", "example.org"); len(got) != 1 || got[0] != "google-site-verification=abc" {
		t.Errorf("the record AutoPanel did not write: %v; want it left", got)
	}
	if zone.published("example.net") == 0 {
		t.Fatal("the other domain's records are gone too")
	}
}

// TestATakeoverWritesNothingForMailThatIsRemoved: a takeover is the other
// writer of records besides a pass. It adds AutoPanel to an SPF record that
// was there, and notes that it did. A removal of mail that ran beside it
// dropped mail's rows first, and the note was written after: a row for mail
// that is not set up. The merged record itself is left either way, as a
// removal leaves every record AutoPanel only added to.
//
// The takeover is held as it changes the record. A removal asked then waits
// for it, and forgets its note with the rest; a takeover after it is refused.
func TestATakeoverWritesNothingForMailThatIsRemoved(t *testing.T) {
	m, st, _, state, _, _ := twoDomainsUp(t)
	ctx := context.Background()
	zone := newFakeDNS(Record{Name: "example.org", Type: "TXT", Value: "v=spf1 include:_spf.other.example ~all"})
	m.SetDNS(zone)
	m.syncAll(ctx, state) // which finds the owner's SPF record in the place of AutoPanel's
	ask := TakeoverAsk{Domain: "example.org", Name: "example.org", Type: "TXT"}

	changing, release := zone.holdsUpdate()
	defer release()
	taken := make(chan error, 1)
	go func() {
		_, err := m.recordsTakeover(ctx, ask)
		taken <- err
	}()
	select {
	case <-changing:
	case err := <-taken:
		t.Fatalf("the takeover ended before it changed a record (%v)", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the takeover never came to change the record")
	}
	removed := make(chan error, 1)
	go func() {
		_, err := m.remove(ctx, RemoveAsk{})
		removed <- err
	}()
	select {
	case err := <-removed:
		t.Fatalf("mail was removed while a takeover was writing (%v): its note would be written for mail that is gone", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	for what, ended := range map[string]chan error{"the takeover": taken, "the removal": removed} {
		select {
		case err := <-ended:
			if err != nil {
				t.Fatalf("%s, once it could go on: %v", what, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s never ended", what)
		}
	}
	if _, ok, _ := st.State(ctx); ok {
		t.Fatal("mail's record is left")
	}
	if owners, _ := st.Owners(ctx); len(owners) != 0 {
		t.Fatalf("the store names records of %v after mail was removed", owners)
	}
	if got := zone.has("TXT", "example.org"); len(got) != 1 || !strings.Contains(got[0], "include:_spf.other.example") {
		t.Fatalf("the owner's SPF record: %v; want it there, with what the owner wrote", got)
	}
	if _, err := m.recordsTakeover(ctx, ask); !errors.Is(err, ErrNotSetUp) {
		t.Fatalf("a takeover after mail was removed: %v, want %v", err, ErrNotSetUp)
	}
}

// TestARowIsForgottenOnlyWhileItNamesTheRecordWithdrawn: a withdrawal reads
// the rows that name an owner's records, then asks the provider to delete
// each, then forgets its row. A pass may publish between the reading and the
// forgetting: a record that was gone at the provider is made again, and its
// new id written into the same row. The withdrawal then deleted the old id,
// which was gone already, and forgot the row by its name: the new record
// stayed published with nothing that names it, and no later pass or removal
// of mail found it.
//
// A domain's removal is held at its first deletion, after it read the rows. A
// pass that was held as it made the domain's MX again is let go, and writes
// the new id into the row. The removal then goes on.
func TestARowIsForgottenOnlyWhileItNamesTheRecordWithdrawn(t *testing.T) {
	m, st, zone, state, _, _ := twoDomainsUp(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	if !zone.forgets("MX", "example.org") {
		t.Fatal("the domain has no MX record for a pass to publish again")
	}

	making, letMake := zone.holdsCreate()
	defer letMake()
	passed := make(chan Sync, 1)
	go func() { passed <- m.syncAll(ctx, state) }()
	select {
	case <-making:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never came to publish the domain's record again")
	}
	deleting, letDelete := zone.holdsDelete()
	defer letDelete()
	gone := make(chan error, 1)
	go func() {
		_, err := m.domainRemove(ctx, Name{Name: "example.org"})
		gone <- err
	}()
	select {
	case <-deleting:
	case err := <-gone:
		t.Fatalf("the domain's removal ended before it deleted a record (%v)", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the domain's removal never came to delete a record")
	}
	before := zone.made()
	letMake()
	select {
	case <-passed:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never ended")
	}
	if zone.made() == before {
		t.Fatal("the pass made no record inside the removal's withdrawal: this test shows nothing")
	}
	letDelete()
	select {
	case err := <-gone:
		if err != nil {
			t.Fatalf("removing the domain: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the domain's removal never ended")
	}
	if ds, _ := st.Domains(ctx); slices.Contains(ds, "example.org") {
		t.Fatal("the domain is still mail's")
	}

	m.syncAll(ctx, state)
	if n := zone.published("example.org"); n != 0 {
		t.Fatalf("%d records of the removed domain are published after the pass that followed: the row that named the one made meanwhile was forgotten", n)
	}
	if owners, _ := st.Owners(ctx); slices.Contains(owners, "example.org") {
		t.Fatal("the store still names records of the removed domain")
	}
}

// TestADomainIsNotAddedToMailThatIsRemoved: adding a domain waits for a pass
// that is withdrawing what the same domain's removal left, and it had looked
// whether mail is set up before that wait. A whole removal of mail could run
// in it: the domain's row was then written after the drop, for mail that is
// not set up, and a later setup that named that domain first failed on it.
//
// A pass is held as it deletes a record the domain's removal left. The domain
// is added again, which waits for the pass, and mail is removed meanwhile.
func TestADomainIsNotAddedToMailThatIsRemoved(t *testing.T) {
	m, st, zone, state, _, _ := twoDomainsUp(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	zone.fails(errors.New("the DNS provider is down"))
	if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatal(err)
	}
	zone.fails(nil)
	if zone.published("example.org") == 0 {
		t.Fatal("the domain's removal left none of its records for a pass to withdraw")
	}

	deleting, release := zone.holdsDelete()
	defer release()
	passed := make(chan Sync, 1)
	go func() { passed <- m.syncAll(ctx, state) }()
	select {
	case <-deleting:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never came to withdraw the removed domain's records")
	}
	added := make(chan error, 1)
	go func() {
		_, err := m.domainAdd(ctx, Name{Name: "example.org"})
		added <- err
	}()
	select {
	case err := <-added:
		t.Fatalf("the domain was added while a pass was withdrawing its records (%v)", err)
	case <-time.After(300 * time.Millisecond): // it waits for the pass by now
	}
	removed := make(chan error, 1)
	go func() {
		_, err := m.remove(ctx, RemoveAsk{})
		removed <- err
	}()
	time.Sleep(300 * time.Millisecond) // the removal ends in this time when nothing holds it
	release()
	select {
	case <-passed:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never ended")
	}
	// The adding may have been in time, and its domain went with mail, or
	// late, and it was refused: either is right. A row left behind is not.
	select {
	case err := <-added:
		if err != nil && !errors.Is(err, ErrNotSetUp) {
			t.Fatalf("adding the domain: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the adding never ended")
	}
	select {
	case err := <-removed:
		if err != nil {
			t.Fatalf("removing mail: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the removal never ended")
	}
	if _, ok, _ := st.State(ctx); ok {
		t.Fatal("mail's record is left")
	}
	if ds, _ := st.Domains(ctx); len(ds) != 0 {
		t.Fatalf("mail is removed, and %v is a mail domain: its row was written after the drop", ds)
	}
}

// TestAPassRunsAtOnceWhenMailIsSetUpAgain: the loop remembered when its last
// pass ran, and kept that through a removal of mail. Mail set up again in the
// same run of the core then had its first pass up to an hour later: nothing
// published until then, and what the last pass of the mail before had seen
// still shown as the last pass's.
func TestAPassRunsAtOnceWhenMailIsSetUpAgain(t *testing.T) {
	m, st, zone, state, _, _ := twoDomainsUp(t)
	defer func(d time.Duration) { tick = d }(tick)
	tick = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		_ = m.Run(ctx)
		close(ended)
	}()
	defer func() {
		cancel()
		<-ended
	}()
	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	wait("the loop's first pass never published the mail host's address", func() bool { return len(zone.has("A", state.Host)) == 1 })
	wait("the loop's first pass never ended", func() bool { return m.lastSync().At != 0 })
	if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
		t.Fatal(err)
	}
	if n := zone.published("example.net") + zone.published("example.org"); n != 0 {
		t.Fatalf("%d records are published after mail was removed", n)
	}

	// Set up again, as mail.setup and its first sign-in leave it.
	if err := m.vault.Put(ctx, sealedKey, []byte(prod(m).Key)); err != nil {
		t.Fatal(err)
	}
	again := State{Host: state.Host, CreatedAt: state.CreatedAt, Bootstrapped: 1} // the same host, the same second
	st.mu.Lock()
	st.state, st.domains = &again, []string{"example.net", "example.org"}
	st.mu.Unlock()
	wait("mail set up again had no pass: it would come an hour after the last one of the mail before", func() bool {
		return len(zone.has("A", state.Host)) == 1
	})
}

// TestALockedVaultIsNotSaidToBeNoToken: with the vault locked the DNS client
// cannot read its token, and answers as it does with none. Removing mail then
// says that the vault is locked, not that there is no token and that the
// records may be left: a token may be sealed, and unlocking is all it takes.
// The case is a removal asked again after its first try took the stack down,
// since with the stack up a locked vault is met sooner, at the mail server.
func TestALockedVaultIsNotSaidToBeNoToken(t *testing.T) {
	m, st, zone, state, _, _ := twoDomainsUp(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	published := zone.published("example.org") + zone.published("example.net")
	zone.fails(errors.New("the DNS provider is down"))
	if _, err := m.remove(ctx, RemoveAsk{}); err == nil {
		t.Fatal("removing mail while the provider fails: want it refused part of the way, its records still named")
	}
	zone.fails(nil)

	v := m.vault.(*fakeVault)
	lock := func(locked bool) {
		v.mu.Lock()
		v.locked = locked
		v.mu.Unlock()
		zone.noToken(locked) // what the DNS client answers while it cannot read its token
	}
	lock(true)
	if _, err := m.remove(ctx, RemoveAsk{}); !errors.Is(err, ErrLocked) {
		t.Fatalf("removing mail with the vault locked: %v; want ErrLocked", err)
	}
	if _, ok, _ := st.State(ctx); !ok {
		t.Fatal("mail's record was dropped with the vault locked")
	}
	if n := zone.published("example.org") + zone.published("example.net"); n != published {
		t.Fatalf("%d records are published after the refusal; want the %d there were", n, published)
	}

	lock(false)
	if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
		t.Fatalf("removing mail once the vault is unlocked: %v", err)
	}
	if n := zone.published("example.org") + zone.published("example.net"); n != 0 {
		t.Fatalf("%d records are published after mail is removed", n)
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
//
// The mail server here is the stand-in, which drops a removed domain's keys
// because the provider's contract says a server does. That Stalwart's client
// does is shown where that code is: its own test and the conformance suite.
// What this test holds is the module's part, the rows and the pair made anew.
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

// TestAPairWhoseKeysAreGoneIsMadeAfresh: removing a domain destroys its keys at
// the mail server first, one call each, and the domain after. Stopped between
// the two (a call that times out, the server restarting, the core killed), the
// domain is still the server's and mail's, its rows are in the store, and its
// keys are gone for good: nobody but the server ever held their private
// halves. Before, the rows kept the rotation from making a pair, and the
// domain sent mail unsigned for the ninety days a pair lasts, with nothing
// saying so. Now, when the server holds none of the domain's keys, each row is
// retired at the next pass and said: its record stays published for
// retireAfter, as a retired key's does, and then goes; and the domain gets a
// whole pair afresh, under names not used before.
func TestAPairWhoseKeysAreGoneIsMadeAfresh(t *testing.T) {
	m, st, zone, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	rowsOf := func() []string {
		rows, err := st.DKIM(ctx, "example.org")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Selector)
		}
		slices.Sort(out)
		return out
	}
	sorted := func(s []string) []string { s = slices.Clone(s); slices.Sort(s); return s }
	first := sorted(keysOf(t, m, "example.org"))
	other := sorted(keysOf(t, m, "example.net"))
	if len(first) != 2 || !slices.Equal(first, rowsOf()) {
		t.Fatalf("the first pair: keys %v, rows %v", first, rowsOf())
	}

	// The removal's first half, and no more.
	org := domainIDOf(t, m, "example.org")
	ks, err := mem(m).DKIMKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range ks {
		if k.DomainID == org {
			if err := mem(m).RemoveDKIMKey(ctx, k.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := keysOf(t, m, "example.org"); len(got) != 0 || len(rowsOf()) != 2 {
		t.Fatalf("after the keys are destroyed: keys %v, rows %v; the test did not make the state it is about", got, rowsOf())
	}

	out := m.syncAll(ctx, state)
	if !slices.ContainsFunc(out.Errors, func(e string) bool {
		return strings.HasPrefix(e, "example.org DKIM") && strings.Contains(e, "holds none of the domain's keys")
	}) {
		t.Fatalf("the pass did not say the keys were forgotten: %v", out.Errors)
	}
	again := sorted(keysOf(t, m, "example.org"))
	if len(again) != 2 || algorithmOf(again[0]) == algorithmOf(again[1]) {
		t.Fatalf("after the next pass: keys %v; want a whole pair afresh, one of each algorithm", again)
	}
	for _, s := range again {
		if slices.Contains(first, s) {
			t.Fatalf("the selector %s is used again: a resolver may still hold the old key under it", s)
		}
	}
	rows, err := st.DKIM(ctx, "example.org")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if slices.Contains(first, r.Selector) != (r.Step == stepRetired) {
			t.Fatalf("after the next pass: %+v; want the old keys retired and only them", rows)
		}
	}
	for _, sel := range first {
		if got := zone.has("TXT", sel+"._domainkey.example.org"); len(got) != 1 {
			t.Fatalf("the retired key %s's record: %v; want it kept for its week", sel, got)
		}
	}
	if got := sorted(keysOf(t, m, "example.net")); !slices.Equal(got, other) {
		t.Fatalf("the other domain's keys: %v, were %v", got, other)
	}

	// Its week over, the retired keys' records go. Their rows stay, marked:
	// AutoPanel removed no such key, so it is known should it come back.
	clock := time.Now()
	m.now = func() time.Time { return clock }
	passes(m, state, &clock, int(retireAfter/time.Hour)+2)
	for _, sel := range first {
		if got := zone.has("TXT", sel+"._domainkey.example.org"); len(got) != 0 {
			t.Fatalf("the retired key %s's record after its week: %v", sel, got)
		}
	}
	if got := inStep(stepsOf(t, st, "example.org"), stepGone); !slices.Equal(got, first) {
		t.Fatalf("marked gone after the week: %v; want %v", got, first)
	}
	if got := rowsOf(); len(got) != 4 {
		t.Fatalf("the rows after the week: %v; want the new pair's and the two gone", got)
	}
}

// TestADomainAddedAgainDuringAPassKeepsItsRecords: a pass reads which domains
// are mail's as it begins. A domain whose removal left records, and that is
// added again while that pass is under way, is mail's again: the pass must not
// withdraw its records on the word of a list as old as itself. The pass is
// held between its reading of the domains and its withdrawals.
func TestADomainAddedAgainDuringAPassKeepsItsRecords(t *testing.T) {
	m, st, zone, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	zone.fails(errors.New("the DNS provider is down"))
	if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatal(err)
	}
	zone.fails(nil)
	left := zone.published("example.org")
	if owners, _ := st.Owners(ctx); left == 0 || !slices.Contains(owners, "example.org") {
		t.Fatalf("the removal left nothing to withdraw: %d records, owners %v", left, owners)
	}

	held, release := zone.holdsAt(state.Host) // the mail host's own records: after the domains, before the withdrawals
	done := make(chan Sync, 1)
	go func() { done <- m.syncAll(ctx, state) }()
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never reached the mail host's records")
	}
	if _, err := m.domainAdd(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatalf("adding the domain again while a pass is under way: %v", err)
	}
	release()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never ended")
	}
	if n := zone.published("example.org"); n != left {
		t.Fatalf("a pass that began before the domain was added again left %d of its %d records", n, left)
	}
	if owners, _ := st.Owners(ctx); !slices.Contains(owners, "example.org") {
		t.Fatal("the store no longer names the records of a domain that is mail's again")
	}
}

// TestMailIsRemovedThoughTheServersAdministratorIsThere: the mail server
// lists its own administrator as an account, on every host that is set up. It
// is no mailbox. Before, removing mail counted it and answered "mail still has
// accounts" for ever: mail could not be removed while it ran.
func TestMailIsRemovedThoughTheServersAdministratorIsThere(t *testing.T) {
	m, st, _, _ := twoDomains(t)
	ctx := context.Background()
	mem(m).AddAdmin("admin", domainIDOf(t, m, "example.net")) // as a bootstrap leaves it
	if _, err := m.accountAdd(ctx, AccountAsk{Address: "ana@example.net"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.remove(ctx, RemoveAsk{}); !errors.Is(err, ErrHasAccounts) {
		t.Fatalf("removing mail with a mailbox: %v; want ErrHasAccounts", err)
	}
	if _, err := m.accountRemove(ctx, AccountAsk{Address: "ana@example.net"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
		t.Fatalf("removing mail with no mailbox, the server's administrator being there: %v", err)
	}
	if _, ok, _ := st.State(ctx); ok {
		t.Fatal("mail's record is still there")
	}
}

// TestRemovingMailWithdrawsWhatARemovedDomainLeft: the records a removed
// domain left are in the store until each is withdrawn, and removing mail
// drops the store's rows. So it withdraws them first, as it does a current
// domain's, and is refused while one cannot be: dropped unwithdrawn, they
// would stay published with nothing left that names them.
func TestRemovingMailWithdrawsWhatARemovedDomainLeft(t *testing.T) {
	m, st, zone, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	down := errors.New("the DNS provider refuses this zone")
	zone.failsAt("example.org", down)
	if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatal(err)
	}
	left := zone.published("example.org")
	if left == 0 {
		t.Fatal("the removal left nothing to withdraw")
	}

	if _, err := m.remove(ctx, RemoveAsk{}); !errors.Is(err, down) {
		t.Fatalf("removing mail while a removed domain's records cannot be withdrawn: %v; want it refused", err)
	}
	if _, ok, _ := st.State(ctx); !ok {
		t.Fatal("mail's record was dropped though records it published are left")
	}
	if owners, _ := st.Owners(ctx); !slices.Contains(owners, "example.org") || zone.published("example.org") != left {
		t.Fatalf("after the refusal: owners %v, %d of %d records", owners, zone.published("example.org"), left)
	}

	zone.fails(nil)
	if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
		t.Fatalf("removing mail once the provider answers: %v", err)
	}
	if org, net := zone.published("example.org"), zone.published("example.net"); org != 0 || net != 0 {
		t.Fatalf("after mail is removed: %d records of the removed domain and %d of the other are published still", org, net)
	}
	if got := zone.has("TXT", "example.org"); len(got) != 1 || got[0] != "google-site-verification=abc" {
		t.Errorf("the record AutoPanel did not write: %v; want it left", got)
	}
}

// TestADomainIsNotAddedAgainWhileItsRecordsAreWithdrawn: reading the domains
// afresh is not enough by itself, for a domain could be added again between
// that reading and the deletions. So the two are ordered: a pass that has
// found a domain removed and is withdrawing its records finishes before the
// domain is mail's again, and the pass after publishes for it anew. The pass
// is held inside the withdrawal, after its reading.
func TestADomainIsNotAddedAgainWhileItsRecordsAreWithdrawn(t *testing.T) {
	m, st, zone, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	zone.fails(errors.New("the DNS provider is down"))
	if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatal(err)
	}
	zone.fails(nil)

	held, release := zone.holdsAt("example.org") // this pass asks for its zone only to withdraw
	passed := make(chan Sync, 1)
	go func() { passed <- m.syncAll(ctx, state) }()
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never came to withdraw the removed domain's records")
	}
	added := make(chan error, 1)
	go func() {
		_, err := m.domainAdd(ctx, Name{Name: "example.org"})
		added <- err
	}()
	select {
	case err := <-added:
		t.Fatalf("the domain was made mail's again while a pass was withdrawing its records (%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	for what, done := range map[string]func() bool{
		"the pass never ended": func() bool {
			select {
			case <-passed:
				return true
			case <-time.After(10 * time.Second):
				return false
			}
		},
		"the domain was never added again": func() bool {
			select {
			case err := <-added:
				if err != nil {
					t.Fatalf("adding the domain again: %v", err)
				}
				return true
			case <-time.After(10 * time.Second):
				return false
			}
		},
	} {
		if !done() {
			t.Fatal(what)
		}
	}
	if n := zone.published("example.org"); n != 0 {
		t.Fatalf("the pass that found the domain removed left %d of its old records", n)
	}
	if ds, _ := st.Domains(ctx); !slices.Contains(ds, "example.org") {
		t.Fatal("the domain is not mail's again")
	}
	m.syncAll(ctx, state)
	if zone.published("example.org") == 0 {
		t.Fatal("the pass after published nothing for the domain that is mail's again")
	}
}

// TestRemovingMailIsRefusedWhileItHasNoTokenToWithdrawWith: with no DNS token
// nothing can be withdrawn. Nothing is lost by that for records published by
// hand, which the store does not name. A record it names is AutoPanel's:
// removing mail drops the row that names it, and the record would stay
// published with nothing left to say whose it is. So mail is not removed
// then, and the refusal comes before any of it is taken down. With a token
// again, asking again removes it and withdraws every record: a current
// domain's, the mail host's, and those of a domain removed while there was no
// token.
func TestRemovingMailIsRefusedWhileItHasNoTokenToWithdrawWith(t *testing.T) {
	m, st, zone, state, h, on := twoDomainsUp(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	zone.noToken(true)
	if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
		t.Fatalf("removing a domain with no token: %v; want it removed, its records left for a later pass", err)
	}
	org, net := zone.published("example.org"), zone.published("example.net")
	if org == 0 || net == 0 {
		t.Fatalf("published before mail is removed: %d and %d; want some of each", org, net)
	}

	if _, err := m.remove(ctx, RemoveAsk{}); !errors.Is(err, ErrRecordsPublished) {
		t.Fatalf("removing mail with records published and no token: %v; want it refused", err)
	}
	if _, ok, _ := st.State(ctx); !ok {
		t.Fatal("mail's record was dropped though records it published are left")
	}
	if owners, _ := st.Owners(ctx); !slices.Contains(owners, "example.org") || !slices.Contains(owners, "example.net") {
		t.Fatalf("after the refusal the store names records of %v; want both domains still", owners)
	}
	if h.definition == nil || !on.Load() {
		t.Fatalf("the refusal took mail down part of the way: definition %v, streams %v", h.definition != nil, on.Load())
	}
	if zone.published("example.org") != org || zone.published("example.net") != net {
		t.Fatal("the refusal changed the zone")
	}

	zone.noToken(false)
	if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
		t.Fatalf("removing mail once there is a token: %v", err)
	}
	if org, net := zone.published("example.org"), zone.published("example.net"); org != 0 || net != 0 {
		t.Fatalf("after mail is removed: %d records of the removed domain and %d of the other are published still", org, net)
	}
	if _, ok, _ := st.State(ctx); ok {
		t.Fatal("mail's record is left")
	}
}

// TestATokenGoneWhileMailIsRemovedLosesNoRecord: the token can go between the
// refusal's check and the withdrawal. The withdrawal then meets no token, and
// mail's rows are not dropped for it: asking again with a token finishes.
func TestATokenGoneWhileMailIsRemovedLosesNoRecord(t *testing.T) {
	m, st, zone, state, _, _ := twoDomainsUp(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	published := zone.published("example.org") + zone.published("example.net")
	zone.noTokenAfter(1) // the check is answered; the withdrawal is not

	if _, err := m.remove(ctx, RemoveAsk{}); !errors.Is(err, ErrRecordsPublished) {
		t.Fatalf("removing mail as the token goes: %v; want it refused", err)
	}
	if _, ok, _ := st.State(ctx); !ok {
		t.Fatal("mail's record was dropped though records it published are left")
	}
	if owners, _ := st.Owners(ctx); len(owners) == 0 || zone.published("example.org")+zone.published("example.net") != published {
		t.Fatalf("after the refusal: the store names records of %v, and the zone holds %d of %d", owners, zone.published("example.org")+zone.published("example.net"), published)
	}

	zone.noToken(false)
	if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
		t.Fatalf("removing mail once there is a token: %v", err)
	}
	if left := zone.published("example.org") + zone.published("example.net"); left != 0 {
		t.Fatalf("after mail is removed %d records are published still", left)
	}
}

// TestRemovingMailNeedsNoDNSForWhatItDidNotPublish: what a removal has to
// withdraw is what the store names, and nothing else needs the DNS provider.
// Mail whose records were all published by hand is removed with no token. A
// domain in a zone the token does not reach has no record of AutoPanel's, and
// does not keep mail from being removed. An SPF record AutoPanel added itself
// to is left as it is, so it takes no token to forget.
func TestRemovingMailNeedsNoDNSForWhatItDidNotPublish(t *testing.T) {
	ctx := context.Background()
	t.Run("no token ever", func(t *testing.T) {
		m, st, zone, state, _, _ := twoDomainsUp(t)
		zone.noToken(true)
		m.syncAll(ctx, state)
		if owners, _ := st.Owners(ctx); len(owners) != 0 {
			t.Fatalf("with no token the store names records of %v", owners)
		}
		if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
			t.Fatalf("removing mail: %v", err)
		}
		if _, ok, _ := st.State(ctx); ok {
			t.Fatal("mail's record is left")
		}
	})
	t.Run("a zone out of the token's reach", func(t *testing.T) {
		m, st, zone, state, _, _ := twoDomainsUp(t)
		zone.losesZone("example.org", errors.New("the account has no zone of that name"))
		m.syncAll(ctx, state)
		if zone.published("example.org") != 0 || zone.published("example.net") == 0 {
			t.Fatalf("published: %d in the zone out of reach, %d in the other", zone.published("example.org"), zone.published("example.net"))
		}
		if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
			t.Fatalf("removing mail with a domain whose zone the token does not reach: %v; want it removed, for nothing was published there", err)
		}
		if _, ok, _ := st.State(ctx); ok || zone.published("example.net") != 0 {
			t.Fatalf("after: mail recorded %v, %d records published still", ok, zone.published("example.net"))
		}
	})
	t.Run("a record only added to", func(t *testing.T) {
		m, st, zone, _, _, _ := twoDomainsUp(t)
		zone.noToken(true)
		spf := Record{Name: "example.net", Type: "TXT", Value: "v=spf1 include:_spf.example.com a:mail.example.net -all"}
		if err := st.PutOwned(ctx, "example.net", Owned{Record: spf, RemoteID: "foreign7", Merged: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := m.remove(ctx, RemoveAsk{}); err != nil {
			t.Fatalf("removing mail that only added itself to a record: %v", err)
		}
		if _, ok, _ := st.State(ctx); ok {
			t.Fatal("mail's record is left")
		}
	})
}

// TestMailIsRemovedWithItsRecordsLeftWhenItIsToldTo: an administrator whose
// token is gone for good, or whose zone has left the account, could not
// remove mail at all. Told to leave the records, the removal goes on: it
// still withdraws what it can, and answers each record it left published, for
// the administrator to delete at the DNS provider. Not told to, it is refused
// as before.
func TestMailIsRemovedWithItsRecordsLeftWhenItIsToldTo(t *testing.T) {
	ctx := context.Background()
	t.Run("no token", func(t *testing.T) {
		m, st, zone, state, _, _ := twoDomainsUp(t)
		m.syncAll(ctx, state)
		zone.noToken(true)
		if _, err := m.domainRemove(ctx, Name{Name: "example.org"}); err != nil {
			t.Fatal(err)
		}
		published := zone.published("example.org") + zone.published("example.net")
		if _, err := m.remove(ctx, RemoveAsk{}); !errors.Is(err, ErrRecordsPublished) {
			t.Fatalf("removing mail, not told to leave its records: %v; want it refused", err)
		}
		out, err := m.remove(ctx, RemoveAsk{LeaveRecords: true})
		if err != nil {
			t.Fatalf("removing mail, told to leave its records: %v", err)
		}
		if len(out.Left) != published || published == 0 {
			t.Fatalf("it answers %d records left; the zone holds %d that AutoPanel published", len(out.Left), published)
		}
		for _, r := range out.Left {
			if !slices.Contains(zone.has(r.Type, r.Name), r.Value) {
				t.Errorf("it answers %s %s as left, and the zone does not hold it so", r.Type, r.Name)
			}
		}
		if _, ok, _ := st.State(ctx); ok {
			t.Fatal("mail's record is left")
		}
		if got := zone.published("example.org") + zone.published("example.net"); got != published {
			t.Fatalf("with no token the zone changed: %d records, were %d", got, published)
		}
	})
	t.Run("a zone the provider refuses", func(t *testing.T) {
		m, st, zone, state, _, _ := twoDomainsUp(t)
		m.syncAll(ctx, state)
		down := errors.New("the DNS provider refuses this zone")
		zone.failsAt("example.org", down)
		org := zone.published("example.org")
		if _, err := m.remove(ctx, RemoveAsk{}); !errors.Is(err, down) {
			t.Fatalf("removing mail, not told to leave its records: %v; want it refused", err)
		}
		out, err := m.remove(ctx, RemoveAsk{LeaveRecords: true})
		if err != nil {
			t.Fatalf("removing mail, told to leave its records: %v", err)
		}
		if len(out.Left) != org || org == 0 || zone.published("example.org") != org {
			t.Fatalf("it answers %d records left; the refused zone holds %d of the %d it held", len(out.Left), zone.published("example.org"), org)
		}
		for _, r := range out.Left {
			if r.Name != "example.org" && !strings.HasSuffix(r.Name, ".example.org") {
				t.Errorf("it answers %s %s as left: that zone was not refused", r.Type, r.Name)
			}
		}
		if got := zone.published("example.net"); got != 0 {
			t.Fatalf("%d records of the zone that answers are published still: what can be withdrawn is", got)
		}
		if _, ok, _ := st.State(ctx); ok {
			t.Fatal("mail's record is left")
		}
	})
	t.Run("one record the provider will not delete", func(t *testing.T) {
		m, st, zone, state, _, _ := twoDomainsUp(t)
		m.syncAll(ctx, state)
		zone.failsAt("_dmarc.example.org", errors.New("the DNS provider will not delete this record"))
		out, err := m.remove(ctx, RemoveAsk{LeaveRecords: true})
		if err != nil {
			t.Fatalf("removing mail, told to leave its records: %v", err)
		}
		if len(out.Left) != 1 || out.Left[0].Name != "_dmarc.example.org" {
			t.Fatalf("it answers %+v as left; want the one record the provider kept", out.Left)
		}
		if got := zone.published("example.org") + zone.published("example.net"); got != 1 {
			t.Fatalf("%d records are published still; want the one the provider kept: the others of its domain were not asked for", got)
		}
		if _, ok, _ := st.State(ctx); ok {
			t.Fatal("mail's record is left")
		}
	})
	t.Run("the store failing is not the provider failing", func(t *testing.T) {
		m, st, zone, state, _, _ := twoDomainsUp(t)
		m.syncAll(ctx, state)
		failing := errors.New("the store is failing")
		st.mu.Lock()
		st.forgetErr = failing
		st.mu.Unlock()
		out, err := m.remove(ctx, RemoveAsk{LeaveRecords: true})
		if !errors.Is(err, failing) {
			t.Fatalf("removing mail while the store cannot forget a record it withdrew: %v, %+v left; want the store's error", err, out.Left)
		}
		if _, ok, _ := st.State(ctx); !ok {
			t.Fatal("mail's record was dropped, with rows that no longer say what is published")
		}
		st.mu.Lock()
		st.forgetErr = nil
		st.mu.Unlock()
		out, err = m.remove(ctx, RemoveAsk{LeaveRecords: true})
		if err != nil || len(out.Left) != 0 {
			t.Fatalf("asking again, the store answering: %v, %+v left; want it finished with nothing left", err, out.Left)
		}
		if got := zone.published("example.org") + zone.published("example.net"); got != 0 {
			t.Fatalf("%d records are published still", got)
		}
	})
	t.Run("nothing in the way", func(t *testing.T) {
		m, _, zone, state, _, _ := twoDomainsUp(t)
		m.syncAll(ctx, state)
		out, err := m.remove(ctx, RemoveAsk{LeaveRecords: true})
		if err != nil || len(out.Left) != 0 {
			t.Fatalf("removing mail with a token that works: %v, %d left; want everything withdrawn", err, len(out.Left))
		}
		if got := zone.published("example.org") + zone.published("example.net"); got != 0 {
			t.Fatalf("%d records are published still", got)
		}
	})
}

// TestAListShortOfAKeyForgetsNothing: the mail server's list of keys holds
// some of a domain's keys and not one of them. A short list is no word that
// the key is gone: the row stays as it is, its record stays published, no key
// is made in its place, and the pass says which key was not listed.
func TestAListShortOfAKeyForgetsNothing(t *testing.T) {
	m, st, zone, state := twoDomains(t)
	ctx := context.Background()
	m.syncAll(ctx, state)
	keys := keysOf(t, m, "example.org")
	if len(keys) != 2 {
		t.Fatalf("the first pair: %v", keys)
	}
	before, err := st.DKIM(ctx, "example.org")
	if err != nil {
		t.Fatal(err)
	}
	gone := keys[0]
	org := domainIDOf(t, m, "example.org")
	ks, err := mem(m).DKIMKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range ks {
		if k.DomainID == org && k.Selector == gone {
			if err := mem(m).RemoveDKIMKey(ctx, k.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	out := m.syncAll(ctx, state)
	if !slices.ContainsFunc(out.Errors, func(e string) bool {
		return strings.HasPrefix(e, "example.org DKIM") && strings.Contains(e, "does not list the key "+gone)
	}) {
		t.Fatalf("the pass did not say the key was not listed: %v", out.Errors)
	}
	after, err := st.DKIM(ctx, "example.org")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(after, before) {
		t.Fatalf("the rows after a short list: %+v, were %+v", after, before)
	}
	if got := keysOf(t, m, "example.org"); len(got) != 1 {
		t.Fatalf("the keys after a short list: %v; want no key made in the missing one's place", got)
	}
	if got := zone.has("TXT", gone+"._domainkey.example.org"); len(got) != 1 {
		t.Fatalf("the record of the key not listed: %v; want it kept", got)
	}
}

// loseKey takes one of domain's keys from the mail server, as a removal that
// stopped between a pair's two keys does.
func loseKey(t *testing.T, m *Module, domain, selector string) {
	t.Helper()
	id := domainIDOf(t, m, domain)
	ks, err := mem(m).DKIMKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range ks {
		if k.DomainID == id && k.Selector == selector {
			if err := mem(m).RemoveDKIMKey(context.Background(), k.ID); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("the server has no key %s", selector)
}

// stepsOf is each key of domain's step, by selector.
func stepsOf(t *testing.T, st Store, domain string) map[string]string {
	t.Helper()
	rows, err := st.DKIM(context.Background(), domain)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Selector] = r.Step
	}
	return out
}

// inStep are the selectors at step, sorted.
func inStep(steps map[string]string, step string) []string {
	var out []string
	for sel, s := range steps {
		if s == step {
			out = append(out, sel)
		}
	}
	slices.Sort(out)
	return out
}

// passes runs a pass an hour, n of them, and answers the last one's errors.
func passes(m *Module, state State, clock *time.Time, n int) []string {
	var errs []string
	for range n {
		*clock = clock.Add(time.Hour)
		errs = m.syncAll(context.Background(), state).Errors
	}
	return errs
}

// TestASigningPairThatLostAKeyIsReplaced: one key of a signing pair goes, as
// by a removal stopped between the two. For a day nothing is forgotten; then
// its row is retired, a whole pair is made and signs, the key that was left
// stops, and every record has its week.
func TestASigningPairThatLostAKeyIsReplaced(t *testing.T) {
	m, st, zone, state, h, _ := twoDomainsUp(t)
	clock := m.now()
	m.now = func() time.Time { return clock }
	h.resolve = func(name string) []string { return zone.has("TXT", name) } // each record resolves as it is published
	m.syncAll(context.Background(), state)
	passes(m, state, &clock, 2)
	first := inStep(stepsOf(t, st, "example.org"), stepSigning)
	if len(first) != 2 {
		t.Fatalf("the first pair does not sign: %v", stepsOf(t, st, "example.org"))
	}
	lost, left := first[0], first[1]
	loseKey(t, m, "example.org", lost)

	passes(m, state, &clock, 24)
	if got := inStep(stepsOf(t, st, "example.org"), stepSigning); !slices.Equal(got, first) {
		t.Fatalf("signing within the day: %v, want %v", got, first)
	}
	errs := passes(m, state, &clock, 1)
	if !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, "has not listed the key "+lost) }) {
		t.Fatalf("the pass did not say the key is retired: %v", errs)
	}
	if got := stepsOf(t, st, "example.org")[lost]; got != stepRetired {
		t.Fatalf("after a day the lost key's row is %q", got)
	}
	passes(m, state, &clock, 3)
	steps := stepsOf(t, st, "example.org")
	now := inStep(steps, stepSigning)
	if len(now) != 2 || slices.Contains(now, lost) || slices.Contains(now, left) || steps[left] != stepRetired {
		t.Fatalf("after the switch: %v", steps)
	}
	ks, err := mem(m).DKIMKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range ks {
		if k.Selector == left && k.DomainID == domainIDOf(t, m, "example.org") && k.Stage == provider.Active {
			t.Error("the key that was left still signs")
		}
	}
	for _, sel := range first {
		if got := zone.has("TXT", sel+"._domainkey.example.org"); len(got) != 1 {
			t.Errorf("the record of %s within its week: %v", sel, got)
		}
	}
	errs = passes(m, state, &clock, 8*24)
	if slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, "DKIM") }) {
		t.Fatalf("a pass after the week: %v", errs)
	}
	for _, sel := range first {
		if got := zone.has("TXT", sel+"._domainkey.example.org"); len(got) != 0 {
			t.Errorf("the record of %s after its week: %v", sel, got)
		}
	}
	if got := inStep(stepsOf(t, st, "example.org"), stepSigning); !slices.Equal(got, now) {
		t.Errorf("signing after the week: %v, want %v", got, now)
	}
}

// TestALostKeyDoesNotStopTheRotation: a key of the signing pair goes just as
// the next pair is ready. The next pair signs all the same.
func TestALostKeyDoesNotStopTheRotation(t *testing.T) {
	m, st, zone, state, h, _ := twoDomainsUp(t)
	clock := m.now()
	m.now = func() time.Time { return clock }
	h.resolve = func(name string) []string { return zone.has("TXT", name) } // each record resolves as it is published
	m.syncAll(context.Background(), state)
	passes(m, state, &clock, 2)
	first := inStep(stepsOf(t, st, "example.org"), stepSigning)
	clock = clock.Add(rotateAfter)
	passes(m, state, &clock, 1) // the next pair is made
	loseKey(t, m, "example.org", first[0])
	passes(m, state, &clock, 3)
	steps := stepsOf(t, st, "example.org")
	if got := inStep(steps, stepSigning); len(got) != 2 || slices.Contains(got, first[0]) || slices.Contains(got, first[1]) {
		t.Fatalf("the next pair does not sign: %v", steps)
	}
}

// TestAFirstPairThatLostAKeySigns: a published key goes before its pair ever
// signed. After a day it is retired and its mate made, and the domain signs.
func TestAFirstPairThatLostAKeySigns(t *testing.T) {
	m, st, zone, state, h, _ := twoDomainsUp(t)
	clock := m.now()
	m.now = func() time.Time { return clock }
	h.resolve = func(name string) []string { return zone.has("TXT", name) } // each record resolves as it is published
	m.syncAll(context.Background(), state)
	first := inStep(stepsOf(t, st, "example.org"), stepPublished)
	if len(first) != 2 {
		t.Fatalf("the first pair is not published: %v", stepsOf(t, st, "example.org"))
	}
	loseKey(t, m, "example.org", first[0])
	passes(m, state, &clock, 24)
	if got := inStep(stepsOf(t, st, "example.org"), stepSigning); len(got) != 0 {
		t.Fatalf("half a pair signs: %v", got)
	}
	passes(m, state, &clock, 5)
	steps := stepsOf(t, st, "example.org")
	if got := inStep(steps, stepSigning); len(got) != 2 || !slices.Contains(got, first[1]) || steps[first[0]] != stepRetired {
		t.Fatalf("the pair mended: %v", steps)
	}
}

// TestAKeyListedAgainIsKept: a key missed for less than a day and listed again
// starts its day anew.
func TestAKeyListedAgainIsKept(t *testing.T) {
	var u unlistedKeys
	t0 := time.Unix(1_000_000, 0)
	if got := u.since("d", "a", t0); !got.Equal(t0) {
		t.Fatal(got)
	}
	if got := u.since("d", "a", t0.Add(time.Hour)); !got.Equal(t0) {
		t.Fatal("the first miss is not kept")
	}
	u.seen("d", "a")
	if got := u.since("d", "a", t0.Add(2*time.Hour)); !got.Equal(t0.Add(2 * time.Hour)) {
		t.Fatal("a key listed again keeps its old day")
	}

	m, st, zone, state, h, _ := twoDomainsUp(t)
	clock := m.now()
	m.now = func() time.Time { return clock }
	h.resolve = func(name string) []string { return zone.has("TXT", name) } // each record resolves as it is published
	ctx := context.Background()
	m.syncAll(ctx, state)
	passes(m, state, &clock, 2)
	sel := inStep(stepsOf(t, st, "example.org"), stepSigning)[0]
	m.unlisted.since("example.org", sel, clock.Add(-23*time.Hour)) // missed by the passes of a day but one hour
	passes(m, state, &clock, 1)                                    // which lists it
	if got := m.unlisted.since("example.org", sel, clock); !got.Equal(clock) {
		t.Errorf("a pass that lists the key keeps its old day: %v", got)
	}
}

// hiddenKeys is a mail server whose list of DKIM keys leaves some out, which
// it holds and goes on signing with.
type hiddenKeys struct {
	provider.Server
	hide map[string]bool // by selector
	// onStage, when set, is asked before a key's stage is changed and after:
	// an error is what the core is answered.
	onStage func(to provider.DKIMStage, done bool) error
	faults  int // the passes that failed, when a test makes them
	faulty  bool
}

func (h *hiddenKeys) SetDKIMStage(ctx context.Context, id string, to provider.DKIMStage) error {
	if h.onStage != nil {
		if err := h.onStage(to, false); err != nil {
			return err
		}
	}
	if err := h.Server.SetDKIMStage(ctx, id, to); err != nil {
		return err
	}
	if h.onStage != nil {
		return h.onStage(to, true)
	}
	return nil
}

func (h *hiddenKeys) DKIMKeys(ctx context.Context) ([]provider.DKIMKey, error) {
	ks, err := h.Server.DKIMKeys(ctx)
	return slices.DeleteFunc(slices.Clone(ks), func(k provider.DKIMKey) bool { return h.hide[k.Selector] }), err
}

// signingAt are the selectors the server signs a domain's mail with, whatever
// its list says, sorted.
func signingAt(t *testing.T, s provider.Server, domainID string) []string {
	t.Helper()
	ks, err := s.DKIMKeys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, k := range ks {
		if k.DomainID == domainID && k.Stage == provider.Active {
			out = append(out, k.Selector)
		}
	}
	slices.Sort(out)
	return out
}

// rotateHidden is a domain whose rotation is run by itself, an hour a step,
// against a server that hides keys. The zone holds every key the server has,
// and its records resolve when resolving says so.
func rotateHidden(t *testing.T) (h *hiddenKeys, id string, st *fakeStore, step func(n int) []string, resolving *bool) {
	t.Helper()
	m, st, _, _, host, _ := twoDomainsUp(t)
	clock := time.Now()
	m.now = func() time.Time { return clock }
	h = &hiddenKeys{Server: mem(m), hide: map[string]bool{}}
	id = domainIDOf(t, m, "example.org")
	yes := true
	resolving = &yes
	host.resolve = func(name string) []string {
		if !*resolving {
			return nil
		}
		return []string{"v=DKIM1; k=x; p=KEY" + strings.TrimSuffix(name, "._domainkey.example.org")}
	}
	step = func(n int) (publish []string) {
		for range n {
			clock = clock.Add(time.Hour)
			ks, err := h.Server.DKIMKeys(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var zone []Record
			for _, k := range ks {
				zone = append(zone, Record{Name: k.Selector + "._domainkey.example.org", Type: "TXT", Value: "v=DKIM1; k=x; p=KEY" + k.Selector})
			}
			got, err := m.rotate(context.Background(), h, "example.org", id, zone)
			switch {
			case err != nil && h.faulty: // the pass keeps every record as it was
				h.faults++
			case err != nil:
				t.Fatal(err)
			default:
				publish = got
			}
		}
		slices.Sort(publish)
		return publish
	}
	return h, id, st, step, resolving
}

// TestAReturningPairSignsUntilItsReplacementDoes: one empty list retires a
// pair that signs. It is listed again while the new pair's records do not yet
// resolve: it signs on, its records published, and stops when the new one
// signs; its week begins there.
func TestAReturningPairSignsUntilItsReplacementDoes(t *testing.T) {
	h, id, st, step, resolving := rotateHidden(t)
	step(3)
	old := signingAt(t, h.Server, id)
	if len(old) != 2 {
		t.Fatalf("the first pair does not sign: %v", old)
	}
	*resolving = false
	h.hide[old[0]], h.hide[old[1]] = true, true
	step(1)
	clear(h.hide)
	publish := step(48)
	if got := signingAt(t, h.Server, id); !slices.Equal(got, old) {
		t.Fatalf("signing while the new pair waits: %v, want %v", got, old)
	}
	for _, sel := range old {
		if !slices.Contains(publish, sel) {
			t.Errorf("the record of %s, which signs, is let go: %v", sel, publish)
		}
	}
	*resolving = true
	step(1)
	now := signingAt(t, h.Server, id)
	if len(now) != 2 || slices.Contains(now, old[0]) || slices.Contains(now, old[1]) {
		t.Fatalf("after the new pair resolves the server signs with %v", now)
	}
	if publish = step(int(retireAfter/time.Hour) - 2); !slices.Contains(publish, old[0]) || !slices.Contains(publish, old[1]) {
		t.Errorf("the old records go before a week after the old keys stopped: %v", publish)
	}
	step(4)
	if got := stepsOf(t, st, "example.org"); len(got) != 2 || !slices.Equal(inStep(got, stepSigning), now) {
		t.Errorf("after the week: %v", got)
	}
}

// TestAKeyHiddenPastItsWeekIsStopped: a key that signs is left out of every
// list through its retirement and its week. When it is listed again it is
// known: it has its record, stops, and goes a week later.
func TestAKeyHiddenPastItsWeekIsStopped(t *testing.T) {
	h, id, st, step, _ := rotateHidden(t)
	step(3)
	old := signingAt(t, h.Server, id)
	h.hide[old[0]] = true
	publish := step(int((lostAfter+retireAfter)/time.Hour) + 3)
	if got := stepsOf(t, st, "example.org")[old[0]]; got != stepGone || slices.Contains(publish, old[0]) {
		t.Fatalf("after a week in no list the key is %q, published %v", got, publish)
	}
	if got := signingAt(t, h.Server, id); !slices.Contains(got, old[0]) || len(got) != 3 {
		t.Fatalf("the test did not make its state: the server signs with %v", got)
	}
	clear(h.hide)
	publish = step(1)
	if got := signingAt(t, h.Server, id); slices.Contains(got, old[0]) || len(got) != 2 {
		t.Errorf("the key listed again signs on: %v", got)
	}
	if !slices.Contains(publish, old[0]) {
		t.Errorf("the key listed again has no record for the mail it signed: %v", publish)
	}
	step(int(retireAfter/time.Hour) + 1)
	if _, ok := stepsOf(t, st, "example.org")[old[0]]; ok {
		t.Error("a week after it stopped the key is not removed")
	}
}

// TestAnAbsenceIsCountedPassByPass: passes far apart do not add up, and a
// domain that is removed leaves nothing noted.
func TestAnAbsenceIsCountedPassByPass(t *testing.T) {
	var u unlistedKeys
	t0 := time.Unix(1_000_000, 0)
	u.since("d", "a", t0)
	if got := u.since("d", "a", t0.Add(missGap)); !got.Equal(t0) {
		t.Error("a pass within the gap begins the absence anew")
	}
	late := t0.Add(2*missGap + time.Second)
	if got := u.since("d", "a", late); !got.Equal(late) {
		t.Error("passes further apart than the gap add up")
	}
	u.since("e", "a", late)
	u.forget("d")
	if len(u.at) != 1 {
		t.Errorf("after one domain is removed: %v", u.at)
	}
	u.forget("")
	if len(u.at) != 0 {
		t.Errorf("after mail is removed: %v", u.at)
	}
}

// TestAFaultAtTheStopKeepsTheRecordItsWeek: the pass that stops a returned key
// is broken off, by the store or by the server, before the change or after.
// Whichever it is, the key's record is published for a week from the last hour
// the key signed, though it was first retired long before; and it stops.
func TestAFaultAtTheStopKeepsTheRecordItsWeek(t *testing.T) {
	broken := errors.New("broken off")
	for _, at := range []string{"the store refuses the week", "the server refuses", "the server's answer is lost"} {
		t.Run(at, func(t *testing.T) {
			h, id, st, step, resolving := rotateHidden(t)
			step(3)
			old := signingAt(t, h.Server, id)
			*resolving = false
			h.hide[old[0]], h.hide[old[1]] = true, true
			step(1)
			clear(h.hide)
			step(int(retireAfter/time.Hour) + 24) // retired for longer than a week, and signing
			if got := signingAt(t, h.Server, id); !slices.Equal(got, old) {
				t.Fatalf("the test did not make its state: the server signs with %v", got)
			}

			h.faulty = true
			once := func() error {
				if h.faults > 0 {
					return nil
				}
				return broken
			}
			switch at {
			case "the store refuses the week":
				st.putHook = func(_ string, r DKIMRow) error {
					if r.Selector == old[0] {
						return once()
					}
					return nil
				}
			default:
				h.onStage = func(to provider.DKIMStage, done bool) error {
					if to == provider.Retiring && done == (at == "the server's answer is lost") {
						return once()
					}
					return nil
				}
			}
			*resolving = true
			published := old
			sinceStop := -1 // hours since the first pass that found old[0] stopped
			for hour := range 2 * int(retireAfter/time.Hour) {
				if got := step(1); got != nil {
					published = got
				}
				if slices.Contains(signingAt(t, h.Server, id), old[0]) {
					if !slices.Contains(published, old[0]) {
						t.Fatalf("hour %d: the key signs and its record is let go", hour)
					}
					continue
				}
				sinceStop++
				if sinceStop < int(retireAfter/time.Hour)-1 && !slices.Contains(published, old[0]) {
					t.Fatalf("its record is let go %d hours after it stopped", sinceStop)
				}
			}
			if h.faults != 1 {
				t.Fatalf("%d passes failed; the test makes one", h.faults)
			}
			if sinceStop < 0 || slices.Contains(published, old[0]) {
				t.Errorf("at the end: stopped %v, published %v", sinceStop >= 0, published)
			}
			if got := signingAt(t, h.Server, id); len(got) != 2 {
				t.Errorf("at the end the server signs with %v", got)
			}
		})
	}
}

// TestRemovingMailWithItsDataForgetsWhatOpenedIt: each secret the server's
// set-up sealed goes with its data, and stays with it.
func TestRemovingMailWithItsDataForgetsWhatOpenedIt(t *testing.T) {
	ctx := context.Background()
	for _, purge := range []bool{true, false} {
		m, st, v, _, _, _ := newTestModule(t)
		st.state = &State{Host: "mail.example.net", CreatedAt: 1, Bootstrapped: 1}
		for _, name := range prod(m).Sealed() {
			v.m[sealedServer+name] = []byte("x")
		}
		v.m[sealedKey] = []byte(prod(m).Key)
		if _, err := m.remove(ctx, RemoveAsk{Purge: purge}); err != nil {
			t.Fatalf("purge %v: %v", purge, err)
		}
		for _, name := range prod(m).Sealed() {
			if _, left := v.m[sealedServer+name]; left == purge {
				t.Errorf("purge %v: %s is left: %v", purge, name, left)
			}
		}
	}
}
