package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// THE MAIL HOST'S CERTIFICATE AND ITS RECORDS — once mail is set up, a pass
// every hour (and after a change) hands Stalwart the mail host's certificate
// from AutoPanel's own manager, moves each domain's DKIM keys along, and keeps
// every domain's zone and the mail host's in step.
//
// Decision: docs/decisions/mail.md#the-mail-hosts-certificate-is-autopanels

// Certs is AutoPanel's certificate manager, for the mail host's name: it
// answers the certificate it holds, obtaining it first when it has none.
type Certs interface {
	For(ctx context.Context, host string) (*tls.Certificate, error)
}

// syncEvery is how often the pass runs. A variable so a test need not wait.
var syncEvery = time.Hour

// Sync is the last pass's result, for mail.records and mail.status.
type Sync struct {
	At          int64                   `json:"at"` // Unix seconds; 0 before the first
	Certificate string                  `json:"certificate"`
	Records     map[string][]RecordView `json:"records"` // by owner: each domain, and the mail host
	DKIM        map[string][]DKIMRow    `json:"dkim"`
	Errors      []string                `json:"errors"`
	// Address is the host's public address, and Reverse the names it resolves
	// back to: a mail host whose address does not name it back is refused by
	// many receivers. ReverseKnown is false when the lookup itself failed.
	Address      string   `json:"address"`
	Reverse      []string `json:"reverse"`
	ReverseKnown bool     `json:"reverse_known"`
	// Port25 is whether a connection out to port 25 got through: "ok",
	// "blocked", or "" before the first try.
	Port25 string `json:"port25"`
	// Sender is whether who is signed in is held to their own address in what
	// they send: "held", "theirs" where the server's administrator has a rule
	// of their own, or why it is not; "" while the server was not asked.
	Sender string `json:"sender"`
}

// port25Every is how often the way out to port 25 is tried once it works: a
// provider's block does not come and go by the hour.
const port25Every = 24 * time.Hour

type syncState struct {
	mu   sync.Mutex
	last Sync
	kick chan struct{}

	port25At time.Time // when the way out to port 25 was last tried: the pass's, and cleared by a removal of mail
}

// kickSync asks for a pass now (after a change), without waiting for it.
func (m *Module) kickSync() {
	select {
	case m.sync.kick <- struct{}{}:
	default:
	}
}

func (m *Module) lastSync() Sync {
	m.sync.mu.Lock()
	defer m.sync.mu.Unlock()
	return m.sync.last
}

// syncAll runs one pass. It needs the vault (the API key, the DNS token).
func (m *Module) syncAll(ctx context.Context, st State) Sync {
	return m.syncFor(ctx, st, m.removals())
}

