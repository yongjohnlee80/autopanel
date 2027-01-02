// Package control is the control-plane host: msgpack-RPC on a private unix
// socket. The OS identifies the peer: a connection from a user the socket does
// not name is dropped at accept, and the directory holding the socket must be
// one no other user can write (R18). The core serves two such sockets: the
// control socket, for the CLI and the admin TUI, and the link socket, for the
// gate process alone.
package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yongjohnlee80/golib/msgpack"
	"github.com/yongjohnlee80/golib/server/rpc"
	"github.com/yongjohnlee80/golib/server/rpc/msgpackrpc"

	"github.com/yongjohnlee80/autopanel/core/audit"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/internal/peercred"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
)

// Server serves every module's verbs on the socket.
type Server struct {
	rpc  *rpc.Server
	path string
}

// InUse reports whether a running AutoPanel answers on the socket at path.
func InUse(path string) bool {
	c, err := net.Dial("unix", path)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// Access says who may connect to a socket.
type Access struct {
	// Peers are the users whose processes may connect. Empty means this
	// process's own user.
	Peers []int
	// Mode is the socket file's mode. Zero means 0600; a socket for another
	// user's process is 0660, in a directory only its group can enter.
	Mode os.FileMode
	// Concurrent bounds the calls one connection runs at once. Zero means
	// golib's default (8); a socket with a long-poll verb needs more.
	Concurrent int
	// Audit records each privileged verb: its attempt before it runs, and its
	// outcome after. A socket that offers a privileged verb must have one.
	Audit Auditor
	// Authorizer decides, on every call of a logged-in connection, whether its
	// principal may call the verb (docs/decisions/auth.md). A socket with a
	// verb that is neither Open nor reached by the gate alone must have one.
	Authorizer Authorizer
}

// Authorizer re-reads a session's principal on every call (a demotion, a
// disable, a revocation takes effect at the next one) and answers its name for
// the audit log, or why it may not call c: an error the socket's modules
// declare (forbidden, must change, expired).
type Authorizer interface {
	Authorize(ctx context.Context, principal string, since time.Time, c module.Contract) (actor string, err error)
}

// Auditor is where a privileged verb's record goes. AuditAttempt writes the
// entry and answers its id; AuditResult sets the outcome on it.
type Auditor interface {
	AuditAttempt(ctx context.Context, actor, action, subject string) (int64, error)
	AuditResult(ctx context.Context, id int64, outcome string) error
}

func (a Access) peers() []int {
	if len(a.Peers) == 0 {
		return []int{os.Getuid()}
	}
	return a.Peers
}

// Listen binds the socket at path for the peers acc names. Its directory must
// be one no other user can write (CheckDir); a socket left by a crashed run is
// replaced, a live one is refused.
func Listen(path string, log *slog.Logger, acc Access, mods ...module.Module) (*Server, error) {
	if err := peercred.CheckDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if InUse(path) {
		return nil, fmt.Errorf("control: %s is in use by a running AutoPanel", path)
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	mode := acc.Mode
	if mode == 0 {
		mode = 0o600
	}
	if err := os.Chmod(path, mode); err != nil {
		_ = ln.Close()
		return nil, err
	}
	refused := func(err error) { log.Warn("control: refused a connection", "socket", path, "err", err) }
	opts := []rpc.Option{
		rpc.WithListener(peercred.ListenerFor(ln, peercred.Allow(acc.peers()...), refused)),
		// The peer's user, from the kernel's record: what the audit log names;
		// and the login its process belongs to, for the firewall's guard.
		rpc.WithSessionAttach(func(nc net.Conn) any {
			p := peer{name: "local:" + strconv.Itoa(peercred.PeerUID(nc))}
			if pid, err := peercred.PeerPID(nc); err == nil {
				l := loginOf(pid)
				p.login = module.Login{Session: l.Session, From: l.Client, To: l.Server}
			}
			return p
		}),
	}
	if acc.Concurrent > 0 {
		opts = append(opts, rpc.MaxConcurrent(acc.Concurrent))
	}
	srv := rpc.New(msgpackrpc.New(msgpack.DefaultLimits()), opts...)
	seen := map[string]bool{}
	errs := allErrs(mods)
	for _, m := range mods {
		for _, v := range m.Verbs() {
			if seen[v.Verb] {
				_ = ln.Close()
				return nil, fmt.Errorf("control: verb %s is registered twice", v.Verb)
			}
			seen[v.Verb] = true
			if v.Privileged && acc.Audit == nil {
				_ = ln.Close()
				return nil, fmt.Errorf("control: %s is privileged, and the socket has no audit log", v.Verb)
			}
			if (v.Mutates || v.Privileged) && !v.Open && acc.Authorizer == nil {
				_ = ln.Close()
				return nil, fmt.Errorf("control: %s changes state, and the socket has no authorizer", v.Verb)
			}
			srv.Handle(v.Verb, handler(v, errs, log, acc))
		}
	}
	return &Server{rpc: srv, path: path}, nil
}

// peer is a connection's caller: its user, by the kernel's record, and the
// login its process belongs to.
type peer struct {
	name  string // "local:<uid>"
	login module.Login
}

// loginOf finds a process's login; a test gives its own.
var loginOf = sysinfo.LoginOf

// The session values a successful login sets: the principal ("user:7",
// "token:3"), its name for the audit log, and when it logged in. A login on a
// connection already logged in replaces all three (M4).
const (
	sessionUser  = "autopanel.user"
	sessionActor = "autopanel.actor"
	sessionSince = "autopanel.since"
)

// allErrs are every module's declared errors: a verb may answer an error its
// authorizer declares (forbidden, must change).
func allErrs(mods []module.Module) []module.PublicError {
	var out []module.PublicError
	for _, m := range mods {
		out = append(out, m.Errors()...)
	}
	return out
}

// handler adapts a verb to the wire. Every verb but an open one needs a
// logged-in connection; the caller is named for the audit log, by the user the
// kernel says is at the other end; a declared error crosses
// with its code and message, and any other error crosses as a bare internal
// error (R13), its detail kept in the log.
//
// A privileged verb leaves its record first: the entry is written before the
// verb runs, a verb whose entry can't be written is refused with nothing done,
// and the outcome is set on the entry afterwards, on failure too.
func handler(v module.Verb, errs []module.PublicError, log *slog.Logger, acc Access) rpc.Handler {
	aud := acc.Audit
	return func(ctx context.Context, req *rpc.Request) (any, error) {
		who, _ := req.Session.Attachment().(peer)
		local := who.name
		actor := local
		principal, _ := req.Session.Value(sessionUser).(string)
		switch {
		case principal != "":
			name, _ := req.Session.Value(sessionActor).(string)
			actor = name + " (" + local + ")"
		case !v.Open:
			return nil, &rpc.Error{Code: rpc.CodeAccessDenied, Message: "log in first (auth.login)"}
		}
		if principal != "" && !v.Open && acc.Authorizer != nil {
			since, _ := req.Session.Value(sessionSince).(time.Time)
			name, err := acc.Authorizer.Authorize(ctx, principal, since, v.Contract)
			if name != "" {
				actor = name + " (" + local + ")"
			}
			if err != nil {
				Refused(ctx, aud, actor, v, req.Params, err, errs) // a refusal is on record too
				if pe, ok := module.Public(err, errs); ok {
					return nil, &rpc.Error{Code: pe.Code, Message: pe.Message}
				}
				return nil, &rpc.Error{Code: rpc.CodeAccessDenied, Message: "log in again (auth.login)"}
			}
		}
		res, err := Invoke(module.WithLogin(module.WithPrincipal(audit.WithActor(ctx, actor), principal), who.login), v, errs, log, aud, actor, req.Params)
		if err == nil {
			if v.Login {
				if m, ok := res.(map[string]any); ok {
					p, _ := m["principal"].(string)
					u, _ := m["user"].(string)
					if p == "" && u != "" { // a module of the first kind: the user is its principal
						p = u
					}
					if p != "" {
						req.Session.SetValue(sessionUser, p)
						req.Session.SetValue(sessionActor, u)
						req.Session.SetValue(sessionSince, time.Now())
					}
				}
			}
			return res, nil
		}
		return nil, err
	}
}

// Refused records a call its caller's role did not allow: the attempt and why,
// as one entry. A socket with no auditor records nothing.
func Refused(ctx context.Context, aud Auditor, actor string, v module.Verb, params []any, err error, errs []module.PublicError) {
	if aud == nil {
		return
	}
	if id, aerr := aud.AuditAttempt(ctx, actor, v.Verb, named(v, params)); aerr == nil {
		_ = aud.AuditResult(context.WithoutCancel(ctx), id, outcome(err, errs))
	}
}

// Invoke runs v for a caller already admitted and authorised, as every surface
// must: a privileged verb's entry is written before it runs (and it does not
// run if that fails), its outcome is set on the entry afterwards, and a
// failure leaves as a declared error or nothing a caller can read. ctx carries
// the actor and the principal. The control socket and the HTTPS API both call
// it, so neither can run a verb another way.
func Invoke(ctx context.Context, v module.Verb, errs []module.PublicError, log *slog.Logger, aud Auditor, actor string, params []any) (any, error) {
	var attempt int64
	if v.Privileged {
		id, err := aud.AuditAttempt(ctx, actor, v.Verb, named(v, params))
		if err != nil {
			log.Error("control: a privileged verb's audit entry could not be written; nothing was done", "verb", v.Verb, "err", err)
			return nil, &rpc.Error{Code: rpc.CodeInternal, Message: "the audit log could not be written, so nothing was done"}
		}
		attempt = id
	}
	res, err := v.Call(ctx, params)
	if v.Privileged {
		// The caller may be gone by now: the outcome is recorded regardless.
		if aerr := aud.AuditResult(context.WithoutCancel(ctx), attempt, outcome(err, errs)); aerr != nil {
			log.Error("control: recording a privileged verb's outcome", "verb", v.Verb, "err", aerr)
		}
	}
	if err == nil {
		return res, nil
	}
	// A verb's own look at who calls, such as a token of one stack and another
	// stack, is a refusal like the role's: on the log, whatever the verb is. A
	// privileged one's is its entry's outcome already.
	if pe, ok := module.Public(err, errs); ok && !v.Privileged && pe.Name == forbidden {
		Refused(ctx, aud, actor, v, params, err, errs)
	}
	if errors.Is(err, module.ErrInvalidParams) {
		return nil, &rpc.Error{Code: rpc.CodeInvalidParams, Message: err.Error()}
	}
	if pe, ok := module.Public(err, errs); ok {
		msg := pe.Message
		var d module.Detailed
		if errors.As(err, &d) {
			msg += ": " + d.PublicDetail()
		}
		return nil, &rpc.Error{Code: pe.Code, Message: msg}
	}
	log.Error("control: verb failed", "verb", v.Verb, "err", err)
	return nil, err
}

// forbidden is the declared name of a caller who may not.
const forbidden = "auth.forbidden"

// named is what a call names, for its audit entry: nothing when the verb's
// param is a person's own data.
func named(v module.Verb, params []any) string {
	if v.Personal {
		return ""
	}
	return strings.TrimSpace(subject(params) + carried(v.Carries, params))
}

// carried is which of keys the call's param has, as " sets aliases, forward":
// the contract's own words, and nothing of what was sent.
func carried(keys []string, params []any) string {
	if len(params) == 0 {
		return ""
	}
	m, _ := params[0].(map[string]any)
	var has []string
	for _, k := range keys {
		if m[k] != nil {
			has = append(has, k)
		}
	}
	if len(has) == 0 {
		return ""
	}
	return " sets " + strings.Join(has, ", ")
}

// subject is what a privileged call names, for its audit entry: the "name" of
// its one param, with the "service", the folder an import copies "from" and
// the review it accepts when the call names them, the "user" a mailbox is
// given to, and an app password's device ("description") and "id", as the
// caller sent them. It is recorded before the verb
// has validated any of it, so each is quoted and cut short.
func subject(params []any) string {
	if len(params) == 0 {
		return ""
	}
	m, ok := params[0].(map[string]any)
	if !ok {
		return ""
	}
	out := ""
	// An allowlist: a key that holds a secret (mail's password) never reaches
	// the audit log.
	for _, k := range []string{"name", "service", "from", "accept", "host", "domain", "address", "user", "description", "id"} {
		if s, ok := m[k].(string); ok && s != "" {
			limit := 64
			if k == "from" {
				limit = 160 // a path is longer than a name
			}
			if len(s) > limit {
				s = s[:limit]
			}
			if out != "" {
				out += " "
			}
			out += k + " " + strconv.QuoteToASCII(s)
		}
	}
	return out
}

// outcome is a privileged verb's result as the audit log keeps it: "ok", the
// declared error's name, or "failed" for an error no module declared.
func outcome(err error, errs []module.PublicError) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, module.ErrInvalidParams):
		return "invalid params"
	}
	if pe, ok := module.Public(err, errs); ok {
		return pe.Name
	}
	return "failed"
}

