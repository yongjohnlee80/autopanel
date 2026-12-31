package mail

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// DKIM, ROTATED BY AUTOPANEL — the core makes each key, hands it to the mail
// server not yet signing, publishes its record, waits until public resolvers
// answer it, and only then has the server sign with it;
// the old key's record stays published a week for mail in flight. A domain
// signs nothing until its first key's record resolves.
//
// Decision: docs/decisions/mail.md#dkim-is-rotated-by-autopanel

// The rotation's timing. Variables so a test need not wait.
var (
	rotateAfter  = 90 * 24 * time.Hour // a key signs this long before the next is made
	retireAfter  = 7 * 24 * time.Hour  // an old key's record stays published this long
	settleBefore = 10 * time.Minute    // a new record is published this long before it is trusted to resolve
	lostAfter    = 24 * time.Hour      // a key no pass has listed for this long is retired
	missGap      = 6 * time.Hour       // passes further apart than this do not add up to a key's absence
)

// The steps of a key's rotation, as mail_dkim keeps them.
const (
	stepIntended  = "intended"  // written before the mail server is asked for it: the key of this name is AutoPanel's
	stepCreated   = "created"   // in the mail server, pending; its record not yet published
	stepPublished = "published" // its record is in the zone; not signing
	stepSigning   = "signing"   // the mail server signs with it
	stepRetired   = "retired"   // no longer signs, or is not to; its record stays published for retireAfter
	stepGone      = "gone"      // the mail server listed no such key for retireAfter: no record, and the row stays, should it come back
)

// DKIMRow is one key's place in its rotation.
type DKIMRow struct {
	Selector string `json:"selector"`
	Step     string `json:"step"`
	Since    int64  `json:"since"` // when it reached Step, Unix seconds
}

// dkimAlgorithm is one key of a pair: its selector's letter and its algorithm.
type dkimAlgorithm struct {
	suffix string
	alg    provider.DKIMAlg
}

// algorithms are the key pair each rotation makes: one selector each (L2).
var algorithms = []dkimAlgorithm{
	{"e", provider.Ed25519},
	{"r", provider.RSA},
}

// algorithmOf is a selector's letter: ap202611e2 is "e" (selectorFor).
func algorithmOf(selector string) string {
	rest := strings.TrimPrefix(selector, "ap")
	if len(rest) < 7 {
		return ""
	}
	return rest[6:7]
}

// newKey makes a private key of alg, PEM (PKCS #8).
func newKey(alg provider.DKIMAlg) (string, error) {
	var key any
	switch alg {
	case provider.Ed25519:
		_, k, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return "", err
		}
		key = k
	case provider.RSA:
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return "", err
		}
		key = k
	default:
		return "", fmt.Errorf("mail: no DKIM algorithm %s", alg)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}

// selectorFor is a new selector for a month: ap202611e, or ap202611e2 when that
// is taken.
func selectorFor(now time.Time, suffix string, taken map[string]bool) string {
	base := "ap" + now.UTC().Format("200601") + suffix
	if !taken[base] {
		return base
	}
	for i := 2; ; i++ {
		if s := base + strconv.Itoa(i); !taken[s] {
			return s
		}
	}
}

// rotate moves one domain's keys along their rotation, and answers the
// selectors whose records the zone must hold now.
func (m *Module) rotate(ctx context.Context, c provider.Server, domain, domainID string, zone []Record) ([]string, error) {
	return m.rotateSaying(ctx, c, domain, domainID, zone, func(error) {})
}

