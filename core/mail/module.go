package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	corefw "github.com/yongjohnlee80/autopanel/core/firewall"
	"github.com/yongjohnlee80/autopanel/core/gate"
	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

// State is the store's record of mail: that it exists, and how far it got.
type State struct {
	Host         string
	Bootstrapped int64 // Unix seconds; 0 while the mail server is not set up
	CreatedAt    int64
}

// Store is mail's part of the store. Each write leaves its audit entry.
type Store interface {
	State(ctx context.Context) (State, bool, error)
	Create(ctx context.Context, host, firstDomain string) error
	// Forget drops a setup Stalwart never took up (bootstrapped 0), with its
	// domains: what a v0.2.6 setup left when its review was quit. ErrSetUp
	// once Stalwart has taken it.
	Forget(ctx context.Context) error
	// Drop drops mail's record, its domains, records and DKIM rows, whatever
	// its state: mail.remove's last step.
	Drop(ctx context.Context) error
	SetBootstrapped(ctx context.Context, at int64) error
	Domains(ctx context.Context) ([]string, error)
	AddDomain(ctx context.Context, name string) error
	// RemoveDomain removes a domain with its DKIM rows, in one transaction:
	// a row left behind would be taken for a key when the domain is added
	// again. The records it published stay until each is withdrawn.
	RemoveDomain(ctx context.Context, name string) error

	// The DNS records AutoPanel published, by owner (a domain, or the mail
	// host), and each DKIM key's place in its rotation. Owners are the owners
	// that have a record: a domain no longer mail's among them, until its
	// records are withdrawn.
	Owners(ctx context.Context) ([]string, error)
	Owned(ctx context.Context, owner string) ([]Owned, error)
	PutOwned(ctx context.Context, owner string, o Owned) error
	// DeleteOwned forgets the record of that owner, name and type only while
	// its row still names remoteID. A row that names another record by now
	// (one published since the caller read the rows) is left: it is the only
	// thing that names that record.
	DeleteOwned(ctx context.Context, owner, name, typ, remoteID string) error
	DKIM(ctx context.Context, domain string) ([]DKIMRow, error)
	PutDKIM(ctx context.Context, domain string, r DKIMRow) error
	DeleteDKIM(ctx context.Context, domain, selector string) error

	// The joins of users to mailboxes (box.go).
	//
	// UserID is the id of the user of that name; false when there is none.
	UserID(ctx context.Context, name string) (id int64, found bool, err error)
	// Boxes are the joins, by address.
	Boxes(ctx context.Context) ([]Box, error)
	// BoxOf is the join of a user, as its row is now; false when there is none.
	BoxOf(ctx context.Context, userID int64) (Box, bool, error)
	// BoxJoin writes a join's row, at its first generation, and answers it
	// as written: with the id the store gave it, which no join had before and
	// none will have again. The user must be there, and is kept from being
	// removed until the row is written: ErrNoSuchUser otherwise. ErrBoxTaken
	// when the user has a mailbox or the account a user.
	BoxJoin(ctx context.Context, b Box) (Box, error)
	// BoxStep moves the row was names (the join's id, its user, its account
	// and the generation that was read) to state, with that app password.
	// False, and nothing changed, when the row is no longer that one: another
	// generation, or another join of the same user and account.
	BoxStep(ctx context.Context, was Box, state, wayID string, wayMade int64) (bool, error)
	// Updating is the record of the last move of the mail server to another
	// image, "" when there was none; SetUpdating writes it, with its audit
	// entry. It holds no secret (update.go).
	Updating(ctx context.Context) (string, error)
	SetUpdating(ctx context.Context, record string) error
	// StillForwarding are the ids of the accounts that were disabled before an
	// account's forwarding stopped with it, and forward on; false while that
	// was never written down.
	StillForwarding(ctx context.Context) (ids []string, known bool, err error)
	SetStillForwarding(ctx context.Context, ids []string) error
	// Lasting is an error when a cut of power can take back what the store
	// has answered for: a move is not begun, or decided, on such a store.
	Lasting(ctx context.Context) error
	// BoxEnd deletes the row was names. False when it is no longer that one.
	BoxEnd(ctx context.Context, was Box) (bool, error)
}

// Vault keeps mail's keys and settings, sealed under the master key. Get
// answers ErrLocked while the vault is locked, and ErrNoSecret for a name it
// does not hold.
type Vault interface {
	Put(ctx context.Context, name string, value []byte) error
	Get(ctx context.Context, name string) ([]byte, error)
	Delete(ctx context.Context, name string) error
}

// Registry is the gate's registry of the administrator's domains.
type Registry interface {
	All(ctx context.Context) ([]gate.Domain, error)
}

// Stacks is what mail asks of the services module about the stack it owns.
type Stacks interface {
	EnsureUser(ctx context.Context, name string) error
	Up(ctx context.Context, name string) (state string, since int64, err error)
	Restart(ctx context.Context, name string) error
	// CheckDraft reviews a definition held in memory; Add registers and
	// applies the stack written since, given the review's sha256.
	CheckDraft(ctx context.Context, name string, compose []byte) (services.Review, error)
	Add(ctx context.Context, name, accept string) error
	// Check reviews the registered stack's definition as it is written: a
	// set-up that failed after its stack was added is resumed from it.
	Check(ctx context.Context, name string) (services.Review, error)
	// RemoveOwned removes the stack, for mail.remove.
	RemoveOwned(ctx context.Context, name string, purge bool) error
	// Apply applies the registered stack's definition as it is written, given
	// its review's sha256: a repair's change to it.
	Apply(ctx context.Context, name, accept string) error
	// Stop stops the stack, and keeps it stopped across a boot, until Start.
	Stop(ctx context.Context, name string) error
	Start(ctx context.Context, name string) error
	// Stopped reports whether the stack was stopped, by a person or by Stop:
	// one whose service was ended and starts again is not.
	Stopped(ctx context.Context, name string) (bool, error)
	// Reserve runs hold, which writes down that mail holds the stack, when no
	// deploy of the stack is under way; from then on none is admitted.
	// services.ErrDeploying says that one is, and that hold was not run.
	Reserve(ctx context.Context, name string, hold func() error) error
	// PullImage has the stack's user hold an image, named by its digest.
	PullImage(ctx context.Context, name, ref string) error
	// TrialStart runs compose beside the stopped stack, on the data in dir
	// and with no way out; TrialRuns says whether it runs, or has failed;
	// TrialStop ends it, whatever became of it.
	TrialStart(ctx context.Context, name string, compose []byte, dir string) error
	TrialRuns(ctx context.Context, name string, compose []byte, dir string) (up, failed bool, err error)
	TrialStop(ctx context.Context, name string, compose []byte, dir string) error
}

// Firewall is the core's firewall as mail, an owner of rules, uses it: the
// gate's mail ports are mail's.
//
// Decision: docs/decisions/firewall.md#mails-ports
type Firewall interface {
	Review(ctx context.Context, owner string, wants []corefw.Want) ([]corefw.PortState, error)
	Open(ctx context.Context, owner string, wants []corefw.Want) error
	Close(ctx context.Context, owner string, wants []corefw.Want) error
}

// SetFirewall gives mail the firewall. It is set once, before the verbs are
// served.
func (m *Module) SetFirewall(f Firewall) { m.firewall = f }

// SetProxyProbe gives mail what the gate's probe found: the ports whose
// server no longer waits for the header naming the client, and when the gate
// last looked (0: never). It is set once, before the verbs are served.
func (m *Module) SetProxyProbe(fn func() (ports []string, at int64)) { m.proxyProbe = fn }

// wants are the firewall openings of public mail ports: all of them for nil.
func wants(ports []int) ([]corefw.Want, error) {
	if ports == nil {
		for _, p := range Ports {
			ports = append(ports, p.Public)
		}
	}
	var out []corefw.Want
	for _, n := range ports {
		ok := false
		for _, p := range Ports {
			ok = ok || p.Public == n
		}
		if !ok {
			return nil, ErrNotMailPort
		}
		out = append(out, corefw.Want{Proto: "tcp", From: n, To: n})
	}
	return out, nil
}

// Host is the machine side of mail (host/mail).
type Host interface {
	// CPU is the host's processor: its architecture (GOARCH's names) and its
	// /proc/cpuinfo flags, for the product to judge.
	CPU() (arch string, flags map[string]bool, err error)
	// WriteDefinition writes the mail stack's compose.yaml into the stacks'
	// directory.
	WriteDefinition(ctx context.Context, compose []byte) error
	// Definition is the mail stack's compose.yaml as it is written.
	Definition(ctx context.Context) ([]byte, error)
	// DataSize is how many bytes the stack's folder holds, and how many its
	// disk has free, those of the copy an earlier move kept counted as free.
	DataSize(ctx context.Context) (size, free int64, err error)
	// CopyData makes a copy of the stopped stack's folder beside it, the one
	// kept from an earlier move removed first; DropCopy removes the copy.
	CopyData(ctx context.Context) error
	DropCopy(ctx context.Context) error
	// SwapData puts the copy in the folder's place and keeps the folder as it
	// was beside it. Done already, it does nothing.
	SwapData(ctx context.Context) error
	// StartFile is a small file of the folder dir in the stack user's home,
	// nil when there is none; PutStartFile puts another content in its place,
	// whole or not at all, its owner and mode kept.
	StartFile(ctx context.Context, dir, path string) ([]byte, error)
	PutStartFile(ctx context.Context, dir, path string, content []byte) error
	// Memory is how many bytes of memory the host has.
	Memory(ctx context.Context) (int64, error)
	// Settled has all of it on the host's disks, for a record that says so to
	// be written after it.
	Settled(ctx context.Context) error
	// RemoveDefinition takes the mail stack's folder out of the stacks'
	// directory: the undo of WriteDefinition when a setup fails.
	RemoveDefinition(ctx context.Context) error
	// StackUID is the mail stack user's id.
	StackUID(ctx context.Context) (int, error)
	// Journal is what the mail stack printed since, line by line, from its
	// user's journal.
	Journal(ctx context.Context, since time.Time) ([]string, error)
	// Forwarder is the source the mail server sees forwarded connections
	// arrive from, as a prefix: the mail stack network's subnet, from Podman.
	// Forwarder is the subnet connections reach the mail server from, read
	// from the stack's network, which must hold container alone.
	Forwarder(ctx context.Context, container string) (string, error)
	// InstallLoopback writes and loads the loopback rule, ordered before the
	// stack user's systemd; EnsureLoopback checks it and loads it again if the
	// kernel lost it, reporting whether it had to.
	InstallLoopback(ctx context.Context, stackUID int) error
	// RemoveLoopback takes the rule out of the kernel and off the host: the
	// undo of InstallLoopback when a setup fails.
	RemoveLoopback(ctx context.Context, stackUID int) error
	EnsureLoopback(ctx context.Context, stackUID int) (reloaded bool, err error)
	// PublicIPv4 is the host's one global IPv4 address, for the mail host's A
	// record; "" when it has none or several.
	PublicIPv4(ctx context.Context) (string, error)
	// ReverseNames are the names an address resolves back to, as the world
	// sees it: none is an empty answer, not an error.
	ReverseNames(ctx context.Context, addr string) ([]string, error)
	// SMTPOut tries a connection out to port 25 of a mail server on the
	// internet: nil when one greets, an error when none can be reached.
	SMTPOut(ctx context.Context) error
	// ResolveTXT asks public resolvers for a name's TXT records.
	ResolveTXT(ctx context.Context, name string) ([]string, error)
}

// Sealed names: every key and setting of mail is in the vault. The mail
// server's own (its API key, its administrator) are under sealedServer, by the
// names its product gives them.
const (
	sealedConfig = "mail/config"
	sealedServer = "mail/"
	sealedKey    = sealedServer + provider.SealedAPIKey
)

// Config is mail's settings, sealed as mail/config.
type Config struct {
	Host         string `json:"host"`
	FirstDomain  string `json:"first_domain"`
	QuotaDefault int64  `json:"quota_default"` // bytes
	DMARC        string `json:"dmarc"`         // the first policy: quarantine
}

