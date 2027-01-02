package ui

import (
	"context"
	"errors"
	tuidecl "github.com/yongjohnlee80/golib/tui/decl"
	"time"

	"github.com/yongjohnlee80/golib/tui"

	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// SIGN-IN — the login dialog. The panel opens signed out and reads nothing
// until a panel user has logged in: the dialog is the first thing on screen.
//
// An answer closes the dialog while the daemon is asked; a refused answer (no
// user, or the service saying no) opens it again, the reason in its error
// line. One attempt runs at a time. Quitting it quits: a signed-out panel has
// nothing to show, and every verb but the login is refused.
//
// The passphrase is passed to the Client and kept nowhere here: no source
// holds it, and the field is emptied each time the dialog opens.

// defaultUser is the name the login starts with: the user --init makes.
const defaultUser = "root"

// promptLogin opens the login dialog. Posted: at the start the program's
// loop is not running yet, and after a refusal the handler that refused is
// still closing the dialog. Before it opens it asks whether the vault is
// locked, so the dialog can say so before anyone types (N3).
func (h *host) promptLogin() {
	h.p.Post(func() {
		var locked bool
		h.background(func(ctx context.Context) error {
			var err error
			locked, err = h.client.VaultLocked(ctx)
			return err
		}, func(err error) {
			_ = h.p.Set("App.loginVaultLocked", err == nil && locked)
			_ = h.p.Call("loginDialog", "open")
		})
	})
}

// refuseLogin opens the login again, saying why.
func (h *host) refuseLogin(why string) {
	_ = h.p.SetMany(map[string]any{"App.loginError": why, "App.loginErrorShown": true})
	h.promptLogin()
}

// login is App.login: the login dialog answered, by its button or by Enter in
// the code field. The dialog is closed while the daemon is asked: a close by
// the host answers nothing, so it never reads as Quit.
func (h *host) login(user, pass, code string) error {
	_ = h.p.Call("loginDialog", "close")
	if user == "" {
		user = defaultUser
	}
	_ = h.p.Set("App.lastUser", user)
	if h.signingIn {
		h.refuseLogin(h.tr("autopanel.notice.login.running"))
		return nil
	}
	h.signingIn, h.lost = true, false
	var me auth.Whoami
	h.background(func(ctx context.Context) error {
		if _, err := h.client.Login(ctx, user, pass, code); err != nil {
			return err
		}
		var err error
		me, err = h.client.Whoami(ctx)
		return err
	}, func(err error) {
		h.signingIn = false
		if err != nil {
			h.refuseLogin(h.trf("autopanel.notice.app.error", err.Error()))
			return
		}
		if h.lost { // signed in to a connection that is gone
			h.refuseLogin(h.tr("autopanel.notice.login.lost"))
			return
		}
		h.newSession(me.User)
		h.signedIn = true
		h.setMe(me)
		h.touch()
		if me.MustChange { // nothing else is allowed until it is done (M2)
			_ = h.changePassphrase()
			_ = h.p.SetMany(map[string]any{"App.secretError": h.tr("autopanel.notice.account.mustChange"), "App.secretErrorShown": true})
			return
		}
		_ = h.p.SetMany(map[string]any{"App.loginError": "", "App.loginErrorShown": false, "App.status": tui.Msg("autopanel.status.bar.loading")})
		h.say(h.trf("autopanel.notice.login.signedIn", user))
		h.loadPrefs()
		h.startPolling()
		h.loadMail() // the Mail menu's state, for Set up mail
		_ = h.panelLeft()
	})
	return nil
}

// loginDeclined is App.loginDeclined: the login's Quit, or Escape. The panel
// quits.
func (h *host) loginDeclined() error {
	h.p.Quit()
	return nil
}

// setMe puts who is logged in on screen: the menus a role cannot use are
// greyed out (the daemon refuses regardless).
func (h *host) setMe(me auth.Whoami) {
	h.me = me
	admin := me.Role == auth.RoleAdmin
	changes := admin || me.Role == auth.RoleOperator
	_ = h.p.SetMany(map[string]any{
		"App.isAdmin":    admin,
		"App.canChange":  changes,
		"App.canMail":    changes || me.Role == auth.RoleMail,
		"App.canReadAll": changes || me.Role == auth.RoleViewer,
	})
	h.renderCloudflare()
}

// idleAfter is how long the panel waits with no key from its person before
// it asks for the login again (D6). A variable so a test need not wait.
var idleAfter = 30 * time.Minute

// touch records a person's action: every command the screen sends is one; the
// panel's own five-second reads are not.
func (h *host) touch() { h.lastAction = time.Now() }

// checkIdle signs the panel out after idleAfter with no action, and when the
// daemon says the session has ended (12 hours at most).
func (h *host) checkIdle() {
	if h.signedIn && !h.lastAction.IsZero() && time.Since(h.lastAction) > idleAfter {
		h.signOut(h.tr("autopanel.notice.login.idle"))
	}
}

// endSession ends what the session leaves behind. Every answer still on its
// way is dropped (background). The dialogs and the panels close, and what they
// and the widgets were read into is as at the start (cleanSlate): the next
// person, or the same one in another role, begins at an empty main screen. A
// change the daemon has begun goes on there, and is in the audit log. The
// terminal's shells are this process's own and run on, hidden in the dock.
func (h *host) endSession() {
	h.session++
	h.busy, h.polling, h.pollAgain = false, false, false
	h.clearAppPassword() // off the clipboard too, if Copy put it there; not kept, it expires at the daemon
	h.confirmed, h.other, h.prompted, h.secreted, h.secretShort = nil, nil, nil, nil, ""
	for _, d := range sessionDialogs {
		_ = h.p.Call(d, "close")
	}
	for _, s := range panelSpecs {
		switch {
		case !h.panelOpen[s.key]:
		case s.key == "terminal":
			if !h.hidden(s.id) {
				_ = h.p.Call(s.id, "minimize")
			}
		default:
			_ = h.p.Call(s.id, "close")
		}
	}
	h.cleanSlate()
}

// sessionDialogs are the dialogs that show or ask for something of a session's:
// all but the login's own, the keys and About.
var sessionDialogs = []string{"routeDialog", "browseDialog", "siteThemeDialog", "reviewDialog", "planDialog", "promptDialog",
	"secretDialog", "totpDialog", "onceDialog", "appPasswordDialog", "dnsDialog", "updateDialog", "driveDevicesDialog", "confirmDialog"}

// cleanSlate puts what the panels and the widgets were read into back to its
// start. The lists are the models on screen, so they are emptied and kept.
func (h *host) cleanSlate() {
	mon, stk, fw, wid, brw := newMonitors(), newStacks(), newFirewallView(), newWidgets(), newBrowser()
	form, m, acct, sit := newRouteForm(), newMailPanes(), newAccountPanes(), newSitesState()
	fwd, tun, drv, thm := newForwardsState(), newTunnelsState(), newDrivesState(), newThemesState()
	mon.metrics, mon.audit, mon.logins, mon.ports, mon.certs, mon.memory = h.mon.metrics, h.mon.audit, h.mon.logins, h.mon.ports, h.mon.certs, h.mon.memory
	stk.model, stk.logs, stk.review = h.stk.model, h.stk.logs, h.stk.review
	fw.rules, fw.checks, fw.planM = h.fw.rules, h.fw.checks, h.fw.planM
	wid.network, wid.stacks, wid.domains, wid.hosts, wid.ports, wid.activity, wid.mailQueue =
		h.wid.network, h.wid.stacks, h.wid.domains, h.wid.hosts, h.wid.ports, h.wid.activity, h.wid.mailQueue
	// the counts go on, so an older answer stays older; where it opens is the process's
	brw.model, brw.start, brw.seq, brw.preview = h.brw.model, h.brw.start, h.brw.seq, h.brw.preview
	form.domains, form.ports = h.form.domains, h.form.ports
	m.domains, m.records, m.accounts, m.apps, m.server, m.dns = h.mail.domains, h.mail.records, h.mail.accounts, h.mail.apps, h.mail.server, h.mail.dns
	acct.users, acct.tokens = h.acct.users, h.acct.tokens
	sit.model, sit.docs, thm.model, thm.choices = h.sit.model, h.sit.docs, h.thm.model, h.thm.choices
	fwd.model, tun.model = h.fwd.model, h.tun.model
	drv.model, drv.devices, drv.seq = h.drv.model, h.drv.devices, h.drv.seq
	h.mon, h.stk, h.fw, h.wid, h.brw, h.form, h.mail, h.acct, h.sit, h.fwd, h.tun, h.drv, h.thm = mon, stk, fw, wid, brw, form, m, acct, sit, fwd, tun, drv, thm
	h.routes, h.domains, h.domainsRead, h.status = nil, nil, false, nil
	h.mailWidgetDue, h.mailAskedAt = false, time.Time{}
	h.upd = updateState{asked: h.upd.asked + 1} // nor does a poll of this session speak in the next

	vals := map[string]any{}
	for name, v := range h.sessionState() {
		if model, ok := v.(*tuidecl.ListModel); ok {
			model.Reset(nil)
			continue
		}
		vals[name] = v
	}
	_ = h.p.SetMany(vals)
	h.renderNews()       // it is no session's
	h.renderMailWidget() // its labels
}

// newSession begins user's session. An answer asked for in an earlier one is
// dropped when it comes (host.session), and what an earlier one read of mail
// is gone, from the screen too: the role may be another, under the same name.
// The Mail widget shown by itself goes back to the dock until this session is
// told that mail is set up. Shown or hidden by hand, it stays so for the same
// person signing in again.
func (h *host) newSession(user string) {
	h.endSession()
	h.olderSaid = false
	h.mailWidgetOffered = false
	h.mailWidgetByHand = h.mailWidgetByHand && user == h.me.User
	if !h.mailWidgetByHand && !h.hidden(mailWidgetID) && h.p.Call(mailWidgetID, "toggle") == nil {
		h.tidyRows()
		h.refreshDock()
	}
}

// signOut stops reading and asks for the login again; the next login
// replaces this connection's.
func (h *host) signOut(why string) {
	h.signedIn = false
	h.endSession()
	_ = h.p.SetMany(map[string]any{"App.loginError": why, "App.loginErrorShown": true})
	h.promptLogin()
}

// connectionEnded signs the panel out when the service has gone: the session was
// the connection's. What it showed leaves the screen, and the login waits for
// the service to be back (promptLogin asks it about the vault first).
func (h *host) connectionEnded() {
	h.lost = h.signingIn
	if h.signedIn {
		h.signOut(h.tr("autopanel.notice.login.lost"))
	}
}

// expired reports a daemon's answer that the login has ended.
func expired(err error) bool { return errors.Is(err, auth.ErrExpired) }
