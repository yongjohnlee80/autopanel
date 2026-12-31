package mail

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// DNS AND ITS RECORDS — every record a mail domain needs is kept in its zone
// by the core: published when the domain is added, kept in step, and only
// ever the records it published itself. A record of the same kind that
// AutoPanel did not write is never touched or given a sibling: the domain's
// records show it as different until the administrator takes it over.
//
// Decision: docs/decisions/mail.md#dns-is-kept-by-autopanel

// Record is one DNS record in zone-file terms: a fully qualified name without
// its final dot, a type, and the data as a zone file writes it after the type
// (MX "10 mail.example.com", SRV "0 1 993 mail.example.com", TXT its text
// unquoted, A an address). The mail server's Records answer them so.
type Record = provider.Record

// Remote is a record as the DNS provider holds it.
type Remote struct {
	ID string
	Record
}

// DNS is the zone's provider: Cloudflare, through the sealed token.
type DNS interface {
	// Zone is the provider's handle for the zone that holds name.
	Zone(ctx context.Context, name string) (string, error)
	Records(ctx context.Context, zone string) ([]Remote, error)
	Create(ctx context.Context, zone string, r Record) (id string, err error)
	Update(ctx context.Context, zone, id string, r Record) error
	Delete(ctx context.Context, zone, id string) error
}

// ErrNoDNS is a DNS with no token to publish with: every record is manual.
var ErrNoDNS = errors.New("mail: no DNS token: records are published by hand")

// ErrRecordsPublished refuses to remove mail while records AutoPanel
// published are in a zone and there is no token to withdraw them with.
var ErrRecordsPublished = errors.New("mail: records AutoPanel published cannot be withdrawn: no DNS token")

// Owned is a record AutoPanel published, as the store keeps it.
type Owned struct {
	Record
	RemoteID string
	Merged   bool // AutoPanel added to a record that was there (SPF), and did not create it
}

// RecordView is one record a domain needs, and where it stands.
type RecordView struct {
	Record
	Found string `json:"found"` // what the zone holds of that kind, when it is not Value
	State string `json:"state"` // ok, publishing, different, manual, failed
	Why   string `json:"why"`   // what the record is for
	Error string `json:"error,omitempty"`
}

func fqdn(n string) string { return strings.ToLower(strings.TrimSuffix(n, ".")) }

// --- what a domain needs ----------------------------------------------------

// kind tells records of one type apart where a name may hold several that
// mean different things: an apex holds an SPF TXT beside a verification TXT.
func kind(r Record) string {
	if r.Type != "TXT" {
		return r.Type
	}
	v := strings.ToLower(strings.TrimSpace(r.Value))
	for _, p := range []string{"v=spf1", "v=dmarc1", "v=tlsrptv1", "v=dkim1", "v=stsv1"} {
		if strings.HasPrefix(v, p) {
			return "TXT " + p
		}
	}
	return "TXT"
}

// why says what a record is for, in the panel's words.
func why(r Record) string {
	switch k := kind(r); {
	case r.Type == "MX":
		return "receives mail"
	case k == "TXT v=spf1":
		return "says who may send (SPF)"
	case k == "TXT v=dmarc1":
		return "says what to do with mail that fails (DMARC)"
	case k == "TXT v=dkim1":
		return "signs mail (DKIM)"
	case k == "TXT v=tlsrptv1":
		return "asks for TLS failure reports"
	case r.Type == "SRV":
		return "lets mail apps find the server"
	case r.Type == "A" || r.Type == "AAAA":
		return "the mail host's address"
	}
	return ""
}

// served is what a domain's zone must hold, from Stalwart's zone file: only
// what this host serves, DKIM never from here (AutoPanel publishes a key's
// record when its rotation says so), and DMARC with AutoPanel's policy.
func served(zone []Record, domain, host, dmarc string) []Record {
	var out []Record
	for _, r := range zone {
		switch {
		case r.Type == "MX" && r.Name == domain:
			out = append(out, r)
		case kind(r) == "TXT v=spf1" && r.Name == domain:
			out = append(out, Record{Name: domain, Type: "TXT", Value: "v=spf1 a:" + host + " -all"})
		case r.Type == "SRV" && (r.Name == "_imaps._tcp."+domain || r.Name == "_submissions._tcp."+domain):
			out = append(out, r)
		case kind(r) == "TXT v=tlsrptv1" && r.Name == "_smtp._tls."+domain:
			out = append(out, r)
		}
	}
	if dmarc == "" {
		dmarc = "quarantine"
	}
	out = append(out,
		Record{Name: "_dmarc." + domain, Type: "TXT", Value: "v=DMARC1; p=" + dmarc + "; rua=mailto:postmaster@" + domain},
		Record{Name: "_submission._tcp." + domain, Type: "SRV", Value: "0 1 587 " + host})
	sort.Slice(out, func(i, j int) bool { return out[i].Name+out[i].Type < out[j].Name+out[j].Type })
	return out
}