// defaultQuota is an account's quota when none is given.
const defaultQuota = 5 << 30

var (
	ErrNotSetUp          = errors.New("mail: mail is not set up")
	ErrSetUp             = errors.New("mail: mail is set up already")
	ErrNotReady          = errors.New("mail: the mail server is not set up yet")
	ErrBadHost           = errors.New("mail: the mail host is not a host name")
	ErrNotRegistered     = errors.New("mail: the domain is not in the registry")
	ErrCPU               = errors.New("mail: this processor cannot run the mail server")
	ErrSmallHost         = errors.New("mail: this host has too little memory for the mail server")
	ErrLocked            = errors.New("mail: the vault is locked")
	ErrNoSecret          = errors.New("mail: no such sealed value")
	ErrDomainExists      = errors.New("mail: the domain receives mail already")
	ErrNoDomain          = errors.New("mail: the domain does not receive mail")
	ErrDomainHasAccounts = errors.New("mail: the domain has accounts")
	ErrDomainHoldsAdmin  = errors.New("mail: the domain holds the mail server's administrator")
	ErrNotMailPort       = errors.New("mail: a port to open is not one of mail's")
	ErrNotOurs           = errors.New("mail: the mail stack's definition is not AutoPanel's")
	ErrHasAccounts       = errors.New("mail: mail still has accounts")
	ErrBadAddress        = errors.New("mail: not a mail address of a mail domain")
	ErrNoAccount         = errors.New("mail: no such account")
	ErrAccountExists     = errors.New("mail: the account exists")
	ErrAddressTaken      = errors.New("mail: the address is an account's, or another account's alias")
	ErrTooManyAliases    = errors.New("mail: an account has at most 20 aliases")
	ErrBadForward        = errors.New("mail: a forwarding address is an address outside mail's own domains")
	ErrTooManyForwards   = errors.New("mail: the mail server sends a message on to fewer addresses than that")
	ErrServer            = errors.New("mail: the mail server refused")
	ErrAdminAccount      = errors.New("mail: that is the mail server's administrator")
	ErrNoRecord          = errors.New("mail: no record of that name and type is held by another")
	ErrNoPending         = errors.New("mail: no setup is waiting to be applied")
	ErrChanged           = errors.New("mail: the setup changed since it was reviewed")
	ErrWeakSecret        = errors.New("mail: the mail server made a weak app password")
	ErrExpired           = errors.New("mail: the app password expired before it was kept")
	ErrNoAppPassword     = errors.New("mail: no such app password")
	ErrBadDescription    = errors.New("mail: an app password's device name is 1 to 64 characters")
)

// Streams switches the gate's forwarding of mail's ports on or off.
type Streams func(on bool)

// Module is mail.*, and the loop that keeps mail running: the loopback rule
// held, Stalwart set up once its stack runs, the gate's streams on once it is.
type Module struct {
	store      Store
	vault      Vault
	registry   Registry
	stacks     Stacks
	host       Host
	firewall   Firewall                 // nil: this core drives no firewall
	proxyProbe func() ([]string, int64) // nil: no gate to ask
	product    provider.Product         // the mail server: its stack, its first start, its API
	streams    Streams
	log        *slog.Logger
	now        func() time.Time
	base       string // Stalwart's management API: ManageURL()
	trialBase  string // the same of a server that is being tried
	dns        DNS    // nil: records are shown, never published
	certs      Certs  // nil: no certificate is handed over
	sync       syncState
	hostName   atomic.Value // string: the mail host, for IsHost

	mu       sync.Mutex
	progress Progress
	setupMu  sync.Mutex   // one bootstrap at a time
	unlisted unlistedKeys // the DKIM keys the mail server does not list (dkim.go)
	boxMu    sync.Mutex   // one join, end of a join, removal of an account or removal of mail at a time (join.go)

	// ownersMu orders a domain's coming back to mail with the withdrawal of
	// the records its removal left. A pass withdraws them only while the
	// domain is not mail's, read under this lock, and a domain is not made
	// mail's again while a pass is withdrawing its records.
	ownersMu sync.Mutex
	// dropMu keeps anything from being written for mail that is being
	// forgotten. A removal of mail holds it from before it takes anything
	// down to its drop. Under its read side, each after looking that mail is
	// still set up: a pass publishes an owner's records (keepIfOurs), a
	// takeover changes one (recordsTakeover) and a domain is added
	// (domainAdd). It is a lock of its own, and not ownersMu: a pass would
	// then hold that one through its publishing, and adding a domain would
	// wait for all of it, where it waits only for a pass's withdrawal of what
	// the same domain's removal left.
	dropMu sync.RWMutex
	// forgotten counts the removals of mail in this run of the core, under
	// dropMu. It is how a pass knows the mail it began for: a time in seconds
	// and a host's name would be the same for mail removed and set up again
	// within one second.
	forgotten uint64

	// pending is a setup answered and reviewed but not applied: held here
	// alone, so a setup left at its review leaves nothing behind (no row, no
	// file, no rule). pendMu orders mail.setup and mail.setup.apply.
	pendMu  sync.Mutex
	pending *pendingSetup
	// setupOpen is true while mail.setup or mail.setup.apply runs, or a
	// setup waits to be applied: the guard then admits the stack mail with
	// AutoPanel's own definition before mail is recorded. Read without
	// pendMu, since the guard is called from inside both verbs.
	setupOpen atomic.Bool
	// repairOpen is true while a repair reviews or applies the definition
	// with the recovery administrator.
	repairOpen atomic.Bool
	repairs    repairState
	movers     sync.WaitGroup
	// passMu is held by a pass, which writes to the mail server and can take
	// minutes, and by a move of the server from before it is stopped to its
	// end: what a pass changed during the copy would be lost.
	passMu   sync.Mutex
	doorMu   sync.Mutex                      // the gate's mail ports are set as the store says under it, and a move closes them under it
	ending   atomic.Pointer[context.Context] // ends with Run: what a move lives by; nil before it
	updating atomic.Bool                     // the mail server is being moved to another image (update.go)

	// forwardMu keeps the pass from writing back forwarding that a person
	// changes at that moment: it reads one account's and writes it anew.
	forwardMu sync.Mutex
	// An earlier AutoPanel's forwarding was looked for in these mailboxes, and
	// in every one. The pass's own, under passMu.
	forwardsSeen    map[string]bool
	forwardsRenewed bool
	audit           Auditor // nil: the steps of a repair are not audited
	queued          queueCache
}

// pendingSetup is mail.setup's answers, until mail.setup.apply.
type pendingSetup struct {
	host, domain string
	accept       string // the review's sha256
}

// Progress is where mail's setting up is, for mail.status.
type Progress struct {
	Step     string `json:"step"`  // "", "waiting for the stack", "setting up", "ready"
	Error    string `json:"error"` // the last failure, with its step
	At       int64  `json:"at"`    // when Step or Error last changed, Unix seconds
	Loopback string `json:"loopback"`
}

// NewModule is the mail verbs and loop.
func NewModule(store Store, vault Vault, registry Registry, stacks Stacks, host Host, product provider.Product, streams Streams, log *slog.Logger) *Module {
	return &Module{store: store, vault: vault, registry: registry, stacks: stacks, host: host, product: product, streams: streams, log: log, now: time.Now,
		base: ManageURL(), trialBase: trialURL(), sync: syncState{kick: make(chan struct{}, 1)}}
}

// SetDNS names the DNS provider records are published with. Set once, before
// Run.
func (m *Module) SetDNS(d DNS) { m.dns = d }

// SetCerts names AutoPanel's certificate manager. Set once, before Run.
func (m *Module) SetCerts(c Certs) { m.certs = c }

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// IsHost reports whether name is the mail host: the certificate manager admits
// it, though no route names it.
func (m *Module) IsHost(name string) bool {
	h, _ := m.hostName.Load().(string)
	return h != "" && h == name
}

// HostName is the mail host, or "" before mail is set up.
func (m *Module) HostName() string {
	h, _ := m.hostName.Load().(string)
	return h
}

func (m *Module) Name() string { return "mail" }

func (m *Module) Errors() []module.PublicError {
	return []module.PublicError{
		{Err: ErrNotSetUp, Code: -32130, Name: "mail.not_set_up", Message: "mail is not set up: Mail → Set up mail"},
		{Err: ErrSetUp, Code: -32131, Name: "mail.set_up", Message: "mail is set up already"},
		{Err: ErrNoPending, Code: -32148, Name: "mail.no_pending", Message: "no setup is waiting to be applied: Mail → Set up mail first"},
		{Err: ErrChanged, Code: -32149, Name: "mail.changed", Message: "the setup changed since it was reviewed: set mail up again"},
		{Err: ErrNotReady, Code: -32132, Name: "mail.not_ready", Message: "the mail server is not set up yet: apply the mail stack, and wait for mail.status to say ready"},
		{Err: ErrBadHost, Code: -32133, Name: "mail.bad_host", Message: "the mail host is a host name with a dot: mail.example.com"},
		{Err: ErrNotRegistered, Code: -32134, Name: "mail.not_registered", Message: "the domain is not in the registry: add it under Domains first"},
		{Err: ErrCPU, Code: -32135, Name: "mail.cpu", Message: "this processor cannot run the mail server"},
		{Err: ErrSmallHost, Code: -32337, Name: "mail.small_host", Message: "this host has too little memory for the mail server: it needs at least 1.75 GiB, and 2 GB are advised"},
		{Err: ErrLocked, Code: -32136, Name: "mail.locked", Message: "the vault is locked: log in as root first"},
		{Err: ErrDomainExists, Code: -32137, Name: "mail.domain_exists", Message: "the domain receives mail already"},
		{Err: ErrNoDomain, Code: -32138, Name: "mail.no_domain", Message: "the domain does not receive mail"},
		{Err: ErrDomainHasAccounts, Code: -32139, Name: "mail.domain_has_accounts", Message: "the domain has accounts, or aliases of accounts: remove them first"},
		{Err: ErrDomainHoldsAdmin, Code: -32228, Name: "mail.domain_holds_admin", Message: "the domain holds the mail server's own administrator, which is how AutoPanel manages the server and is no mailbox: the domain goes when mail is removed (mail.remove), not by itself"},
		{Err: ErrBoxTaken, Code: -32230, Name: "mail.box_taken", Message: "that user has a mailbox already, or that mailbox is joined to another user: one mailbox a user, and one user a mailbox"},
		{Err: ErrNoBox, Code: -32231, Name: "mail.no_box", Message: "that mail account is joined to no user"},
		{Err: ErrAccountJoined, Code: -32232, Name: "mail.account_joined", Message: "that mail account is joined to a user: end the join first (mail.account.unjoin)"},
		{Err: ErrHasJoins, Code: -32233, Name: "mail.has_joins", Message: "a mailbox is still joined to a user: end every join first (mail.account.joins lists them, mail.account.unjoin ends one)"},
		{Err: ErrNoSuchUser, Code: -32234, Name: "mail.no_user", Message: "no user of that name"},
		{Err: ErrBoxEnding, Code: -32281, Name: "mail.box_ending", Message: "the join opens the mailbox no more, and is not yet undone at the mail server, which did not do it: AutoPanel tries again each hour, or ask again"},
		{Err: ErrBoxWhich, Code: -32235, Name: "mail.box_which", Message: "that address alone does not say which join is meant (more than one was made at it, or the mail server did not answer): name the user as well"},
		{Err: ErrNotMailPort, Code: -32215, Name: "mail.not_mail_port", Message: "a port to open is not one of mail's (25, 465, 587, 993)"},
		{Err: ErrNotOurs, Code: -32216, Name: "mail.not_ours", Message: "the mail stack's definition is not AutoPanel's: Mail cannot go on from it"},
		{Err: ErrHasAccounts, Code: -32217, Name: "mail.has_accounts", Message: "mail still has accounts: remove them first"},
		{Err: ErrBadAddress, Code: -32140, Name: "mail.bad_address", Message: "an address is a local part (letters, digits, . _ + -) and a domain that receives mail"},
		{Err: ErrNoAccount, Code: -32141, Name: "mail.no_account", Message: "no such account"},
		{Err: ErrAccountExists, Code: -32142, Name: "mail.account_exists", Message: "that account exists"},
		{Err: ErrAddressTaken, Code: -32218, Name: "mail.address_taken", Message: "the address is an account's, or another account's alias"},
		{Err: ErrTooManyAliases, Code: -32219, Name: "mail.too_many_aliases", Message: "an account has at most 20 aliases"},
		{Err: ErrBadForward, Code: -32224, Name: "mail.bad_forward", Message: "a forwarding address is a mail address outside mail's own domains (inside them, an alias does it)"},
		{Err: ErrTooManyForwards, Code: -32225, Name: "mail.too_many_forwards", Message: "the mail server sends a message on to fewer addresses than that: forward_max in mail.account.list says how many (one, unless its administrator raised it)"},
		{Err: ErrServer, Code: -32144, Name: "mail.refused", Message: "the mail server refused the change"},
		{Err: ErrNoRecord, Code: -32146, Name: "mail.no_record", Message: "no needed record of that name and type is held by one AutoPanel did not write"},
		{Err: ErrNoDNS, Code: -32147, Name: "mail.no_dns", Message: "no DNS token: set one (certs.cloudflare.set) for AutoPanel to publish records"},
		{Err: ErrRecordsPublished, Code: -32226, Name: "mail.records_published", Message: "AutoPanel published DNS records for mail and has no DNS token to withdraw them with: set one (certs.cloudflare.set) and remove mail again, or remove it with leave_records to leave them published"},
		{Err: ErrWeakSecret, Code: -32175, Name: "mail.weak_secret", Message: "the mail server made an app password weaker than 128 bits; it is not handed out and stops signing in within ten minutes, and none is handed out until the server is fixed"},
		{Err: ErrExpired, Code: -32176, Name: "mail.expired", Message: "the app password expired before it was kept, and was destroyed: add another"},
		{Err: ErrNoAppPassword, Code: -32177, Name: "mail.no_app_password", Message: "the account has no such app password"},
		{Err: ErrBadDescription, Code: -32178, Name: "mail.bad_description", Message: "an app password's device name is 1 to 64 characters, with no control characters"},
		{Err: ErrAdminAccount, Code: -32145, Name: "mail.admin_account", Message: "that address is the mail server's administrator, which AutoPanel manages it with; it is not a mailbox"},
		{Err: ErrUnreachable, Code: -32221, Name: "mail.unreachable", Message: "the mail server does not answer; a repair would not help: see the stack's state and the host checks"},
		{Err: ErrNoRepair, Code: -32222, Name: "mail.no_repair", Message: "this mail server cannot be repaired by AutoPanel"},
		{Err: ErrUpdating, Code: -32295, Name: "mail.updating", Message: "the mail server is being moved to a newer version, or given more memory: mail.update.check says how far it is"},
		{Err: ErrNoMove, Code: -32296, Name: "mail.no_move", Message: "this AutoPanel has no move for the mail server this host runs"},
		{Err: ErrNotLasting, Code: -32338, Name: "mail.store_not_lasting", Message: "AutoPanel's PostgreSQL does not wait for its disk (fsync is off), so a cut of power in the move could lose mail: turn fsync on first"},
		{Err: ErrNoRoom, Code: -32297, Name: "mail.no_room", Message: "the disk has no room for a copy of mail's data"},
		{Err: ErrRepairFails, Code: -32223, Name: "mail.repair_failed", Message: "the repair did not finish; the recovery administrator, if one was given, was taken away again"},
	}
}

