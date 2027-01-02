package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/tui/decl/decltest"

	corefw "github.com/yongjohnlee80/autopanel/core/firewall"
	"github.com/yongjohnlee80/autopanel/core/gate"
	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/services"
)

// fakeMail is the Mail menu's daemon, in memory.
type fakeMail struct {
	status    mail.Status
	records   map[string]mail.RecordsAnswer
	accounts  []mail.AccountView
	setups    []string                          // "host domain"
	pending   string                            // the setup the daemon holds until it is applied: "host domain"
	asks      []string                          // "add-domain x", "takeover d TXT n", "sync"
	apps      map[string][]mail.AppPasswordView // by address
	appSeq    int
	diagnosis mail.Diagnosis   // what mail.repair.check answers
	update    mail.UpdateState // what mail.update.check answers
	// The queue mail.queue answers; an error instead; or that the role may
	// not read it.
	queue       mail.QueueView
	queueErr    error
	queueDenied bool

	joins    []mail.JoinView // what mail.account.joins answers
	joinSeq  int             // the next join's id
	joinsErr error           // or its refusal: a role that may not read users' names
	accErr   error           // what mail.account.list fails with: the mail server down
	small    bool            // the host has too little memory for mail
}

// appSecret is the secret the fake daemon answers for its n-th app password.
func appSecret(n int) string { return fmt.Sprintf("app_q7%034d", n) }

func (f *fakeClient) MailStatus(context.Context) (mail.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mail.status, nil
}

func (f *fakeClient) MailSetup(_ context.Context, host, domain string) (mail.Setup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.setups = append(f.mail.setups, host+" "+domain)
	if f.mail.small {
		return mail.Setup{}, fmt.Errorf("%w (the daemon's words)", mail.ErrSmallHost)
	}
	if domain != "example.com" && domain != "example.net" {
		return mail.Setup{}, mail.ErrNotRegistered
	}
	// Set up mail writes nothing: the setup waits for MailSetupApply.
	f.mail.pending = host + " " + domain
	return mail.Setup{Stack: mail.Stack, SHA256: webSHA, Review: warned(webSHA)}, nil
}

func (f *fakeClient) MailPortsOpen(_ context.Context, ports []int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	ask := "ports"
	for _, p := range ports {
		ask += " " + strconv.Itoa(p)
	}
	f.mail.asks = append(f.mail.asks, ask)
	return nil
}

func (f *fakeClient) MailSetupApply(_ context.Context, accept string, open []int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	ask := "apply " + accept
	for _, p := range open {
		ask += " open " + strconv.Itoa(p)
	}
	f.mail.asks = append(f.mail.asks, ask)
	if f.mail.pending == "" {
		return mail.ErrNoPending
	}
	host, domain, _ := strings.Cut(f.mail.pending, " ")
	f.mail.status = mail.Status{SetUp: true, Host: host, Domains: []string{domain}, Stack: "applied"}
	f.mail.pending = ""
	return nil
}

func (f *fakeClient) MailAddDomain(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "add-domain "+name)
	f.mail.status.Domains = append(f.mail.status.Domains, name)
	return nil
}

func (f *fakeClient) MailRemoveDomain(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "remove-domain "+name)
	return nil
}

func (f *fakeClient) MailRecords(_ context.Context, domain string) (mail.RecordsAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mail.records[domain], nil
}

func (f *fakeClient) MailTakeover(_ context.Context, domain, name, typ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "takeover "+domain+" "+typ+" "+name)
	return nil
}

func (f *fakeClient) MailSync(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "sync")
	return nil
}

func (f *fakeClient) MailAccounts(context.Context, string) ([]mail.AccountView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mail.accErr != nil {
		return nil, f.mail.accErr
	}
	return append([]mail.AccountView(nil), f.mail.accounts...), nil
}

func (f *fakeClient) MailJoins(context.Context) ([]mail.JoinView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mail.joinsErr != nil {
		return nil, f.mail.joinsErr
	}
	return append([]mail.JoinView(nil), f.mail.joins...), nil
}

func (f *fakeClient) MailAddAccount(_ context.Context, address string, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "add-account "+address)
	f.mail.accounts = append(f.mail.accounts, mail.AccountView{Address: address, Quota: 5 << 30, Aliases: []string{}})
	return nil
}

func (f *fakeClient) MailLockAccount(_ context.Context, address string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "lock "+address)
	return nil
}

func (f *fakeClient) MailAppPasswords(_ context.Context, address string) ([]mail.AppPasswordView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]mail.AppPasswordView(nil), f.mail.apps[address]...), nil
}

func (f *fakeClient) MailAddAppPassword(_ context.Context, address, device string) (mail.NewAppPassword, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.appSeq++
	id := fmt.Sprintf("p%d", f.mail.appSeq)
	if f.mail.apps == nil {
		f.mail.apps = map[string][]mail.AppPasswordView{}
	}
	exp := time.Date(2026, 11, 17, 9, 10, 0, 0, time.Local).Unix()
	f.mail.apps[address] = append(f.mail.apps[address], mail.AppPasswordView{ID: id, Description: device, CreatedAt: exp - 600, Pending: true, ExpiresAt: exp})
	f.mail.asks = append(f.mail.asks, "app-add "+address+" "+device)
	return mail.NewAppPassword{ID: id, Secret: appSecret(f.mail.appSeq), User: address, Host: "mail.example.com",
		IMAP: 993, SMTP: 465, Submission: 587, ExpiresAt: exp}, nil
}

func (f *fakeClient) MailKeepAppPassword(_ context.Context, address, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, p := range f.mail.apps[address] {
		if p.ID == id {
			f.mail.apps[address][i].Pending, f.mail.apps[address][i].ExpiresAt = false, 0
		}
	}
	f.mail.asks = append(f.mail.asks, "app-keep "+id)
	return nil
}

