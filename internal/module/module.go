// Package module is how an AutoPanel feature offers verbs: a Module declares
// each verb's contract and handler, and every host (the control socket, the
// CLI's --contracts, later the panel's JSON API) is derived from the contract,
// so a verb is said once.
//
// Interim: a minimal form of AutoDoc's core/module, kept until golib ships the
// shared seam (ADR Q3, tracked by AutoPanel M1.8). Its shape follows AutoDoc's
// (Contract, Verb, Module, PublicError) so the move is mechanical.
package module

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
)

// Contract is a verb as every surface sees it. It is pure data.
type Contract struct {
	Verb   string `json:"verb"`             // "gate.route.add"
	Since  int64  `json:"since"`            // the protocol it arrived in
	Param  string `json:"param,omitempty"`  // the one param's shape, for people: "{host, path_prefix?, upstream}"; "" for none
	Result string `json:"result,omitempty"` // the result's shape, for people
	Doc    string `json:"doc"`
	// Public marks a verb the HTTPS API may serve to an API token. The default
	// is private: reachable only on the control socket.
	Public bool `json:"public,omitempty"`
	// Session marks a verb a browser session may call
	// (docs/decisions/auth.md#browser-sessions): on the admin host, and on the
	// members' app host only with App beside it. Public and Session are the two
	// public sets: a verb may be in either, or both. A verb in Session alone is
	// session-only: a token never reaches it.
	Session bool `json:"session,omitempty"`
	// App marks a session verb that the app host serves too, where every role
	// signs in. Without Session it means nothing, and the core refuses it.
	App bool `json:"app,omitempty"`
	// Fresh marks a session verb that a browser runs only for 15 minutes after
	// its person gave a code of their second factor in that session
	// (auth.session.fresh). It is the admin host's alone, and no token's: the
	// core refuses the mark on any other. The control socket asks nothing.
	Fresh bool `json:"fresh,omitempty"`
	// FreshFor narrows Fresh to the calls that carry one of these keys of the
	// param, whatever they hold: the rest of the verb asks for no code. An
	// entry "key=false" lets by a call that has true under the key: turning a
	// thing off asks for a code, and turning it on doesn't.
	FreshFor []string `json:"fresh_for,omitempty"`
	// MaxBody is the largest request body, in bytes, the API takes for the
	// verb; 0 is the API's default. Only a Public verb may set it.
	MaxBody int `json:"max_body,omitempty"`
	// Mutates marks a verb that changes state; its success is audited.
	Mutates bool `json:"mutates,omitempty"`
	// Personal marks a verb whose param names a person's own data (a file's
	// name): nothing of the param reaches the audit log, whoever reads it.
	Personal bool `json:"personal,omitempty"`
	// Carries are the keys of the param that the audit log notes the presence
	// of, and never their values: what a change that sets one thing or another
	// was about. Without it such a call is on record by its subject alone.
	Carries []string `json:"-"`
	// Open marks a verb callable before logging in: the login, and the link
	// socket's verbs, whose only caller is the gate process (it has no
	// passphrase; the kernel's record of its user is its identity).
	Open bool `json:"open,omitempty"`
	// Login marks the verb whose success authenticates the connection as the
	// user its result names ({"user": …}).
	Login bool `json:"login,omitempty"`
	// Privileged marks a verb that changes the host, not only the store: it
	// starts, stops or installs something. Its host writes the audit entry
	// before the verb runs, refuses the verb when the entry can't be written,
	// and records the outcome on the entry afterwards.
	Privileged bool `json:"privileged,omitempty"`
	// Right names what a caller must be allowed to do: "services.deploy". It is
	// data for now: root is the only user, and holds every right.
	Right string `json:"right,omitempty"`
	// Area is what a role is allowed by (docs/decisions/auth.md): "sys",
	// "sys.admin", "gate", "certs", "services", "mail", "mail.admin", "auth".
	// Empty: the verb's first word.
	Area string `json:"area,omitempty"`
	// Discloses says what the verb's answer may hold. The zero value is
	// Sensitive: a verb no one marked is kept from the read-only roles, so a
	// new verb fails closed.
	Discloses Disclosure `json:"discloses"`
}

// Disclosure is what a verb's answer may hold.
type Disclosure uint8

const (
	// Sensitive is secrets, the host's files, logs, people's data: the
	// default, for the admin and the operator only.
	Sensitive Disclosure = iota
	// Plain is state any role may read: lists, counts, states.
	Plain
)

// AreaOf is the contract's area: its own, or its verb's first word.
func (c Contract) AreaOf() string {
	if c.Area != "" {
		return c.Area
	}
	for i := 0; i < len(c.Verb); i++ {
		if c.Verb[i] == '.' {
			return c.Verb[:i]
		}
	}
	return c.Verb
}

// Verb is a Contract and its handler. A verb takes zero or one param, an object.
type Verb struct {
	Contract
	Call  func(ctx context.Context, params []any) (any, error)
	takes []string // the keys of its param, by Handle
}

// Takes reports whether the verb's param has a key of that name.
func (v Verb) Takes(key string) bool { return key != "" && slices.Contains(v.takes, key) }

