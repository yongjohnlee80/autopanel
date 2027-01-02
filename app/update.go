package app

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/internal/module"
	relnotice "github.com/yongjohnlee80/autopanel/internal/notice" // the package's own notice is a severity (checks.go)
)

// noticeBase is where the newest release's notice is. It is compiled in: a
// notice cannot move it. A variable so that no test asks the project's host.
var noticeBase = "https://github.com/yongjohnlee80/autopanel/releases/latest/download/"

// How the notice is asked for.
const (
	// noticeEvery is how long an answer is good for, and noticeLook how often
	// the core looks whether it is due. A fetch nobody answered is tried
	// again at the next look.
	noticeEvery = 24 * time.Hour
	noticeLook  = time.Hour
	noticeWait  = 15 * time.Second // for the two files together
	sigMax      = 1 << 10

	updateSince = 17 // the protocol these verbs arrived in
)

// noticeHosts are the hosts a release's file is read from: GitHub, and where
// it sends a download.
var noticeHosts = []string{"github.com", "release-assets.githubusercontent.com"}

// The settings the notice is kept under. Only updateCheckSetting is a
// person's choice, and is audited.
const (
	updateCheckSetting = "update.check"      // "off", or anything else: on
	noticeSetting      = "update.notice"     // the held notice, as fetched
	checkedSetting     = "update.checked_at" // the last fetch that was answered
)

// Why the last fetch brought nothing that is believed. The panel has a
// sentence for each.
const (
	noticeUnreachable = "unreachable" // no answer, or none within noticeWait
	noticeNone        = "none"        // the newest release has no notice
	noticeUnsigned    = "unsigned"    // no known key signed it
	noticeMalformed   = "malformed"   // signed, and no notice
	noticeNoKey       = "no_key"      // this build can believe none
)

var errUpdateOff = errors.New("app: the update check is off")

// Update is sys.update.get's answer.
type Update struct {
	Running   string `json:"running"`         // this build
	Newest    string `json:"newest"`          // the held notice's version; "" when none was ever held
	Newer     bool   `json:"newer"`           // newest is a later version than running
	Published int64  `json:"published"`       // the held notice's date; 0 when none is held
	CheckedAt int64  `json:"checked_at"`      // the last fetch that was answered, whatever it brought; 0 when none was
	Error     string `json:"error,omitempty"` // why the last fetch brought nothing that is believed
	Check     bool   `json:"check"`           // the daily check is on
	// Mail is the mail server beside what this AutoPanel has for it; nil when
	// mail is not set up.
	Mail *mail.Standing `json:"mail,omitempty"`
}

// UpdateSet is sys.update.set's param.
type UpdateSet struct {
	Check bool `json:"check"`
}

// News is sys.news's answer: the held notice's items, newest first. Held is
// false when no notice was ever held.
type News struct {
	Held  bool             `json:"held"`
	Items []relnotice.Item `json:"items"`
}

// heldNotice is the notice as it is kept: the bytes and the signature as they
// were fetched, so that they are verified again when they are read back.
type heldNotice struct {
	Raw []byte `json:"raw"`
	Sig []byte `json:"sig"`
}

// updateStore is what the check keeps between two starts.
type updateStore interface {
	Setting(ctx context.Context, key string) (string, bool, error)
	PutSetting(ctx context.Context, key, value string) error
	Keep(ctx context.Context, notes ...[2]string) error
}

// updates knows the newest release: the last notice whose signature held.
//
// Decision: docs/decisions/updates.md#a-host-asks-once-a-day-and-says-nothing-of-itself
type updates struct {
	st     updateStore
	log    *slog.Logger
	keys   []ed25519.PublicKey
	base   string
	client *http.Client
	now    func() time.Time
	wake   chan struct{}                                 // the check was turned on
	mail   func(context.Context) (*mail.Standing, error) // nil in a test that has none

	fetching sync.Mutex // one fetch at a time; taken before mu

	mu      sync.Mutex
	held    relnotice.Notice
	has     bool
	checked int64
	failed  string
	stop    context.CancelCauseFunc // ends the fetch that runs; nil when none does
}

// newUpdates reads what an earlier run kept. A kept notice no key signed is
// not believed, however it came to be in the store.
func newUpdates(ctx context.Context, st updateStore, log *slog.Logger) (*updates, error) {
	return loadUpdates(ctx, &updates{st: st, log: log, keys: relnotice.Keys(), base: noticeBase, client: noticeClient(noticeHosts), now: time.Now})
}