func (f *fakeClient) MailRevokeAppPassword(_ context.Context, address, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.apps[address] = slices.DeleteFunc(f.mail.apps[address], func(p mail.AppPasswordView) bool { return p.ID == id })
	f.mail.asks = append(f.mail.asks, "app-revoke "+id)
	return nil
}

func (f *fakeClient) MailSetAccount(_ context.Context, address string, disabled *bool, aliases *[]string) (mail.AccountView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.mail.accounts {
		a := &f.mail.accounts[i]
		if a.Address != address {
			continue
		}
		if disabled != nil {
			a.Disabled = *disabled
			f.mail.asks = append(f.mail.asks, "set-disabled "+address+" "+strconv.FormatBool(*disabled))
		}
		if aliases != nil {
			a.Aliases = append([]string{}, (*aliases)...)
			f.mail.asks = append(f.mail.asks, "set-aliases "+address+" "+strings.Join(*aliases, ","))
		}
		return *a, nil
	}
	return mail.AccountView{}, errors.New("no such account")
}

func (f *fakeClient) MailQueue(context.Context) (mail.QueueView, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "queue")
	if f.mail.queueErr != nil {
		return mail.QueueView{}, false, f.mail.queueErr
	}
	return f.mail.queue, !f.mail.queueDenied, nil
}

func (f *fakeClient) MailSetForward(_ context.Context, address string, to []string, keep bool) (mail.AccountView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.mail.accounts {
		a := &f.mail.accounts[i]
		if a.Address != address {
			continue
		}
		f.mail.asks = append(f.mail.asks, "set-forward "+address+" "+strings.Join(to, ",")+" keep="+strconv.FormatBool(keep))
		a.Forward = nil
		if len(to) > 0 {
			a.Forward = &mail.ForwardView{To: append([]string{}, to...), Keep: keep}
		}
		return *a, nil
	}
	return mail.AccountView{}, errors.New("no such account")
}

func (f *fakeClient) MailRemoveAccount(_ context.Context, address string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "remove-account "+address)
	return nil
}

func (f *fakeClient) mailAsked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.mail.asks...)
}

// withMail is a client whose mail is set up, with a domain whose zone holds
// another provider's MX.
func withMail() *fakeClient {
	f := newFakeClient()
	f.mail.status = mail.Status{SetUp: true, Host: "mail.example.com", Bootstrapped: 1, Stack: "applied",
		Domains: []string{"example.com"}, Certificate: "ok until 2027-02-12", Progress: mail.Progress{Step: "ready", Loopback: "ok"}}
	f.mail.records = map[string]mail.RecordsAnswer{"example.com": {At: 1, Records: []mail.RecordView{
		{Record: mail.Record{Name: "example.com", Type: "MX", Value: "10 mail.example.com"}, State: "different", Found: "10 mx.other.example", Why: "receives mail"},
		{Record: mail.Record{Name: "_dmarc.example.com", Type: "TXT", Value: "v=DMARC1; p=quarantine"}, State: "ok", Why: "says what to do with mail that fails (DMARC)"},
	}, DKIM: []mail.DKIMRow{{Selector: "ap202611e", Step: "published", Since: 1}}},
		"mail.example.com": {At: 1, Records: []mail.RecordView{
			{Record: mail.Record{Name: "mail.example.com", Type: "A", Value: "192.0.2.10"}, State: "manual", Why: "the mail host's address"},
		}}}
	f.mail.accounts = []mail.AccountView{{Address: "ana@example.com", Quota: 5 << 30, Used: 3 << 20, Aliases: []string{}}}
	return f
}

// TestSettingMailUp: Mail › Set up mail asks the host, then the first domain
// (an unregistered one refused in the prompt), and opens the mail stack's
// review, having written nothing. Left there, it can be asked again, with the
// answers offered; Add and start makes the whole setup in one call.
func TestSettingMailUp(t *testing.T) {
	f := newFakeClient()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.mailSetup)
	s.WaitForText(t, "Set up mail: the mail host")
	s.WaitForText(t, "mail.example.com") // offered from the first registered domain
	s.Keys(t, enter)
	s.WaitForText(t, "Set up mail: the first domain")
	for range len("example.com") {
		s.Keys(t, backspace)
	}
	s.Keys(t, decltest.Type("example.org")...)
	s.Keys(t, enter)
	s.WaitForText(t, "example.org is not a registered domain")
	for range len("example.org") {
		s.Keys(t, backspace)
	}
	s.Keys(t, decltest.Type("example.com")...)
	s.Keys(t, enter)
	s.WaitForText(t, "Add stack mail: review")
	if a := f.mailAsked(); len(a) != 0 || len(f.asked().applies) != 0 {
		t.Fatalf("something was applied before Add and start: %v %v", a, f.asked().applies)
	}

	// Left at its review: Set up mail is open again, with the answers offered.
	s.Keys(t, escape)
	s.WaitFor(t, "the review to close", func(screen string) bool { return !strings.Contains(screen, "Add stack mail: review") })
	if !onLoop(h, h.mailMaySetUp) {
		t.Fatal("Set up mail is closed after its review was left")
	}
	run(t, h, h.mailSetup)
	s.WaitForText(t, "Set up mail: the mail host")
	s.Keys(t, enter)
	s.WaitForText(t, "Set up mail: the first domain")
	s.Keys(t, enter)
	s.WaitForText(t, "Add stack mail: review")
	s.Keys(t, decltest.Rune('a'))
	s.WaitFor(t, "the setup applied", func(string) bool {
		a := f.mailAsked()
		return len(a) == 1 && a[0] == "apply "+webSHA
	})
	s.WaitForText(t, "mail is set up")
	if ap := f.asked().applies; len(ap) != 0 {
		t.Fatalf("the mail stack was added as any stack: %v", ap)
	}
	f.mu.Lock()
	setups := strings.Join(f.mail.setups, ";")
	f.mu.Unlock()
	if setups != "mail.example.com example.org;mail.example.com example.com;mail.example.com example.com" {
		t.Fatalf("setups: %q", setups)
	}
	s.WaitFor(t, "Set up mail to close", func(string) bool { return !onLoop(h, h.mailMaySetUp) })
}