// rotateSaying is rotate, saying through say what an owner should know of
// it that is no failure: a key forgotten, or one the server does not list.
func (m *Module) rotateSaying(ctx context.Context, c provider.Server, domain, domainID string, zone []Record, say func(error)) ([]string, error) {
	rows, err := m.store.DKIM(ctx, domain)
	if err != nil {
		return nil, err
	}
	keys, err := c.DKIMKeys(ctx)
	if err != nil {
		return nil, err
	}
	keyID := map[string]string{}
	taken := map[string]bool{}
	held := map[string]provider.DKIMKey{} // the domain's keys at the server, by selector
	for _, k := range keys {
		if k.DomainID == domainID {
			keyID[k.Selector] = k.ID
			held[k.Selector] = k
			// A selector the server holds is taken, row or no row: a key it
			// took whose row was not written would otherwise be asked for
			// again under the same name, and refused at every pass.
			taken[k.Selector] = true
		}
	}
	now := m.now()
	by := map[string][]DKIMRow{}
	// A row whose key the mail server does not list. A list with none of the
	// domain's keys says with authority that they are gone (a removal that
	// destroyed them and then failed, or rows an older removal left). A list
	// with some of them may be short of one: it forgets nothing by itself,
	// but a key no pass has listed for lostAfter is gone too (a removal that
	// stopped between the two). Forgetting is no withdrawal: such a row is
	// retired, as a rotation retires a key, so its record stays published for
	// retireAfter and then goes, and the domain gets a pair afresh, or the
	// pair in flight its mate, under names not used before. An intent's row,
	// and one retired already, are left as they are.
	for i, r := range rows {
		if _, listed := held[r.Selector]; listed {
			m.unlisted.seen(domain, r.Selector)
			if r.Step == stepGone { // it was not gone: it has its week, and stops below
				r.Step, r.Since = stepRetired, now.Unix()
				if err := m.store.PutDKIM(ctx, domain, r); err != nil {
					return nil, err
				}
				rows[i] = r
				say(fmt.Errorf("the mail server lists the key %s again: it is retired, its record published for %s", r.Selector, retireAfter))
			}
			continue
		}
		if r.Step == stepIntended || r.Step == stepGone {
			continue
		}
		missing := now.Sub(m.unlisted.since(domain, r.Selector, now))
		if r.Step == stepRetired {
			continue
		}
		switch {
		case len(held) == 0:
			say(fmt.Errorf("the mail server holds none of the domain's keys: the key %s is retired, its record kept for %s, and a new pair is made", r.Selector, retireAfter))
		case missing >= lostAfter:
			say(fmt.Errorf("the mail server has not listed the key %s for %s: it is retired, its record kept for %s, and a new key is made", r.Selector, lostAfter, retireAfter))
		default:
			say(fmt.Errorf("the mail server does not list the key %s; it is kept for now, as the server lists the domain's other keys", r.Selector))
			continue
		}
		r.Step, r.Since = stepRetired, now.Unix()
		if err := m.store.PutDKIM(ctx, domain, r); err != nil {
			return nil, err
		}
		rows[i] = r
	}
	for _, r := range rows {
		by[r.Step] = append(by[r.Step], r)
		taken[r.Selector] = true
	}
	oldest := func(rs []DKIMRow) time.Time {
		t := now
		for _, r := range rs {
			if s := time.Unix(r.Since, 0); s.Before(t) {
				t = s
			}
		}
		return t
	}

	// A new pair: for a domain with none, for one whose signing pair is due,
	// and for one whose signing pair has lost a key. And a pair left half made, by a rotation that stopped between its
	// two keys, is made whole: with one key in flight and its mate never
	// made, no later pass would make a pair, and the one key would sign
	// alone until the next rotation.
	// makeKey asks the server for the key sel of a, whose intent row is
	// written. A key the server holds under that name is the one an earlier
	// pass asked for, whose next row was not written; it is taken only when
	// its algorithm is a's. The row then says created.
	makeKey := func(sel string, a dkimAlgorithm) error {
		if k, ok := held[sel]; ok {
			if k.Alg != a.alg {
				return fmt.Errorf("a DKIM key for %s: the mail server holds %s as %s, not %s; remove it there", domain, sel, k.Alg, a.alg)
			}
		} else {
			pemKey, err := newKey(a.alg)
			if err != nil {
				return err
			}
			id, err := c.AddDKIMKey(ctx, domainID, sel, a.alg, pemKey)
			if err != nil {
				return fmt.Errorf("a DKIM key for %s: %w", domain, err)
			}
			keyID[sel] = id
			held[sel] = provider.DKIMKey{ID: id, DomainID: domainID, Selector: sel, Alg: a.alg, Stage: provider.Pending}
		}
		return m.store.PutDKIM(ctx, domain, DKIMRow{Selector: sel, Step: stepCreated, Since: now.Unix()})
	}
	// add writes the intent of a new key, then asks for it. Its row comes
	// before the server is asked: a key the server takes whose next row is
	// not written is known as AutoPanel's by it, and a store that refuses
	// the intent has nothing asked of the server.
	add := func(a dkimAlgorithm) error {
		sel := selectorFor(now, a.suffix, taken)
		if err := m.store.PutDKIM(ctx, domain, DKIMRow{Selector: sel, Step: stepIntended, Since: now.Unix()}); err != nil {
			return err
		}
		taken[sel] = true
		return makeKey(sel, a)
	}
	// The intents an earlier pass wrote and did not see through: each is
	// asked for again, or taken from the server, before anything is new.
	if len(by[stepIntended]) > 0 {
		for _, r := range by[stepIntended] {
			i := slices.IndexFunc(algorithms, func(a dkimAlgorithm) bool { return a.suffix == algorithmOf(r.Selector) })
			if i < 0 {
				return nil, fmt.Errorf("a DKIM key for %s: %s names no algorithm", domain, r.Selector)
			}
			if err := makeKey(r.Selector, algorithms[i]); err != nil {
				return nil, err
			}
		}
		if rows, err = m.store.DKIM(ctx, domain); err != nil {
			return nil, err
		}
		by = map[string][]DKIMRow{}
		for _, r := range rows {
			by[r.Step] = append(by[r.Step], r)
		}
	}
	inFlight := append(append([]DKIMRow{}, by[stepCreated]...), by[stepPublished]...)
	var missing []dkimAlgorithm
	switch {
	case len(inFlight) == 0 && (!wholePair(by[stepSigning]) || now.Sub(oldest(by[stepSigning])) >= rotateAfter):
		missing = algorithms
	case len(inFlight) > 0:
		for _, a := range algorithms {
			if !slices.ContainsFunc(inFlight, func(r DKIMRow) bool { return algorithmOf(r.Selector) == a.suffix }) {
				missing = append(missing, a)
			}
		}
	}
	if len(missing) > 0 {
		for _, a := range missing {
			if err := add(a); err != nil {
				return nil, err
			}
		}
		if rows, err = m.store.DKIM(ctx, domain); err != nil {
			return nil, err
		}
		by = map[string][]DKIMRow{}
		for _, r := range rows {
			by[r.Step] = append(by[r.Step], r)
		}
	}

	// Created keys are published by this pass's keep.
	for _, r := range by[stepCreated] {
		r.Step, r.Since = stepPublished, now.Unix()
		if err := m.store.PutDKIM(ctx, domain, r); err != nil {
			return nil, err
		}
	}

	// Published keys switch once every one's record has settled and
	// resolves, each by its own time: a pair's second key may be made passes
	// after its first. A pass that publishes a key switches none, so a key
	// published alone waits for the mate this pass made.
	stage := func(sel string, to provider.DKIMStage) error {
		if err := c.SetDKIMStage(ctx, keyID[sel], to); err != nil {
			return err
		}
		k := held[sel]
		k.Stage = to
		held[sel] = k
		return nil
	}
	if pub := by[stepPublished]; len(pub) > 0 && len(by[stepCreated]) == 0 {
		ready := true
		for _, r := range pub {
			if now.Sub(time.Unix(r.Since, 0)) < settleBefore {
				ready = false
				break
			}
			want := dkimFromZone(zone, domain, []string{r.Selector})
			if keyID[r.Selector] == "" || len(want) != 1 || !m.resolves(ctx, want[0]) {
				ready = false
				break
			}
		}
		if ready {
			for _, r := range pub {
				if err := stage(r.Selector, provider.Active); err != nil {
					return nil, err
				}
			}
			for _, r := range by[stepSigning] {
				// A key the server does not list cannot be told to stop. It is
				// told when it is listed again (below).
				if keyID[r.Selector] != "" {
					if err := stage(r.Selector, provider.Retiring); err != nil {
						return nil, err
					}
				}
				r.Step, r.Since = stepRetired, now.Unix()
				if err := m.store.PutDKIM(ctx, domain, r); err != nil {
					return nil, err
				}
			}
			for _, r := range pub {
				r.Step, r.Since = stepSigning, now.Unix()
				if err := m.store.PutDKIM(ctx, domain, r); err != nil {
					return nil, err
				}
			}
			m.log.Info("mail: DKIM keys signing", "domain", domain)
		}
	}

	if rows, err = m.store.DKIM(ctx, domain); err != nil {
		return nil, err
	}
	signs := make([]DKIMRow, 0, len(algorithms)) // the keys known to sign now
	for _, r := range rows {
		if r.Step == stepSigning && held[r.Selector].Stage == provider.Active {
			signs = append(signs, r)
		}
	}
	for _, r := range rows {
		if r.Step != stepRetired {
			continue
		}
		k, listed := held[r.Selector]
		// Retired while it was not listed, and signing: it stops once a pair
		// signs in its place, and not before, or the domain would sign with
		// nothing. Its week begins when it stops.
		if listed && k.Stage == provider.Active {
			if !wholePair(signs) {
				continue
			}
			// The week is written before the server is told: a store that
			// refuses it leaves the key signing, to be told by the next pass,
			// and a server that refuses has its week written anew then.
			r.Since = now.Unix()
			if err := m.store.PutDKIM(ctx, domain, r); err != nil {
				return nil, err
			}
			if err := stage(r.Selector, provider.Retiring); err != nil {
				return nil, err
			}
			continue
		}
		// Retired keys go once mail they signed has had its week.
		if now.Sub(time.Unix(r.Since, 0)) < retireAfter {
			continue
		}
		if listed {
			if err := c.RemoveDKIMKey(ctx, k.ID); err != nil {
				return nil, err
			}
			if err := m.store.DeleteDKIM(ctx, domain, r.Selector); err != nil {
				return nil, err
			}
			continue
		}
		// Not AutoPanel's to remove, for it is not listed. Lists without it
		// for a whole week, with no long gap between them, are taken as word
		// that it is gone. The row stays, so that it is known should it come
		// back; it goes with the domain.
		if now.Sub(m.unlisted.since(domain, r.Selector, now)) >= retireAfter {
			r.Step, r.Since = stepGone, now.Unix()
			if err := m.store.PutDKIM(ctx, domain, r); err != nil {
				return nil, err
			}
			m.unlisted.seen(domain, r.Selector)
		}
	}

	rows, err = m.store.DKIM(ctx, domain)
	if err != nil {
		return nil, err
	}
	var publish []string
	for _, r := range keyRows(rows) {
		publish = append(publish, r.Selector)
	}
	return publish, nil
}

