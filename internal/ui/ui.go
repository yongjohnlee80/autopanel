// Package ui is AutoPanel's admin TUI. The main screen is a set of widgets
// tiled over the window (host, network, stacks, traffic, certificates, ports
// and activity), each read again every few seconds while it is shown. A menu
// bar sits above them, with the dock in its right corner: an icon for each
// widget and each open panel, which a click hides or shows. The status bar is
// below.
//
// The menus open the panels: the proxy routes and the domains, the System
// monitors (metrics, the audit log, login attempts, open ports), the stacks
// and a stack's log, and the terminal. A list and what acts on it are two
// panes: the rows on the left, the selected row's details on the right, the
// buttons under both. Every button carries its key in its label; Help › Keys
// is the one place the keys are listed.
//
// The panel opens on a login dialog and reads nothing until a panel user has
// signed in. All of it is over a Client that talks to the daemon. The panel
// keeps no state of its own: every change goes through the Client, and what it
// changed is read again after it.
//
// Decision: docs/decisions/ui.md
package ui

import (
	"context"
	"errors"
	"fmt"
	"github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/core/forward"
	"github.com/yongjohnlee80/autopanel/core/tunnel"
	"strconv"
	"strings"

	"github.com/caddyserver/certmagic"
	"github.com/yongjohnlee80/golib/tui"
	tuidecl "github.com/yongjohnlee80/golib/tui/decl"
	"github.com/yongjohnlee80/golib/tui/term"

	corefw "github.com/yongjohnlee80/autopanel/core/firewall"
	"github.com/yongjohnlee80/autopanel/core/gate"
	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/memory"
	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/core/site"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
)

// Status is what the status bar shows: sys.status's answer.
type Status struct {
	Version   string `json:"version"`
	HTTPS     string `json:"https"`
	HTTP      string `json:"http"`
	Store     string `json:"store"`
	CA        string `json:"ca"`
	Challenge string `json:"challenge"`
	Routes    int    `json:"routes"`
	Uptime    string `json:"uptime"`
}

// Metrics is sys.metrics's answer.
type Metrics struct {
	Uptime        string `json:"uptime"`
	Goroutines    int    `json:"goroutines"`
	HeapBytes     uint64 `json:"heap_bytes"`
	RuntimeBytes  uint64 `json:"runtime_bytes"`
	HTTPSRequests int64  `json:"https_requests"`
	HTTPRequests  int64  `json:"http_requests"`
	Routes        int    `json:"routes"`
	Gate          struct {
		Running     bool   `json:"running"`
		PID         int    `json:"pid"`
		MemoryBytes uint64 `json:"memory_bytes"`
	} `json:"gate"`
	Host struct {
		Load struct {
			One     float64 `json:"one"`
			Five    float64 `json:"five"`
			Fifteen float64 `json:"fifteen"`
		} `json:"load"`
		MemTotal     uint64 `json:"mem_total"`
		MemAvailable uint64 `json:"mem_available"`
		DiskTotal    uint64 `json:"disk_total"`
		DiskFree     uint64 `json:"disk_free"`
	} `json:"host"`
	// Activity is the host's CPU, swap, uptime and network, with the rates
	// since the daemon's last read.
	Activity sysinfo.Sample `json:"activity"`
}

// Cert is one row of certs.list: a name AutoPanel serves and the certificate
// the store holds for it.
type Cert struct {
	Host      string `json:"host"`
	State     string `json:"state"` // none, ok, due, expired, unknown
	Issuer    string `json:"issuer"`
	NotBefore int64  `json:"not_before"`
	NotAfter  int64  `json:"not_after"`
	RenewFrom int64  `json:"renew_from"`
	Error     string `json:"error"`
	FailedAt  int64  `json:"failed_at"`
}

// AuditEntry is one row of sys.audit.list.
type AuditEntry struct {
	ID      int64  `json:"id"`
	At      int64  `json:"at"`
	Actor   string `json:"actor"`
	Action  string `json:"action"`
	Subject string `json:"subject"`
	Detail  string `json:"detail"`
	// Outcome is set on a privileged action's entry: "attempt" until it
	// ends, then "ok" or the error's name.
	Outcome string `json:"outcome"`
}