func loadUpdates(ctx context.Context, u *updates) (*updates, error) {
	u.wake = make(chan struct{}, 1)
	at, _, err := u.st.Setting(ctx, checkedSetting)
	if err != nil {
		return nil, err
	}
	u.checked, _ = strconv.ParseInt(at, 10, 64) // unreadable: never checked
	kept, ok, err := u.st.Setting(ctx, noticeSetting)
	if err != nil || !ok {
		return u, err
	}
	var h heldNotice
	n, verr := relnotice.Notice{}, json.Unmarshal([]byte(kept), &h)
	if verr == nil {
		n, verr = relnotice.Verify(h.Raw, h.Sig, u.keys)
	}
	if verr != nil {
		u.log.Warn("updates: the notice kept in the store is not believed", "err", verr)
		u.checked = 0 // so a good one is asked for at once
		return u, nil
	}
	u.held, u.has = n, true
	return u, nil
}

// noticeClient follows a redirect only over HTTPS and only to hosts. Its
// connections are its own: closing them after a fetch closes no other's.
func noticeClient(hosts []string) *http.Client {
	return &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone(), CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("too many redirects")
		}
		if !mayFetch(r.URL, hosts) {
			return fmt.Errorf("a redirect to %s is not followed", r.URL.Host)
		}
		return nil
	}}
}

func mayFetch(u *url.URL, hosts []string) bool {
	return u.Scheme == "https" && slices.Contains(hosts, u.Host)
}

// on reports whether the daily check is on: unless it was turned off.
func (u *updates) on(ctx context.Context) (bool, error) {
	v, _, err := u.st.Setting(ctx, updateCheckSetting)
	return v != "off", err
}