func change(verb, param, doc string) module.Contract {
	return module.Contract{Verb: verb, Since: 6, Param: param, Mutates: true, Privileged: true, Doc: doc}
}

// browsers marks a verb the admin application calls too, on the admin host: a
// mailbox's daily changes, and the app passwords a page shows for them.
//
// Decision: docs/decisions/auth.md#a-mailboxs-daily-changes
func browsers(c module.Contract) module.Contract {
	c.Session = true
	return c
}

// fresh asks a browser for a fresh code before c, or, with keys, before a call
// of it that carries one of them (module.Contract.FreshFor): what opens a
// person's mail to somebody.
//
// Decision: docs/decisions/auth.md#a-fresh-code
func fresh(c module.Contract, keys ...string) module.Contract {
	c.Fresh, c.FreshFor = true, keys
	return c
}

// adminChange is a change that administers the host (it writes a stack, or
// runs a recovery): the admin's and the operator's, never the mail role's.
func adminChange(verb, param, doc string) module.Contract {
	c := change(verb, param, doc)
	c.Area = "mail.admin"
	return c
}

func (m *Module) Verbs() []module.Verb {
	return []module.Verb{
		module.Handle(module.Contract{Verb: "mail.status", Session: true, Discloses: module.Plain, Since: 6, Result: "{set_up, host, bootstrapped, stack, step, error, at, loopback, domains, records_not_ok: [{domain, count}], records_manual, ports: [{key, verdict, why, needs, by, managed, commands}]}",
			Doc: "Whether mail is set up, how far the mail server's setting up got, the mail stack's state, the loopback rule's, and the mail domains."}, m.status),
		module.Handle(adminChange("mail.setup", "{host, domain}",
			"Answers the review of the mail stack (the mail server, pinned) for this host and first domain, and holds the answers until mail.setup.apply. It writes nothing: a setup left here leaves no trace, and may be asked again."), m.setup),
		module.Handle(adminChange("mail.setup.apply", "{accept, open?: [port]}",
			"Applies the setup mail.setup reviewed, as one transaction: the stack's user, the loopback rule, its definition, the stack added and started, the ports chosen opened in the firewall, then the record of the host and first domain. A step that fails undoes the ones before it; the stack's own apply, once begun, is finished by asking again. Refused unless accept is the review's sha256."), m.apply),
		module.Handle(adminChange("mail.ports.open", "{ports: [port]}",
			"Opens mail's public ports in the firewall, as mail's: for a host where they were not opened at set-up. Closes nothing."), m.portsOpen),
		module.Handle(func() module.Contract {
			c := adminChange("mail.remove", "{purge?, leave_records?}",
				"Removes mail: its ports closed (each through the lockout guard), its stack (with purge, its mailboxes too), the loopback rule, the definition, the DNS records AutoPanel published, and its record. Refused while it has accounts, and while a record it published cannot be withdrawn: with leave_records it goes on, withdraws each record it can, and answers the records it could not confirm withdrawn, which are then the administrator's to delete. A step that fails says which; asking again finishes.")
			c.Result = "{left?: [{type, name, value}]}"
			return c
		}(), m.remove),
		module.Handle(module.Contract{Verb: "mail.domain.list", Discloses: module.Plain, Since: 6, Result: "[{name}]", Doc: "The domains that receive mail."}, m.domainList),
		module.Handle(change("mail.domain.add", "{name}", "Has a registry domain receive mail."), m.domainAdd),
		module.Handle(change("mail.domain.remove", "{name}", "Stops a domain receiving mail, and withdraws the DNS records AutoPanel published for it; refused while it has accounts, or aliases of accounts."), m.domainRemove),
		module.Handle(module.Contract{Verb: "mail.account.list", Session: true, Discloses: module.Plain, Since: 6, Param: "{domain?}", Result: "[{address, quota, used, aliases, disabled, forward?: {to, keep}, forward_other?, forward_paused?, forward_still?, forward_max, join?, join_id?}]",
			Doc: "The mail accounts, of one domain or of all. join is the state of an account's join to a user, when it has one, and join_id that join's id; whose it is, mail.account.joins says, by the same id."}, m.accountList),
		module.Handle(browsers(change("mail.account.add", "{address, quota?}", "Makes a mail account. Its own password is generated and told to no one: mail apps sign in with its app passwords.")), m.accountAdd),
		module.Handle(change("mail.account.lock", "{address}", "Replaces an account's own password, typed under an older AutoPanel, with one no one knows: from then on only its app passwords sign in."), m.accountLock),
		module.Handle(module.Contract{Verb: "mail.queue", Session: true, Since: 12, Result: "{waiting, more, failing, oldest_at, sample: [{from, to, others, since, attempts, next_at, why}], read_at}",
			Doc: "What waits to leave the mail server: how many messages (at most 200 are counted; more says there are more), how many of them a recipient's last attempt failed for, when the oldest was queued, and the failing ones, oldest first, each with its sender, a recipient, its attempts and the server's reason. The server is asked at most every 30 seconds (read_at). It names senders and recipients, so the read-only role does not see it."}, m.queue),
		module.Handle(module.Contract{Verb: "mail.apppassword.list", Session: true, Discloses: module.Plain, Since: 6, Param: "{address}", Result: "[{id, description, created_at, pending, expires_at}]",
			Doc: "An account's app passwords, never their secrets. A pending one stops at expires_at unless kept."}, m.appPasswordList),
		module.Handle(fresh(browsers(change("mail.apppassword.add", "{address, description}",
			"Makes an app password for a device, and answers its secret, once, with the settings a mail app needs. It is pending: it stops working after ten minutes unless mail.apppassword.keep keeps it."))), m.appPasswordAdd),
		module.Handle(browsers(change("mail.apppassword.keep", "{address, id}", "Keeps a pending app password, once its device signs in: it works until revoked. One already expired is destroyed instead.")), m.appPasswordKeep),
		module.Handle(browsers(change("mail.apppassword.revoke", "{address, id}", "Revokes an app password: its device stops signing in at once.")), m.appPasswordRevoke),
		module.Handle(change("mail.account.quota", "{address, quota}", "Sets an account's quota, in bytes."), m.accountQuota),
		module.Handle(func() module.Contract {
			c := fresh(browsers(change("mail.account.set", "{address, disabled?, aliases?: [address], forward?: {to: [address], keep}}", "Disables an account or enables it again (a disabled account signs nothing in, keeps its mail, and sends nothing on), replaces its aliases (addresses of mail's domains that deliver to it), or sets where its mail is sent on to: addresses outside mail's domains, with a copy kept in the mailbox when keep is true; an empty to turns forwarding off. Mail the server marks as spam is not sent on. The server sends to forward_max addresses (one, unless its administrator raised it). An account with a Sieve script of its own is not changed.")), "forward", "disabled=false")
			c.Since, c.Carries = 11, []string{"disabled", "aliases", "forward"}
			return c
		}(), m.accountSet),
		module.Handle(change("mail.account.remove", "{address}", "Deletes a mail account and its mail. Refused while the account is joined to a user: end the join first."), m.accountRemove),
		module.Handle(func() module.Contract {
			c := fresh(browsers(adminChange("mail.account.join", "{address, user}", "Joins a user of AutoPanel to a mail account: the mailbox is that user's, and nobody else's, in the mail page. One mailbox a user, and one user a mailbox.")))
			c.Since, c.Result = 14, "{address, user, state}"
			return c
		}(), m.join),
		module.Handle(func() module.Contract {
			c := browsers(adminChange("mail.account.unjoin", "{id?, user?, address?}", "Ends a join of a mail account to a user. The account and its mail stay. The join's id names that join and no other, ever; the user's name names the user's one join. Neither needs anything of the mail server. An address alone names the join of the mailbox the mail server has there now, and nothing when that mailbox has none; with no mailbox there, the one join made at that address. It is refused when the mail server does not answer: name the user then."))
			c.Since = 14
			return c
		}(), m.unjoin),
		module.Handle(module.Contract{Verb: "mail.account.joins", Session: true, Area: "mail.admin", Since: 14, Result: "[{id, address, user, state, now?, gone?, checked}]",
			Doc: "The joins of users to mail accounts, from AutoPanel's own record: each with its user, the address it was made at and its state. When the mail server answers (checked), a join whose account it no longer lists is marked gone, and one whose account has another address has that address (now). It answers with the mail server down, so a join can always be found and ended."}, m.joins),
		module.Handle(module.Contract{Verb: "mail.records", Discloses: module.Plain, Since: 6, Param: "{domain}", Result: "{at, records: [{name, type, value, found, state, why, error?}], dkim: [{selector, step, since}]}",
			Doc: "The records a mail domain (or the mail host) needs, and each one's state as the last pass found it: ok, publishing, different (a record AutoPanel did not write holds its place), manual (no DNS token), failed."}, m.records),
		module.Handle(change("mail.records.takeover", "{domain, name, type}",
			"Replaces the records AutoPanel did not write that hold a needed record's place, after the panel showed them: an SPF record is merged, any other is deleted. The next pass publishes the record."), m.recordsTakeover),
		module.Handle(module.Contract{Verb: "mail.repair.check", Area: "mail.admin", Discloses: module.Plain, Since: 11, Result: "{case, says, detail?, review?, plan}",
			Doc: "Tells why AutoPanel cannot manage the mail server, by trying, and changes nothing: ok, unreachable, not_set_up, recovery_leftover, key_lost or admin_lost; with what mail.repair would do, and for admin_lost the review of the mail stack with the recovery administrator."}, m.repairCheck),
		module.Handle(func() module.Contract {
			c := adminChange("mail.repair", "{accept?}", "Repairs AutoPanel's access to the mail server, as mail.repair.check says: a new API key made by the administrator; or, with accept (the review's sha256), the recovery administrator for one start to give the administrator a new secret, then a new key, then the recovery administrator taken away. Nothing of mail's data is touched.")
			c.Since = 11
			return c
		}(), m.repair),
		module.Handle(module.Contract{Verb: "mail.update.check", Area: "mail.admin", Discloses: module.Plain, Since: 16, Result: "{runs, pinned, available, size?, free?, enough?, accept?, plan?, step?, outcome?, why?, at?, kept?, kind?, memory?, memory_to?, host_memory?, small?, partly?}",
			Doc: "Whether the mail server this host runs is older than this AutoPanel's, what moving it would do and how much is copied for it, and how far a move is or how the last one ended. With kind memory, what is available gives the server more memory and leaves its version. Changes nothing."}, m.updateCheck),
		module.Handle(func() module.Contract {
			c := adminChange("mail.update", "{accept}", "Moves the mail server to this AutoPanel's version, as mail.update.check reviewed it: mail stops, its data is copied, the new version is tried on the copy with no way in or out, and is used only when it has everything the old one had. Else the old one is started again on its own data, which the new one never opened. With kind memory it is stopped for about a minute, given its new limit and settings, and started again. Answers once the move has begun; mail.update.check says how it goes.")
			c.Since, c.Result = 16, "{step}"
			return c
		}(), m.update),
		module.Handle(change("mail.sync", "", "Starts the DNS, DKIM and certificate pass now, in the background, and answers the last one's result: mail.records and mail.status show the new one when it ends."), m.syncNow),
	}
}