// LoginAttempt is one row of sys.logins.
type LoginAttempt struct {
	At     int64  `json:"at"`
	Source string `json:"source"`
	User   string `json:"user"`
	From   string `json:"from"`
	Result string `json:"result"`
	Detail string `json:"detail"`
}

// Logins is sys.logins's answer.
type Logins struct {
	Attempts []LoginAttempt `json:"attempts"`
	SSHNote  string         `json:"ssh_note"`
}

// Port is one row of sys.ports.
type Port struct {
	Proto   string `json:"proto"`
	Address string `json:"address"`
	Port    int    `json:"port"`
	Process string `json:"process"`
	PID     int    `json:"pid"`
	User    string `json:"user"`
	Use     string `json:"use"`
	// What the firewall does to a new connection from anywhere, and why (the
	// sources of a limited one, the reason of an unknown one, the rule of a
	// rule nothing listens behind). To is a stale rule's last port.
	Firewall string `json:"firewall"`
	Why      string `json:"why"`
	To       int    `json:"to,omitempty"`
}

// Check is one of Host checks' findings: a constant id (its message), its
// severity, and data for the message.
type Check struct {
	ID       string `json:"id"`
	Severity string `json:"severity"` // "notice" or "alert"
	Detail   string `json:"detail"`
}

// Prefs are the panel's kept preferences; an empty field is one not chosen
// (read) or left as it is (written).
type Prefs struct {
	Theme    string `json:"theme"`
	Language string `json:"language"`
}