func (u *updates) get(ctx context.Context, _ struct{}) (Update, error) {
	on, err := u.on(ctx)
	if err != nil {
		return Update{}, err
	}
	var ms *mail.Standing
	if u.mail != nil {
		if ms, err = u.mail(ctx); err != nil { // what is known of a release is still answered
			u.log.Warn("updates: how the mail server stands was not read whole", "err", err)
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return Update{Running: Version, Newest: u.held.Version, Newer: u.has && relnotice.Newer(u.held.Version, Version),
		Published: u.held.Published, CheckedAt: u.checked, Error: u.failed, Check: on, Mail: ms}, nil
}

func (u *updates) check(ctx context.Context, _ struct{}) (Update, error) {
	if err := u.fetch(ctx); err != nil {
		return Update{}, err
	}
	return u.get(ctx, struct{}{})
}

func (u *updates) set(ctx context.Context, p UpdateSet) (Update, error) {
	v := "off"
	if p.Check {
		v = "on"
	}
	if err := u.st.PutSetting(ctx, updateCheckSetting, v); err != nil {
		return Update{}, err
	}
	if p.Check {
		select {
		case u.wake <- struct{}{}:
		default:
		}
	} else {
		// A fetch that read the setting before it was off is ended and waited
		// for: once this answers, nothing more leaves the host.
		u.mu.Lock()
		if u.stop != nil {
			u.stop(errUpdateOff)
		}
		u.mu.Unlock()
		u.fetching.Lock()
		u.fetching.Unlock() //nolint:staticcheck // its turn is all that is asked
	}
	return u.get(ctx, struct{}{})
}

func (u *updates) news(context.Context, struct{}) (News, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	items := u.held.News
	if items == nil {
		items = []relnotice.Item{}
	}
	return News{Held: u.has, Items: items}, nil
}

// Run asks once a day, until ctx ends: at once when the last answer is a day
// old, or when there never was one.
func (u *updates) Run(ctx context.Context) {
	t := time.NewTicker(noticeLook)
	defer t.Stop()
	for {
		if u.due() {
			if err := u.fetch(ctx); err != nil && !errors.Is(err, errUpdateOff) && ctx.Err() == nil {
				u.log.Error("updates: the check failed", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-u.wake:
		}
	}
}

// due reports whether the last answer is a day old. One from after now is
// too: the clock was put back.
func (u *updates) due() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	since := u.now().Sub(time.Unix(u.checked, 0))
	return since >= noticeEvery || since < 0
}

// fetch asks for the newest notice and holds it when it is believed and later
// than the one held. What it could not bring is in Update.Error; an error is
// the store's, or errUpdateOff.
func (u *updates) fetch(ctx context.Context) error {
	u.fetching.Lock()
	defer u.fetching.Unlock()
	// Before the setting is read: turned off after that, it finds this to end.
	asking, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	u.mu.Lock()
	u.stop = stop
	u.mu.Unlock()
	defer func() {
		u.mu.Lock()
		u.stop = nil
		u.mu.Unlock()
	}()
	switch on, err := u.on(ctx); { // read with the turn taken: off means nothing leaves the host
	case err != nil:
		return err
	case !on:
		return errUpdateOff
	}
	if len(u.keys) == 0 {
		u.mu.Lock()
		u.failed = noticeNoKey
		u.mu.Unlock()
		return nil
	}
	h, n, why, err := u.read(asking)
	if asking.Err() != nil {
		return context.Cause(asking) // the caller left, the core stops, or it was turned off: it says nothing of the notice
	}
	if why != "" {
		u.log.Warn("updates: the newest release's notice was not read", "why", why, "err", err)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.failed = why
	if why == noticeUnreachable {
		return nil
	}
	at := u.now().Unix()
	notes := [][2]string{{checkedSetting, strconv.FormatInt(at, 10)}}
	later := why == "" && (!u.has || n.After(u.held))
	if later {
		kept, err := json.Marshal(h)
		if err != nil {
			return err
		}
		notes = append(notes, [2]string{noticeSetting, string(kept)})
	}
	if err := u.st.Keep(ctx, notes...); err != nil {
		return err
	}
	u.checked = at
	if later {
		u.held, u.has = n, true
		u.log.Info("updates: a newer notice", "version", n.Version, "running", Version)
	}
	return nil
}

// read fetches the two files and verifies them. why is "" when n is believed.
func (u *updates) read(ctx context.Context) (h heldNotice, n relnotice.Notice, why string, err error) {
	ctx, cancel := context.WithTimeout(ctx, noticeWait)
	defer cancel()
	defer u.client.CloseIdleConnections()
	if h.Raw, why, err = u.file(ctx, relnotice.File, relnotice.MaxBytes); why != "" {
		return h, n, why, err
	}
	if h.Sig, why, err = u.file(ctx, relnotice.SigFile, sigMax); why != "" {
		return h, n, why, err
	}
	n, err = relnotice.Verify(h.Raw, h.Sig, u.keys)
	switch {
	case errors.Is(err, relnotice.ErrShape):
		why = noticeMalformed
	case err != nil:
		why = noticeUnsigned
	}
	return h, n, why, err
}

// file fetches one of the release's files, at most limit bytes of it.
func (u *updates) file(ctx context.Context, name string, limit int64) (b []byte, why string, err error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.base+name, nil)
	if err != nil {
		return nil, noticeUnreachable, err
	}
	r.Header.Set("User-Agent", "autopanel") // the same from every host
	res, err := u.client.Do(r)
	if err != nil {
		return nil, noticeUnreachable, err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return nil, noticeNone, fmt.Errorf("%s: %s", name, res.Status)
	case res.StatusCode != http.StatusOK:
		return nil, noticeUnreachable, fmt.Errorf("%s: %s", name, res.Status)
	}
	if b, err = io.ReadAll(io.LimitReader(res.Body, limit+1)); err != nil {
		return nil, noticeUnreachable, err
	}
	if int64(len(b)) > limit {
		return nil, noticeMalformed, fmt.Errorf("%s is longer than %d bytes", name, limit)
	}
	return b, "", nil
}

// updateVerbs are the verbs about a newer release. sys.status, which an API
// token may call, does not say whether a host is behind.
func (m *sysModule) updateVerbs() []module.Verb {
	u := m.updates
	if u == nil { // the list of contracts, and a core in a test
		u = &updates{}
	}
	const shape = "{running, newest, newer, published, checked_at, error?, check, mail?: {runs, pinned, offer, step?, unread?}}"
	return []module.Verb{
		module.Handle(module.Contract{Verb: "sys.update.get", Session: true, Area: "sys.admin", Since: updateSince, Result: shape,
			Doc: "The running version and the newest release known, from the last signed notice; when it was last asked for, and why that brought nothing (unreachable, none, unsigned, malformed or no_key). With mail set up, also the mail server that runs, the one this AutoPanel has, and what mail.update offers (version, memory or nothing); runs is empty when that cannot be told, and unread says that not even whether mail is set up could be read. Fetches nothing, and does not ask the mail server."}, u.get),
		module.Handle(module.Contract{Verb: "sys.update.check", Area: "sys.admin", Since: updateSince, Result: shape,
			Doc: "Asks for the newest release's notice now, then answers as sys.update.get does. Refused while the check is off."}, u.check),
		module.Handle(module.Contract{Verb: "sys.update.set", Area: "sys.admin", Since: updateSince, Param: "{check}", Result: shape, Mutates: true,
			Doc: "Turns the daily check for a newer release on or off. Off, nothing is fetched."}, u.set),
		module.Handle(module.Contract{Verb: "sys.news", Discloses: module.Plain, Since: updateSince, Result: "{held, items: [{kind, title, body, at}]}",
			Doc: "What the project says in the newest signed notice, newest first; held is false when none was ever read. An item is text: nothing in it is to be run, followed or read as markup."}, u.news),
	}
}