// dkimFromZone is the DKIM record of each selector named, from Stalwart's
// zone file (which writes it with the public key Stalwart derived).
func dkimFromZone(zone []Record, domain string, selectors []string) []Record {
	want := map[string]bool{}
	for _, s := range selectors {
		want[s+"._domainkey."+domain] = true
	}
	var out []Record
	for _, r := range zone {
		if want[r.Name] && kind(r) == dkimKind { // a TXT there that is no DKIM key is no key's record
			out = append(out, r)
		}
	}
	return out
}

// dkimKind is a DKIM key's record, as keep tells records apart (kind).
const dkimKind = "TXT v=dkim1"

// noLongerPublished are the kinds of record (kind) this build no longer
// publishes. A release that stops publishing one names it here, and a pass
// withdraws what AutoPanel published of it. Empty: none has been dropped.
var noLongerPublished = map[string]bool{}

// wanted is what a pass keeps for owner: want, the DKIM records of the keys
// named, and every record AutoPanel published for owner that this pass did
// not give, kept as it was published (answered in kept). It withdraws two
// things: a DKIM record whose key a rotation that ended well (sure) no longer
// names, and a record of a kind in noLongerPublished. (The third named
// reason, a kind not the host's under the host's name, is keepHost's, which
// gives wanted only the host's own; and the host's A is let go by handOver.)
// A record the
// pass did not give for any other reason (an export short of it, a read that
// failed, a host that shares a domain's name) is no word that it is gone:
// withdrawing a record is for a removal someone asked for. Records are
// matched by name and kind, as keep matches them.
func wanted(owner string, want, zone []Record, named []string, sure bool, owned []Owned) ([]Record, []Owned) {
	want = append(want, dkimFromZone(zone, owner, named)...)
	// One record a name and kind, the first given: Stalwart's zone file
	// lists the mail host's SPF and its domain's at one name when the host
	// is the domain, and keep would publish both (two SPF records are an
	// error to every receiver).
	have := map[string]bool{}
	given := want
	want = nil
	for _, w := range given {
		if k := fqdn(w.Name) + " " + kind(w); !have[k] {
			have[k] = true
			want = append(want, w)
		}
	}
	isNamed := map[string]bool{}
	for _, s := range named {
		isNamed[fqdn(s+"._domainkey."+owner)] = true
	}
	var kept []Owned
	for _, o := range owned {
		name, k := fqdn(o.Name), kind(o.Record)
		switch {
		case have[name+" "+k]:
			continue
		case noLongerPublished[k]:
			continue // withdrawn: a kind this build no longer publishes
		case k == dkimKind && sure && !isNamed[name]:
			continue // withdrawn: a key a rotation that ended well retired
		}
		want = append(want, o.Record)
		have[name+" "+k] = true
		kept = append(kept, o)
	}
	return want, kept
}

// keepHost keeps the mail host's own records, for a host that is no mail
// domain (the domains were read): its A and its SPF, and nothing else under
// its name. A record AutoPanel published there of another kind was a
// domain's, when the host was one, and is withdrawn. Its A is carried
// forward when the address could not be read (ipErr); when it was read and
// there is none to give, the A is handed over (handOver). keep is the keep to
// use: a pass's (keepIfOurs, which keeps nothing once mail was removed since
// the pass began), or a removal's own.
func (m *Module) keepHost(ctx context.Context, host, ip string, ipErr error, fail func(string, error),
	keep func(ctx context.Context, owner string, want []Record) ([]RecordView, error)) []RecordView {
	owned, err := m.store.Owned(ctx, host)
	if err != nil {
		fail(host+" DNS", err)
		return nil
	}
	if owned, err = m.handOver(ctx, host, owned, ip, ipErr, fail); err != nil {
		fail(host+" DNS", err)
		return nil
	}
	var own []Owned
	for _, o := range owned {
		if o.Type == "A" || kind(o.Record) == "TXT v=spf1" {
			own = append(own, o)
		}
	}
	// The host's keep names no keys: it has no word on a DKIM record (sure false).
	want, kept := wanted(host, hostRecords(host, ip), nil, nil, false, own)
	sayKept(fail, host, kept)
	views, err := keep(ctx, host, want)
	if err != nil && !errors.Is(err, ErrNoDNS) {
		fail(host+" DNS", err)
	}
	return views
}