// syncFor is a pass for the mail st is, began being the count of mail's
// removals read together with st (observe). A removal of mail between that
// reading and any step of the pass that publishes, and the pass publishes
// nothing more (keepIfOurs). syncAll reads the count as it begins, which is
// right for a caller that has just read st itself and holds nothing that
// could let a removal in between: a test.
func (m *Module) syncFor(ctx context.Context, st State, began uint64) Sync {
	out := Sync{At: m.now().Unix(), Records: map[string][]RecordView{}, DKIM: map[string][]DKIMRow{}, Errors: []string{}}
	fail := func(what string, err error) { out.Errors = append(out.Errors, what+": "+err.Error()) }
	c := m.client()

	cfg, _ := m.config(ctx)
	domains, err := m.store.Domains(ctx)
	domainsRead := err == nil
	if err != nil {
		fail("the domains", err)
	}
	theirs, err := c.Domains(ctx)
	m.noteAccess(err)
	if err != nil {
		fail("the mail server's domains", err)
	}
	ids := map[string]string{}
	for _, d := range theirs {
		ids[d.Name] = d.ID
	}
	ip, ipErr := m.host.PublicIPv4(ctx)
	if ipErr != nil {
		fail("the mail host's address", ipErr)
	}
	// A mail host whose name is also a mail domain's is one owner of records:
	// its address goes with the domain's records, in the domain's one keep.
	// Kept apart, the host's keep wanted only its own two records and
	// withdrew the domain's under the same owner. The host's own SPF is not
	// wanted there: the domain's names the host already.
	hostIsDomain := slices.Contains(domains, st.Host)
	for _, d := range domains {
		id := ids[d]
		if id == "" {
			fail(d, errors.New("the mail server does not hold the domain"))
			continue
		}
		zone, err := c.Records(ctx, id)
		if err != nil {
			fail(d, err)
			continue
		}
		selectors, err := m.rotateSaying(ctx, c, d, id, zone, func(e error) { fail(d+" DKIM", e) })
		rows, rowsErr := m.store.DKIM(ctx, d)
		if rowsErr == nil {
			rows = keyRows(rows)
			out.DKIM[d] = rows
		}
		// Which keys' records are wanted is named with authority only by a
		// rotation that ended well. A rotation that stopped answers none: the
		// store's rows name the keys then, and nothing names a key gone.
		named, sure := selectors, err == nil
		if err != nil {
			fail(d+" DKIM", err)
			if rowsErr == nil {
				for _, r := range rows {
					named = append(named, r.Selector)
				}
			} else {
				fail(d+" DKIM keys", rowsErr)
			}
		}
		if len(named) > 0 { // the server's records now list the new keys too
			if again, err := c.Records(ctx, id); err == nil {
				zone = again
			}
		}
		want := served(zone, d, st.Host, cfg.DMARC)
		if d == st.Host {
			for _, r := range hostRecords(st.Host, ip) {
				if kind(r) != "TXT v=spf1" {
					want = append(want, r)
				}
			}
		}
		owned, err := m.store.Owned(ctx, d)
		if err == nil && d == st.Host {
			owned, err = m.handOver(ctx, d, owned, ip, ipErr, fail)
		}
		if err != nil {
			fail(d+" DNS", err)
			continue
		}
		want, kept := wanted(d, want, zone, named, sure, owned)
		sayKept(fail, d, kept)
		views, err := m.keepIfOurs(ctx, began, d, want) // nothing, once mail was removed since the pass began
		if err != nil && !errors.Is(err, ErrNoDNS) {
			fail(d+" DNS", err)
		}
		out.Records[d] = views
	}

	switch {
	case !domainsRead:
		// Whether the host is also one of mail's domains is not known: kept
		// alone, its keep would withdraw that domain's records under the
		// same owner. Its records wait for a pass that can read the domains.
		fail(st.Host+" DNS", errors.New("not kept in this pass: the domains could not be read"))
	case !hostIsDomain: // else kept with the domain's, above
		out.Records[st.Host] = m.keepHost(ctx, st.Host, ip, ipErr, fail, func(ctx context.Context, owner string, want []Record) ([]RecordView, error) {
			return m.keepIfOurs(ctx, began, owner, want)
		})
	}
	m.withdrawRemoved(ctx, st.Host, fail)
	m.syncReachability(ctx, &out, ip)

	if out.Sender = holdSender(ctx, c); out.Sender != "" && out.Sender != senderHeld && out.Sender != senderTheirs {
		fail("the rule on senders", errors.New(out.Sender))
	}
	if err := m.sweepAppPasswords(ctx, c); err != nil {
		fail("expired app passwords", err)
	}
	m.renewForwards(ctx, c, fail)
	m.passBoxes(ctx, c, fail)

	// The certificate last: obtaining one can take minutes, and the records
	// must not wait for it (its challenge may even need them).
	if m.certs != nil {
		state, err := m.syncCertificate(ctx, c, st.Host)
		out.Certificate = state
		if err != nil {
			fail("the certificate", err)
		}
	}

	m.sync.mu.Lock()
	m.sync.last = out
	m.sync.mu.Unlock()
	return out
}

// renewForwards has the forwarding that an earlier AutoPanel set report what
// it could not send on: each mailbox once in a run of the core, for nothing
// sets an old one again. One that fails is tried at the next pass.
//
// Decision: docs/decisions/mail.md#forwarding-is-one-sieve-script-which-autopanel-writes
func (m *Module) renewForwards(ctx context.Context, c provider.Server, fail func(string, error)) {
	if m.forwardsRenewed {
		return
	}
	// Before anything is paused, and whole or not at all: a core that ends in
	// it begins it again.
	m.forwardMu.Lock()
	err := m.markStill(ctx, c)
	m.forwardMu.Unlock()
	if err != nil {
		fail("forwarding", err)
		return
	}
	accounts, err := c.Accounts(ctx)
	if err != nil {
		fail("forwarding", err)
		return
	}
	all := true
	for _, a := range accounts {
		if a.Admin || m.forwardsSeen[a.ID] {
			continue
		}
		if err := m.renewForward(ctx, c, a.ID); err != nil {
			fail(a.Address+" forwarding", err)
			all = false
		}
	}
	m.forwardsRenewed = all
}