// TestTheMailDomainsPanel: the domains, the selected one's records with their
// states, a foreign record's value, the DKIM keys; Take over asks first.
func TestTheMailDomainsPanel(t *testing.T) {
	f := withMail()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailDomains)
	for _, part := range []string{"Mail domains", "example.com", "different", "MX", "_dmarc.example.com", "ap202611e"} {
		s.WaitForText(t, part)
	}
	s.WaitForText(t, "10 mx.other.example") // the first record's: what holds its place now
	run(t, h, func() error { return h.mailTakeover(0) })
	s.WaitForText(t, "Take a record over")
	s.Keys(t, decltest.Rune('y'))
	s.WaitFor(t, "the takeover", func(string) bool {
		a := f.mailAsked()
		return len(a) > 0 && a[len(a)-1] == "takeover example.com MX example.com"
	})
	run(t, h, func() error { return h.mailTakeover(1) }) // an ok record: nothing to take over
	s.WaitForText(t, "nothing to take over")

	// The mail host's own records are the last row; it is no domain to remove.
	s.WaitForText(t, "mail.example.com (mail")
	run(t, h, func() error { return h.mailDomainMoved(1) })
	s.WaitForText(t, "192.0.2.10")
	run(t, h, func() error { return h.mailRemoveDomain(1) })
	s.WaitForText(t, "nothing to remove")
}

// TestAnAppPasswordIsShownOnceAndKeptOnDone: Accounts › Add asks the address
// alone (no password: the daemon makes one no one knows), then offers an app
// password for the first device. Its dialog shows the secret, its groups of
// four and a QR code; Done keeps it, and the secret leaves the screen. Another,
// left with Escape, is revoked.
func TestAnAppPasswordIsShownOnceAndKeptOnDone(t *testing.T) {
	f := withMail()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "ana@example.com")
	run(t, h, h.mailAddAccount)
	s.WaitForText(t, "New mail account")
	for range len("@example.com") { // the field starts with the first domain
		s.Keys(t, backspace)
	}
	s.Keys(t, decltest.Type("bo@example.com")...)
	s.Keys(t, enter)
	s.WaitForText(t, "make one for its first device now?")
	waitMailAsked(t, s, f, "add-account bo@example.com")
	s.Keys(t, decltest.Type("y")...)
	s.WaitForText(t, "New app password")
	s.Keys(t, decltest.Type("Bo's phone")...)
	s.Keys(t, enter)
	secret := appSecret(1)
	s.WaitForText(t, secret)
	s.WaitForText(t, groupsOfFour(secret))
	s.WaitForText(t, "bo@example.com")
	s.WaitForText(t, "993")
	s.WaitForText(t, "▀") // the QR code
	s.WaitForText(t, "Shown once")
	// Copy password: on the clipboard, and said to leave it as the dialog closes.
	s.Keys(t, decltest.Type("p")...)
	s.WaitForText(t, "The password is on the clipboard")
	if got := string(s.Backend.Clipboard()); got != secret {
		t.Fatalf("the clipboard holds %q, not the secret", got)
	}
	s.Keys(t, decltest.Type("d")...)
	waitMailAsked(t, s, f, "app-keep p1")
	s.WaitForText(t, "the app password is kept")
	if strings.Contains(s.String(), secret) || strings.Contains(s.String(), "▀▀") {
		t.Fatal("the secret stayed on the screen after Done")
	}
	if got := s.Backend.Clipboard(); len(got) != 0 {
		t.Fatalf("the clipboard still holds %q after Done", got)
	}
	run(t, h, func() error { // on the loop, which owns it
		if h.appShown != nil {
			t.Error("the host still holds the app password after Done")
		}
		return nil
	})

	// A second, for the selected account, left with Escape: revoked at once.
	run(t, h, func() error { return h.mailAddAppPassword(1) })
	s.WaitForText(t, "New app password")
	s.Keys(t, decltest.Type("laptop")...)
	s.Keys(t, enter)
	s.WaitForText(t, appSecret(2))
	s.Keys(t, escape)
	waitMailAsked(t, s, f, "app-revoke p2")
	s.WaitFor(t, "the second secret to leave the screen", func(sc string) bool { return !strings.Contains(sc, appSecret(2)) })
}

// TestAnExpiryFromOutsideIsShownAsItsDate: an app password with an expiry set
// outside AutoPanel is not called pending; its row says until when.
func TestAnExpiryFromOutsideIsShownAsItsDate(t *testing.T) {
	f := withMail()
	until := time.Date(2027, 1, 5, 12, 0, 0, 0, time.Local)
	f.mail.apps = map[string][]mail.AppPasswordView{"ana@example.com": {
		{ID: "x1", Description: "a loan", CreatedAt: until.Unix() - 86400, ExpiresAt: until.Unix()}}}
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "a loan")
	s.WaitForText(t, "until 2027-01-05")
	if strings.Contains(s.String(), "pending until") {
		t.Fatal("an expiry from outside is called pending")
	}
}

func waitMailAsked(t *testing.T, s *decltest.Screen, f *fakeClient, want string) {
	t.Helper()
	s.WaitFor(t, want, func(string) bool { return slices.Contains(f.mailAsked(), want) })
}

