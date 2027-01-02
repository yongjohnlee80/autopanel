package ui

import (
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	tuidecl "github.com/yongjohnlee80/golib/tui/decl"
	"github.com/yongjohnlee80/golib/tui/decl/decltest"

	"github.com/yongjohnlee80/autopanel/core/site"
)

// leftovers are the fields of a pane that hold something of a session: a list
// with rows, or any other field that is not empty. except are fields that are
// no session's.
func leftovers(pane any, except ...string) (left []string) {
	v := reflect.ValueOf(pane)
	for i := range v.NumField() {
		f, name := v.Field(i), v.Type().Field(i).Name
		if f.Type() == reflect.TypeFor[*tuidecl.ListModel]() {
			if n := (*tuidecl.ListModel)(f.UnsafePointer()).Len(); n > 0 {
				left = append(left, v.Type().Name()+"."+name)
			}
			continue
		}
		empty := f.IsZero() || (f.Kind() == reflect.Map || f.Kind() == reflect.Slice) && f.Len() == 0
		skip := false
		for _, e := range except {
			skip = skip || e == name
		}
		if !empty && !skip {
			left = append(left, v.Type().Name()+"."+name)
		}
	}
	return left
}

// sessionLeftovers are the leftovers of every pane, on the loop. The host's
// fields are walked, so a pane added later is looked at too.
func sessionLeftovers(h *host) (left []string) {
	v := reflect.ValueOf(h).Elem()
	for i := range v.NumField() {
		f, t := v.Field(i), v.Type().Field(i)
		if f.Type() == reflect.TypeFor[*tuidecl.ListModel]() && t.Name != "dock" && t.Name != "themes" {
			if (*tuidecl.ListModel)(f.UnsafePointer()).Len() > 0 {
				left = append(left, "host."+t.Name)
			}
		}
	}
	for _, pane := range []any{h.mon, h.stk, h.fw, h.wid, h.form, h.mail, h.acct, h.sit, h.thm, h.fwd, h.tun} {
		left = append(left, leftovers(pane)...)
	}
	left = append(left, leftovers(h.brw, "start", "seq", "preview")...)
	left = append(left, leftovers(h.drv, "seq")...)
	for name, held := range map[string]bool{"routes": len(h.routes) > 0, "domains": len(h.domains) > 0, "status": h.status != nil,
		"busy": h.busy, "confirmed": h.confirmed != nil, "prompted": h.prompted != nil, "secreted": h.secreted != nil, "appShown": h.appShown != nil} {
		if held {
			left = append(left, "host."+name)
		}
	}
	return left
}

// TestEveryPaneIsLookedAt: each struct of the host's that holds a list is one
// sessionLeftovers looks at, so that a panel added later is not forgotten.
func TestEveryPaneIsLookedAt(t *testing.T) {
	looked := map[string]bool{"monitors": true, "stacks": true, "firewallView": true, "widgets": true, "routeForm": true, "mailPanes": true,
		"accountPanes": true, "sitesState": true, "themesState": true, "forwardsState": true, "tunnelsState": true, "browser": true, "drivesState": true}
	for i := range reflect.TypeFor[host]().NumField() {
		f := reflect.TypeFor[host]().Field(i)
		if f.Type.Kind() != reflect.Struct {
			continue
		}
		for j := range f.Type.NumField() {
			if f.Type.Field(j).Type == reflect.TypeFor[*tuidecl.ListModel]() && !looked[f.Type.Name()] {
				t.Errorf("host.%s (%s) holds a list; clear it in cleanSlate, and look at it in sessionLeftovers", f.Name, f.Type.Name())
				break
			}
		}
	}
}

// TestASessionLeavesNothingBehind: the panels are opened and read, and the
// person is signed out. No list, no cached answer and no panel is left, under
// the login or for the next session, which reads anew.
func TestASessionLeavesNothingBehind(t *testing.T) {
	f := withMail()
	f.drives, f.driveDevs = withDrives().drives, withDrives().driveDevs
	f.site.themes = []site.Theme{{Name: "mine", Files: 5}}
	h, s := openHost(t, f, 160, 42)
	signIn(t, s)
	s.WaitForText(t, "42% of 4 CPUs")
	for _, open := range []func() error{h.openRoutes, h.openDomains, h.openForwards, h.openTunnels, h.openUsers, h.openTokens, h.openStacks,
		h.openFirewall, h.openChecks, h.openMailDomains, h.openMailAccounts, h.openMailServer, h.openSites, h.openSiteThemes, h.openDrives, func() error { h.loadDriveDevices("ana", false); return nil }} {
		run(t, h, open)
	}
	for _, m := range []string{"metrics", "audit", "logins", "ports", "certList", "memory"} {
		run(t, h, func() error { return h.openMonitor(m) })
	}
	s.WaitFor(t, "the panels read", func(string) bool {
		return onLoop(h, func() bool {
			return h.routesModel.Len() > 0 && h.mon.audit.Len() > 0 && h.mail.accounts.Len() > 0 && h.wid.activity.Len() > 0 && h.drv.model.Len() > 0 && h.thm.model.Len() > 0 && h.drv.devices.Len() > 0 && len(h.panelOpen) > 10
		})
	})
	if n := onLoop(h, func() int { return len(sessionLeftovers(h)) }); n < 20 {
		t.Fatalf("only %d fields hold something while signed in: the test proves little", n)
	}
	// The lists on screen are these models: each is emptied, and is still the
	// one the host fills.
	lists := func() map[string]*tuidecl.ListModel {
		m := map[string]*tuidecl.ListModel{}
		for name, v := range h.sessionState() {
			if model, ok := v.(*tuidecl.ListModel); ok {
				m[name] = model
			}
		}
		return m
	}
	before := onLoop(h, lists)
	run(t, h, func() error { h.signOut("idle"); return nil })
	run(t, h, func() error { return nil })
	after := onLoop(h, lists)
	if len(before) < 20 || len(after) != len(before) {
		t.Fatalf("%d lists, then %d", len(before), len(after))
	}
	for name, model := range before {
		if after[name] != model {
			t.Errorf("%s is another list than the one on screen", name)
		}
		if n := onLoop(h, model.Len); n > 0 {
			t.Errorf("%s has %d rows on screen", name, n)
		}
	}
	if left := onLoop(h, func() []string { return sessionLeftovers(h) }); len(left) > 0 {
		t.Errorf("left after the sign-out: %s", strings.Join(left, ", "))
	}
	if n := onLoop(h, func() int { return len(h.panelOpen) }); n > 0 {
		t.Errorf("%d panels are open after the sign-out", n)
	}
	signIn(t, s)
	s.WaitForText(t, "42% of 4 CPUs") // read anew
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity,Mail")
}

