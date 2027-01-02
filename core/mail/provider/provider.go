// Package provider is the boundary between mail's rules (core/mail) and the
// mail server that carries them out. core/mail talks to a server only
// through Server and Product, in these neutral terms; a server's own
// protocol, deployment and quirks live in its SDK package (sdk/stalwart),
// which implements both. Moving AutoPanel to another mail server is a new SDK
// package that passes provider/conformance, and no change to core/mail.
//
// Nothing here imports core/mail or any SDK, so both can import it.
//
// Decision: docs/decisions/mail.md#mails-rules-name-no-mail-server
package provider

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"
)

// Server is a running mail server as AutoPanel manages it. Ids are the
// server's own, opaque to the caller. Every method is safe to call again
// after a failure.
type Server interface {
	// Domains are the domains the server receives mail for.
	Domains(ctx context.Context) ([]Domain, error)
	// AddDomain makes a domain that signs nothing and publishes nothing by
	// itself: AutoPanel keeps its records and its DKIM keys.
	AddDomain(ctx context.Context, name string) (Domain, error)
	// RemoveDomain removes a domain with the DKIM keys the server holds for
	// it. A domain an account or an alias is in is refused, and keeps its
	// keys: a domain that stays signs as it did.
	RemoveDomain(ctx context.Context, id string) error
	// Records are what the server needs in a domain's zone (and the mail
	// host's): MX, SPF, DMARC, SRV, TLS reporting, and a TXT record for each
	// of the domain's DKIM keys, pending ones included. AutoPanel decides which
	// it publishes.
	Records(ctx context.Context, domainID string) ([]Record, error)

	// Accounts are the user accounts, the server's administrator marked.
	Accounts(ctx context.Context) ([]Account, error)
	// Account is one account by its id, as the server has it now, read by
	// itself; ErrNoAccount when the server holds none of that id.
	Account(ctx context.Context, id string) (Account, error)
	// AddAccount makes an account with a password nobody knows: at least 256
	// random bits, made by the provider, stored as its server stores a
	// password, and kept nowhere else. Mail apps sign in with app passwords.
	AddAccount(ctx context.Context, a NewAccount) (string, error)
	// LockPassword replaces an account's password with one nobody knows, as
	// AddAccount makes, and nothing else: its app passwords and any second
	// factor stay.
	LockPassword(ctx context.Context, accountID string) error
	// SetQuota sets an account's disk quota, and nothing else.
	SetQuota(ctx context.Context, accountID string, bytes int64) error
	// SetDisabled disables an account or enables it again, and nothing else:
	// a disabled account signs nothing in, by any password or app password,
	// and keeps its mail, its app passwords and its aliases for when it is
	// enabled. Nothing is sent on meanwhile, neither by what SetForward set nor
	// by a script of the account's own, which is switched off and not changed:
	// what comes in stays in the mailbox, and is not sent on later. Enabling
	// switches on again what disabling switched off, and nothing else. Asked
	// again, it does what a try before left undone.
	SetDisabled(ctx context.Context, accountID string, disabled bool) error
	// SetAliases replaces an account's aliases with these, and nothing else.
	// Each is an address of a domain the server receives mail for, delivered
	// to the account.
	SetAliases(ctx context.Context, accountID string, aliases []Alias) error
	RemoveAccount(ctx context.Context, accountID string) error
	// SetForward has the account's mail sent on to f.To, addresses outside
	// the server's own domains, keeping a copy in the mailbox when f.Keep; no
	// address turns forwarding off, which is no error when it was off. Mail
	// the server marks as spam is not sent on, and neither is a mail server's
	// own report. On a disabled account it is set and begins once the account
	// is enabled. When a message cannot be sent on, the mailbox gets such a
	// report, with a copy kept and without. Forwarding set by other means
	// (a script the account's owner wrote) is never replaced: a Refusal.
	// More addresses than the server sends to is ErrTooManyForwards.
	SetForward(ctx context.Context, accountID string, f Forward) error
	// Forward answers how the account forwards.
	Forward(ctx context.Context, accountID string) (ForwardState, error)
	// RenewForward has forwarding that an earlier AutoPanel set do what
	// SetForward's does now: to the same addresses, a copy kept or not as it
	// was, and paused when the account is disabled at that moment, as SetDisabled
	// pauses it; with goesOn it is not paused, whether disabled or not. It reports whether there was anything to do. What is off, or
	// is not AutoPanel's on an enabled account, is left as it is, and so is
	// whether the account is disabled.
	RenewForward(ctx context.Context, accountID string, goesOn bool) (bool, error)
	// Queue sums what waits to leave the server: at most limit messages are
	// counted (MaxQueue when limit is 0 or more than it).
	Queue(ctx context.Context, limit int) (Queue, error)

	// AppPasswords are an account's app passwords, never their secrets.
	AppPasswords(ctx context.Context, accountID string) ([]AppPassword, error)
	// AddAppPassword makes an app password for a device, signing in until
	// expires, and answers its secret: the server generates it, and gives it
	// this once. The provider neither keeps nor logs the secret. The account
	// may hold at least room app passwords: a provider raises a lower limit.
	AddAppPassword(ctx context.Context, accountID, device string, expires time.Time, room int) (AppPassword, string, error)
	// AddScopedAppPassword is AddAppPassword for one that AutoPanel uses
	// itself: it may do what scope allows and nothing else the account may,
	// from scope's network alone. A server that cannot hold it to all of
	// that, and to its end, refuses.
	AddScopedAppPassword(ctx context.Context, accountID, name string, scope Scope, expires time.Time, room int) (AppPassword, string, error)
	// KeepAppPassword clears an app password's expiry. A server may bring an
	// expired one back this way: the caller never keeps one that expired.
	KeepAppPassword(ctx context.Context, accountID, id string) error
	RevokeAppPassword(ctx context.Context, accountID, id string) error

	// DKIMKeys are every DKIM key the server holds.
	DKIMKeys(ctx context.Context) ([]DKIMKey, error)
	// AddDKIMKey gives the server a private key (PEM, PKCS #8) for a
	// domain's selector, pending: it signs nothing until made active. The
	// key's public half, in the TXT record Records answers for it, is the
	// base64 of its DER.
	AddDKIMKey(ctx context.Context, domainID, selector string, alg DKIMAlg, privatePEM string) (string, error)
	SetDKIMStage(ctx context.Context, id string, s DKIMStage) error
	RemoveDKIMKey(ctx context.Context, id string) error

	// Certificates are the TLS certificates the server holds.
	Certificates(ctx context.Context) ([]Certificate, error)
	// ServeCertificate hands the server a certificate (replacing id, or new
	// when id is ""), and has it served. It answers whether the server must
	// restart before it serves it.
	ServeCertificate(ctx context.Context, id, chainPEM, keyPEM string) (restart bool, err error)

	// HoldSender has the server refuse a message of somebody who is signed in
	// unless its From header names one address, and that is the one it is sent
	// from, by whichever way they send. Mail from other servers is not judged
	// by it. The server goes on running. Where its administrator has a rule of
	// their own, that is left: ErrSenderRule. SenderHeld reports whether the
	// server runs by it.
	HoldSender(ctx context.Context) error
	SenderHeld(ctx context.Context) (bool, error)
	// Tune gives the running server AutoPanel's settings for how much it does
	// at once, so that it stays within its definition's memory. They hold from
	// its next start. Tuned reports whether it has them.
	Tune(ctx context.Context) error
	Tuned(ctx context.Context) (bool, error)
}