// wholePair reports whether rows hold a key of each algorithm.
func wholePair(rows []DKIMRow) bool {
	for _, a := range algorithms {
		if !slices.ContainsFunc(rows, func(r DKIMRow) bool { return algorithmOf(r.Selector) == a.suffix }) {
			return false
		}
	}
	return true
}

// unlistedKeys is since when each key of a row has been in no list of the
// mail server's, pass after pass. It is in memory only: a core started again
// counts anew, which keeps a key longer and never gives one up sooner.
type unlistedKeys struct {
	mu sync.Mutex
	at map[[2]string]missed // by domain and selector
}

// missed is a key's absence: the first pass that missed it and the last.
type missed struct{ first, last time.Time }

// since notes that a pass missed the key now, and answers since when passes
// have, none more than missGap after the one before.
func (u *unlistedKeys) since(domain, selector string, now time.Time) time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	k := [2]string{domain, selector}
	a, ok := u.at[k]
	if !ok || now.Sub(a.last) > missGap {
		a.first = now
	}
	a.last = now
	if u.at == nil {
		u.at = map[[2]string]missed{}
	}
	u.at[k] = a
	return a.first
}

// seen ends a key's absence: it is listed again, or given up.
func (u *unlistedKeys) seen(domain, selector string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.at, [2]string{domain, selector})
}