func TestQRTextDrawsTheCodeForTheTheme(t *testing.T) {
	dark, err := qrText("app_abc", true)
	if err != nil {
		t.Fatal(err)
	}
	light, _ := qrText("app_abc", false)
	lines := strings.Split(dark, "\n")
	// Version 1 at level M is 21 modules, plus two of margin each side: 25
	// wide, 13 lines of two module rows.
	if len(lines) != 13 || len([]rune(lines[0])) != 25 {
		t.Fatalf("the code is %d lines of %d", len(lines), len([]rune(lines[0])))
	}
	// On a dark window the margin is drawn (it is light); on a light one, not.
	if lines[0] != strings.Repeat("█", 25) || strings.Split(light, "\n")[0] != strings.Repeat(" ", 25) {
		t.Fatalf("the margin: dark %q, light %q", lines[0], strings.Split(light, "\n")[0])
	}
}

func TestRelHostAndZone(t *testing.T) {
	for _, c := range []struct{ name, zone, want string }{
		{"example.com", "example.com", "@"},
		{"_dmarc.example.com", "example.com", "_dmarc"},
		{"ap202611e._domainkey.example.com", "example.com", "ap202611e._domainkey"},
		{"mail.example.com", "example.com", "mail"},
	} {
		if got := relHost(c.name, c.zone); got != c.want {
			t.Errorf("relHost(%s, %s) = %q, want %q", c.name, c.zone, got, c.want)
		}
	}
	if z := zoneOf("mail.lists.example.com", []string{"example.com"}, []gate.DomainView{{Name: "lists.example.com"}}); z != "lists.example.com" {
		t.Errorf("the longest domain a name is under: %s", z)
	}
	if z := zoneOf("mail.example.org", nil, nil); z != "example.org" {
		t.Errorf("under no known domain, the parent: %s", z)
	}
}

// TestTheDNSRecordsDialog: every record of every mail domain and of the mail
// host, each host as a DNS provider's form takes it, an MX split into its
// fields; with records to enter by hand, the intro says how.
func TestTheDNSRecordsDialog(t *testing.T) {
	f := withMail()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailDomains)
	s.WaitForText(t, "example.com")
	run(t, h, h.openDNSRecords)
	for _, part := range []string{"Records to enter at your DNS provider", "Custom MX", "_dmarc", "192.0.2.10"} {
		s.WaitForText(t, part)
	}
	waitFact(t, s, "Host", "@") // the first: the MX, at the zone itself
	waitFact(t, s, "Priority", "10")
	waitFact(t, s, "Target", "mail.example.com")
	run(t, h, func() error { return h.dnsMoved(2) }) // the mail host's A
	waitFact(t, s, "Host", "mail")
	run(t, h, func() error { return h.dnsCopy(2) })
	s.WaitForText(t, "clipboard")
}

// TestTheMailServerShowsItsPortsAndOpensThem: Mail › Server lists mail's four
// ports with the firewall's verdict, who allowed each, and the commands for
// one AutoPanel cannot open; Open ports opens the ones it can, as mail's.
func TestTheMailServerShowsItsPortsAndOpensThem(t *testing.T) {
	f := withMail()
	want := func(p int) corefw.Want { return corefw.Want{Proto: "tcp", From: p, To: p} }
	f.mail.status.Ports = []corefw.PortState{
		{Key: "tcp/25", Want: want(25), Verdict: "blocked", Needs: true, Managed: true},
		{Key: "tcp/465", Want: want(465), Verdict: "allowed", By: "other"},
		{Key: "tcp/587", Want: want(587), Verdict: "blocked", Needs: true, Commands: []string{"firewall-cmd --add-port=587/tcp"}},
		{Key: "tcp/993", Want: want(993), Verdict: "allowed", By: "mail"},
	}
	f.mail.status.SyncErrors = []string{"example.com DNS: the token does not reach the zone", "the certificate: not issued"}
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailServer)
	for _, part := range []string{"Mail server", "tcp/25: blocked", "tcp/465: allowed · a rule not AutoPanel's", "tcp/587: blocked · firewall-cmd --add-port=587/tcp",
		"tcp/993: allowed · mail", "example.com DNS: the token does not reach the zone", "the certificate: not issued", "Open ports"} {
		s.WaitForText(t, part)
	}
	s.Keys(t, decltest.Rune('p'))
	s.WaitForText(t, "Mail's ports are open in the firewall.")
	if a := f.mailAsked(); len(a) == 0 || a[len(a)-1] != "ports 25" {
		t.Fatalf("Open ports asked %v; want the one port AutoPanel can open", a)
	}

	// With nothing to open the button is gone, and its key does nothing.
	f.mu.Lock()
	f.mail.status.Ports = f.mail.status.Ports[1:2]
	f.mu.Unlock()
	s.Keys(t, decltest.Rune('r'))
	gone(t, s, "Open ports")
	s.Keys(t, decltest.Rune('p'))
	if a := f.mailAsked(); a[len(a)-1] != "ports 25" {
		t.Fatalf("Open ports with nothing to open asked %v", a)
	}
}