// Product is a mail server as AutoPanel runs it: its stack definition, what
// it needs of the host, its first start, and the client to manage it with.
type Product interface {
	// Name is the server's name, for status and messages: "Stalwart".
	Name() string
	// Service is the name of the stack's one service: its container is the
	// stack's name, a hyphen, and this.
	Service() string
	// Compose is the mail stack's definition, its image pinned by digest:
	// each of mail's ports published on its loopback port, and the
	// management API on its own.
	Compose(s Stack) []byte
	// Image is the image Compose pins, by its digest, and Version the
	// server's version in it, for people.
	Image() string
	Version() string
	// Moves are the images a stack may be moved from to Image, each with its
	// version: the moves that were tried with stored mail, and no other.
	Moves() map[string]string
	// Memory is how many bytes Compose lets the server hold, and how many it
	// did in the definition Stack.Earlier asks for.
	Memory() (now, earlier int64)
	// TuneFile is the file, in the stack's folder, of the settings the server
	// reads at its start and that Server.Tune does not reach. TuneStart is
	// its content with AutoPanel's settings for memory, and everything else as
	// it was; known is false for a content AutoPanel does not know, which is
	// left alone. What it answers, given to it again, stays the same.
	TuneFile() string
	TuneStart(content []byte) (tuned []byte, known bool)
	// CPU is nil when a processor of arch with these /proc/cpuinfo flags runs
	// the server.
	CPU(arch string, flags map[string]bool) error
	// FirstCredential is the one-time credential a first start prints, if
	// line is the one holding it.
	FirstCredential(line string) (string, bool)
	// Mask is the server's log lines with any secret in them hidden.
	Mask(lines []string) []string
	// Bootstrap takes a freshly started server to one AutoPanel manages:
	// through env it reads the first start's credential, restarts the stack,
	// and seals what it must keep, the API key (SealedAPIKey) above all. It is
	// safe to run again after any failure: each step checks what the one
	// before left in env's sealed values. Values that are another server's, one
	// that is gone, do not stop it.
	Bootstrap(ctx context.Context, env Env) error
	// Sealed are the names of all that Bootstrap seals. They go when the
	// server's data goes: kept, they would be taken for the next server's.
	Sealed() []string
	// Client is the server's API at base, signing in with the sealed API key.
	// apiKey is called for every request and its answer is never kept: the
	// key is sealed, and a vault locked later must stop the client.
	Client(base string, apiKey func(ctx context.Context) (string, error)) Server
}