// --- the guard: the stack mail owns -------------------------------------------

// Owns: the stack named mail is AutoPanel's.
func (m *Module) Owns(name string) bool { return name == Stack }

// Review refuses a mail stack that was not set up from Mail, and warns of one
// whose definition is no longer the one AutoPanel wrote. Mail is recorded as
// set up only once its stack is added (setting mail up is one transaction),
// so while a setup is open the stack is admitted with AutoPanel's own
// definition, and with no other.
func (m *Module) Review(ctx context.Context, name string, compose []byte) []services.Finding {
	if name != Stack {
		return nil
	}
	_, recorded, err := m.store.State(ctx)
	ours := m.setupOpen.Load() && string(compose) == string(m.compose())
	if err != nil || (!recorded && !ours) {
		return []services.Finding{{ID: "reserved-name", Severity: services.Refused,
			Detail: "the stack mail is AutoPanel's: set it up from Mail → Set up mail"}}
	}
	// Stalwart trusts PROXY headers from its stack's network: a second service
	// there could forge one, past the gate and the loopback rule. Webmail and
	// the like are stacks of their own.
	if st, _ := services.Parse(compose, nil); len(st.Services) != 1 {
		return []services.Finding{{ID: "mail-one-service", Severity: services.Refused,
			Detail: "the mail stack runs the mail server alone: it trusts its network, so any other service belongs in a stack of its own"}}
	}
	if m.isRecovery(compose) {
		return []services.Finding{{ID: "mail-recovery", Severity: services.Warning,
			Detail: "the mail server's recovery administrator, for one start: Mail → Repair access takes it away again"}}
	}
	// One of a version before, or with less memory, is AutoPanel's too:
	// Findings says so.
	if _, ours := m.formOf(compose); ours {
		if had, err := m.host.Memory(ctx); err == nil && had < SmallHost && m.setupOpen.Load() {
			now, _ := m.product.Memory()
			return []services.Finding{{ID: "mail-small-host", Severity: services.Warning,
				Detail: fmt.Sprintf("this host has %d MiB of memory, and the mail server may use %d: when much mail comes in, the system may end a program of this host for want of memory. 2 GiB are advised", had>>20, now>>20)}}
		}
	} else {
		return []services.Finding{{ID: "not-autopanels", Severity: services.Warning,
			Detail: "the mail stack's definition is not the one AutoPanel wrote; Mail may not manage it"}}
	}
	return nil
}

// Sealed: the mail stack may reference one sealed value, the recovery
// administrator a repair gives it for one start.
func (m *Module) Sealed(name string) []string {
	if name != Stack {
		return nil
	}
	return []string{recoveryKey}
}

// Held: while the mail server is being moved, from before it is stopped until
// it runs for use again, nobody but the move starts or changes the stack. A
// record that cannot be read holds it.
func (m *Module) Held(ctx context.Context, name string) error {
	if name != Stack {
		return nil
	}
	if u, err := m.lastUpdate(ctx); err != nil {
		return err
	} else if u.holds() {
		return services.ErrHeld
	}
	return nil
}

// Reserved: the loopback ports the mail stack publishes are its alone.
func (m *Module) Reserved() []services.Claim {
	out := make([]services.Claim, 0, len(Ports)+1)
	for _, p := range append(LoopbackPorts(), ManagePort, TrialPort) {
		out = append(out, services.Claim{Stack: Stack, PortUse: services.PortUse{Proto: "tcp", From: p, To: p}})
	}
	return out
}

// Mask hides any secret in the mail stack's log lines: the mail server's
// product knows which.
func (m *Module) Mask(name string, lines []string) []string {
	if name != Stack {
		return lines
	}
	return m.product.Mask(lines)
}

// --- status and setup ---------------------------------------------------------

// Status is mail.status's answer.
type Status struct {
	SetUp        bool     `json:"set_up"`
	Host         string   `json:"host"`
	Bootstrapped int64    `json:"bootstrapped"`
	Stack        string   `json:"stack"`
	Domains      []string `json:"domains"`
	Certificate  string   `json:"certificate"` // the mail host's, as Stalwart serves it
	// Ports are mail's public ports, each with the firewall's verdict, who
	// allowed it, and the commands when AutoPanel will not open it.
	Ports      []corefw.PortState `json:"ports"`
	SyncedAt   int64              `json:"synced_at"` // the last DNS and certificate pass
	SyncErrors []string           `json:"sync_errors"`
	// RecordsNotOK are the domains with DNS records the last pass did not
	// find as they should be, each with how many: neither ok nor left to the
	// administrator (manual). The mail host's own records are under its name.
	RecordsNotOK []RecordsCount `json:"records_not_ok"`
	// RecordsManual is how many records the last pass left to the
	// administrator to publish (manual): nobody looks whether they are there.
	RecordsManual int `json:"records_manual"`
	// Update is the last move of the mail server to another version, or the
	// one that runs; nil when there was none.
	Update *Update `json:"update,omitempty"`
	Progress
}

// RecordsCount is how many of a domain's records are not ok.
type RecordsCount struct {
	Domain string `json:"domain"`
	Count  int    `json:"count"`
}

func (m *Module) status(ctx context.Context, _ struct{}) (Status, error) {
	st, ok, err := m.store.State(ctx)
	if err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	p := m.progress
	m.mu.Unlock()
	if !ok {
		return Status{Domains: []string{}, Progress: p}, nil
	}
	out := Status{SetUp: true, Host: st.Host, Bootstrapped: st.Bootstrapped, Progress: p}
	if out.Stack, _, err = m.stacks.Up(ctx, Stack); err != nil {
		out.Stack = "absent"
	}
	if out.Domains, err = m.store.Domains(ctx); err != nil {
		return Status{}, err
	}
	out.Ports = []corefw.PortState{}
	if m.firewall != nil {
		all, _ := wants(nil)
		if ports, err := m.firewall.Review(ctx, corefw.OwnerMail, all); err == nil {
			out.Ports = ports
		}
	}
	last := m.lastSync()
	out.Certificate, out.SyncedAt, out.SyncErrors = last.Certificate, last.At, last.Errors
	if out.SyncErrors == nil {
		out.SyncErrors = []string{}
	}
	if u, err := m.lastUpdate(ctx); err == nil && u.To != "" {
		u.File = nil // the store's alone
		out.Update = &u
	}
	out.RecordsNotOK = []RecordsCount{}
	for domain, records := range last.Records {
		n := 0
		for _, r := range records {
			switch r.State {
			case "ok":
			case "manual":
				out.RecordsManual++
			default:
				n++
			}
		}
		if n > 0 {
			out.RecordsNotOK = append(out.RecordsNotOK, RecordsCount{Domain: domain, Count: n})
		}
	}
	slices.SortFunc(out.RecordsNotOK, func(a, b RecordsCount) int { return strings.Compare(a.Domain, b.Domain) })
	return out, nil
}

// QueueView is mail.queue's answer: what waits to leave the mail server.
type QueueView struct {
	Waiting  int          `json:"waiting"`
	More     bool         `json:"more"` // more wait than were counted
	Failing  int          `json:"failing"`
	OldestAt int64        `json:"oldest_at"` // 0 when nothing waits
	Sample   []QueuedView `json:"sample"`    // the failing ones, oldest first
	ReadAt   int64        `json:"read_at"`   // when the server was last asked
}

// QueuedView is one message that is failing to leave.
type QueuedView struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Others   int    `json:"others"`
	Since    int64  `json:"since"`
	Attempts int    `json:"attempts"`
	NextAt   int64  `json:"next_at"`
	Why      string `json:"why"`
}

// queueEvery is how long an answer of the mail server's about its queue is
// answered again without asking: a panel left open asks it twice a minute,
// whoever watches.
const queueEvery = 30 * time.Second

// queueCache is the last answer about the queue.
type queueCache struct {
	mu   sync.Mutex // held across the read: two callers ask the server once
	at   time.Time
	view QueueView
}

func (m *Module) queue(ctx context.Context, _ struct{}) (QueueView, error) {
	c, err := m.ready(ctx)
	if err != nil {
		return QueueView{}, err
	}
	m.queued.mu.Lock()
	defer m.queued.mu.Unlock()
	now := m.now()
	if !m.queued.at.IsZero() && now.Sub(m.queued.at) < queueEvery {
		return m.queued.view, nil
	}
	q, err := c.Queue(ctx, provider.MaxQueue)
	if err != nil {
		// Never kept: when the server answers again, the next call shows it.
		m.queued.at = time.Time{}
		return QueueView{}, serverErr(err)
	}
	v := QueueView{Waiting: q.Waiting, More: q.More, Failing: q.Failing, Sample: []QueuedView{}, ReadAt: now.Unix()}
	if !q.Oldest.IsZero() {
		v.OldestAt = q.Oldest.Unix()
	}
	for _, s := range q.Sample {
		qv := QueuedView{From: s.From, To: s.To, Others: s.Others, Attempts: s.Attempts, Why: s.Why}
		if !s.Since.IsZero() {
			qv.Since = s.Since.Unix()
		}
		if !s.Next.IsZero() {
			qv.NextAt = s.Next.Unix()
		}
		v.Sample = append(v.Sample, qv)
	}
	m.queued.at, m.queued.view = now, v
	return v, nil
}

// SetupAsk is mail.setup's param.
type SetupAsk struct {
	Host   string `json:"host"`
	Domain string `json:"domain"`
}