// forget drops what is noted of a domain that is removed, or of every one
// for "": one added again later starts with nothing against its keys.
func (u *unlistedKeys) forget(domain string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for k := range u.at {
		if domain == "" || k[0] == domain {
			delete(u.at, k)
		}
	}
}

// keyRows are the rows of keys there are: an intent's row names a key the
// mail server may never have made, whose record is nobody's to publish, and a
// key that is gone has none.
func keyRows(rows []DKIMRow) []DKIMRow {
	out := make([]DKIMRow, 0, len(rows))
	for _, r := range rows {
		if r.Step != stepIntended && r.Step != stepGone {
			out = append(out, r)
		}
	}
	return out
}

// resolves reports whether public resolvers answer a DKIM record with the key
// it should hold.
func (m *Module) resolves(ctx context.Context, r Record) bool {
	want := ""
	for _, part := range strings.Split(r.Value, ";") {
		if p := strings.TrimSpace(part); strings.HasPrefix(p, "p=") {
			want = p
		}
	}
	if want == "" {
		return false
	}
	got, err := m.host.ResolveTXT(ctx, r.Name)
	if err != nil {
		return false
	}
	for _, t := range got {
		if strings.Contains(strings.ReplaceAll(t, " ", ""), want) {
			return true
		}
	}
	return false
}