// SealedAPIKey is the sealed value Bootstrap must leave: the key Client signs
// in with.
const SealedAPIKey = "apikey"

// Repairer is a Product that can give AutoPanel its way back into the server
// when the API key, or the administrator too, no longer signs in
// (docs/decisions/mail.md#repairing-access). Nothing of mail's data is
// touched: no account, domain or message.
type Repairer interface {
	// AdminSignsIn is nil when the administrator Bootstrap sealed signs in;
	// ErrUnauthorized when the server refuses it, ErrNoSecret when none is
	// sealed, and any other error when the server cannot be asked.
	AdminSignsIn(ctx context.Context, env Env) error
	// NewAPIKey makes a new API key with the sealed administrator, seals it
	// as SealedAPIKey, checks that it signs in, and only then destroys the
	// older keys AutoPanel made. Keys someone else made are kept, and named.
	NewAPIKey(ctx context.Context, env Env, at time.Time) (KeyRepair, error)
	// RecoveryCredential is a new recovery administrator's value, for the
	// sealed reference Stack.Recovery names.
	RecoveryCredential() ([]byte, error)
	// ResetAdmin signs in as the recovery administrator (the value
	// RecoveryCredential made, which the server now runs with), finds the
	// server's one administrator, gives it a new secret and seals it. None,
	// or more than one, is refused.
	ResetAdmin(ctx context.Context, env Env, recovery []byte) error
	// RecoverySignsIn is nil while the recovery administrator still signs in,
	// and ErrUnauthorized once the server no longer has it.
	RecoverySignsIn(ctx context.Context, base string, recovery []byte) error
}

// KeyRepair is what a new API key replaced.
type KeyRepair struct {
	Destroyed int      // older keys AutoPanel made
	Kept      []string // keys someone else made, by their description
}

