package ui

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/tui/decl/decltest"

	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

func updateSaid(f *fakeClient) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.updateAsks)
}

// TestUpdateSaysTheLineAndRunsNothing: System › Update… with a newer release
// known, then with none.
func TestUpdateSaysTheLineAndRunsNothing(t *testing.T) {
	f := newFakeClient()
	at := time.Date(2027, 1, 9, 4, 12, 0, 0, time.Local).Unix()
	f.update = UpdateInfo{Running: "v0.2.20", Newest: "v0.2.21", Newer: true, Published: at, CheckedAt: at, Check: true}
	h, s := openHost(t, f, 170, 56)
	signIn(t, s)
	s.WaitForText(t, "a newer release: System → Update…") // read at the sign-in

	run(t, h, h.openUpdate)
	for _, part := range []string{"This AutoPanel: v0.2.20", "A newer release: v0.2.21, published 2027-01-09", "Last asked: 2027-01-09 04:12",
		"run this line on the server", UpdateLine, "is tried before it is used", "Copy the line", "Ask now", "Turn the check off"} {
		s.WaitForText(t, part)
	}
	s.Keys(t, decltest.Rune('c'))
	s.WaitForText(t, "clipboard")
	s.Keys(t, decltest.Rune('t'))
	s.WaitForText(t, "The daily check is off")
	s.WaitForText(t, "Turn the check on")
	s.Keys(t, decltest.Rune('t'))
	gone(t, s, "The daily check is off")

	f.mu.Lock()
	f.update.Newest, f.update.Newer, f.update.Error = "v0.2.20", false, "unreachable"
	f.mu.Unlock()
	s.Keys(t, decltest.Rune('a'))
	s.WaitForText(t, "Nothing newer is released.")
	s.WaitForText(t, "no answer from GitHub")
	gone(t, s, "curl")
	gone(t, s, "Copy the line")
	gone(t, s, "a newer release: System")
	if got, want := updateSaid(f), []string{"get", "get", "set false", "set true", "check"}; !slices.Equal(got, want) {
		t.Errorf("the daemon was asked %v; want %v", got, want)
	}

	// Another language, with the dialog open.
	run(t, h, func() error { return h.setLanguage("ko_KR") })
	s.WaitForText(t, "더 새로운 릴리스가 없습니다")
	s.WaitForText(t, "GitHub이 응답하지 않았습니다")

	// A session's end takes it away.
	run(t, h, func() error { h.signOut("idle"); return nil })
	gone(t, s, "v0.2.20, 2027")
	if onLoop(h, func() bool { return h.upd.info != nil }) {
		t.Error("what the session read is kept after it")
	}
}

// TestEveryReasonOfAFailedCheckHasASentence: and a word this panel does not
// know says nothing false.
func TestEveryReasonOfAFailedCheckHasASentence(t *testing.T) {
	f := newFakeClient()
	h, s := openHost(t, f, 170, 56)
	signIn(t, s)
	s.WaitForText(t, "CA LE staging")
	for why, want := range map[string]string{"": "No release's notice has been read yet", "none": "has no notice", "unsigned": "was not signed by AutoPanel's project",
		"malformed": "could not be read", "no_key": "has no key to know a notice by", "a word of tomorrow": "No release's notice has been read yet"} {
		f.mu.Lock()
		f.update = UpdateInfo{Running: "v0.2.20", Check: true, Error: why}
		f.mu.Unlock()
		run(t, h, h.openUpdate)
		s.WaitForText(t, want)
		if strings.Contains(s.String(), "autopanel.notice") {
			t.Errorf("%q shows a message's name:\n%s", why, s)
		}
		run(t, h, func() error { return h.p.Call("updateDialog", "close") })
		gone(t, s, "This AutoPanel:")
	}
}

// TestOnlyAnAdminIsToldOfARelease: another role's panel does not ask, for the
// daemon would refuse it.
func TestOnlyAnAdminIsToldOfARelease(t *testing.T) {
	f := newFakeClient()
	f.update = UpdateInfo{Running: "v0.2.20", Newest: "v0.2.21", Newer: true, Check: true}
	h, s := openHost(t, f, 170, 56)
	signIn(t, s)
	s.WaitForText(t, "a newer release")
	n := len(updateSaid(f))
	run(t, h, func() error {
		h.me.Role, h.upd = auth.RoleOperator, updateState{}
		h.poll()
		return nil
	})
	gone(t, s, "a newer release")
	if got := updateSaid(f); len(got) != n {
		t.Errorf("an operator's panel asked %v", got[n:])
	}
}

