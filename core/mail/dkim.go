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
)

// The steps of a key's rotation, as mail_dkim keeps them.
const (
	stepCreated   = "created"   // in the mail server, pending; its record not yet published
	stepPublished = "published" // its record is in the zone; not signing
	stepSigning   = "signing"   // the mail server signs with it
	stepRetired   = "retired"   // no longer signs; its record stays published for retireAfter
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

// ourSelector says whether sel is of selectorFor's form: "ap", a year and
// month, an algorithm's letter, and a number when the name was taken.
func ourSelector(sel string) bool {
	rest, ok := strings.CutPrefix(sel, "ap")
	if !ok || len(rest) < 7 {
		return false
	}
	if _, err := strconv.ParseUint(rest[:6], 10, 32); err != nil {
		return false
	}
	if !slices.ContainsFunc(algorithms, func(a dkimAlgorithm) bool { return a.suffix == rest[6:7] }) {
		return false
	}
	if n := rest[7:]; n != "" {
		if _, err := strconv.ParseUint(n, 10, 32); err != nil {
			return false
		}
	}
	return true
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
	for _, k := range keys {
		if k.DomainID == domainID {
			keyID[k.Selector] = k.ID
			// A selector the server holds is taken, row or no row: a key it
			// took whose row was not written would otherwise be asked for
			// again under the same name, and refused at every pass.
			taken[k.Selector] = true
		}
	}
	now := m.now()
	by := map[string][]DKIMRow{}
	rowed := map[string]bool{}
	for _, r := range rows {
		by[r.Step] = append(by[r.Step], r)
		taken[r.Selector] = true
		rowed[r.Selector] = true
	}
	// A key the server took whose row the store did not write: one of
	// AutoPanel's by its name, and pending, so it has never signed. Its row
	// is written now, as created, and it is not made again: a store that
	// went on refusing the row would otherwise have a new key made at the
	// server at every pass.
	for _, k := range keys {
		if k.DomainID != domainID || rowed[k.Selector] || k.Stage != provider.Pending || !ourSelector(k.Selector) {
			continue
		}
		r := DKIMRow{Selector: k.Selector, Step: stepCreated, Since: now.Unix()}
		if err := m.store.PutDKIM(ctx, domain, r); err != nil {
			return nil, err
		}
		by[stepCreated] = append(by[stepCreated], r)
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

	// A new pair: for a domain with none, and for one whose signing pair is
	// due. And a pair left half made, by a rotation that stopped between its
	// two keys, is made whole: with one key in flight and its mate never
	// made, no later pass would make a pair, and the one key would sign
	// alone until the next rotation.
	add := func(a dkimAlgorithm) error {
		sel := selectorFor(now, a.suffix, taken)
		pemKey, err := newKey(a.alg)
		if err != nil {
			return err
		}
		id, err := c.AddDKIMKey(ctx, domainID, sel, a.alg, pemKey)
		if err != nil {
			return fmt.Errorf("a DKIM key for %s: %w", domain, err)
		}
		keyID[sel] = id
		taken[sel] = true
		return m.store.PutDKIM(ctx, domain, DKIMRow{Selector: sel, Step: stepCreated, Since: now.Unix()})
	}
	inFlight := append(append([]DKIMRow{}, by[stepCreated]...), by[stepPublished]...)
	var missing []dkimAlgorithm
	switch {
	case len(inFlight) == 0 && (len(by[stepSigning]) == 0 || now.Sub(oldest(by[stepSigning])) >= rotateAfter):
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
	if pub := by[stepPublished]; len(pub) > 0 && len(by[stepCreated]) == 0 {
		ready := true
		for _, r := range pub {
			if now.Sub(time.Unix(r.Since, 0)) < settleBefore {
				ready = false
				break
			}
			want := dkimFromZone(zone, domain, []string{r.Selector})
			if len(want) != 1 || !m.resolves(ctx, want[0]) {
				ready = false
				break
			}
		}
		if ready {
			for _, r := range pub {
				if err := c.SetDKIMStage(ctx, keyID[r.Selector], provider.Active); err != nil {
					return nil, err
				}
			}
			for _, r := range by[stepSigning] {
				if err := c.SetDKIMStage(ctx, keyID[r.Selector], provider.Retiring); err != nil {
					return nil, err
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

	// Retired keys go once mail they signed has had its week.
	for _, r := range by[stepRetired] {
		if now.Sub(time.Unix(r.Since, 0)) < retireAfter {
			continue
		}
		if id := keyID[r.Selector]; id != "" {
			if err := c.RemoveDKIMKey(ctx, id); err != nil {
				return nil, err
			}
		}
		if err := m.store.DeleteDKIM(ctx, domain, r.Selector); err != nil {
			return nil, err
		}
	}

	rows, err = m.store.DKIM(ctx, domain)
	if err != nil {
		return nil, err
	}
	var publish []string
	for _, r := range rows {
		publish = append(publish, r.Selector)
	}
	return publish, nil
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