// Env is what a Bootstrap may use of AutoPanel.
type Env interface {
	// Base is the management API's URL.
	Base() string
	// Settings are the setup's answers.
	Settings() Settings
	// FirstCredential is the one-time credential the stack's current start
	// printed (read from its journal through Product.FirstCredential);
	// ErrNoCredential when it printed none. Any other error is that the
	// journal could not be read.
	FirstCredential(ctx context.Context) (string, error)
	// Restart restarts the stack and waits until it is up again.
	Restart(ctx context.Context) error
	// Forwarder is the address prefix forwarded connections arrive from: the
	// one to trust for PROXY headers.
	Forwarder(ctx context.Context) (string, error)
	// Sealed reads a sealed value of the server's; ErrNoSecret when none.
	Sealed(ctx context.Context, name string) ([]byte, error)
	// Seal keeps a value sealed under AutoPanel's master key.
	Seal(ctx context.Context, name string, value []byte) error
}

// Settings are a setup's answers.
type Settings struct {
	Host        string // the mail host: mail.example.com
	FirstDomain string
}

// Stack is what a product's definition is written for: the stack's name
// (its network's and its containers' prefix), mail's ports, and the loopback
// port of the management API.
type Stack struct {
	Name   string
	Ports  []PortMap
	Manage int
	// Recovery, when set, is a sealed reference ("${sealed:stack/mail/recovery}")
	// to give the server as its recovery administrator, for the one start a
	// repair needs (Repairer). The definition holds the reference, never the
	// value.
	Recovery string
	// Image is the image to run in place of the product's own: what a stack
	// runs that has not been moved yet. "" for the product's.
	Image string
	// Earlier asks for the definition as AutoPanel wrote it before it gave the
	// server more memory: what a stack runs that was not given it yet.
	Earlier bool
}

// PortMap is one of mail's ports: its name (smtp, submissions, submission,
// imaps) and the loopback port the gate forwards it to.
type PortMap struct {
	Name     string
	Loopback int
}

// Domain is a mail domain.
type Domain struct {
	ID   string
	Name string
}

// Record is a DNS record. Value is the record's value as it is published: for
// MX and SRV the priority is inside it; there is no TTL, which is AutoPanel's
// to set.
type Record struct {
	Type  string `json:"type"`  // MX, TXT, CNAME, SRV, TLSA, A, AAAA
	Name  string `json:"name"`  // "example.com", "ap202611e._domainkey.example.com"
	Value string `json:"value"` // as it is published
}

// Account is a user account.
type Account struct {
	ID       string
	Local    string // the address's local part
	DomainID string
	Address  string
	Quota    int64   // bytes; 0 for none
	Used     int64   // bytes; -1 when the server does not account for it
	Aliases  []Alias // the enabled ones
	Admin    bool    // the server's administrator, AutoPanel's way in: not a mailbox
	Disabled bool    // it signs nothing in: no app password, no password
}

// Queue is the outgoing queue, summed.
type Queue struct {
	Waiting int       // messages waiting to go out, of those counted
	More    bool      // there are more than were counted
	Failing int       // of those, messages a recipient's last attempt failed for
	Oldest  time.Time // when the oldest waiting message was queued; zero when none
	// Sample are the failing ones, oldest first, at most MaxQueueSample.
	Sample []QueuedMessage
}

// QueuedMessage is one message that is failing to leave.
type QueuedMessage struct {
	From     string    // the envelope sender
	To       string    // a recipient it is failing for: the first by name
	Others   int       // how many more of its recipients are failing
	Since    time.Time // when it was queued
	Attempts int
	Next     time.Time // the next attempt; zero when none is due
	Why      string    // the reason as the server has it: printable, at most MaxQueueWhy bytes
}

// The queue's bounds.
const (
	MaxQueue       = 200
	MaxQueueSample = 20
	MaxQueueWhy    = 160
)

// Forward is where an account's mail is sent on to.
type Forward struct {
	To   []string // addresses outside the server's domains; none: not forwarded
	Keep bool     // a copy stays in the mailbox
}

// ForwardState is how an account forwards.
type ForwardState struct {
	Forward
	// Other: forwarding is not AutoPanel's to read or set, because the
	// account has a script of its own in the server.
	Other bool
	// Paused: it is set, or the account has a script of its own, and nothing is
	// sent on while the account is disabled.
	Paused bool
	// Max is how many addresses the server sends one message on to.
	Max int
}

// MaxForwards is the most addresses AutoPanel forwards one account's mail
// to, whatever the server allows.
const MaxForwards = 5