// TestTheUpgradesLineIsTheReadmes: one line, said in two places.
func TestTheUpgradesLineIsTheReadmes(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\n"+UpdateLine+"\n") {
		t.Errorf("the README does not have %q as a line of its own", UpdateLine)
	}
}

// TestUpdateSaysHowTheMailServerStands: a line for each way it can stand, and
// a button only where there is something to review, which opens that review.
func TestUpdateSaysHowTheMailServerStands(t *testing.T) {
	f := newFakeClient()
	h, s := openHost(t, f, 170, 56)
	signIn(t, s)
	s.WaitForText(t, "CA LE staging")
	show := func(m *mail.Standing) {
		f.mu.Lock()
		f.update = UpdateInfo{Running: "v0.2.24", Check: true, Mail: m}
		f.mu.Unlock()
		run(t, h, h.openUpdate)
		s.WaitForText(t, "This AutoPanel: v0.2.24")
	}
	for _, tc := range []struct {
		stands  *mail.Standing
		want    string
		offered bool
	}{
		{nil, "No release's notice has been read yet", false},
		{&mail.Standing{Runs: "v1.4.0", Pinned: "v1.4.0"}, "The mail server: v1.4.0, the one this AutoPanel has.", false},
		{&mail.Standing{Pinned: "v1.4.0"}, "cannot tell which one runs", false},
		{&mail.Standing{Unread: true}, "Mail: its state could not be read.", false},
		{&mail.Standing{Runs: "v1.1.0", Pinned: "v1.4.0", Step: "copying"}, "is being changed: copying", false},
		{&mail.Standing{Runs: "v1.4.0", Pinned: "v1.4.0", Offer: "memory"}, "has more memory or settings for it", true},
		{&mail.Standing{Runs: "v1.1.0", Pinned: "v1.4.0", Offer: "version"}, "The mail server: v1.1.0. This AutoPanel has v1.4.0.", true},
	} {
		show(tc.stands)
		s.WaitForText(t, tc.want)
		if got := strings.Contains(s.String(), "Mail server…"); got != tc.offered {
			t.Errorf("%+v: the button is shown: %v\n%s", tc.stands, got, s)
		}
		if tc.stands == nil && strings.Contains(s.String(), "The mail server:") {
			t.Errorf("no mail is set up, and it is spoken of:\n%s", s)
		}
		if !tc.offered {
			run(t, h, func() error { return h.p.Call("updateDialog", "close") })
			gone(t, s, "This AutoPanel:")
		}
	}
	f.mu.Lock()
	f.mail.update = mail.UpdateState{Runs: "v1.1.0", Pinned: "v1.4.0", Available: true, Enough: true, Size: 3 << 30, Free: 40 << 30, Accept: "the-review", Plan: []string{"mail stops"}}
	f.mu.Unlock()
	run(t, h, h.updateMail)
	s.WaitForText(t, "1. mail stops")
	gone(t, s, "This AutoPanel:")
}

// TestAnOlderPollIsNotPutOverAPersonsCall: the poll read before the check was
// turned off, and is applied after.
func TestAnOlderPollIsNotPutOverAPersonsCall(t *testing.T) {
	f := newFakeClient()
	f.update = UpdateInfo{Running: "v0.2.24", Check: true}
	h, s := openHost(t, f, 170, 56)
	signIn(t, s)
	s.WaitForText(t, "CA LE staging")
	run(t, h, h.openUpdate)
	s.WaitForText(t, "Turn the check off")
	var began int
	run(t, h, func() error { began = h.upd.asked; return nil })
	run(t, h, h.updateToggle)
	s.WaitForText(t, "Turn the check on")
	old := UpdateInfo{Running: "v0.2.24", Newest: "v9.9.9", Newer: true, Check: true}
	run(t, h, func() error { h.updatePolled(began, old, nil); return nil })
	if onLoop(h, func() bool { return h.upd.info.Check || h.updateKnown() }) {
		t.Error("the older answer was put over the newer one")
	}
	run(t, h, func() error { h.updatePolled(h.upd.asked, old, nil); return nil })
	s.WaitForText(t, "A newer release: v9.9.9")
}