// keysOf are the keys that a param of type t is decoded from, an embedded
// struct's among them.
func keysOf(t reflect.Type) []string {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case name == "-", !f.IsExported() && !f.Anonymous:
		case f.Anonymous && name == "":
			out = append(out, keysOf(f.Type)...)
		case name == "":
			out = append(out, f.Name)
		default:
			out = append(out, name)
		}
	}
	return out
}

// Module is a feature's verbs and the public errors they may answer.
type Module interface {
	Name() string
	Verbs() []Verb
	Errors() []PublicError
}

// PublicError is an error a client may see: the code is its identity on the
// wire, and the message is all of it that crosses. errors.Is decides.
type PublicError struct {
	Err     error  `json:"-"`
	Code    int64  `json:"code"`
	Name    string `json:"name"`
	Message string `json:"message"`
}

// Detailed is a declared error that says more than its fixed message: which
// option was refused, and why. What it adds must be safe to show a client: a
// name the module chose, or the caller's own input, bounded.
type Detailed interface {
	error
	PublicDetail() string
}

// ErrInvalidParams is a call whose params don't fit the verb's contract.
var ErrInvalidParams = errors.New("invalid params")

// Handle makes a Verb from a typed handler. P is decoded from the call's one
// param (or its zero value when the verb takes none); the result is returned
// as plain maps and slices, which every wire encodes.
func Handle[P, R any](c Contract, fn func(context.Context, P) (R, error)) Verb {
	return Verb{Contract: c, takes: keysOf(reflect.TypeFor[P]()), Call: func(ctx context.Context, params []any) (any, error) {
		var p P
		switch {
		case len(params) > 1:
			return nil, fmt.Errorf("%w: %s takes at most one param", ErrInvalidParams, c.Verb)
		case len(params) == 1 && params[0] != nil:
			if err := Decode(params[0], &p); err != nil {
				return nil, fmt.Errorf("%w: %s: %v", ErrInvalidParams, c.Verb, err)
			}
		}
		r, err := fn(ctx, p)
		if err != nil {
			return nil, err
		}
		return Wire(r)
	}}
}

// Carried is what a decoded param has under key, as Decode would read it. A
// key's case doesn't count there (encoding/json), so it doesn't here; and of
// several that are the same but for case, Decode keeps the last in order that
// isn't null. nil: the param has no such key, or null.
func Carried(param any, key string) any {
	m, _ := param.(map[string]any)
	var last string
	var has any
	for k, v := range m {
		if v != nil && k >= last && strings.EqualFold(k, key) {
			last, has = k, v
		}
	}
	return has
}

// freshOff ends an entry of FreshFor that is for a key set to false.
const freshOff = "=false"

// FreshKeys are the keys of the param that FreshFor names.
func (c Contract) FreshKeys() []string {
	out := make([]string, len(c.FreshFor))
	for i, k := range c.FreshFor {
		out[i] = strings.TrimSuffix(k, freshOff)
	}
	return out
}

// NeedsFresh reports whether a call of the verb with these params asks a
// browser for a fresh code.
func (c Contract) NeedsFresh(params []any) bool {
	if !c.Fresh || len(c.FreshFor) == 0 {
		return c.Fresh
	}
	for _, p := range params {
		for _, k := range c.FreshFor {
			key, off := strings.CutSuffix(k, freshOff)
			if v := Carried(p, key); v != nil && !(off && v == true) {
				return true
			}
		}
	}
	return false
}

// Decode fills p from a decoded wire value, refusing unknown fields.
func Decode(v any, p any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(p)
}

// Wire turns a result into plain maps, slices, strings, numbers and bools.
func Wire(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Public finds the public form of err among errs; ok is false for an error no
// module declared, which a host reports as an internal error without detail.
func Public(err error, errs []PublicError) (PublicError, bool) {
	for _, pe := range errs {
		if errors.Is(err, pe.Err) {
			return pe, true
		}
	}
	return PublicError{}, false
}

type principalKey struct{}

// WithPrincipal is ctx carrying the logged-in principal a verb runs for
// ("user:7", "token:3"): the control socket sets it, so a verb on one's own
// account knows whose.
func WithPrincipal(ctx context.Context, principal string) context.Context {
	return context.WithValue(ctx, principalKey{}, principal)
}

// Principal is the principal ctx carries, "" for none.
func Principal(ctx context.Context) string {
	p, _ := ctx.Value(principalKey{}).(string)
	return p
}

// Login is the login a control connection's process belongs to, as the
// kernel says: its audit session, and the address its SSH connection came
// from. The control socket finds it from the peer's process, never from what
// the caller sends; the firewall's lockout guard reads it.
type Login struct {
	Session string         // the audit session id; "" for a process no login made
	From    netip.AddrPort // the SSH client's address and port; zero when not over SSH
	To      netip.AddrPort // the address and port that SSH connection reached
}

type loginKey struct{}

// WithLogin is ctx carrying the caller's login.
func WithLogin(ctx context.Context, l Login) context.Context {
	return context.WithValue(ctx, loginKey{}, l)
}

// LoginOf is the login ctx carries; the zero Login (a console, no SSH) for none.
func LoginOf(ctx context.Context) Login {
	l, _ := ctx.Value(loginKey{}).(Login)
	return l
}