// Client is everything the TUI may do.
type Client interface {
	// OnEnd has fn told, off the panel's loop, that the connection has ended:
	// the service stopped, or started again. The next call makes another, which
	// no one is signed in to.
	OnEnd(fn func())

	// Login logs the connection in as a panel user, with its two-factor code
	// ("" without one). Every other call is refused until one has succeeded.
	Login(ctx context.Context, user, passphrase, code string) (auth.LoggedIn, error)
	// VaultLocked says, before anyone logs in, whether the vault is locked:
	// then a non-admin with two-factor cannot log in yet.
	VaultLocked(ctx context.Context) (bool, error)
	Whoami(ctx context.Context) (auth.Whoami, error)

	// Users (admins) and one's own account.
	Users(ctx context.Context) ([]auth.UserView, error)
	UserAdd(ctx context.Context, name, role, passphrase string) error
	UserRole(ctx context.Context, name, role, passphrase string) error
	UserReset(ctx context.Context, name, passphrase string) error
	UserDisable(ctx context.Context, name string, disabled bool) error
	UserUnlock(ctx context.Context, name string) error
	UserRemove(ctx context.Context, name string) error
	PassphraseChange(ctx context.Context, old, new string) error
	TOTPBegin(ctx context.Context, passphrase string) (auth.Enrol, error)
	TOTPConfirm(ctx context.Context, code string) (auth.Recovery, error)
	TOTPDisable(ctx context.Context, passphrase, code string) error
	TOTPAttest(ctx context.Context, code string) error
	Tokens(ctx context.Context) ([]auth.TokenView, error)
	TokenCreate(ctx context.Context, name, role, stack string, days int, passphrase string) (auth.NewToken, error)
	TokenRevoke(ctx context.Context, id int64) error

	Routes(ctx context.Context) ([]gate.RouteView, error)
	Status(ctx context.Context) (Status, error)
	Add(ctx context.Context, s gate.RouteSpec) error
	Update(ctx context.Context, s gate.RouteSpec) error
	Remove(ctx context.Context, id int64) error
	// SetCA chooses the certificate service: "staging" or "production".
	SetCA(ctx context.Context, ca string) error
	// SetCloudflare checks a Cloudflare API token with Cloudflare, then seals
	// it: refused with cloudflare.ErrTokenRefused or cloudflare.ErrNoAnswer.
	SetCloudflare(ctx context.Context, token string) error
	// ClearCloudflare forgets the token.
	ClearCloudflare(ctx context.Context) error

	// Domains are the registered domains, each with its routes' count.
	Domains(ctx context.Context) ([]gate.DomainView, error)
	AddDomain(ctx context.Context, name string) error
	// Drives is how the members' drives stand; the rest change one member's, by
	// their name.
	Drives(ctx context.Context) (Drives, error)
	SetDriveQuota(ctx context.Context, member string, allowed int64) error
	RemoveDrive(ctx context.Context, member string) error
	DriveDevices(ctx context.Context, member string) ([]drive.MemberDevice, error)
	RemoveDriveDevice(ctx context.Context, member string, id int64) error
	// Forwards are the port forwards. CheckForward reviews one and changes
	// nothing; AddForward applies it as reviewed.
	Forwards(ctx context.Context) ([]forward.View, error)
	CheckForward(ctx context.Context, s forward.Spec) (forward.Review, error)
	AddForward(ctx context.Context, a forward.Apply) (forward.View, error)
	RemoveForward(ctx context.Context, id int64) error
	// Agents are the tunnel agents. AddAgent answers the agent's enrolment
	// token, which is shown once and kept nowhere.
	Agents(ctx context.Context) ([]tunnel.View, error)
	AddAgent(ctx context.Context, name string) (tunnel.Added, error)
	RemoveAgent(ctx context.Context, id int64) error
	// APISettings are the HTTPS API's host and allowed sources; SetAPI
	// changes them (an empty host turns the API off) and answers what is set.
	APISettings(ctx context.Context) (API, error)
	SetAPI(ctx context.Context, a API) (API, error)
	// RemoveDomain is refused with gate.ErrDomainInUse while a route would
	// be left under no domain.
	RemoveDomain(ctx context.Context, name string) error

	// The System menu's monitors, and the widgets'.
	Metrics(ctx context.Context) (Metrics, error)
	AuditLog(ctx context.Context) ([]AuditEntry, error)
	Logins(ctx context.Context) (Logins, error)
	Ports(ctx context.Context) ([]Port, error)
	// MemorySummary is a month of what each part of AutoPanel, and each
	// stack's service, held in memory: a row each.
	MemorySummary(ctx context.Context) ([]memory.Summary, error)
	Checks(ctx context.Context) ([]Check, error)
	Certificates(ctx context.Context) ([]Cert, error)

	// System › Firewall (sys.firewall.*): an admin's.
	Firewall(ctx context.Context) (sysinfo.Firewall, error)
	FirewallPlan(ctx context.Context) (corefw.EnablePlan, error)
	FirewallAllow(ctx context.Context, a corefw.AllowAsk) error
	FirewallRevoke(ctx context.Context, id string) error
	// FirewallEnable turns the firewall on as the plan with that hash said,
	// with the ports chosen allowed; it is undone unless confirmed.
	FirewallEnable(ctx context.Context, plan string, allow []string) (corefw.Armed, error)
	FirewallConfirm(ctx context.Context) error
	FirewallDisable(ctx context.Context) error

	// The Services menu: the stacks. Each is a verb of the daemon's.
	Stacks(ctx context.Context) ([]services.View, error)
	// Browse lists a folder of the host for the file browser. A path it
	// cannot read is services.ErrBadPath.
	Browse(ctx context.Context, path string) (services.Listing, error)
	// Preview is a file's text, its secrets masked. A file outside a stack's
	// folder is services.ErrNotInStack; one that is not text,
	// services.ErrNotText.
	Preview(ctx context.Context, path string) (services.PreviewText, error)
	// ImportStack reads a folder as a new stack's definition and answers what
	// it holds; it writes nothing. The review that follows names the folder.
	ImportStack(ctx context.Context, from, name string) (services.Imported, error)
	// ReimportStack reads a stack's source again and answers what it holds
	// now; it writes nothing. The review that follows asks for the source.
	ReimportStack(ctx context.Context, name string) (services.Imported, error)
	// CheckStack reviews a stack's definition and changes nothing. o says
	// where it is read from when that is not the stacks' directory: a folder
	// being imported, or the stack's source asked for again.
	CheckStack(ctx context.Context, name string, o services.Origin) (services.Review, error)
	// ApplyStack runs a reviewed definition: verb is "prepare", "add" or
	// "apply", and accept is the review's sha256. A definition that changed
	// since its review is refused with services.ErrChanged.
	// open are the ports to open in the firewall, of those the review lists.
	// o is the review's own: a definition read from a folder is written into
	// the stacks' directory here, and not before.
	ApplyStack(ctx context.Context, verb, name, accept string, open []corefw.Want, o services.Origin) error
	// DeployStack pulls the images of a stack again, or of one service of it,
	// and answers the deploy that brings up what moved. StackDeploy is a deploy
	// as it stands. ResolveDeploy ends one that was not put back: by the way
	// back once more, or with keep by keeping the units that are installed.
	DeployStack(ctx context.Context, name, service string) (services.DeployView, error)
	StackDeploy(ctx context.Context, name, id string) (services.DeployView, error)
	ResolveDeploy(ctx context.Context, name string, keep bool) (services.DeployView, error)
	// SetRegistry keeps the user and the secret a stack's images are pulled
	// from a private registry with; RemoveRegistry forgets them.
	SetRegistry(ctx context.Context, stack, registry, user, secret string) error
	RemoveRegistry(ctx context.Context, stack, registry string) error
	// StackUnit starts, stops or restarts a stack, or one service of it:
	// action is "start", "stop" or "restart", and service is "" for all.
	StackUnit(ctx context.Context, action, name, service string) error
	// RemoveStack deletes a stack's units and user; with purge, its
	// directory too.
	RemoveStack(ctx context.Context, name string, purge bool) error
	// StackLogs are the newest journal lines of a stack, or of one service.
	StackLogs(ctx context.Context, name, service string) ([]string, error)

	// The Mail menu. Each is a verb of the daemon's (mail.*).
	MailStatus(ctx context.Context) (mail.Status, error)
	// MailQueue is what waits to leave the mail server. allowed is false,
	// with no error, when the user's role may not read it.
	MailQueue(ctx context.Context) (q mail.QueueView, allowed bool, err error)
	// MailSetup answers the review of the mail setup and writes nothing;
	// MailSetupApply makes it, given that review's sha256.
	MailSetup(ctx context.Context, host, domain string) (mail.Setup, error)
	MailSetupApply(ctx context.Context, accept string, open []int) error
	// MailPortsOpen opens mail's public ports in the firewall, as mail's.
	MailPortsOpen(ctx context.Context, ports []int) error
	// MailUpdateCheck says whether the mail server is older than this
	// AutoPanel's and what moving it does; MailUpdate moves it (accept: that
	// review's), and answers once the move has begun.
	MailUpdateCheck(ctx context.Context) (mail.UpdateState, error)
	MailUpdate(ctx context.Context, accept string) error
	// MailRepairCheck tells why AutoPanel cannot manage the mail server, and
	// changes nothing; MailRepair repairs it (accept: admin_lost's review).
	MailRepairCheck(ctx context.Context) (mail.Diagnosis, error)
	MailRepair(ctx context.Context, accept string) (mail.Repaired, error)
	MailAddDomain(ctx context.Context, name string) error
	MailRemoveDomain(ctx context.Context, name string) error
	MailRecords(ctx context.Context, domain string) (mail.RecordsAnswer, error)
	MailTakeover(ctx context.Context, domain, name, typ string) error
	MailSync(ctx context.Context) error
	MailAccounts(ctx context.Context, domain string) ([]mail.AccountView, error)
	// MailAddAccount makes a mailbox whose own password no one knows; its
	// devices sign in with app passwords. MailLockAccount does the same to one
	// made with a typed password.
	MailAddAccount(ctx context.Context, address string, quota int64) error
	MailLockAccount(ctx context.Context, address string) error
	// MailAppPasswords lists a mailbox's app passwords, never their secrets.
	// MailAddAppPassword answers a new one's secret, once; it stops working
	// after ten minutes unless MailKeepAppPassword keeps it.
	MailAppPasswords(ctx context.Context, address string) ([]mail.AppPasswordView, error)
	MailAddAppPassword(ctx context.Context, address, description string) (mail.NewAppPassword, error)
	MailKeepAppPassword(ctx context.Context, address, id string) error
	MailRevokeAppPassword(ctx context.Context, address, id string) error
	MailRemoveAccount(ctx context.Context, address string) error
	// MailSetAccount disables an account or enables it again, or replaces its
	// aliases; nil leaves that one as it is.
	MailSetAccount(ctx context.Context, address string, disabled *bool, aliases *[]string) (mail.AccountView, error)
	// MailSetForward has an account's mail sent on to these addresses,
	// keeping a copy in its mailbox or not; none turns forwarding off.
	MailSetForward(ctx context.Context, address string, to []string, keep bool) (mail.AccountView, error)
	// MailJoin joins a user of AutoPanel to a mail account, and MailUnjoin
	// ends the join of that id, which must be that user's: an administrator's,
	// as the daemon decides. The id is the one the panel was shown, so an end
	// ends the join that was on screen, or nothing.
	// MailJoins lists the joins with their users, from the daemon's own
	// record: it answers with the mail server down, and is refused to a role
	// that may not read users' names.
	MailJoin(ctx context.Context, address, user string) (mail.JoinView, error)
	MailUnjoin(ctx context.Context, id, user string) error
	MailJoins(ctx context.Context) ([]mail.JoinView, error)

	// The Sites menu. Each is a verb of the daemon's (site.*). Listing the
	// sites and reading or changing one is an administrator's; a site's
	// folders and documents are whoever may publish's.
	Sites(ctx context.Context) ([]site.SiteView, error)
	SiteGet(ctx context.Context, host string) (site.SiteConfigView, error)
	SiteStatus(ctx context.Context, host string) (site.Status, error)
	SiteAdd(ctx context.Context, host string) error
	SiteRemove(ctx context.Context, host string) error
	// SiteSetContentHost names the host a site's html documents that run
	// their scripts are served from; "" takes it away.
	SiteSetContentHost(ctx context.Context, host, content string) error
	// SiteSetTheme has a site's pages laid out by one of the kit's themes or of
	// this host's.
	SiteSetTheme(ctx context.Context, host, theme string) error
	// SiteThemes are the owner's themes this host keeps; SiteThemePut keeps the
	// folder from, on the host, under name, in place of one of that name;
	// SiteThemeRemove gives one up that no site uses.
	SiteThemes(ctx context.Context) ([]site.Theme, error)
	SiteThemePut(ctx context.Context, name, from string) (site.Theme, error)
	SiteThemeRemove(ctx context.Context, name string) error
	// SiteNodes are the folders and documents in a folder of a site ("" is
	// its root) that the user may see listed.
	SiteNodes(ctx context.Context, host, path string) ([]site.NodeView, error)
	// SiteFolderSet and SiteDocSet change a folder's or a document's level
	// ("" keeps it) and its share list (nil keeps it): its owner's alone.
	SiteFolderSet(ctx context.Context, host, path, level string, share *[]string) (site.NodeView, error)
	SiteDocSet(ctx context.Context, host, folder, slug, level string, share *[]string) (site.NodeView, error)
	// SiteProtect sets a protected node's passphrase; SiteUnprotect takes it away.
	SiteProtect(ctx context.Context, host, path, passphrase string) error
	SiteUnprotect(ctx context.Context, host, path string) error
	SiteFolderRemove(ctx context.Context, host, path string) error
	SiteDocRemove(ctx context.Context, host, folder, slug string) error

	// The panel's preferences, kept by the daemon.
	Prefs(ctx context.Context) (Prefs, error)
	SetPrefs(ctx context.Context, p Prefs) error
	// UpdateInfo is what the daemon knows of a newer release, UpdateCheck asks
	// for the newest one's notice first, and UpdateSet turns the daily check on
	// or off. An admin's.
	UpdateInfo(ctx context.Context) (UpdateInfo, error)
	UpdateCheck(ctx context.Context) (UpdateInfo, error)
	UpdateSet(ctx context.Context, check bool) (UpdateInfo, error)
	// News is what the newest release's notice says, newest first; held is
	// false when the daemon never had one.
	News(ctx context.Context) (held bool, items []NewsItem, err error)
}