// Alias is another address of an account's.
type Alias struct {
	Local    string
	DomainID string
}

// NewAccount is an account to make.
type NewAccount struct {
	Local        string
	DomainID     string
	Quota        int64 // bytes
	AppPasswords int   // room for at least this many app passwords
}

// AppPassword is one of an account's app passwords, without its secret.
type AppPassword struct {
	ID        string
	Device    string
	CreatedAt time.Time
	ExpiresAt *time.Time // nil: it never expires
	// Scoped: the server holds it to less than its account may do, and to a
	// network: one AddScopedAppPassword made. AddAppPassword's never is.
	Scoped bool
}

// Use is what an app password of AutoPanel's own is for. The provider knows
// what its server calls each thing the use needs.
type Use string

// UseWebmail reads and sends as the account, for the mail page: its folders
// and messages, drafts, moving, marking and deleting, attachments, and
// sending under the account's own addresses. It signs in to no mail app's
// protocol (IMAP, SMTP), changes nothing of the account or its settings, and
// makes no other app password.
const UseWebmail Use = "webmail"

// Scope is what an app password of AutoPanel's own is held to.
type Scope struct {
	Use  Use
	From string // the one network it is taken from, CIDR
}

// Valid is an error for a scope that would hold an app password to nothing:
// left out, a server would take it for "whatever the account may".
func (s Scope) Valid() error {
	if s.Use != UseWebmail {
		return fmt.Errorf("mail: an app password has no use named %q", string(s.Use))
	}
	if _, err := netip.ParsePrefix(s.From); err != nil {
		return fmt.Errorf("mail: an app password's scope names a network: %w", err)
	}
	return nil
}

// DKIMAlg is a DKIM key's algorithm.
type DKIMAlg string

const (
	Ed25519 DKIMAlg = "ed25519"
	RSA     DKIMAlg = "rsa"
)

// DKIMStage is where a key is in its life.
type DKIMStage string

const (
	Pending  DKIMStage = "pending"  // held, not signing; its record may be published
	Active   DKIMStage = "active"   // signs
	Retiring DKIMStage = "retiring" // no longer signs; its record stays published
	Retired  DKIMStage = "retired"
)

// DKIMKey is a DKIM key the server holds.
type DKIMKey struct {
	ID       string
	DomainID string
	Selector string
	Alg      DKIMAlg
	Stage    DKIMStage
}

// Certificate is a TLS certificate the server holds.
type Certificate struct {
	ID       string
	SANs     map[string]bool
	NotAfter time.Time
}

// The errors a Server answers with, besides its transport's. An SDK maps its
// server's refusals onto them, keeping the server's words as the detail.
var (
	// ErrRefused is a change the server refused: Refusal says why.
	ErrRefused = errors.New("the mail server refused")
	// ErrNoAccount is an id the server holds no account of.
	ErrNoAccount = errors.New("the mail server has no such account")
	// ErrOverLimit is an app password beyond what the account may hold.
	ErrOverLimit = errors.New("the account holds as many app passwords as it may")
	// ErrTooManyForwards is more forwarding addresses than the server sends
	// one message on to.
	ErrTooManyForwards = errors.New("the mail server forwards a message to fewer addresses than that")
	// ErrUnauthorized is a credential the server refused.
	ErrUnauthorized = errors.New("the mail server refused AutoPanel's credential")
	// ErrSenderRule is a rule of the administrator's own where HoldSender's
	// would be.
	ErrSenderRule = errors.New("the mail server has a rule of its administrator's own for the messages it takes in")
	// ErrNoSecret is a sealed value that is not there (Env.Sealed).
	ErrNoSecret = errors.New("no such sealed value")
	// ErrNoCredential is a start that printed no one-time credential
	// (Env.FirstCredential).
	ErrNoCredential = errors.New("the mail server printed no one-time credential")
)

// Refusal is ErrRefused with the server's words.
type Refusal struct {
	Why string
}

func (r *Refusal) Error() string { return ErrRefused.Error() + ": " + r.Why }
func (r *Refusal) Unwrap() error { return ErrRefused }