// Setup is mail.setup's answer: the review of the mail stack, to show before
// mail.setup.apply.
type Setup struct {
	Stack  string          `json:"stack"`
	SHA256 string          `json:"sha256"` // the review's: what mail.setup.apply must be given
	Review services.Review `json:"review"`
	// Ports are mail's four public ports, each with the firewall's verdict and
	// whether it needs a rule: the ones to tick are those that need one.
	Ports []corefw.PortState `json:"ports"`
}

// Accept is mail.setup.apply's param.
type Accept struct {
	Accept string `json:"accept"`
	Open   []int  `json:"open,omitempty"` // public ports to open in the firewall, of the review's
}

// Ports is mail.ports.open's param.
type PortsAsk struct {
	Ports []int `json:"ports"`
}

// RemoveAsk is mail.remove's param.
type RemoveAsk struct {
	Purge bool `json:"purge,omitempty"` // also the stack's data: its mailboxes
	// LeaveRecords removes mail though a record AutoPanel published cannot be
	// withdrawn: what can be is, and the rest is left and answered.
	LeaveRecords bool `json:"leave_records,omitempty"`
}

// Removed is mail.remove's answer.
type Removed struct {
	// Left are the records AutoPanel published and did not withdraw, for the
	// administrator to look at the DNS provider: the ones a removal told to
	// leave records could not confirm withdrawn, and, in any removal, the
	// ones that were changed since AutoPanel published them, as they are now.
	Left []Record `json:"left,omitempty"`
}

// setup checks the answers and reviews the mail stack from memory. It writes
// nothing (Decision: docs/decisions/mail.md#setting-mail-up-is-one-transaction):
// the answers wait in memory for mail.setup.apply, and asking again replaces
// them.
func (m *Module) setup(ctx context.Context, p SetupAsk) (Setup, error) {
	m.pendMu.Lock()
	defer m.pendMu.Unlock()
	m.setupOpen.Store(true)
	defer func() { m.setupOpen.Store(m.pending != nil) }()
	st, recorded, err := m.store.State(ctx)
	if err != nil {
		return Setup{}, err
	}
	if recorded && !m.untaken(ctx, st) {
		return Setup{}, ErrSetUp
	}
	host, err := gate.CanonicalHost(p.Host)
	if err != nil || !strings.Contains(host, ".") {
		return Setup{}, ErrBadHost
	}
	domain, err := m.registered(ctx, p.Domain)
	if err != nil {
		return Setup{}, err
	}
	if arch, flags, err := m.host.CPU(); err != nil {
		return Setup{}, err
	} else if err := m.product.CPU(arch, flags); err != nil {
		return Setup{}, with(ErrCPU, err.Error())
	}
	if had, err := m.host.Memory(ctx); err == nil && had < SmallHost {
		// A set-up that has its stack already goes on: refusing it would
		// leave half of one. Its review says that the host is small.
		if _, _, err := m.stacks.Up(ctx, Stack); errors.Is(err, services.ErrNotFound) {
			return Setup{}, with(ErrSmallHost, fmt.Sprintf("it has %d MiB", had>>20))
		}
	}
	if _, err := m.vault.Get(ctx, sealedConfig); errors.Is(err, ErrLocked) { // the apply seals the settings
		return Setup{}, err
	}
	if recorded { // what a v0.2.6 setup left at its review: half a setup, dropped
		if err := m.store.Forget(ctx); err != nil {
			return Setup{}, err
		}
		m.unlisted.forget("")
		if err := m.vault.Delete(ctx, sealedConfig); err != nil && !errors.Is(err, ErrNoSecret) {
			return Setup{}, err
		}
	}
	// A set-up that failed after its stack was added left the stack
	// registered and mail not recorded: it is reviewed from the definition
	// written, and the apply goes on from the steps done.
	var rev services.Review
	if _, _, upErr := m.stacks.Up(ctx, Stack); errors.Is(upErr, services.ErrNotFound) {
		rev, err = m.stacks.CheckDraft(ctx, Stack, m.compose())
	} else if rev, err = m.stacks.Check(ctx, Stack); err == nil && refused(rev.Findings) {
		return Setup{}, ErrNotOurs
	}
	if err != nil {
		return Setup{}, err
	}
	out := Setup{Stack: Stack, SHA256: rev.SHA256, Review: rev, Ports: []corefw.PortState{}}
	if m.firewall != nil {
		all, _ := wants(nil)
		if out.Ports, err = m.firewall.Review(ctx, corefw.OwnerMail, all); err != nil {
			return Setup{}, err
		}
	}
	m.pending = &pendingSetup{host: host, domain: domain, accept: rev.SHA256}
	return out, nil
}

// refused reports whether a review refuses the stack.
func refused(fs []services.Finding) bool {
	for _, f := range fs {
		if f.Severity == services.Refused {
			return true
		}
	}
	return false
}

// apply makes the setup setup reviewed, as one transaction. Every write is
// here, in an order that lets each be undone: the stack's user (the services
// module's, made by any add of the stack), the loopback rule (before the
// stack can run), the definition, the stack added and started, and last the
// record and the sealed settings, which make mail set up. A step that fails
// undoes the writes before it. The stack's own apply keeps its own journal:
// once the stack is registered it is not undone here, and asking again
// finishes it.
func (m *Module) apply(ctx context.Context, p Accept) (Setup, error) {
	m.pendMu.Lock()
	defer m.pendMu.Unlock()
	m.setupOpen.Store(true)
	defer func() { m.setupOpen.Store(m.pending != nil) }()
	pend := m.pending
	if pend == nil {
		return Setup{}, ErrNoPending
	}
	if p.Accept != pend.accept {
		return Setup{}, ErrChanged
	}
	var open []corefw.Want
	if p.Open != nil {
		var err error
		if open, err = wants(p.Open); err != nil {
			return Setup{}, err
		}
	}
	if _, recorded, err := m.store.State(ctx); err != nil {
		return Setup{}, err
	} else if recorded {
		return Setup{}, ErrSetUp
	}
	if _, err := m.vault.Get(ctx, sealedConfig); errors.Is(err, ErrLocked) {
		return Setup{}, err
	}
	registered := func() bool {
		_, _, err := m.stacks.Up(ctx, Stack)
		return !errors.Is(err, services.ErrNotFound)
	}
	var undo []func(context.Context) error
	fail := func(err error) (Setup, error) {
		if !registered() { // the stack's own journal holds what it made, once it is
			bg := context.WithoutCancel(ctx)
			for i := len(undo) - 1; i >= 0; i-- {
				if uerr := undo[i](bg); uerr != nil {
					m.log.Warn("mail: undoing a setup that failed", "err", uerr)
				}
			}
		}
		return Setup{}, err
	}

	if err := m.stacks.EnsureUser(ctx, Stack); err != nil {
		return fail(err)
	}
	uid, err := m.host.StackUID(ctx)
	if err != nil {
		return fail(err)
	}
	if err := m.host.InstallLoopback(ctx, uid); err != nil {
		return fail(fmt.Errorf("mail: the loopback rule: %w", err))
	}
	undo = append(undo, func(ctx context.Context) error { return m.host.RemoveLoopback(ctx, uid) })
	if err := m.host.WriteDefinition(ctx, m.compose()); err != nil {
		return fail(err)
	}
	undo = append(undo, m.host.RemoveDefinition)
	if err := m.stacks.Add(ctx, Stack, pend.accept); err != nil && !errors.Is(err, services.ErrDuplicate) {
		return fail(err)
	}
	// Mail's ports, after its stack and before the record that makes mail set
	// up. A failure here leaves the stack registered: asking again finishes.
	if len(open) > 0 && m.firewall != nil {
		if err := m.firewall.Open(ctx, corefw.OwnerMail, open); err != nil {
			return fail(err)
		}
	}
	cfg, _ := json.Marshal(Config{Host: pend.host, FirstDomain: pend.domain, QuotaDefault: defaultQuota, DMARC: "quarantine"})
	if err := m.vault.Put(ctx, sealedConfig, cfg); err != nil {
		return fail(err)
	}
	if err := m.store.Create(ctx, pend.host, pend.domain); err != nil {
		_ = m.vault.Delete(context.WithoutCancel(ctx), sealedConfig)
		return fail(err)
	}
	m.pending = nil
	m.hostName.Store(pend.host)
	m.note("waiting for the stack", "")
	return Setup{Stack: Stack, SHA256: pend.accept}, nil
}

// untaken says whether a setup was left before its stack was ever added (its
// review closed, the panel quit): Stalwart never ran, nothing was published,
// so mail.setup may run again, with the same answers or new ones.
func (m *Module) untaken(ctx context.Context, st State) bool {
	if st.Bootstrapped != 0 {
		return false
	}
	_, _, err := m.stacks.Up(ctx, Stack)
	return errors.Is(err, services.ErrNotFound)
}

// registered is name as the registry holds it, by its exact name.
func (m *Module) registered(ctx context.Context, name string) (string, error) {
	name, err := gate.CanonicalHost(name)
	if err != nil {
		return "", ErrNotRegistered
	}
	all, err := m.registry.All(ctx)
	if err != nil {
		return "", err
	}
	for _, d := range all {
		if d.Name == name {
			return name, nil
		}
	}
	return "", ErrNotRegistered
}

func (m *Module) note(step, failure string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if step != "" {
		m.progress.Step = step
	}
	m.progress.Error = failure
	m.progress.At = m.now().Unix()
}

// --- the loop -----------------------------------------------------------------

// tick is how often the loop looks at mail. A variable so a test need not wait.
var tick = 20 * time.Second

// loopbackEvery is how often the loopback rule is checked after the start.
var loopbackEvery = time.Hour

// Run keeps mail running until ctx ends. Its first act is the loopback rule:
// a rule that failed to load at boot leaves the mail ports open to every
// local process, so it is checked before anything else of mail's.
func (m *Module) Run(ctx context.Context) error {
	m.ending.Store(&ctx)
	defer m.movers.Wait() // a move ends where it is, and the store says where
	lastLoopback, lastSync, kicked := time.Time{}, time.Time{}, false
	var passedFor uint64 // the count of mail's removals when the last pass began
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		st, ok, now, err := m.observe(ctx)
		if ok {
			m.hostName.Store(st.Host)
		}
		switch {
		case err != nil:
			m.log.Warn("mail: reading its state", "err", err)
		case !ok:
			m.streams(false)
		default:
			if time.Since(lastLoopback) >= loopbackEvery {
				m.holdLoopback(ctx)
				lastLoopback = time.Now()
			}
			if st.Bootstrapped == 0 {
				m.streams(false)
				m.tryBootstrap(ctx, st)
			} else if !m.settleUpdate(ctx) {
				m.setDoors(ctx) // a move that is not at its end, or none can tell
			} else {
				m.note("ready", m.progressError("ready"))
				m.setDoors(ctx)
				if now != passedFor {
					// Mail was removed since the last pass began: that pass was
					// another mail's. Mail set up again in this run of the core
					// has its first pass at once, not an hour after that one.
					lastSync = time.Time{}
				}
				if (time.Since(lastSync) >= syncEvery || kicked) && !m.repairs.running.Load() && m.passMu.TryLock() {
					if _, err := m.vault.Get(ctx, sealedKey); err == nil { // the pass needs the vault open
						m.syncFor(ctx, st, now) // the count read with st: a removal since, and it publishes nothing
						lastSync, passedFor = time.Now(), now
					}
					m.passMu.Unlock()
				}
			}
		}
		kicked = false
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-m.sync.kick:
			kicked = true
		}
	}
}

// progressError keeps the error only while the step is still step.
func (m *Module) progressError(step string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.progress.Step == step {
		return m.progress.Error
	}
	return ""
}

func (m *Module) holdLoopback(ctx context.Context) {
	uid, err := m.host.StackUID(ctx)
	if err != nil {
		m.setLoopback("unknown: " + err.Error())
		return
	}
	reloaded, err := m.host.EnsureLoopback(ctx, uid)
	switch {
	case err != nil:
		m.log.Error("mail: the loopback rule cannot be loaded; the mail ports are open to local processes", "err", err)
		m.setLoopback("failed: " + err.Error())
	case reloaded:
		m.log.Warn("mail: the loopback rule was missing or changed, and was loaded again")
		m.setLoopback("reloaded at " + m.now().UTC().Format(time.RFC3339))
	default:
		m.setLoopback("ok")
	}
}