// handOver gives the mail host's A record to the administrator when the
// host's address was read and there is none to give: no global IPv4, or
// several (PublicIPv4). AutoPanel forgets that it published it and leaves it
// where it is, as it is: it may still be right, and its owner may change it
// now. Carried forward instead, it was rewritten at every pass, over any
// edit. It answers owned without it.
func (m *Module) handOver(ctx context.Context, host string, owned []Owned, ip string, ipErr error, fail func(string, error)) ([]Owned, error) {
	if ip != "" || ipErr != nil {
		return owned, nil
	}
	var out []Owned
	for _, o := range owned {
		if o.Type == "A" && fqdn(o.Name) == fqdn(host) {
			if err := m.store.DeleteOwned(ctx, host, o.Name, o.Type, o.RemoteID); err != nil {
				return nil, err
			}
			fail(host+" DNS", fmt.Errorf("A %s %s is left to the administrator: the host has no one public IPv4 address, and AutoPanel no longer keeps it", o.Name, o.Value))
			continue
		}
		out = append(out, o)
	}
	return out, nil
}

// hostRecords are the mail host's own: its address, and an SPF of its own
// (mail it sends as itself: bounces).
func hostRecords(host, ipv4 string) []Record {
	var out []Record
	if ipv4 != "" {
		out = append(out, Record{Name: host, Type: "A", Value: ipv4})
	}
	return append(out, Record{Name: host, Type: "TXT", Value: "v=spf1 a -all"})
}

// --- keeping a zone in step ------------------------------------------------

// same reports whether two values say the same, as DNS compares them.
func same(a, b Record) bool {
	if a.Type != b.Type || a.Name != b.Name {
		return false
	}
	norm := func(v string) string {
		return strings.Join(strings.Fields(strings.TrimSuffix(strings.ToLower(v), ".")), " ")
	}
	if a.Type == "TXT" {
		return strings.Join(strings.Fields(a.Value), " ") == strings.Join(strings.Fields(b.Value), " ")
	}
	return norm(a.Value) == norm(b.Value)
}