// TestAnAccountIsDisabledAndItsAliasesSet: d on Mail › Accounts disables the
// selected account after a question, and enables it again without one; i
// edits its aliases as one line, and an empty line removes them.
func TestAnAccountIsDisabledAndItsAliasesSet(t *testing.T) {
	f := withMail()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "ana@example.com")

	s.Keys(t, decltest.Rune('d'))
	s.WaitForText(t, "Disable ana@example.com?")
	s.Keys(t, decltest.Type("y")...)
	waitMailAsked(t, s, f, "set-disabled ana@example.com true")
	s.WaitForText(t, "ana@example.com is disabled")
	s.WaitForText(t, "disabled: signs nothing in")

	s.Keys(t, decltest.Rune('d')) // enabling asks nothing
	waitMailAsked(t, s, f, "set-disabled ana@example.com false")
	s.WaitForText(t, "ana@example.com is enabled again")

	s.Keys(t, decltest.Rune('i'))
	s.WaitForText(t, "Addresses that deliver to this account")
	s.Keys(t, decltest.Type("Sales@example.com, info@example.com")...)
	s.Keys(t, enter)
	waitMailAsked(t, s, f, "set-aliases ana@example.com sales@example.com,info@example.com")
	s.WaitForText(t, "ana@example.com has 2 aliases")
	s.WaitForText(t, "sales@example.com, info@example.com")

	s.Keys(t, decltest.Rune('i'))
	s.WaitForText(t, "Addresses that deliver to this account")
	for range len("sales@example.com, info@example.com") {
		s.Keys(t, backspace)
	}
	s.Keys(t, enter)
	waitMailAsked(t, s, f, "set-aliases ana@example.com ")
	s.WaitForText(t, "ana@example.com has 0 aliases")
}

// TestAnAccountsMailIsForwarded: w on Mail › Accounts sets where the
// selected account's mail is sent on to, keeping a copy; c stops keeping the
// copy after a question, and keeps it again without one; an empty line turns
// forwarding off; an account with a script of its own is left alone.
func TestAnAccountsMailIsForwarded(t *testing.T) {
	f := withMail()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "ana@example.com")

	s.Keys(t, decltest.Rune('c')) // nothing to keep a copy of yet
	s.WaitForText(t, "This account does not forward")

	s.Keys(t, decltest.Rune('w'))
	s.WaitForText(t, "Send this account's mail on to")
	s.Keys(t, decltest.Type("ana@home.example.org")...)
	s.Keys(t, enter)
	waitMailAsked(t, s, f, "set-forward ana@example.com ana@home.example.org keep=true")
	s.WaitForText(t, "ana@example.com now forwards to ana@home.example.org")
	s.WaitForText(t, "ana@home.example.org (a copy is") // the pane wraps the rest

	s.Keys(t, decltest.Rune('c'))
	s.WaitForText(t, "Stop keeping a copy of ana@example.com's forwarded mail?")
	s.Keys(t, decltest.Type("y")...)
	waitMailAsked(t, s, f, "set-forward ana@example.com ana@home.example.org keep=false")
	s.WaitForText(t, "ana@home.example.org (no copy")

	s.Keys(t, decltest.Rune('c')) // keeping it again asks nothing
	waitMailAsked(t, s, f, "set-forward ana@example.com ana@home.example.org keep=true")
	s.WaitForText(t, "ana@example.com keeps a copy of what it forwards")

	s.Keys(t, decltest.Rune('w'))
	s.WaitForText(t, "Send this account's mail on to")
	for range len("ana@home.example.org") {
		s.Keys(t, backspace)
	}
	s.Keys(t, enter)
	waitMailAsked(t, s, f, "set-forward ana@example.com  keep=true")
	s.WaitForText(t, "ana@example.com no longer forwards")

	// A script of the owner's own: said, and nothing asked of the server.
	f.mu.Lock()
	f.mail.accounts[0].ForwardOther = true
	n := len(f.mail.asks)
	f.mu.Unlock()
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "set in the mail server")
	s.Keys(t, decltest.Rune('w'))
	s.WaitForText(t, "has a Sieve script of its own")
	f.mu.Lock()
	for _, ask := range f.mail.asks[n:] {
		if strings.HasPrefix(ask, "set-forward") {
			t.Errorf("forwarding was set beside a script of the owner's own: %s", ask)
		}
	}
	f.mu.Unlock()
}

func (f *fakeClient) MailJoin(_ context.Context, address, user string) (mail.JoinView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "join "+address+" "+user)
	if user == "nobody" {
		return mail.JoinView{}, errors.New("no user of that name")
	}
	for i := range f.mail.accounts {
		if a := &f.mail.accounts[i]; a.Address == address {
			f.mail.joinSeq++
			j := mail.JoinView{ID: "j" + strconv.Itoa(f.mail.joinSeq), Address: address, User: user, State: mail.BoxJoined, Checked: true}
			a.Join, a.JoinID, f.mail.joins = mail.BoxJoined, j.ID, append(f.mail.joins, j)
			return j, nil
		}
	}
	return mail.JoinView{}, errors.New("no such account")
}

func (f *fakeClient) MailUnjoin(_ context.Context, id, user string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "unjoin "+id+" "+user)
	for i, j := range f.mail.joins {
		if j.ID != id || j.User != user {
			continue
		}
		f.mail.joins = append(f.mail.joins[:i], f.mail.joins[i+1:]...)
		for k := range f.mail.accounts {
			if a := &f.mail.accounts[k]; a.JoinID == id {
				a.Join, a.JoinID = "", ""
			}
		}
		return nil
	}
	return errors.New("that mail account is joined to no user")
}

// TestTheAccountsPanelSaysWhatADisabledOneForwards: nothing, or, for one from
// before that stopped with it, that it goes on.
func TestTheAccountsPanelSaysWhatADisabledOneForwards(t *testing.T) {
	h, _ := startHost(t, newFakeClient())
	to := &mail.ForwardView{To: []string{"a@example.org", "b@example.org"}}
	for want, a := range map[string]mail.AccountView{
		"a@example.org, b@example.org (the account is disabled, and still forwards)": {Disabled: true, Forward: to, ForwardStill: true},
		"set in the mail server, by a script AutoPanel did not write":                {ForwardOther: true},
	} {
		if got := onLoop(h, func() string { return forwardText(h, a) }); got != want {
			t.Errorf("%+v:\n%q, want\n%q", a, got, want)
		}
	}
	for what, a := range map[string]mail.AccountView{
		"its own rule goes on": {Disabled: true, ForwardOther: true, ForwardStill: true},
		"its own rule stopped": {Disabled: true, ForwardOther: true, ForwardPaused: true},
		"stopped":              {Disabled: true, Forward: to, ForwardPaused: true},
	} {
		got := onLoop(h, func() string { return forwardText(h, a) })
		if strings.Contains(got, "still forwards") != a.ForwardStill || strings.Contains(got, "a@example.org") == a.ForwardOther {
			t.Errorf("%s: %q", what, got)
		}
	}
}