// markStill writes down, once for a mail server, which accounts are disabled
// and send their mail on. Before v0.2.25 disabling stopped the sign-in alone, and
// somebody may have meant the rest to go on: it does, until the account is
// enabled, or disabled again. One that is disabled from now on is never among
// them. forwardMu is held.
func (m *Module) markStill(ctx context.Context, c provider.Server) error {
	if _, known, err := m.store.StillForwarding(ctx); known || err != nil {
		return err
	}
	accounts, err := c.Accounts(ctx)
	if err != nil {
		return err
	}
	still := []string{}
	for _, a := range accounts {
		if a.Admin || !a.Disabled {
			continue
		}
		// One that cannot be read is taken for one that does: then nothing of it
		// is stopped, and it keeps no other from its turn.
		st, err := c.Forward(ctx, a.ID)
		if err != nil {
			m.log.Warn("mail: whether a disabled account forwards cannot be read; nothing of it is stopped", "address", a.Address, "err", err)
		}
		if err != nil || !st.Paused && (st.Other || len(st.To) > 0) {
			still = append(still, a.ID)
		}
	}
	return m.store.SetStillForwarding(ctx, still)
}

// stopsWithIt takes the account out of those that forward on while they are
// disabled: from then on it is like any other. forwardMu is held.
func (m *Module) stopsWithIt(ctx context.Context, id string) error {
	still, known, err := m.store.StillForwarding(ctx)
	if err != nil || !known || !slices.Contains(still, id) {
		return err
	}
	return m.store.SetStillForwarding(ctx, slices.DeleteFunc(still, func(s string) bool { return s == id }))
}

// renewForward is renewForwards' for one mailbox: whether it is disabled the
// server says at that moment, and nothing here changes it, for the pass's list
// may be older than what a person did since.
func (m *Module) renewForward(ctx context.Context, c provider.Server, id string) error {
	m.forwardMu.Lock()
	defer m.forwardMu.Unlock()
	still, _, err := m.store.StillForwarding(ctx)
	if err != nil {
		return err
	}
	goesOn := slices.Contains(still, id)
	if goesOn { // a paused one was stopped since, and what noted it did not end
		st, err := c.Forward(ctx, id)
		if err != nil {
			return err
		}
		if st.Paused {
			if err := m.stopsWithIt(ctx, id); err != nil {
				return err
			}
			goesOn = false
		}
	}
	_, err = c.RenewForward(ctx, id, goesOn)
	if err == nil {
		if m.forwardsSeen == nil {
			m.forwardsSeen = map[string]bool{}
		}
		m.forwardsSeen[id] = true
	}
	return err
}

// setDisabled ends that an account forwards on while it is disabled: also when
// it is disabled again, which is how that is stopped.
func (m *Module) setDisabled(ctx context.Context, c provider.Server, id string, disabled bool) error {
	m.forwardMu.Lock()
	defer m.forwardMu.Unlock()
	if disabled { // first: one that could not be paused is not meant to go on
		// Nor is it to be taken for one from before. An account is disabled all
		// the same when the others cannot be read.
		if err := m.markStill(ctx, c); err != nil {
			m.log.Warn("mail: which disabled accounts forward on is not written down yet", "err", err)
		}
		if err := m.stopsWithIt(ctx, id); err != nil {
			return err
		}
	}
	if err := c.SetDisabled(ctx, id, disabled); err != nil || disabled {
		return err
	}
	return m.stopsWithIt(ctx, id)
}

// setForward sets it as for any account: paused on a disabled one.
func (m *Module) setForward(ctx context.Context, c provider.Server, id string, f provider.Forward) error {
	m.forwardMu.Lock()
	defer m.forwardMu.Unlock()
	if err := c.SetForward(ctx, id, f); err != nil {
		return err
	}
	return m.stopsWithIt(ctx, id)
}