// Run shows the TUI until the user quits or ctx ends. version is the panel's
// own, for About; the daemon reports its own in the status.
//
// The screen is QML (qml/Main.qml and the folders beside it): this package
// builds no widget. It publishes what it read as the App singleton's sources
// and runs the commands the document invokes (commands.go).
func Run(ctx context.Context, c Client, version string) error {
	if c == nil {
		return errors.New("ui: nil client")
	}
	backend, err := term.Open()
	if err != nil {
		return fmt.Errorf("ui: cannot open the terminal: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h := newHost(ctx, c, version)
	// Handler errors go to the status bar as they happen, rather than being
	// kept until the panel closes.
	p, err := tuidecl.NewProgram(h.options(func(err error) { h.say(h.trf("autopanel.notice.app.error", err.Error())) }, tui.WithBackend(backend))...)
	if err != nil {
		return fmt.Errorf("ui: %w", err)
	}
	h.attach(p)
	return p.Run(ctx)
}

// orDash is v, or "-" for nothing to show.
func orDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return v
}

// shortCA names an ACME directory for the status bar: Let's Encrypt's two by
// name, any other by its URL.
func shortCA(w wording, ca string) string {
	switch strings.TrimSpace(ca) {
	case certmagic.LetsEncryptStagingCA:
		return w.tr("autopanel.value.ca.shortStaging")
	case certmagic.LetsEncryptProductionCA:
		return w.tr("autopanel.value.ca.shortProduction")
	case "":
		return "-"
	}
	return ca
}

// statusLine is the status bar's summary of s.
func statusLine(w wording, s Status) string {
	return w.trf("autopanel.status.bar.line", orDash(s.Version), shortCA(w, s.CA), s.Routes, orDash(s.Uptime))
}

// caName names an ACME directory: Let's Encrypt's two by name, any other by
// its URL.
func caName(w wording, ca string) string {
	switch strings.TrimSpace(ca) {
	case certmagic.LetsEncryptStagingCA:
		return w.tr("autopanel.value.ca.nameStaging")
	case certmagic.LetsEncryptProductionCA:
		return w.tr("autopanel.value.ca.nameProduction")
	case "":
		return "-"
	}
	return ca
}

// formHost is the host a route form names: the subdomain under the domain
// chosen, the domain alone for no subdomain, or the subdomain field alone when
// no domain is chosen. A trailing or leading dot typed in either is dropped.
func formHost(sub, domain string) string {
	sub = strings.Trim(strings.TrimSpace(sub), ".")
	domain = strings.Trim(strings.TrimSpace(domain), ".")
	switch {
	case domain == "":
		return sub
	case sub == "":
		return domain
	}
	return sub + "." + domain
}

// splitHost is a stored host as the form shows it: the part under the longest
// domain it is under, and that domain. A host under none is all subdomain,
// with no domain.
func splitHost(host string, domains []gate.DomainView) (sub, domain string) {
	for _, d := range domains {
		if gate.Under(host, d.Name) && len(d.Name) > len(domain) {
			domain = d.Name
		}
	}
	if domain == "" {
		return host, ""
	}
	return strings.TrimSuffix(strings.TrimSuffix(host, domain), "."), domain
}

// formSpec is the route the form's fields describe: trimmed, with "/" for an
// empty path prefix. id is 0 for a new route.
func formSpec(id int64, host, prefix, upstream string) gate.RouteSpec {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		prefix = "/"
	}
	return gate.RouteSpec{ID: id, Host: strings.TrimSpace(host), PathPrefix: prefix, Upstream: strings.TrimSpace(upstream)}
}

// describe is one route on one line, for messages.
func describe(r gate.RouteView) string {
	return "#" + strconv.FormatInt(r.ID, 10) + " " + r.Host + r.PathPrefix + " → " + r.Upstream
}

// domainOf is the longest registered domain host is under, or "".
func domainOf(host string, domains []gate.DomainView) string {
	_, d := splitHost(host, domains)
	return d
}