func (m *Module) setLoopback(s string) {
	m.mu.Lock()
	m.progress.Loopback = s
	m.mu.Unlock()
}

// tryBootstrap sets Stalwart up once its stack runs. It is safe to run again
// after any failure: each step checks what the one before left.
func (m *Module) tryBootstrap(ctx context.Context, st State) {
	if !m.setupMu.TryLock() {
		return
	}
	defer m.setupMu.Unlock()
	state, since, err := m.stacks.Up(ctx, Stack)
	if err != nil || since == 0 {
		m.note("waiting for the stack", "")
		_ = state
		return
	}
	m.note("setting up", "")
	if err := m.bootstrap(ctx, st, time.Unix(since, 0)); err != nil {
		m.log.Warn("mail: setting the mail server up", "err", err)
		m.note("setting up", err.Error())
	}
}

// restartWait restarts the mail stack and waits until it has been up since
// after the restart.
func (m *Module) restartWait(ctx context.Context) (time.Time, error) {
	before := m.now().Unix()
	if err := m.stacks.Restart(ctx, Stack); err != nil {
		return time.Time{}, err
	}
	deadline := time.Now().Add(restartTimeout)
	for time.Now().Before(deadline) {
		if _, since, err := m.stacks.Up(ctx, Stack); err == nil && since >= before {
			sleep(ctx, listenersOpen)
			return time.Unix(since, 0), nil
		}
		select {
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return time.Time{}, errors.New("mail: the stack did not come back after a restart")
}

// bootstrap has the product take the freshly started server to one AutoPanel
// manages (its steps are the product's, resumable through the sealed values
// it keeps); then the sealed API key must sign in, and only then is mail
// marked set up.
func (m *Module) bootstrap(ctx context.Context, st State, upSince time.Time) error {
	cfgRaw, err := m.vault.Get(ctx, sealedConfig)
	if err != nil {
		return fmt.Errorf("reading mail's settings: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(cfgRaw, &cfg); err != nil {
		return fmt.Errorf("mail's settings do not parse: %w", err)
	}
	env := &bootEnv{m: m, set: provider.Settings{Host: cfg.Host, FirstDomain: cfg.FirstDomain}, since: upSince}
	if err := m.product.Bootstrap(ctx, env); err != nil {
		return err
	}
	if _, err := m.client().Domains(ctx); err != nil {
		return fmt.Errorf("the API key does not sign in: %w", err)
	}
	if err := m.store.SetBootstrapped(ctx, m.now().Unix()); err != nil {
		return err
	}
	m.log.Info("mail: the mail server is set up", "server", m.product.Name(), "host", st.Host)
	m.note("ready", "")
	return nil
}

// client is the mail server's API as the core uses it: with the sealed API
// key.
func (m *Module) client() provider.Server { return m.clientAt(m.base) }

func (m *Module) clientAt(base string) provider.Server {
	return m.product.Client(base, func(ctx context.Context) (string, error) {
		k, err := m.vault.Get(ctx, sealedKey)
		return string(k), err
	})
}

// ready is the client of a set-up mail, or why there is none.
func (m *Module) ready(ctx context.Context) (provider.Server, error) {
	st, ok, err := m.store.State(ctx)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, ErrNotSetUp
	case st.Bootstrapped == 0:
		return nil, ErrNotReady
	}
	// A change would be lost if the move is taken back. The store says it also
	// when this core has not looked yet.
	if u, err := m.lastUpdate(ctx); err != nil {
		return nil, err
	} else if u.holds() || m.updating.Load() {
		return nil, ErrUpdating
	}
	return m.client(), nil
}

// serverErr turns the mail server's refusal into the declared error, its
// reason the detail.
func serverErr(err error) error {
	var r *provider.Refusal
	switch {
	case err == nil:
		return nil
	case errors.As(err, &r):
		return with(ErrServer, r.Why)
	case errors.Is(err, provider.ErrOverLimit):
		return with(ErrServer, err.Error())
	case errors.Is(err, provider.ErrTooManyForwards):
		return ErrTooManyForwards
	}
	return err
}

// detailed is a declared error that names what it is about.
type detailed struct {
	err    error
	detail string
}

func (e *detailed) Error() string        { return e.err.Error() + ": " + e.detail }
func (e *detailed) Unwrap() error        { return e.err }
func (e *detailed) PublicDetail() string { return e.detail }

func with(err error, detail string) error {
	if len(detail) > 200 {
		detail = detail[:200]
	}
	return &detailed{err: err, detail: detail}
}

// --- domains ------------------------------------------------------------------

// DomainView is one mail domain.
type DomainView struct {
	Name string `json:"name"`
}

// Name is a param that names one thing.
type Name struct {
	Name string `json:"name"`
}

func (m *Module) domainList(ctx context.Context, _ struct{}) ([]DomainView, error) {
	names, err := m.store.Domains(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]DomainView, 0, len(names))
	for _, n := range names {
		out = append(out, DomainView{Name: n})
	}
	return out, nil
}

func (m *Module) domainAdd(ctx context.Context, p Name) (DomainView, error) {
	// Not to mail that is being forgotten (remove). This waits for a pass
	// below, and a whole removal could run in that wait: the domain's row
	// was then written after the drop, for mail that is not set up, and a
	// later setup that named the domain first failed on it.
	m.dropMu.RLock()
	defer m.dropMu.RUnlock()
	c, err := m.ready(ctx)
	if err != nil {
		return DomainView{}, err
	}
	name, err := m.registered(ctx, p.Name)
	if err != nil {
		return DomainView{}, err
	}
	have, err := m.store.Domains(ctx)
	if err != nil {
		return DomainView{}, err
	}
	if slices.Contains(have, name) {
		return DomainView{}, ErrDomainExists
	}
	theirs, err := c.Domains(ctx)
	if err != nil {
		return DomainView{}, err
	}
	if !slices.ContainsFunc(theirs, func(d provider.Domain) bool { return d.Name == name }) {
		if _, err := c.AddDomain(ctx, name); err != nil {
			return DomainView{}, serverErr(err)
		}
	}
	m.ownersMu.Lock() // not while a pass withdraws what this domain's removal left
	err = m.store.AddDomain(ctx, name)
	m.ownersMu.Unlock()
	if err != nil {
		return DomainView{}, err
	}
	m.kickSync()
	return DomainView{Name: name}, nil
}

// domainRemove takes a mail domain down, each step one that asking again
// finishes: the accounts and aliases are checked while the mail server holds
// the domain (once it is gone there, the check was passed); the mail server
// removes it with its keys; the records AutoPanel published for it are
// withdrawn; and last its rows go. A record that cannot be withdrawn now does
// not keep the domain: the store still names it, and each pass tries again
// (syncAll).
//
// Decision: docs/decisions/mail.md#removing-a-mail-domain
func (m *Module) domainRemove(ctx context.Context, p Name) (struct{}, error) {
	c, err := m.ready(ctx)
	if err != nil {
		return struct{}{}, err
	}
	name, _ := gate.CanonicalHost(p.Name)
	// Whose name this is, read before anything is removed: whether it is the
	// mail host's decides what goes with it. A read that fails refuses the
	// removal here, with nothing changed; read after it, a failure could
	// only guess, and the wrong guess withdrew the host's own records.
	st, hasState, err := m.store.State(ctx)
	if err != nil {
		return struct{}{}, err
	}
	have, err := m.store.Domains(ctx)
	if err != nil {
		return struct{}{}, err
	}
	if !slices.Contains(have, name) {
		return struct{}{}, ErrNoDomain
	}
	theirs, err := c.Domains(ctx)
	if err != nil {
		return struct{}{}, err
	}
	accounts, err := c.Accounts(ctx)
	if err != nil {
		return struct{}{}, err
	}
	for _, d := range theirs {
		if d.Name != name {
			continue
		}
		// The server's administrator is an account of the first domain to the
		// server, and no mailbox to Mail: it is not what "has accounts" means.
		// Its domain is not removed from under it, and is said to be its.
		holdsAdmin := false
		for _, a := range accounts {
			if a.DomainID == d.ID && a.Admin {
				holdsAdmin = true
			} else if a.DomainID == d.ID {
				return struct{}{}, ErrDomainHasAccounts
			}
			// An alias of another domain's account in this one holds it too.
			for _, al := range a.Aliases {
				if al.DomainID == d.ID {
					return struct{}{}, ErrDomainHasAccounts
				}
			}
		}
		if holdsAdmin {
			return struct{}{}, ErrDomainHoldsAdmin
		}
		if err := c.RemoveDomain(ctx, d.ID); err != nil {
			return struct{}{}, serverErr(err)
		}
	}
	// Its records go with it: only the ones AutoPanel published, and of those
	// only the ones that still hold what it published (ChangedSince). A domain
	// that is the mail host's name leaves the host's own two under it.
	var changed *ChangedSince
	if hasState && name == st.Host {
		ip, ipErr := m.host.PublicIPv4(ctx)
		m.keepHost(ctx, name, ip, ipErr, func(what string, err error) {
			if !errors.As(err, &changed) {
				m.log.Warn("mail: a removed domain's records stay until a pass withdraws them", "what", what, "err", err)
			}
		}, m.keep)
	} else if _, err := m.keep(ctx, name, nil); err != nil && !errors.Is(err, ErrNoDNS) && !errors.As(err, &changed) {
		m.log.Warn("mail: a removed domain's records stay until a pass withdraws them", "domain", name, "err", err)
	}
	if err := m.store.RemoveDomain(ctx, name); err != nil {
		return struct{}{}, err
	}
	m.unlisted.forget(name)
	m.kickSync()
	return struct{}{}, nil
}

// Uses reports whether a registry domain receives mail, for the gate's check
// before it removes one.
func (m *Module) Uses(ctx context.Context, name string) (string, bool) {
	have, err := m.store.Domains(ctx)
	if err != nil || !slices.Contains(have, name) {
		return "", false
	}
	return "it receives mail", true
}

// --- accounts -----------------------------------------------------------------

// AccountView is one mail account.
type AccountView struct {
	Address  string   `json:"address"`
	Quota    int64    `json:"quota"`
	Used     int64    `json:"used"`
	Aliases  []string `json:"aliases"`
	Disabled bool     `json:"disabled"`
	// Forward is where its mail is sent on to, nil when it is not.
	// ForwardOther: forwarding is not AutoPanel's to read or set, because the
	// account has a script of its own in the mail server. ForwardMax is how
	// many addresses the server sends one message on to.
	Forward      *ForwardView `json:"forward,omitempty"`
	ForwardOther bool         `json:"forward_other,omitempty"`
	ForwardMax   int          `json:"forward_max"`
	// ForwardPaused: nothing is sent on while the account is disabled.
	ForwardPaused bool `json:"forward_paused,omitempty"`
	// ForwardStill: it is disabled, and sends its mail on all the same, for it
	// was disabled before that stopped with it.
	ForwardStill bool `json:"forward_still,omitempty"`
	// Join is the state of the mailbox's join to a user of AutoPanel, "" when
	// it has none, and JoinID that join's own id. Whose it is, is not said
	// here: this list is every role's that reads mail, and a user's name is
	// not (mail.account.joins, which gives each join by the same id).
	Join   string `json:"join,omitempty"`
	JoinID string `json:"join_id,omitempty"`
}

// ForwardView is where an account's mail is sent on to: Keep, a copy stays
// in its mailbox.
type ForwardView struct {
	To   []string `json:"to"`
	Keep bool     `json:"keep"`
}

// DomainAsk is mail.account.list's param.
type DomainAsk struct {
	Domain string `json:"domain"`
}

// AccountAsk names an account, and what to set.
type AccountAsk struct {
	Address string `json:"address"`
	Quota   int64  `json:"quota"`
}

// AccountSet is mail.account.set's param: what to change of an account.
// What is left out is not changed.
type AccountSet struct {
	Address  string    `json:"address"`
	Disabled *bool     `json:"disabled,omitempty"`
	Aliases  *[]string `json:"aliases,omitempty"` // every alias it is to have; [] for none
	// Forward: where its mail is sent on to; an empty to turns it off.
	Forward *ForwardView `json:"forward,omitempty"`
}

// forwardTo checks where an account's mail is to be sent on to: each a mail
// address with a dotted domain that is none of mail's own and no address
// literal, holding nothing that could end the quoted string it is written
// into; the same address twice is one. At most provider.MaxForwards.
func (m *Module) forwardTo(ctx context.Context, c provider.Server, f ForwardView) (provider.Forward, error) {
	ds, err := c.Domains(ctx)
	if err != nil {
		return provider.Forward{}, err
	}
	own := map[string]bool{}
	for _, d := range ds {
		own[strings.ToLower(d.Name)] = true
	}
	out := provider.Forward{Keep: f.Keep}
	seen := map[string]bool{}
	for _, addr := range f.To {
		addr = strings.TrimSpace(addr)
		local, domain, ok := strings.Cut(addr, "@")
		domain = strings.ToLower(domain)
		if !ok || len(addr) > 254 || !forwardLocal.MatchString(local) || strings.Contains(local, "..") ||
			!forwardDomain.MatchString(domain) || own[domain] {
			return provider.Forward{}, ErrBadForward
		}
		addr = local + "@" + domain
		if seen[strings.ToLower(addr)] {
			continue
		}
		seen[strings.ToLower(addr)] = true
		out.To = append(out.To, addr)
	}
	if len(out.To) > provider.MaxForwards {
		return provider.Forward{}, ErrTooManyForwards
	}
	slices.Sort(out.To)
	return out, nil
}

// A forwarding address's parts: a local part of plain characters (no quote,
// no backslash, no space, nothing a script could be ended with), and a
// domain of labels with at least one dot, the last one letters: never an
// address literal.
var (
	forwardLocal  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+=-]{0,63}$`)
	forwardDomain = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
)

// MaxAliases is how many aliases an account may have.
const MaxAliases = 20

var localPart = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._+-]{0,62}[a-z0-9])?$`)