// What Sync.Sender says beside a failure.
const (
	senderHeld   = "held"
	senderTheirs = "theirs"
)

// holdSender has the mail server hold who is signed in to their own address,
// where it does not yet: each pass looks, so a server of an earlier AutoPanel,
// one that was moved and one whose rule was taken away get it again.
//
// Decision: docs/decisions/mail.md#who-is-signed-in-sends-under-their-own-address
func holdSender(ctx context.Context, c provider.Server) string {
	held, err := c.SenderHeld(ctx)
	if err == nil && !held {
		err = c.HoldSender(ctx)
	}
	switch {
	case err == nil:
		return senderHeld
	case errors.Is(err, provider.ErrSenderRule):
		return senderTheirs
	case lostKey(err), errors.Is(err, ErrLocked): // told by mail-access, and by the vault
		return ""
	}
	return oneLine(err.Error())
}

// withdrawRemoved withdraws the records AutoPanel published for a domain that
// is no longer mail's: the ones its removal could not withdraw (the DNS
// provider failed then), which the store names until each is gone. A record
// left published would be a stranger's later.
func (m *Module) withdrawRemoved(ctx context.Context, host string, fail func(string, error)) {
	owners, err := m.store.Owners(ctx)
	if err != nil {
		fail("the published records' owners", err)
		return
	}
	for _, o := range owners {
		if o == host {
			continue
		}
		if err := m.withdrawIfRemoved(ctx, o); err != nil && !errors.Is(err, ErrNoDNS) {
			fail(o+" DNS, after its removal", err)
		}
	}
}

// removals is how many times mail was removed in this run of the core.
func (m *Module) removals() uint64 {
	m.dropMu.RLock()
	defer m.dropMu.RUnlock()
	return m.forgotten
}

// observe reads mail's state and the count of its removals together, under
// the lock a removal holds: the count is the one of the mail the state is.
// Read apart, a removal and a setup between the two paired the mail before
// with the count of the mail after, and a pass of the one published under
// the other.
func (m *Module) observe(ctx context.Context) (State, bool, uint64, error) {
	m.dropMu.RLock()
	defer m.dropMu.RUnlock()
	st, ok, err := m.store.State(ctx)
	return st, ok, m.forgotten, err
}

// keepIfOurs keeps owner's records as a pass does, unless mail has been
// removed since the pass began. A pass reads mail's state when it begins and
// may take minutes; a removal of mail withdraws every record and then forgets
// them all. Without this a pass that reached an owner between the two
// published its records again, and the removal forgot them: records left
// published with nothing that names them.
//
// began is the count of mail's removals when the pass began. It is read
// again under the read side of the lock a removal holds from before it takes
// anything down to its drop (remove). So a pass either publishes before the
// removal begins, and the removal withdraws what it published, or comes
// after and finds the count moved. Mail set up again since is not the mail
// the pass began for either: the count says so whatever its host and the
// second it was made in.
//
// Whether a domain is still mail's is not looked at here, and need not be:
// what a pass publishes for a domain removed meanwhile is named in the store
// all the same, mail goes on, and a pass withdraws it (withdrawRemoved). A
// removal that is withdrawing beside it forgets only the rows that name what
// it withdrew (DeleteOwned), so the row of a record published meanwhile
// stays. Only a removal of mail forgets every name.
func (m *Module) keepIfOurs(ctx context.Context, began uint64, owner string, want []Record) ([]RecordView, error) {
	m.dropMu.RLock()
	defer m.dropMu.RUnlock()
	if m.forgotten != began {
		return nil, nil
	}
	if _, ok, err := m.store.State(ctx); err != nil {
		return nil, err
	} else if !ok { // a pass handed a state with no mail set up: the loop never does
		return nil, nil
	}
	return m.keep(ctx, owner, want)
}

// withdrawIfRemoved withdraws owner's records unless owner is one of mail's
// domains now. Which domains are mail's is read here, under the lock a domain
// is added under: the pass's own list is as old as the pass, and a domain
// added again since is mail's, its records live. A read that fails withdraws
// nothing.
func (m *Module) withdrawIfRemoved(ctx context.Context, owner string) error {
	m.ownersMu.Lock()
	defer m.ownersMu.Unlock()
	domains, err := m.store.Domains(ctx)
	if err != nil {
		return err
	}
	if slices.Contains(domains, owner) {
		return nil
	}
	_, err = m.keep(ctx, owner, nil)
	return err
}