// keep makes zone hold want for one owner (a domain, or the mail host), and
// answers each record's state. It changes only records owned names; a record
// owned that is no longer wanted is deleted.
func (m *Module) keep(ctx context.Context, owner string, want []Record) ([]RecordView, error) {
	views := make([]RecordView, 0, len(want))
	for _, w := range want {
		views = append(views, RecordView{Record: w, State: "manual", Why: why(w)})
	}
	if m.dns == nil {
		return views, ErrNoDNS
	}
	zone, err := m.dns.Zone(ctx, owner)
	if err != nil {
		if !errors.Is(err, ErrNoDNS) {
			for i := range views {
				views[i].Error = err.Error()
			}
		}
		return views, err
	}
	remote, err := m.dns.Records(ctx, zone)
	if err != nil {
		return views, err
	}
	owned, err := m.store.Owned(ctx, owner)
	if err != nil {
		return views, err
	}
	ownedBy := map[string]Owned{}
	for _, o := range owned {
		ownedBy[o.Name+" "+o.Type+" "+kind(o.Record)] = o
	}
	for i, w := range want {
		k := w.Name + " " + w.Type + " " + kind(w)
		o, isOwned := ownedBy[k]
		delete(ownedBy, k)
		var kin []Remote // the zone's records of w's name, type and kind
		for _, r := range remote {
			if r.Name == w.Name && r.Type == w.Type && kind(r.Record) == kind(w) {
				kin = append(kin, r)
			}
		}
		var match, mine *Remote
		var foreign []Remote
		for j := range kin {
			switch {
			case isOwned && kin[j].ID == o.RemoteID:
				mine = &kin[j]
			case same(kin[j].Record, w):
				match = &kin[j]
			default:
				foreign = append(foreign, kin[j])
			}
		}
		v := &views[i]
		switch {
		case len(foreign) > 0: // never beside, nor over, a record AutoPanel did not write (H2)
			v.State, v.Found = "different", foreign[0].Value
		case mine != nil && o.Merged: // someone's SPF that AutoPanel added itself to (L1)
			v.Record.Value = o.Value
			if same(mine.Record, o.Record) {
				v.State = "ok"
			} else {
				v.State, v.Found = "different", mine.Value
			}
		case mine != nil && same(mine.Record, w):
			v.State = "ok"
		case mine != nil:
			if err := m.dns.Update(ctx, zone, mine.ID, w); err != nil {
				v.State, v.Error = "failed", err.Error()
				continue
			}
			v.State = "publishing"
			if err := m.store.PutOwned(ctx, owner, Owned{Record: w, RemoteID: mine.ID, Merged: o.Merged}); err != nil {
				return views, err
			}
		case match != nil:
			v.State = "ok" // the zone holds it already, as AutoPanel would have written it
		default:
			id, err := m.dns.Create(ctx, zone, w)
			if err != nil {
				v.State, v.Error = "failed", err.Error()
				continue
			}
			v.State = "publishing"
			if err := m.store.PutOwned(ctx, owner, Owned{Record: w, RemoteID: id}); err != nil {
				return views, err
			}
		}
	}
	// Owned records no longer wanted (a retired DKIM key, a removed domain).
	// One the provider will not delete does not keep the others published:
	// each is tried, the store goes on naming what was not deleted, and that
	// one is asked again at the next pass.
	//
	// A record is withdrawn only while it still holds what AutoPanel
	// published. One that was changed in place since (the provider keeps its
	// id) is someone's record now: a removed domain's MX pointed at another
	// mail provider, say. It is left as it is, forgotten, and said, once.
	// The withdrawal may come long after the removal, when a token is set
	// again: deleting by the id alone would then delete a live record of a
	// domain that is no longer mail's.
	//
	// And a row is forgotten only while it still names the record that was
	// withdrawn (DeleteOwned). The rows were read before the provider was
	// asked; a pass that publishes the same name meanwhile, in place of a
	// record that was gone at the provider, writes its new record into that
	// row. Forgetting the row by its name alone would leave that record
	// published with nothing that names it.
	inZone := map[string]Record{}
	for _, r := range remote {
		inZone[r.ID] = r.Record
	}
	var kept []string
	var why error
	var changed []Record
	for _, o := range ownedBy {
		if o.Merged {
			// AutoPanel added to someone else's record: it gives the record back
			// as it found it is beyond what it knows, so it leaves it.
			if err := m.store.DeleteOwned(ctx, owner, o.Name, o.Type, o.RemoteID); err != nil {
				return views, err
			}
			continue
		}
		if now, there := inZone[o.RemoteID]; there && !same(now, o.Record) {
			changed = append(changed, now)
			m.log.Warn("mail: a record AutoPanel published was changed since, and is left as it is", "type", o.Type, "name", o.Name)
		} else if err := m.dns.Delete(ctx, zone, o.RemoteID); err != nil && !notFound(err) {
			// (not in the zone's list: gone already, and Delete says so)
			if kept = append(kept, o.Type+" "+o.Name); why == nil {
				why = err
			}
			continue
		}
		if err := m.store.DeleteOwned(ctx, owner, o.Name, o.Type, o.RemoteID); err != nil {
			return views, err
		}
	}
	if why != nil {
		slices.Sort(kept)
		return views, fmt.Errorf("deleting %s: %w", strings.Join(kept, ", "), why)
	}
	if len(changed) > 0 {
		return views, &ChangedSince{Records: changed}
	}
	return views, nil
}

// ChangedSince is what a withdrawal answers when it left records as they
// are: AutoPanel published them, and they hold something else now. Nothing
// failed, and nothing is left to do: the records are no longer AutoPanel's,
// and its store has forgotten them. It is an error so that it is said, once,
// by whoever asked for the withdrawal.
type ChangedSince struct {
	Records []Record // as the zone holds them now
}

func (c *ChangedSince) Error() string {
	names := make([]string, 0, len(c.Records))
	for _, r := range c.Records {
		names = append(names, r.Type+" "+r.Name)
	}
	slices.Sort(names)
	return "left as they are, changed since AutoPanel published them and no longer its own: " + strings.Join(names, ", ")
}

