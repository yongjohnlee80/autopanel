package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/yongjohnlee80/autopanel/core/mail"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/host/webmail"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// THE MAIL PAGE'S QUESTION — whose mailbox a browser's request is for. The
// core checks the request as it checks every call of a session, and hands
// over the way in to that user's own mailbox and to no other: nothing in the
// question names one.
//
// Decision: docs/decisions/mail.md#the-mail-pages-process

// wayIn is mail's module as this asks it.
type wayIn interface {
	WayIn(ctx context.Context, userID int64) mail.BoxAnswer
}

// mailCore answers the mail page's process.
type mailCore struct {
	api  *apiModule
	mail wayIn
	log  *slog.Logger
}

var _ webmail.Core = mailCore{}

func (c mailCore) MailBox(ctx context.Context, q webmail.Ask) webmail.Answer {
	if _, _, ours := c.api.sentTo(hostgate.HostApp, q.Authority); !ours || !c.api.reachable(hostgate.HostApp, q.Client) {
		return webmail.Answer{Status: webmail.Forbidden}
	}
	s, u, err := c.api.resolve(ctx, q.Session, hostgate.HostApp)
	switch {
	case errors.Is(err, auth.ErrNoSession):
		return webmail.Answer{Status: webmail.Unauthorised}
	case err != nil:
		c.log.Warn("webmail: a session could not be read", "err", err)
		return webmail.Answer{Status: mail.WayUnavailable}
	}
	if q.Call && (!c.api.sameOrigin(hostgate.HostApp, q.Authority, q.Origin, q.FetchSite) || !c.api.sessions.CSRF(s, q.Session, q.CSRF)) {
		return webmail.Answer{Status: webmail.CrossOrigin}
	}
	if u.MustChange { // as a session's call: nothing but the passphrase's change first
		return webmail.Answer{Status: webmail.MustChange}
	}
	return c.mail.WayIn(ctx, u.ID)
}

// mailPage follows whether the mail page's process is to run. Mail's module
// says at each of its looks whether mail is up, and this wakes the keeper only
// when what is wanted has changed.
type mailPage struct {
	wanted func(ctx context.Context) (bool, error)
	keeper *keeper

	mu   sync.Mutex
	last *bool
}

func (p *mailPage) look(ctx context.Context) {
	on, err := p.wanted(ctx)
	if err != nil {
		return // the next look
	}
	p.mu.Lock()
	changed := p.last == nil || *p.last != on
	p.last = &on
	p.mu.Unlock()
	if changed {
		p.keeper.turned(ctx)
	}
}

// mailPageWanted reports whether the mail page's process is to run: once mail
// is set up, while the applications have a host.
func mailPageWanted(ctx context.Context, state func(context.Context) (mail.State, bool, error), api *apiModule) (bool, error) {
	if api.appHostOf(hostgate.HostApp) == "" {
		return false, nil
	}
	st, ok, err := state(ctx)
	return err == nil && ok && st.Bootstrapped != 0, err
}