// TestAMailboxIsJoinedToAUser: u on Mail › Accounts joins the selected
// mailbox to a user of AutoPanel, by name, and the pane then says whose it
// is. A refusal of the daemon's is said in the prompt, which stays. A mailbox
// that is one user's is not given to another in one answer; an empty line ends
// the join, named by its user as well; and a join that is not whole is said
// so, and only ended.
func TestAMailboxIsJoinedToAUser(t *testing.T) {
	f := withMail()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "ana@example.com")
	clear := func(text string) {
		for range len(text) {
			s.Keys(t, backspace)
		}
	}

	s.Keys(t, decltest.Rune('u'))
	s.WaitForText(t, "The user of AutoPanel this mailbox belongs to")
	s.Keys(t, decltest.Type("nobody")...)
	s.Keys(t, enter)
	waitMailAsked(t, s, f, "join ana@example.com nobody")
	s.WaitForText(t, "no user of that name")
	clear("nobody")
	s.Keys(t, decltest.Type("mia")...)
	s.Keys(t, enter)
	waitMailAsked(t, s, f, "join ana@example.com mia")
	s.WaitForText(t, "ana@example.com is now mia's mailbox")

	// One user's: another name is refused here, and nothing is asked of the daemon.
	s.Keys(t, decltest.Rune('u'))
	s.WaitForText(t, "The user of AutoPanel this mailbox belongs to")
	clear("mia")
	s.Keys(t, decltest.Type("noa")...)
	s.Keys(t, enter)
	s.WaitForText(t, "This mailbox is joined to mia")
	clear("noa")
	// An empty line ends the join, which is named by the id it was shown with.
	s.Keys(t, enter)
	waitMailAsked(t, s, f, "unjoin j1 mia")
	s.WaitForText(t, "ana@example.com is no longer joined to a user")
	for _, ask := range f.mailAsked() {
		if strings.HasPrefix(ask, "join ana@example.com noa") {
			t.Errorf("a mailbox that was one user's was given to another in one answer: %s", ask)
		}
	}

	// A join that is not whole: said beside the name, and the same name again
	// does not make it whole.
	f.mu.Lock()
	f.mail.accounts[0].Join, f.mail.accounts[0].JoinID = mail.BoxBroken, "j9"
	f.mail.joins = []mail.JoinView{{ID: "j9", Address: "was-ana@example.com", User: "mia", State: mail.BoxBroken, Now: "ana@example.com", Checked: true}}
	n := len(f.mail.asks)
	f.mu.Unlock()
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "mia (this join opens nothing")
	s.Keys(t, decltest.Rune('u'))
	s.WaitForText(t, "The user of AutoPanel this mailbox belongs to")
	s.Keys(t, enter)
	s.WaitForText(t, "This mailbox is joined to mia")
	f.mu.Lock()
	for _, ask := range f.mail.asks[n:] {
		if strings.HasPrefix(ask, "join") || strings.HasPrefix(ask, "unjoin") {
			t.Errorf("a join that is not whole was changed by its own name: %s", ask)
		}
	}
	f.mu.Unlock()
}

// TestAJoinWithNoMailboxIsARowOfItsOwn: a mailbox removed at the mail server
// while it was joined leaves its join, and another mailbox may be made at the
// same address. The join is then a row after the accounts, and nothing but
// User… applies to it: Remove, Disable and the rest would act on the mailbox
// that has the address now. User… ends that join, by its user, and the
// mailbox beside it is not touched.
func TestAJoinWithNoMailboxIsARowOfItsOwn(t *testing.T) {
	f := withMail() // ana@example.com, made again at the address of a mailbox that is gone
	f.mail.joins = []mail.JoinView{{ID: "gone-1", Address: "ana@example.com", User: "mia", State: mail.BoxJoined, Gone: true, Checked: true}}
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "join only")

	const joinRow = 1 // after the one account
	run(t, h, func() error { return h.mailAccountMoved(joinRow) })
	s.WaitForText(t, "mia (the mail server no longer has")
	for what, act := range map[string]func(int) error{
		"Remove": h.mailRemoveAccount, "Disable": h.mailToggleAccount, "Aliases": h.mailAccountAliases,
		"Forward": h.mailAccountForward, "Keep copy": h.mailForwardKeep, "Lock password": h.mailLockAccount,
		"New app password": h.mailAddAppPassword,
	} {
		before := len(f.mailAsked())
		run(t, h, func() error { return act(joinRow) })
		s.WaitForText(t, "only User… applies")
		run(t, h, func() error { h.say(""); return nil })
		if asked := f.mailAsked()[before:]; len(asked) != 0 {
			t.Errorf("%s on a row that is only a join asked the daemon: %v", what, asked)
		}
	}
	if strings.Contains(s.String(), "Delete ana@example.com") {
		t.Error("a confirmation was opened to delete the mailbox that has the address now")
	}

	// User… ends that join, by its user; the mailbox beside it stays.
	run(t, h, func() error { return h.mailAccountUser(joinRow) })
	s.WaitForText(t, "The user of AutoPanel this mailbox belongs to")
	for range len("mia") {
		s.Keys(t, backspace)
	}
	s.Keys(t, enter)
	waitMailAsked(t, s, f, "unjoin gone-1 mia")
	s.WaitForText(t, "ana@example.com is no longer joined to a user")
	for _, ask := range f.mailAsked() {
		if strings.HasPrefix(ask, "remove-account") {
			t.Errorf("the mailbox beside the join was removed: %s", ask)
		}
	}
}