// Run serves until ctx ends, then drains and removes the socket.
func (s *Server) Run(ctx context.Context) error {
	defer os.Remove(s.path)
	return s.rpc.Run(ctx)
}

// Client calls verbs on a running AutoPanel's socket.
type Client struct{ c *rpc.Client }

// Dial connects to the socket; it refuses a server run by a user other than
// servers name. With none named, the server must run as this process's user.
func Dial(ctx context.Context, path string, servers ...int) (*Client, error) {
	if len(servers) == 0 {
		servers = []int{os.Getuid()}
	}
	c, err := rpc.Dial(ctx, path, msgpackrpc.New(nil), rpc.ClientNetwork("unix"),
		rpc.WithConnDialer(peercred.DialFor(peercred.Allow(servers...))))
	if err != nil {
		return nil, err
	}
	return &Client{c: c}, nil
}

// Call calls verb with at most one param and decodes the result into out
// (nil to drop it).
func (c *Client) Call(ctx context.Context, verb string, param any, out any) error {
	var params []any
	if param != nil {
		w, err := module.Wire(param)
		if err != nil {
			return err
		}
		params = []any{w}
	}
	res, err := c.c.Call(ctx, verb, params...)
	if err != nil || out == nil {
		return err
	}
	return module.Decode(res, out)
}

// Done is closed when the connection has ended, by either side.
func (c *Client) Done() <-chan struct{} { return c.c.Done() }

// ServerPID is the process that opened the socket at path, by the kernel's
// record, when a user named by servers runs it (none named: this process's).
func ServerPID(ctx context.Context, path string, servers ...int) (int, error) {
	if len(servers) == 0 {
		servers = []int{os.Getuid()}
	}
	c, err := peercred.DialFor(peercred.Allow(servers...))(ctx, "unix", path)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return peercred.PeerPID(c)
}

// Close closes the connection.
func (c *Client) Close() error { return c.c.Close() }