// config is mail's sealed settings.
func (m *Module) config(ctx context.Context) (Config, error) {
	raw, err := m.vault.Get(ctx, sealedConfig)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	err = jsonUnmarshal(raw, &cfg)
	return cfg, err
}

// syncCertificate hands Stalwart the mail host's certificate when it does not
// serve the one AutoPanel holds. The first one is made and Stalwart restarted,
// since a new certificate is served only after a restart; a renewal is an
// update, served at once after ReloadTlsCertificates.
func (m *Module) syncCertificate(ctx context.Context, c provider.Server, host string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cert, err := m.certs.For(cctx, host)
	if err != nil {
		return "not issued", err
	}
	if cert.Leaf == nil {
		if cert.Leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return "not issued", err
		}
	}
	have, err := c.Certificates(ctx)
	if err != nil {
		return "unknown", err
	}
	id := ""
	for _, h := range have {
		if h.SANs[host] {
			if h.NotAfter.Equal(cert.Leaf.NotAfter.UTC().Truncate(time.Second)) || h.NotAfter.Unix() == cert.Leaf.NotAfter.Unix() {
				return "ok until " + cert.Leaf.NotAfter.UTC().Format("2006-01-02"), nil
			}
			id = h.ID
		}
	}
	chainPEM, keyPEM, err := pemOf(cert)
	if err != nil {
		return "unknown", err
	}
	restart, err := c.ServeCertificate(ctx, id, chainPEM, keyPEM)
	if err != nil {
		return "not handed over", err
	}
	if restart {
		m.log.Info("mail: the mail host's certificate is handed to the mail server; restarting it", "host", host)
		if _, err := m.restartWait(ctx); err != nil {
			return "handed over, not served", err
		}
	}
	return "ok until " + cert.Leaf.NotAfter.UTC().Format("2006-01-02"), nil
}

// pemOf is a certificate's chain and private key as PEM. The key is in the
// core's memory for the call only, and then in Stalwart's store.
func pemOf(c *tls.Certificate) (chain, key string, err error) {
	var b strings.Builder
	for _, der := range c.Certificate {
		b.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	k, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
	if err != nil {
		return "", "", fmt.Errorf("the certificate's key: %w", err)
	}
	return b.String(), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k})), nil
}

// syncReachability looks at the two things about the host that decide whether
// its mail is accepted and that AutoPanel cannot set: the reverse name of its
// address, which is the provider's record, and the way out to port 25, which
// the provider may block. Both are read, never changed.
//
// Decision: docs/decisions/mail.md#what-autopanel-cannot-set
func (m *Module) syncReachability(ctx context.Context, out *Sync, ip string) {
	prev := m.lastSync()
	out.Address = ip
	if ip != "" {
		names, err := m.host.ReverseNames(ctx, ip)
		if err == nil {
			out.Reverse, out.ReverseKnown = names, true
		} else {
			m.log.Warn("mail: the reverse name of the host's address", "address", ip, "err", err)
		}
	}
	out.Port25 = prev.Port25
	m.sync.mu.Lock() // a removal of mail clears it, and may run beside a pass
	tried := m.sync.port25At
	m.sync.mu.Unlock()
	if prev.Port25 != "ok" || m.now().Sub(tried) >= port25Every {
		if err := m.host.SMTPOut(ctx); err != nil {
			out.Port25 = "blocked"
			m.log.Warn("mail: no connection out to port 25", "err", err)
		} else {
			out.Port25 = "ok"
		}
		m.sync.mu.Lock()
		m.sync.port25At = m.now()
		m.sync.mu.Unlock()
	}
}

// Finding is something about mail the administrator should know, for Host
// checks: an id the panel has words for, and data for them.
type Finding struct {
	ID     string
	Alert  bool   // false: a notice
	Detail string // data, never prose
}