// TestTheJoinsAreShownWhenTheMailServerDoesNotAnswer: a join stops its user's
// removal, so it is found, and ended, with the mail server down: the accounts
// cannot be read, the title says so, and the joins are the rows. A role that
// may not read users' names is told that a mailbox is joined, and not whose.
func TestTheJoinsAreShownWhenTheMailServerDoesNotAnswer(t *testing.T) {
	f := withMail()
	f.mail.accounts[0].Join, f.mail.accounts[0].JoinID = mail.BoxJoined, "j5"
	f.mail.joins = []mail.JoinView{{ID: "j5", Address: "ana@example.com", User: "mia", State: mail.BoxJoined, Checked: true}}
	f.mail.joinsErr = errors.New("not allowed for this role")
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "joined to a user") // joined, and no name
	if strings.Contains(s.String(), "mia") {
		t.Error("a role that may not read users' names is shown whose the mailbox is")
	}

	f.mu.Lock()
	f.mail.joinsErr, f.mail.accErr = nil, errors.New("the mail server does not answer")
	f.mail.joins[0].Checked = false
	f.mu.Unlock()
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "mail server down")
	s.WaitForText(t, "join only")
	if strings.Contains(s.String(), "App passwords · ana@example.com") {
		t.Error("the app passwords' pane still names a mailbox, though the selected row is only a join")
	}
	run(t, h, func() error { return h.mailAccountMoved(0) })
	s.WaitForText(t, "mia (the mailbox could not be read")
	run(t, h, func() error { return h.mailAccountUser(0) })
	s.WaitForText(t, "The user of AutoPanel this mailbox belongs to")
	for range len("mia") {
		s.Keys(t, backspace)
	}
	s.Keys(t, enter)
	waitMailAsked(t, s, f, "unjoin j5 mia")
}

// TestAJoinIsItsAccountsOnlyByItsId: the accounts and the joins are two reads,
// and between them a mailbox may be removed at the mail server and another
// made at its address, and that one joined. The panel then holds an account
// row read before (joined to nobody) and a join read after, at the same
// address. They are not put together by the address: the row shows nobody,
// User… on it ends nothing, and the join stands in a row of its own.
func TestAJoinIsItsAccountsOnlyByItsId(t *testing.T) {
	f := withMail() // ana@example.com, as it was read: joined to nobody
	f.mail.joins = []mail.JoinView{{ID: "later", Address: "ana@example.com", User: "noa", State: mail.BoxJoined, Checked: true}}
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openMailAccounts)
	s.WaitForText(t, "join only") // the join no listed account names
	run(t, h, func() error { return h.mailAccountMoved(0) })
	if strings.Contains(h.mailAccountDetail(), "noa") {
		t.Fatalf("the account's facts name the user of a join its row does not name:\n%s", h.mailAccountDetail())
	}
	run(t, h, func() error { return h.mailAccountUser(0) })
	s.WaitForText(t, "The user of AutoPanel this mailbox belongs to")
	s.Keys(t, enter) // an empty line, on a row that names no join
	for _, ask := range f.mailAsked() {
		if strings.HasPrefix(ask, "unjoin") {
			t.Errorf("a join was ended from a row that does not name it: %s", ask)
		}
	}
}

func (f *fakeClient) MailUpdateCheck(context.Context) (mail.UpdateState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mail.update, nil
}

func (f *fakeClient) MailUpdate(_ context.Context, accept string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "update "+accept)
	return nil
}