// published answers the owners of the records AutoPanel created in a zone and
// has not withdrawn: what removing mail has to withdraw. A record it only
// added itself to (someone's SPF) is left as it is, and takes no DNS to
// forget.
func (m *Module) published(ctx context.Context) ([]string, error) {
	owners, err := m.store.Owners(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, o := range owners {
		owned, err := m.store.Owned(ctx, o)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(owned, func(r Owned) bool { return !r.Merged }) {
			out = append(out, o)
		}
	}
	return out, nil
}

// cannotWithdraw answers why name's records cannot be withdrawn, where that
// is known before the provider is asked: the vault is locked, or there is no
// DNS token. A locked vault is not a missing token: one may be sealed in it,
// and the DNS client answers "no token" for either. Nil when neither.
func (m *Module) cannotWithdraw(ctx context.Context, name string) error {
	if _, err := m.vault.Get(ctx, sealedConfig); errors.Is(err, ErrLocked) {
		return ErrLocked
	}
	if m.tokenless(ctx, name) {
		return ErrRecordsPublished
	}
	return nil
}

// tokenless reports whether there is no DNS token to reach name's zone with.
// A provider that fails some other way is not that: it may answer next time.
func (m *Module) tokenless(ctx context.Context, name string) bool {
	if m.dns == nil {
		return true
	}
	_, err := m.dns.Zone(ctx, name)
	return errors.Is(err, ErrNoDNS)
}

// notFound reports a provider's answer that the record is gone already.
func notFound(err error) bool {
	return err != nil && (strings.Contains(err.Error(), " 404") || strings.Contains(err.Error(), "81044"))
}

// --- taking a record over ----------------------------------------------------

// mergeSPF adds a:host to an SPF record before its all term, and refuses a
// record that would then pass SPF's limit of 10 DNS lookups (L1).
func mergeSPF(existing, host string) (string, error) {
	terms := strings.Fields(existing)
	if len(terms) == 0 || !strings.EqualFold(terms[0], "v=spf1") {
		return "", errors.New("not an SPF record")
	}
	lookups := 1 // the term added
	for _, t := range terms[1:] {
		bare := strings.TrimLeft(strings.ToLower(t), "+-~?")
		if bare == "a:"+host || bare == "a:"+host+"." {
			return existing, nil // there already
		}
		for _, p := range []string{"include:", "a", "mx", "ptr", "exists:", "redirect="} {
			if bare == p || strings.HasPrefix(bare, p+":") || strings.HasPrefix(bare, p+"/") || (strings.HasSuffix(p, ":") || strings.HasSuffix(p, "=")) && strings.HasPrefix(bare, p) {
				lookups++
				break
			}
		}
	}
	if lookups > 10 {
		return "", fmt.Errorf("adding a:%s would make %d DNS lookups, past SPF's limit of 10", host, lookups)
	}
	out := []string{terms[0]}
	added := false
	for _, t := range terms[1:] {
		if !added && strings.HasSuffix(strings.ToLower(t), "all") {
			out = append(out, "a:"+host)
			added = true
		}
		out = append(out, t)
	}
	if !added {
		out = append(out, "a:"+host)
	}
	merged := strings.Join(out, " ")
	if len(merged) > 255 {
		return "", errors.New("the merged SPF record would pass 255 characters")
	}
	return merged, nil
}

// takeover replaces, in owner's zone, the records of w's name, type and kind
// that AutoPanel did not write, after the panel showed them: an SPF record is
// merged (AutoPanel adds itself to it); any other kind is deleted, and the
// next keep publishes w. host is the mail host, for the SPF merge.
func (m *Module) takeover(ctx context.Context, owner, host string, w Record) error {
	if m.dns == nil {
		return ErrNoDNS
	}
	zone, err := m.dns.Zone(ctx, owner)
	if err != nil {
		return err
	}
	remote, err := m.dns.Records(ctx, zone)
	if err != nil {
		return err
	}
	owned, err := m.store.Owned(ctx, owner)
	if err != nil {
		return err
	}
	mine := map[string]bool{}
	for _, o := range owned {
		mine[o.RemoteID] = true
	}
	var foreign []Remote
	for _, r := range remote {
		if r.Name == w.Name && r.Type == w.Type && kind(r.Record) == kind(w) && !mine[r.ID] && !same(r.Record, w) {
			foreign = append(foreign, r)
		}
	}
	if len(foreign) == 0 {
		return nil
	}
	if kind(w) == "TXT v=spf1" {
		merged, err := mergeSPF(foreign[0].Value, host)
		if err != nil {
			return err
		}
		r := Record{Name: w.Name, Type: "TXT", Value: merged}
		if err := m.dns.Update(ctx, zone, foreign[0].ID, r); err != nil {
			return err
		}
		return m.store.PutOwned(ctx, owner, Owned{Record: r, RemoteID: foreign[0].ID, Merged: true})
	}
	for _, f := range foreign {
		if err := m.dns.Delete(ctx, zone, f.ID); err != nil && !notFound(err) {
			return err
		}
	}
	return nil
}