// TestNoDialogOutlivesItsSession: a secret on screen, a question and a form
// are closed by the sign-out, and what they would have run is gone.
func TestNoDialogOutlivesItsSession(t *testing.T) {
	for _, d := range sessionDialogs {
		t.Run(d, func(t *testing.T) {
			h, s := openHost(t, withMail(), 160, 42)
			signIn(t, s)
			waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity,Mail")
			ran := false
			run(t, h, func() error {
				h.confirmed = func() error { ran = true; return nil }
				_ = h.p.Set("App.appPwText", "the-secret")
				return h.p.Call(d, "open")
			})
			s.WaitFor(t, "the dialog", func(sc string) bool { return !strings.Contains(sc, "┌ Network") || strings.Count(sc, "├") > 0 })
			run(t, h, func() error { h.signOut("idle"); return nil })
			signIn(t, s)
			waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity,Mail")
			s.Keys(t, decltest.Rune('y'))
			run(t, h, func() error { return nil })
			if onLoop(h, func() bool { return ran || h.confirmed != nil }) || strings.Contains(s.String(), "the-secret") {
				t.Error("what the dialog held is there still")
			}
		})
	}
	// Every dialog Main.qml declares is on that list, but three that hold
	// nothing of a session's.
	for _, m := range regexp.MustCompile(`(?m)^\s+\w+ \{ id: (\w+Dialog) \}`).FindAllStringSubmatch(qmlSources(t)["qml/Main.qml"], -1) {
		if !slices.Contains(append([]string{"loginDialog", "keysDialog", "aboutDialog"}, sessionDialogs...), m[1]) {
			t.Errorf("%s is not closed at a sign-out", m[1])
		}
	}
}

// TestTheTerminalRunsOn: its shells are the process's, not a session's: the
// panel is hidden at a sign-out, not closed.
func TestTheTerminalRunsOn(t *testing.T) {
	h, s := openHost(t, newFakeClient(), 160, 42)
	signIn(t, s)
	run(t, h, h.toggleTerminal)
	s.WaitFor(t, "the terminal", func(string) bool { return onLoop(h, func() bool { return h.panelShown("terminal") }) })
	run(t, h, func() error { h.signOut("idle"); return nil })
	if !onLoop(h, func() bool { return h.panelOpen["terminal"] && h.hidden("terminalPanel") }) {
		t.Error("the terminal is closed, or is on the next session's screen")
	}
}

// TestACopiedAppPasswordLeavesTheClipboard: a sign-out empties the clipboard
// of an app password Copy put there, and leaves one it did not fill alone. The
// daemon is asked nothing: an app password not kept expires there.
func TestACopiedAppPasswordLeavesTheClipboard(t *testing.T) {
	for _, copied := range []bool{true, false} {
		h, s := openHost(t, withMail(), 160, 42)
		signIn(t, s)
		// The session begins just after its dialog closes, and begins clean.
		s.WaitFor(t, "the session", func(string) bool { return onLoop(h, func() bool { return h.signedIn && !h.polling }) })
		run(t, h, func() error {
			h.appShown = &shownAppPassword{address: "ana@example.com", id: "1", device: "phone", secret: "the-secret"}
			return h.p.Call("appPasswordDialog", "open")
		})
		// What the panel puts there arrives with a frame, a moment later.
		holds := func(want string) {
			t.Helper()
			s.WaitFor(t, "the clipboard to hold "+strconv.Quote(want), func(string) bool { return string(s.Backend.Clipboard()) == want })
		}
		if copied {
			run(t, h, h.appPasswordCopy)
			holds("the-secret")
		} else {
			run(t, h, func() error { h.p.App().CopyToClipboard("the person's own"); return nil })
			holds("the person's own")
		}
		run(t, h, func() error { h.signOut("idle"); return nil })
		s.WaitForText(t, "Sign in to AutoPanel") // the sign-out's frame, and with it what it did to the clipboard
		if copied {
			holds("")
		} else if got := string(s.Backend.Clipboard()); got != "the person's own" {
			t.Errorf("a sign-out took %q for what the person had copied", got)
		}
		if onLoop(h, func() bool { return h.appShown != nil }) {
			t.Error("the host still holds the app password")
		}
	}
}