// TestUpdateTheMailServer: Mail › Server › Update… says what is known, asks
// with the plan and the sizes, and asks nothing where there is nothing to do.
func TestUpdateTheMailServer(t *testing.T) {
	f := newFakeClient()
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	put := func(u mail.UpdateState) {
		f.mu.Lock()
		f.mail.update = u
		f.mu.Unlock()
		run(t, h, h.mailUpdate)
	}
	ready := mail.UpdateState{Runs: "v1.1.0", Pinned: "v1.4.0", Available: true, Enough: true, Size: 3 << 30, Free: 40 << 30, Accept: "the-review", Plan: []string{"mail stops", "the data is copied"}}
	for want, u := range map[string]mail.UpdateState{
		"is this AutoPanel's version already: v1.4.0": {Runs: "v1.4.0", Pinned: "v1.4.0"},
		"does not know the mail server":               {Pinned: "v1.4.0"},
		"is being moved already: copying":             {Runs: "v1.1.0", Pinned: "v1.4.0", Step: "copying"},
		"has no room for a copy":                      {Runs: "v1.1.0", Pinned: "v1.4.0", Available: true, Size: 3 << 30, Free: 1 << 30},
	} {
		put(u)
		s.WaitForText(t, want)
	}
	put(ready)
	for _, part := range []string{"The mail server of this host is v1.1.0", "has v1.4.0", "3.0 GiB", "40.0 GiB", "1. mail stops", "2. the data is copied"} {
		s.WaitForText(t, part)
	}
	if got := f.mailAsked(); slices.ContainsFunc(got, func(a string) bool { return strings.HasPrefix(a, "update") }) {
		t.Errorf("moved before it was answered: %v", got)
	}
	s.Keys(t, decltest.Rune('y'))
	s.WaitForText(t, "The mail server is being moved.")
	if got := f.mailAsked(); !slices.Contains(got, "update the-review") {
		t.Errorf("the daemon was asked %v", got)
	}

	// More memory is another question: no version moves, and nothing is copied.
	put(mail.UpdateState{Runs: "v1.4.0", Pinned: "v1.4.0", Available: true, Enough: true, Kind: "memory", Memory: 250 << 20, MemoryTo: 512 << 20, HostMemory: 1 << 30, Small: true, Accept: "more", Plan: []string{"mail stops for about a minute"}})
	for _, part := range []string{"Give the mail server more memory", "250.0 MiB", "512.0 MiB", "stays v1.4.0", "This host has 1.0 GiB", "1. mail stops for about a minute", "No mail is moved or changed"} {
		s.WaitForText(t, part)
	}
	s.Keys(t, decltest.Rune('y'))
	s.WaitForText(t, "The mail server is being changed.")
	if got := f.mailAsked(); !slices.Contains(got, "update more") {
		t.Errorf("the daemon was asked %v", got)
	}
	if q := onLoop(h, func() string { return h.mailMemoryQuestion(mail.UpdateState{Partly: true}) }); !strings.Contains(q, "lacks some of its settings") || strings.Contains(q, "This host has") {
		t.Errorf("the question when settings are missing: %s", q)
	}

	// Mail › Server says how far a move is, and how the last one ended.
	for want, u := range map[string]*mail.Update{"copying": {Step: "copying", To: "x"}, "moving · no systemd": {Step: "moving", Why: "no systemd", To: "x"},
		"is kept in stack.before": {Outcome: "updated", At: 1, To: "x"}, "taken back on": {Outcome: "taken back", Why: "it ended", At: 1, To: "x"},
		"it runs as it was before: silent": {Kind: "memory", Outcome: "taken back", Why: "silent", At: 1, To: "x"}, "given more memory on": {Kind: "memory", Outcome: "given more memory", At: 1, To: "x"},
		"(Update… tries again): gone": {Kind: "memory", Outcome: "settings missing", Why: "gone", At: 1, To: "x"}} {
		rows := onLoop(h, func() string {
			h.mail.status = mail.Status{SetUp: true, Update: u}
			out := ""
			for _, r := range h.mailServerRows() {
				out += fmt.Sprintln(r["label"], r["value"])
			}
			return out
		})
		if !strings.Contains(rows, want) {
			t.Errorf("the server's rows lack %q:\n%s", want, rows)
		}
	}
}

func (f *fakeClient) MailRepairCheck(context.Context) (mail.Diagnosis, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "repair check")
	return f.mail.diagnosis, nil
}

func (f *fakeClient) MailRepair(_ context.Context, accept string) (mail.Repaired, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mail.asks = append(f.mail.asks, "repair "+accept)
	return mail.Repaired{Case: f.mail.diagnosis.Case, Done: []string{"a new API key was made and sealed"}, Destroyed: 1, Kept: []string{"monitoring"}}, nil
}

// TestRepairAccess: Mail › Server › Repair access says what is wrong and what
// will be done, asks, and repairs; with nothing wrong it says so and asks
// nothing.
func TestRepairAccess(t *testing.T) {
	f := newFakeClient()
	f.mail.diagnosis = mail.Diagnosis{Case: mail.CaseOK}
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.mailRepair)
	s.WaitForText(t, "nothing to repair")
	f.mu.Lock()
	f.mail.diagnosis = mail.Diagnosis{Case: mail.CaseAdminLost, Says: "neither the API key nor the administrator signs in",
		Plan: []string{"add the recovery administrator", "remove it"}, Review: &services.Review{SHA256: "the-review", Findings: []services.Finding{{ID: "sealed-reference", Detail: "STALWART_RECOVERY_ADMIN ← stack/mail/recovery"}}}}
	f.mu.Unlock()
	run(t, h, h.mailRepair)
	s.WaitForText(t, "neither the API key nor the administrator")
	s.WaitForText(t, "stack/mail/recovery")
	s.Keys(t, decltest.Rune('y'))
	s.WaitFor(t, "the repair", func(string) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Contains(f.mail.asks, "repair the-review")
	})
	s.WaitForText(t, "1 older key")
}

// TestASmallHostIsRefusedInTheUsersLanguage: the refusal is the panel's own
// sentence, with what the host has and what mail needs.
func TestASmallHostIsRefusedInTheUsersLanguage(t *testing.T) {
	f := newFakeClient()
	f.mail.small = true
	h, s := startHost(t, f)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.mailSetup)
	s.WaitForText(t, "Set up mail: the mail host")
	s.Keys(t, enter)
	s.WaitForText(t, "Set up mail: the first domain")
	s.Keys(t, enter)
	s.WaitForText(t, "this host has 2048 MiB of memory") // as the fake's metrics say
	s.WaitForText(t, "at least 1792 MiB")
	run(t, h, func() error { return h.setLanguage("ko_KR") })
	s.Keys(t, enter)
	s.WaitForText(t, "2048 MiB이고")
	if strings.Contains(s.String(), "the daemon's words") {
		t.Errorf("the daemon's English is shown:\n%s", s)
	}

	// Nothing says how much there is: the refusal still stands.
	run(t, h, func() error { return h.setLanguage("en") })
	for _, unread := range []func(){func() { f.noMemory = true }, func() { f.noMemory, f.metricsErr = false, errors.New("gone") }} {
		f.mu.Lock()
		unread()
		f.mu.Unlock()
		s.Keys(t, enter)
		s.WaitForText(t, "this host has — MiB")
		f.mu.Lock()
		f.noMemory, f.metricsErr = false, nil
		f.mu.Unlock()
		s.Keys(t, enter)
		s.WaitForText(t, "this host has 2048 MiB")
	}
}