// Findings are the host checks that are mail's: none until mail is set up.
//
//   - mail-cpu: this processor cannot run the mail server.
//   - mail-loopback-rule: the rule that keeps other local programs off mail's
//     ports was missing or changed and was loaded again (a notice), or could
//     not be loaded or looked at (an alert).
//   - mail-ptr: the host's address does not resolve back to the mail host.
//   - mail-port-25: no connection out to port 25 gets through.
//   - mail-proxy-trust: the mail server greets the gate without waiting for
//     the header that names the client, so it no longer knows who connects.
//   - mail-sender: who is signed in is not held to their own address in what
//     they send; mail-sender-rule: a rule of the administrator's own is where
//     AutoPanel's would be, and may not do so either. Both are alerts.
//   - mail-access: the API key no longer signs in (Mail → Repair access).
//   - mail-update: the mail server is older than this AutoPanel's (an alert),
//     or a move of it is not at its end.
//   - mail-memory: this AutoPanel gives the mail server more memory than it
//     has (a notice); mail-memory-partly: it was given, and not all of the
//     settings that go with it (an alert).
//   - mail-recovery-active: a repair left the recovery administrator in
//     place (Mail → Repair access takes it away).
//
// Decision: docs/decisions/mail.md#what-autopanel-cannot-set
func (m *Module) Findings(ctx context.Context) []Finding {
	st, ok, err := m.store.State(ctx)
	if err != nil || !ok {
		return nil
	}
	var out []Finding
	if arch, flags, err := m.host.CPU(); err == nil {
		if m.product.CPU(arch, flags) != nil {
			out = append(out, Finding{ID: "mail-cpu", Alert: true, Detail: arch})
		}
	}
	m.mu.Lock()
	lb := m.progress.Loopback
	m.mu.Unlock()
	if lb != "" && lb != "ok" {
		// Loaded again, it holds now: a notice. Anything else (it could not be
		// loaded, or not looked at) means the ports may be open to local
		// programs now: an alert.
		out = append(out, Finding{ID: "mail-loopback-rule", Alert: !strings.HasPrefix(lb, "reloaded"), Detail: oneLine(lb)})
	}
	last := m.lastSync()
	if last.Address != "" && last.ReverseKnown && !namesHost(last.Reverse, st.Host) {
		back := "nothing"
		if len(last.Reverse) > 0 {
			back = oneLine(strings.TrimSuffix(last.Reverse[0], ".")) // a resolver's answer: not ours
		}
		out = append(out, Finding{ID: "mail-ptr", Detail: last.Address + " → " + back + ", not " + st.Host})
	}
	if last.Port25 == "blocked" {
		out = append(out, Finding{ID: "mail-port-25", Alert: true})
	}
	switch last.Sender {
	case "", senderHeld:
	case senderTheirs:
		out = append(out, Finding{ID: "mail-sender-rule", Alert: true})
	default:
		out = append(out, Finding{ID: "mail-sender", Alert: true, Detail: last.Sender})
	}
	if m.proxyProbe != nil {
		if ports, at := m.proxyProbe(); at != 0 && len(ports) > 0 {
			out = append(out, Finding{ID: "mail-proxy-trust", Alert: true, Detail: oneLine(strings.Join(ports, ", "))})
		}
	}
	out = append(out, m.updateFindings(ctx)...)
	return append(out, m.accessFindings(ctx)...)
}

// namesHost reports whether one of an address's reverse names is host.
func namesHost(names []string, host string) bool {
	for _, n := range names {
		if strings.EqualFold(strings.TrimSuffix(n, "."), host) {
			return true
		}
	}
	return false
}

// oneLine is s for a check's detail: printable, on one line, and short.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160]) + "…"
	}
	return strings.TrimSpace(s)
}

// sayKept says each record a pass kept as it was published, a line a record:
// a key's under "<owner> DKIM", any other under "<owner> DNS".
func sayKept(fail func(string, error), owner string, kept []Owned) {
	for _, o := range kept {
		if kind(o.Record) == dkimKind {
			fail(owner+" DKIM", fmt.Errorf("the record of the key %s is kept as it was published: this pass did not give it",
				strings.TrimSuffix(fqdn(o.Name), "._domainkey."+fqdn(owner))))
			continue
		}
		fail(owner+" DNS", fmt.Errorf("%s %s is kept as it was published: this pass did not give it", o.Type, o.Name))
	}
}