// address splits a mail address of a mail domain, validated.
func (m *Module) address(ctx context.Context, addr string) (local, domain string, err error) {
	addr = strings.ToLower(strings.TrimSpace(addr))
	local, domain, ok := strings.Cut(addr, "@")
	if !ok || !localPart.MatchString(local) || strings.Contains(local, "..") {
		return "", "", ErrBadAddress
	}
	have, err := m.store.Domains(ctx)
	if err != nil {
		return "", "", err
	}
	if !slices.Contains(have, domain) {
		return "", "", ErrBadAddress
	}
	return local, domain, nil
}

// domainIDs maps the mail server's domain ids to names.
func domainIDs(ds []provider.Domain) map[string]string {
	out := make(map[string]string, len(ds))
	for _, d := range ds {
		out[d.ID] = d.Name
	}
	return out
}

func (m *Module) accountList(ctx context.Context, p DomainAsk) ([]AccountView, error) {
	c, err := m.ready(ctx)
	if err != nil {
		return nil, err
	}
	ds, err := c.Domains(ctx)
	if err != nil {
		return nil, err
	}
	names := domainIDs(ds)
	accounts, err := c.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	still, _, err := m.store.StillForwarding(ctx)
	if err != nil {
		return nil, err
	}
	boxes, err := m.store.Boxes(ctx)
	if err != nil {
		return nil, err
	}
	joined := map[string]Box{}
	for _, b := range boxes {
		joined[b.Account] = b
	}
	out := []AccountView{}
	for _, a := range accounts {
		if a.Admin { // Stalwart's administrator is AutoPanel's means of managing it, not a mailbox
			continue
		}
		if p.Domain != "" && names[a.DomainID] != strings.ToLower(p.Domain) {
			continue
		}
		v := AccountView{Address: a.Address, Quota: a.Quota, Used: a.Used, Aliases: []string{}, Disabled: a.Disabled}
		if b, ok := joined[a.ID]; ok {
			v.Join, v.JoinID = stateOf(b, a.Address), b.ID
		}
		for _, al := range a.Aliases {
			v.Aliases = append(v.Aliases, al.Local+"@"+names[al.DomainID])
		}
		// One question of the server an account: how it forwards. When it
		// cannot be read the account is still listed, with forward_max 0:
		// nothing can be set until it can be read.
		if st, err := c.Forward(ctx, a.ID); err == nil {
			v.ForwardOther, v.ForwardMax, v.ForwardPaused = st.Other, st.Max, st.Paused
			v.ForwardStill = a.Disabled && !st.Paused && (st.Other || len(st.To) > 0) && slices.Contains(still, a.ID)
			if len(st.To) > 0 {
				v.Forward = &ForwardView{To: st.To, Keep: st.Keep}
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// find is the account at an address, with Stalwart's id for its domain.
func (m *Module) find(ctx context.Context, c provider.Server, local, domain string) (provider.Account, string, error) {
	ds, err := c.Domains(ctx)
	if err != nil {
		return provider.Account{}, "", err
	}
	domainID := ""
	for _, d := range ds {
		if d.Name == domain {
			domainID = d.ID
		}
	}
	if domainID == "" {
		return provider.Account{}, "", ErrBadAddress
	}
	accounts, err := c.Accounts(ctx)
	if err != nil {
		return provider.Account{}, "", err
	}
	for _, a := range accounts {
		if a.DomainID == domainID && a.Local == local {
			if a.Admin { // never changed or removed through Mail: AutoPanel would lose its way in
				return provider.Account{}, domainID, ErrAdminAccount
			}
			return a, domainID, nil
		}
	}
	return provider.Account{}, domainID, ErrNoAccount
}

func (m *Module) accountAdd(ctx context.Context, p AccountAsk) (AccountView, error) {
	c, err := m.ready(ctx)
	if err != nil {
		return AccountView{}, err
	}
	local, domain, err := m.address(ctx, p.Address)
	if err != nil {
		return AccountView{}, err
	}
	quota := p.Quota
	if quota <= 0 {
		quota = defaultQuota
	}
	_, domainID, err := m.find(ctx, c, local, domain)
	switch {
	case err == nil:
		return AccountView{}, ErrAccountExists
	case !errors.Is(err, ErrNoAccount):
		return AccountView{}, err
	}
	if owner, err := aliasOwner(ctx, c, local, domainID); err != nil {
		return AccountView{}, err
	} else if owner != "" {
		return AccountView{}, ErrAddressTaken
	}
	if _, err := c.AddAccount(ctx, provider.NewAccount{Local: local, DomainID: domainID, Quota: quota, AppPasswords: AppPasswordLimit}); err != nil {
		return AccountView{}, serverErr(err)
	}
	return AccountView{Address: local + "@" + domain, Quota: quota, Aliases: []string{}}, nil
}

func (m *Module) accountQuota(ctx context.Context, p AccountAsk) (struct{}, error) {
	c, err := m.ready(ctx)
	if err != nil {
		return struct{}{}, err
	}
	local, domain, err := m.address(ctx, p.Address)
	if err != nil {
		return struct{}{}, err
	}
	if p.Quota <= 0 {
		return struct{}{}, module.ErrInvalidParams
	}
	a, _, err := m.find(ctx, c, local, domain)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, serverErr(c.SetQuota(ctx, a.ID, p.Quota))
}

// aliasOwner is the id of the account that has local@domainID as an alias,
// or "".
func aliasOwner(ctx context.Context, c provider.Server, local, domainID string) (string, error) {
	accounts, err := c.Accounts(ctx)
	if err != nil {
		return "", err
	}
	for _, a := range accounts {
		for _, al := range a.Aliases {
			if al.Local == local && al.DomainID == domainID {
				return a.ID, nil
			}
		}
	}
	return "", nil
}

// accountSet disables or enables an account, or replaces its aliases. An
// alias is an address of a domain that receives mail, and is no account's
// own address and no other account's alias. Aliases are checked before
// anything is changed: a change that is refused changes nothing.
func (m *Module) accountSet(ctx context.Context, p AccountSet) (AccountView, error) {
	c, err := m.ready(ctx)
	if err != nil {
		return AccountView{}, err
	}
	local, domain, err := m.address(ctx, p.Address)
	if err != nil {
		return AccountView{}, err
	}
	if p.Disabled == nil && p.Aliases == nil && p.Forward == nil {
		return AccountView{}, module.ErrInvalidParams
	}
	a, _, err := m.find(ctx, c, local, domain)
	if err != nil {
		return AccountView{}, err
	}
	var want []provider.Alias
	if p.Aliases != nil {
		if len(*p.Aliases) > MaxAliases {
			return AccountView{}, ErrTooManyAliases
		}
		ds, err := c.Domains(ctx)
		if err != nil {
			return AccountView{}, err
		}
		ids := map[string]string{}
		for _, d := range ds {
			ids[d.Name] = d.ID
		}
		accounts, err := c.Accounts(ctx)
		if err != nil {
			return AccountView{}, err
		}
		seen := map[provider.Alias]bool{}
		for _, addr := range *p.Aliases {
			l, dom, err := m.address(ctx, addr)
			if err != nil {
				return AccountView{}, err
			}
			id, ok := ids[dom]
			if !ok {
				return AccountView{}, ErrBadAddress
			}
			al := provider.Alias{Local: l, DomainID: id}
			if seen[al] {
				continue
			}
			seen[al] = true
			for _, o := range accounts {
				if o.Local == l && o.DomainID == id {
					return AccountView{}, ErrAddressTaken // an account's own address, this one's included
				}
				if o.ID != a.ID && slices.Contains(o.Aliases, al) {
					return AccountView{}, ErrAddressTaken
				}
			}
			want = append(want, al)
		}
	}
	var forward provider.Forward
	if p.Forward != nil {
		// Checked whole before anything is changed, like the aliases.
		if forward, err = m.forwardTo(ctx, c, *p.Forward); err != nil {
			return AccountView{}, err
		}
		if len(forward.To) > 0 {
			st, err := c.Forward(ctx, a.ID)
			if err != nil {
				return AccountView{}, serverErr(err)
			}
			if !st.Other && len(forward.To) > st.Max {
				return AccountView{}, ErrTooManyForwards
			}
		}
		// An account with a script of its own is refused here, before the
		// aliases of the same call are set (tifa, N2).
		if st, err := c.Forward(ctx, a.ID); err != nil {
			return AccountView{}, serverErr(err)
		} else if st.Other {
			return AccountView{}, with(ErrServer, "the account has a Sieve script of its own in the mail server: forwarding is set there")
		}
	}
	if p.Aliases != nil {
		if err := c.SetAliases(ctx, a.ID, want); err != nil {
			return AccountView{}, serverErr(err)
		}
	}
	if p.Forward != nil {
		if err := m.setForward(ctx, c, a.ID, forward); err != nil {
			return AccountView{}, serverErr(err)
		}
	}
	if p.Disabled != nil { // also when it is so: a try before may have left its forwarding as it was
		if err := m.setDisabled(ctx, c, a.ID, *p.Disabled); err != nil {
			return AccountView{}, serverErr(err)
		}
	}
	views, err := m.accountList(ctx, DomainAsk{Domain: domain})
	if err != nil {
		return AccountView{}, err
	}
	for _, v := range views {
		if v.Address == local+"@"+domain {
			return v, nil
		}
	}
	return AccountView{}, ErrNoAccount
}

func (m *Module) accountRemove(ctx context.Context, p AccountAsk) (struct{}, error) {
	c, err := m.ready(ctx)
	if err != nil {
		return struct{}{}, err
	}
	local, domain, err := m.address(ctx, p.Address)
	if err != nil {
		return struct{}{}, err
	}
	// Under the join's lock: an account is not removed while it is being
	// joined, and a joined one is not removed at all. Its join is ended first.
	m.boxMu.Lock()
	defer m.boxMu.Unlock()
	a, _, err := m.find(ctx, c, local, domain)
	if err != nil {
		return struct{}{}, err
	}
	if _, joined, err := m.joinOf(ctx, a.ID); err != nil {
		return struct{}{}, err
	} else if joined {
		return struct{}{}, ErrAccountJoined
	}
	if err := c.RemoveAccount(ctx, a.ID); err != nil {
		return struct{}{}, serverErr(err)
	}
	m.forwardMu.Lock()
	defer m.forwardMu.Unlock()
	if err := m.stopsWithIt(ctx, a.ID); err != nil { // it is gone all the same, and its id with it
		m.log.Warn("mail: a removed account is still noted as one that forwards on", "address", a.Address, "err", err)
	}
	return struct{}{}, nil
}

// --- records ------------------------------------------------------------------

// RecordsAnswer is mail.records' answer.
type RecordsAnswer struct {
	At      int64        `json:"at"`
	Records []RecordView `json:"records"`
	DKIM    []DKIMRow    `json:"dkim"`
}

func (m *Module) records(ctx context.Context, p DomainAsk) (RecordsAnswer, error) {
	st, ok, err := m.store.State(ctx)
	if err != nil {
		return RecordsAnswer{}, err
	}
	if !ok {
		return RecordsAnswer{}, ErrNotSetUp
	}
	owner := strings.ToLower(strings.TrimSuffix(p.Domain, "."))
	if owner != st.Host {
		have, err := m.store.Domains(ctx)
		if err != nil {
			return RecordsAnswer{}, err
		}
		if !slices.Contains(have, owner) {
			return RecordsAnswer{}, ErrNoDomain
		}
	}
	last := m.lastSync()
	out := RecordsAnswer{At: last.At, Records: last.Records[owner], DKIM: last.DKIM[owner]}
	if out.Records == nil {
		out.Records = []RecordView{}
	}
	if out.DKIM == nil {
		out.DKIM = []DKIMRow{}
	}
	return out, nil
}

// TakeoverAsk names the record to take over.
type TakeoverAsk struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	Type   string `json:"type"`
}

func (m *Module) recordsTakeover(ctx context.Context, p TakeoverAsk) (struct{}, error) {
	// Not beside a removal of mail, as a pass's publishing is not
	// (keepIfOurs): a takeover changes a record and notes that it did, and a
	// removal forgets every note. Its note would be written after, for mail
	// that is not set up.
	m.dropMu.RLock()
	defer m.dropMu.RUnlock()
	st, ok, err := m.store.State(ctx)
	if err != nil {
		return struct{}{}, err
	}
	if !ok {
		return struct{}{}, ErrNotSetUp
	}
	owner := strings.ToLower(p.Domain)
	for _, v := range m.lastSync().Records[owner] {
		if v.Name == strings.ToLower(p.Name) && v.Type == strings.ToUpper(p.Type) && v.State == "different" {
			if err := m.takeover(ctx, owner, st.Host, v.Record); err != nil {
				return struct{}{}, with(ErrServer, err.Error())
			}
			m.kickSync()
			return struct{}{}, nil
		}
	}
	return struct{}{}, ErrNoRecord
}

func (m *Module) syncNow(ctx context.Context, _ struct{}) (Sync, error) {
	st, ok, err := m.store.State(ctx)
	switch {
	case err != nil:
		return Sync{}, err
	case !ok:
		return Sync{}, ErrNotSetUp
	case st.Bootstrapped == 0:
		return Sync{}, ErrNotReady
	}
	if _, err := m.vault.Get(ctx, sealedKey); err != nil {
		return Sync{}, err
	}
	m.kickSync()
	return m.lastSync(), nil
}

// portsOpen opens mail's public ports as mail's, for a host where they were
// not opened at set-up: unticked then, a firewall turned on since, or mail set
// up before the firewall work.
//
// Decision: docs/decisions/firewall.md#mails-ports
func (m *Module) portsOpen(ctx context.Context, p PortsAsk) (struct{}, error) {
	if _, ok, err := m.store.State(ctx); err != nil {
		return struct{}{}, err
	} else if !ok {
		return struct{}{}, ErrNotSetUp
	}
	open, err := wants(p.Ports)
	if err != nil || len(p.Ports) == 0 {
		if err == nil {
			err = ErrNotMailPort
		}
		return struct{}{}, err
	}
	if m.firewall == nil {
		return struct{}{}, ErrNotSetUp
	}
	return struct{}{}, m.firewall.Open(ctx, corefw.OwnerMail, open)
}

// withdrawOrLeave withdraws the records AutoPanel published for owner, for a
// removal told to leave what it cannot withdraw. It asks the provider for
// each record by itself: one the provider will not delete does not keep the
// others of its owner from being deleted. It answers the records it could
// not confirm withdrawn, each said in the log, since the rows that name them
// are dropped with the rest. Those are not known to be published still: with
// no token, or a zone that cannot be reached, nothing was asked.
//
// Only the provider's failures are passed over. The store failing is an
// error: a record deleted at the provider whose row could not be forgotten is
// not one to answer as left, and mail's rows stay for the next asking.
func (m *Module) withdrawOrLeave(ctx context.Context, owner string) ([]Record, error) {
	owned, err := m.store.Owned(ctx, owner)
	if err != nil {
		return nil, err
	}
	zone, zoneErr := "", ErrNoDNS
	if m.dns != nil {
		zone, zoneErr = m.dns.Zone(ctx, owner)
	}
	// What the zone holds now, by the provider's id: a record is deleted only
	// while it still holds what AutoPanel published (keep). A zone that cannot
	// be listed is one that cannot be reached: nothing is deleted unseen.
	inZone := map[string]Record{}
	if zoneErr == nil {
		remote, err := m.dns.Records(ctx, zone)
		for _, r := range remote {
			inZone[r.ID] = r.Record
		}
		zoneErr = err
	}
	var left []Record
	for _, o := range owned {
		if !o.Merged { // someone's own SPF that AutoPanel added itself to is left as it is, and forgotten
			err := zoneErr
			if err == nil {
				if now, there := inZone[o.RemoteID]; there && !same(now, o.Record) {
					// Changed in place since: someone's record now. Left as it
					// is, answered as it is, and forgotten below.
					left = append(left, now)
					m.log.Warn("mail: a record AutoPanel published was changed since, and is left as it is", "type", o.Type, "name", o.Name)
				} else if err = m.dns.Delete(ctx, zone, o.RemoteID); notFound(err) {
					err = nil
				}
			}
			if err != nil {
				left = append(left, o.Record)
				m.log.Warn("mail: a record AutoPanel published is not confirmed withdrawn", "type", o.Type, "name", o.Name, "why", err)
				continue
			}
		}
		if err := m.store.DeleteOwned(ctx, owner, o.Name, o.Type, o.RemoteID); err != nil {
			return nil, err
		}
	}
	return left, nil
}

// remove takes mail down, each step one that asking again finishes: the
// accounts checked while the server still runs (once its stack is gone the
// check was passed), the gate's mail streams off, mail's firewall rules closed
// through the lockout guard, the stack, the loopback rule, the definition,
// the DNS records AutoPanel published for each domain, the mail host and any
// domain removed before whose records are still to withdraw, the settings,
// and last the record that says mail is set up. It is refused, before any
// step, while such records are published and there is no token to withdraw
// them with; told to leave records, it goes on and answers what it left.
//
// Decision: docs/decisions/mail.md#removing-mail
func (m *Module) remove(ctx context.Context, p RemoveAsk) (Removed, error) {
	m.pendMu.Lock()
	defer m.pendMu.Unlock()
	st, ok, err := m.store.State(ctx)
	switch {
	case err != nil:
		return Removed{}, err
	case !ok:
		return Removed{}, ErrNotSetUp
	}
	// A move that waits to be tried again has given its lock back.
	if err := m.notMoving(ctx); err != nil {
		return Removed{}, err
	}
	// A join, whatever its state, is ended first: removing mail drops mail's
	// rows, and a join's row and the secret sealed for it would be left
	// behind. It is asked of the store and not of the mail server, so a join
	// whose account is already gone there stops the removal too.
	m.boxMu.Lock()
	defer m.boxMu.Unlock()
	if boxes, err := m.store.Boxes(ctx); err != nil {
		return Removed{}, err
	} else if len(boxes) > 0 {
		return Removed{}, ErrHasJoins
	}
	_, _, upErr := m.stacks.Up(ctx, Stack)
	present := !errors.Is(upErr, services.ErrNotFound)
	if present && st.Bootstrapped != 0 {
		accounts, err := m.client().Accounts(ctx)
		if err != nil {
			return Removed{}, serverErr(err)
		}
		// The server's own administrator is always there, and is no mailbox:
		// it goes with the server.
		for _, a := range accounts {
			if !a.Admin {
				return Removed{}, ErrHasAccounts
			}
		}
	}
	// Refused before anything is taken down, where it is known already that
	// the removal cannot finish: records to withdraw, and no token.
	if !p.LeaveRecords {
		if owners, err := m.published(ctx); err != nil {
			return Removed{}, err
		} else if len(owners) > 0 {
			if err := m.cannotWithdraw(ctx, owners[0]); err != nil {
				return Removed{}, err
			}
		}
	}
	// From here mail is being forgotten, and nothing else writes for it: a
	// pass's publishing, a takeover and the adding of a domain each take this
	// lock's read side and look that mail is still set up. One that is
	// writing now is waited for here, before anything is taken down: what it
	// wrote is in the store when the records are read below, and is
	// withdrawn. One that comes after finds mail gone.
	m.dropMu.Lock()
	defer m.dropMu.Unlock()
	if err := ctx.Err(); err != nil {
		// Whoever asked has gone while this waited. The wait itself cannot
		// be given up, so it ends here, with nothing taken down.
		return Removed{}, err
	}
	m.streams(false)
	if m.firewall != nil {
		if err := m.firewall.Close(ctx, corefw.OwnerMail, nil); err != nil {
			return Removed{}, err
		}
	}
	uid, uidErr := m.host.StackUID(ctx) // before the stack's user goes
	if present {
		if err := m.stacks.RemoveOwned(ctx, Stack, p.Purge); err != nil {
			return Removed{}, err
		}
	}
	if uidErr == nil {
		if err := m.host.RemoveLoopback(ctx, uid); err != nil {
			return Removed{}, err
		}
	}
	if err := m.host.RemoveDefinition(ctx); err != nil {
		return Removed{}, err
	}
	// What is to withdraw is what the store names: the records AutoPanel
	// published for a domain, for the mail host, or for a domain removed
	// before. Drop forgets them all, so none may be left published: it would
	// be a stranger's later. A domain whose records were published by hand has
	// none, and its zone is not asked for.
	owners, err := m.published(ctx)
	if err != nil {
		return Removed{}, err
	}
	var out Removed
	for _, owner := range owners {
		if p.LeaveRecords {
			left, err := m.withdrawOrLeave(ctx, owner)
			if err != nil {
				return Removed{}, err
			}
			out.Left = append(out.Left, left...)
			continue
		}
		var changed *ChangedSince
		switch _, err := m.keep(ctx, owner, nil); {
		case err == nil:
		case errors.As(err, &changed):
			// Left as they are, and forgotten: they are in the answer, since
			// nothing will name them after this.
			out.Left = append(out.Left, changed.Records...)
		case errors.Is(err, ErrNoDNS): // the token went, or the vault was locked, since the check above
			if err := m.cannotWithdraw(ctx, owner); err != nil {
				return Removed{}, err
			}
			return Removed{}, ErrRecordsPublished
		default:
			return Removed{}, err
		}
	}
	names := []string{sealedConfig}
	if p.Purge { // else the server's data stays, and so does what opens it
		for _, name := range m.product.Sealed() {
			names = append(names, sealedServer+name)
		}
	}
	for _, name := range names {
		if err := m.vault.Delete(ctx, name); err != nil && !errors.Is(err, ErrNoSecret) {
			return Removed{}, err
		}
	}
	if err := m.store.Drop(ctx); err != nil {
		return Removed{}, err
	}
	m.unlisted.forget("")

	m.forgotten++ // under dropMu: a pass that began before this is another mail's from here on
	m.hostName.Store("")
	// What the last pass saw was this setup's: a later one starts with nothing.
	m.setLoopback("")
	m.sync.mu.Lock()
	m.sync.last, m.sync.port25At = Sync{}, time.Time{}
	m.sync.mu.Unlock()
	m.note("", "")
	return out, nil
}
