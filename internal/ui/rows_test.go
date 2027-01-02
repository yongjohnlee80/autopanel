package ui

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yongjohnlee80/golib/tui"
	"github.com/yongjohnlee80/golib/tui/decl/decltest"

	"github.com/yongjohnlee80/autopanel/core/mail"
)

// titles are the main screen's frames, a line of the screen each: the titles
// in it, left to right, and the column each frame begins at.
func titles(screen string) (rows [][]string, cols [][]int) {
	for _, l := range strings.Split(screen, "\n") {
		if !strings.HasPrefix(l, "┌ ") {
			continue
		}
		var names []string
		var at []int
		r := []rune(l)
		for i := range r {
			if r[i] != '┌' {
				continue
			}
			name, _, _ := strings.Cut(string(r[i+1:]), "─")
			names, at = append(names, strings.TrimSpace(name)), append(at, i)
		}
		rows, cols = append(rows, names), append(cols, at)
	}
	return rows, cols
}

// waitRows waits until the main screen's rows are want, each a row's titles
// joined by commas.
func waitRows(t *testing.T, s *decltest.Screen, want ...string) {
	t.Helper()
	s.WaitFor(t, "the rows "+strings.Join(want, " / "), func(screen string) bool {
		rows, _ := titles(screen)
		got := make([]string, len(rows))
		for i, r := range rows {
			got[i] = strings.Join(r, ",")
		}
		return slices.Equal(got, want)
	})
}

// TestTheMainScreenIsThreeEvenRows: at each size of terminal the widgets stand
// in three rows, three of one width in the first two.
func TestTheMainScreenIsThreeEvenRows(t *testing.T) {
	for _, size := range [][2]int{{160, 42}, {120, 36}} {
		_, s := openHost(t, withStacks(), size[0], size[1])
		signIn(t, s)
		waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity")
		_, cols := titles(s.String())
		for _, c := range cols[:2] {
			for i, want := range []int{0, size[0] / 3, 2 * size[0] / 3} {
				if d := c[i] - want; d < -2 || d > 2 {
					t.Errorf("%d×%d: a tile begins at %v; want thirds", size[0], size[1], c)
				}
			}
		}
	}
}

// even fails unless the frames' beginnings are at even shares of size.
func even(t *testing.T, what string, at []int, size int) {
	t.Helper()
	for i, x := range at {
		if d := x - i*size/len(at); d < -2 || d > 2 {
			t.Errorf("%s: they begin at %v of %d; want even shares", what, at, size)
			return
		}
	}
}

// tops are the lines the rows begin at, the first at 0.
func tops(screen string) (at []int) {
	for i, l := range strings.Split(screen, "\n") {
		if strings.HasPrefix(l, "┌ ") {
			at = append(at, i-1)
		}
	}
	return at
}

// TestEveryWidgetHides: each widget of the main screen can be hidden and shown
// again, the ones beside it taking its place; a row with none shown leaves its
// height to the others; Reset the layout brings all back.
func TestEveryWidgetHides(t *testing.T) {
	h, s := openHost(t, withStacks(), 160, 42)
	signIn(t, s)
	first, last := "Host,Stacks,Certificates", "Activity"
	waitRows(t, s, first, "Network,Traffic,Ports", last)
	toggle := func(id string) {
		t.Helper()
		run(t, h, func() error { return h.toggleWidgetNamed(id) })
	}
	for _, w := range widgetSpecs {
		was := onLoop(h, func() bool { return h.hidden(w.id) })
		toggle(w.id)
		if now := onLoop(h, func() bool { return h.hidden(w.id) }); now == was {
			t.Errorf("%s did not change", w.id)
		}
		toggle(w.id)
	}
	waitRows(t, s, first, "Network,Traffic,Ports", last)

	toggle("certsWidget") // the last of its row
	waitRows(t, s, "Host,Stacks", "Network,Traffic,Ports", last)
	_, cols := titles(s.String())
	even(t, "two of the first row", cols[0], 160)
	toggle("certsWidget")
	toggle("networkWidget")
	toggle("portsWidget")
	waitRows(t, s, first, "Traffic", last)
	toggle("trafficWidget")
	waitRows(t, s, first, last)
	if !onLoop(h, func() bool { return h.hidden("rowTwo") }) {
		t.Error("a row with nothing shown keeps its height")
	}
	even(t, "two rows", tops(s.String()), 40)
	toggle("portsWidget")
	waitRows(t, s, first, "Ports", last)
	for _, id := range []string{"hostWidget", "stacksWidget", "certsWidget", "portsWidget", "activityWidget"} {
		toggle(id)
	}
	waitRows(t, s) // everything away
	run(t, h, h.resetLayout)
	waitRows(t, s, first, "Network,Traffic,Ports", last)
	even(t, "three rows", tops(s.String()), 40)
}

// TestResetNeedsItsMarks: the layout marks its widgets once, and what is left
// without them has none; one that does not is refused.
func TestResetNeedsItsMarks(t *testing.T) {
	src := []byte(qmlSources(t)["qml/Main.qml"])
	bare, err := withoutWidgets(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range widgetSpecs {
		if strings.Contains(string(bare), "id: "+w.id) {
			t.Errorf("%s is left", w.id)
		}
	}
	for _, p := range panelSpecs {
		if !strings.Contains(string(bare), "id: "+p.id) {
			t.Errorf("the panel %s went with the widgets", p.id)
		}
	}
	for _, bad := range []string{"", widgetsEnd + widgetsBegin, widgetsBegin, string(src) + widgetsBegin + widgetsEnd} {
		if _, err := withoutWidgets([]byte(bad)); err == nil {
			t.Error("a layout without its marks was taken")
		}
	}
}

// TestActivityMakesRoom: Activity takes two thirds of the last row beside one
// widget and a third beside two, until its border is moved by hand; Reset the
// layout gives it back.
func TestActivityMakesRoom(t *testing.T) {
	h, s := openHost(t, withStacks(), 160, 42)
	signIn(t, s)
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity")
	second := func() int {
		_, cols := titles(s.String())
		return cols[2][1]
	}
	run(t, h, func() error { return h.toggleWidgetNamed("mailWidget") })
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity,Mail")
	if x := second(); x < 100 || x > 112 {
		t.Errorf("Mail begins at %d of 160; want two thirds", x)
	}
	run(t, h, func() error { return h.toggleWidgetNamed("newsWidget") })
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity,Mail,Newsletter")
	if x := second(); x < 50 || x > 58 {
		t.Errorf("Mail begins at %d of 160 beside two; want a third", x)
	}
	run(t, h, func() error { return h.widgetResized("activityWidget", 50) })
	run(t, h, func() error { return h.toggleWidgetNamed("newsWidget") })
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity,Mail")
	if x := second(); x < 76 || x > 84 {
		t.Errorf("Mail begins at %d of 160; the border was put at the middle", x)
	}
	run(t, h, h.resetLayout)
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity")
	run(t, h, func() error { return h.toggleWidgetNamed("mailWidget") })
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity,Mail")
	if x := second(); x < 100 || x > 112 {
		t.Errorf("after Reset Mail begins at %d of 160; want two thirds", x)
	}
}

// toldOfMail waits until the session has begun and its own first read of mail's
// state is in, so that what a test then says of mail is the last word: the
// next read is a minute later.
func toldOfMail(t *testing.T, h *host, s *decltest.Screen) {
	t.Helper()
	s.WaitFor(t, "the first word of mail", func(string) bool {
		return onLoop(h, func() bool { return h.signedIn && !h.polling && !h.pollAgain && !h.mailAskedAt.IsZero() })
	})
}

// TestTheMailWidgetShowsOnceMailIsSetUp: it stays in the dock without mail,
// shows by itself once mail is set up, and stays hidden for a person who hid
// it, until Reset the layout.
func TestTheMailWidgetShowsOnceMailIsSetUp(t *testing.T) {
	without := "Activity"
	with := "Activity,Mail"
	one, two := "Host,Stacks,Certificates", "Network,Traffic,Ports"

	h, s := openHost(t, newFakeClient(), 160, 42)
	signIn(t, s)
	toldOfMail(t, h, s)
	waitRows(t, s, one, two, without)
	up := mail.Status{SetUp: true, Bootstrapped: 1}
	ready := func() error { h.mailSaid(up); return nil }
	run(t, h, func() error { h.mailSaid(mail.Status{SetUp: true}); return nil }) // not running yet
	waitRows(t, s, one, two, without)
	run(t, h, ready) // set up while the panel is open
	waitRows(t, s, one, two, with)
	run(t, h, func() error { return h.toggleWidgetNamed("mailWidget") })
	waitRows(t, s, one, two, without)
	run(t, h, ready) // read again: the person hid it
	waitRows(t, s, one, two, without)
	run(t, h, h.resetLayout)
	waitRows(t, s, one, two, with)

	h, s = openHost(t, withMail(), 160, 42) // set up at the start
	signIn(t, s)
	waitRows(t, s, one, two, with)

	h, s = openHost(t, newFakeClient(), 160, 42) // shown and hidden by hand before mail was there
	signIn(t, s)
	toldOfMail(t, h, s)
	waitRows(t, s, one, two, without)
	for range 2 {
		run(t, h, func() error { return h.toggleWidgetNamed("mailWidget") })
	}
	run(t, h, func() error { h.mailSaid(up); return nil })
	waitRows(t, s, one, two, without)

	// Set up by someone else while the panel is open: the poll sees it.
	f := newFakeClient()
	h, s = openHost(t, f, 160, 42)
	signIn(t, s)
	toldOfMail(t, h, s)
	waitRows(t, s, one, two, without)
	f.mu.Lock()
	f.mail = withMail().mail
	f.mu.Unlock()
	run(t, h, func() error { h.mailAskedAt = time.Time{}; h.poll(); return nil })
	waitRows(t, s, one, two, with)

	// Another person signs in: what the first hid is asked anew, and what the
	// daemon told the first is not known of the second.
	run(t, h, func() error { return h.toggleWidgetNamed("mailWidget") })
	waitRows(t, s, one, two, without)
	f.mu.Lock()
	f.mail = newFakeClient().mail // the second's own poll finds no mail
	f.mu.Unlock()
	run(t, h, func() error { h.newSession("ana"); h.me.User = "ana"; h.pollNow(); return nil })
	toldOfMail(t, h, s)
	run(t, h, h.resetLayout)
	waitRows(t, s, one, two, without)
	run(t, h, func() error { h.mailSaid(up); return nil })
	waitRows(t, s, one, two, with)

	// What a read for the shown widget says counts for Reset too.
	run(t, h, func() error { h.mailSaid(mail.Status{}); return nil })
	run(t, h, h.resetLayout)
	waitRows(t, s, one, two, without)
}

// drag presses button at one cell with Alt held, moves to another and lets go.
func drag(t *testing.T, s *decltest.Screen, button tui.MouseButton, x, y, toX, toY int) {
	t.Helper()
	at := func(kind tui.MouseKind, x, y int) tui.MouseEvent {
		return tui.MouseEvent{Kind: kind, Button: button, X: x, Y: y, Mods: tui.ModAlt}
	}
	s.Keys(t, at(tui.MousePress, x, y), at(tui.MouseMotion, (x+toX)/2, (y+toY)/2), at(tui.MouseMotion, toX, toY), at(tui.MouseRelease, toX, toY))
}

// TestAWidgetMovesWithinItsRow: Alt and the left button swap two widgets of a
// row, and a drag into another row changes nothing there; Alt and the right
// button move the border between two widgets, never between two rows; Reset
// the layout puts all back.
func TestAWidgetMovesWithinItsRow(t *testing.T) {
	h, s := openHost(t, withStacks(), 160, 42)
	signIn(t, s)
	two, three := "Network,Traffic,Ports", "Activity"
	waitRows(t, s, "Host,Stacks,Certificates", two, three)

	drag(t, s, tui.MouseLeft, 20, 6, 80, 6) // Host onto Stacks
	waitRows(t, s, "Stacks,Host,Certificates", two, three)
	run(t, h, h.resetLayout)
	waitRows(t, s, "Host,Stacks,Certificates", two, three)

	drag(t, s, tui.MouseLeft, 80, 6, 80, 20) // Stacks toward Traffic
	run(t, h, func() error { return nil })
	rows, _ := titles(s.String())
	if len(rows) != 3 || len(rows[0]) != 3 || strings.Join(rows[1], ",") != two {
		t.Errorf("a drag out of its row moved a widget: %v", rows)
	}

	_, before := titles(s.String())
	drag(t, s, tui.MouseRight, 45, 20, 65, 20) // Network's right border
	s.WaitFor(t, "Network wider", func(screen string) bool {
		_, now := titles(screen)
		return len(now) == 3 && len(now[1]) == 3 && now[1][1] >= before[1][1]+15 && slices.Equal(now[0], before[0])
	})

	// The rows keep one height: a drag of the border between two does nothing.
	at := func(screen string) int {
		return slices.IndexFunc(strings.Split(screen, "\n"), func(l string) bool { return strings.Contains(l, "┌ Traffic") })
	}
	was := at(s.String())
	drag(t, s, tui.MouseRight, 20, was-2, 20, was+3)
	run(t, h, func() error { return nil })
	if now := at(s.String()); now != was {
		t.Errorf("the second row began at line %d, now at %d", was, now)
	}

	// Reset the layout undoes a swap and a moved border.
	drag(t, s, tui.MouseLeft, 20, 6, 80, 6)
	waitRows(t, s, "Stacks,Host,Certificates", two, three)
	run(t, h, h.resetLayout)
	waitRows(t, s, "Host,Stacks,Certificates", two, three)
	if _, now := titles(s.String()); !slices.Equal(now[1], before[1]) {
		t.Errorf("the second row begins at %v after Reset; want %v", now[1], before[1])
	}
	s.WaitForText(t, "42% of 4 CPUs") // the widgets built again are read again
}

// TestTabGoesThroughTheWidgets: Tab moves the keyboard from widget to widget,
// row by row, then to the rest of the window and around.
func TestTabGoesThroughTheWidgets(t *testing.T) {
	h, s := openHost(t, withStacks(), 160, 42)
	signIn(t, s)
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity")
	ids := []string{"Stacks", "Certificates", "Network", "Traffic", "Ports", "Activity"} // the host has nothing to take the keyboard
	// The frame around the keyboard is drawn in a colour of its own.
	focused := func() string {
		run(t, h, func() error { return nil })
		cells := s.Backend.Snapshot()
		plain := cells[1][0].Attrs.FG // Host's frame, never focused
		for _, row := range cells {
			for x, c := range row {
				if c.Content == "┌" && c.Attrs.FG != plain {
					var b strings.Builder
					for _, n := range row[x+1:] {
						if n.Content == "─" {
							break
						}
						b.WriteString(n.Content)
					}
					return strings.TrimSpace(b.String())
				}
			}
		}
		return ""
	}
	// The frame is drawn a little after the keyboard has moved.
	reaches := func(want string) {
		t.Helper()
		got := focused()
		for end := time.Now().Add(10 * time.Second); got != want && time.Now().Before(end); got = focused() {
			time.Sleep(10 * time.Millisecond)
		}
		if got != want {
			t.Fatalf("the keyboard is at %q; want %q:\n%s", got, want, s)
		}
	}
	reaches(ids[0]) // the first list
	for _, want := range ids[1:] {
		s.Keys(t, tui.KeyEvent{Kind: tui.KeyPress, Code: tui.KeyTab})
		reaches(want)
	}
}

// TestResetKeepsAnOpenPanel: Reset the layout builds the widgets again and
// leaves an open panel open, on the row it was on.
func TestResetKeepsAnOpenPanel(t *testing.T) {
	h, s := openHost(t, withStacks(), 160, 42)
	signIn(t, s)
	openStacks(t, s, "web*")
	s.Keys(t, decltest.Rune('j'), decltest.Rune('j'), decltest.Rune('j'))
	waitFact(t, s, "Service", "app of stack web")
	run(t, h, h.resetLayout)
	run(t, h, func() error { return nil })
	waitFact(t, s, "Service", "app of stack web")
	s.Keys(t, decltest.Rune('q')) // the keyboard is still the panel's
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity")
}

// heldMail is a daemon whose answer about mail waits, once hold is set, until
// release is closed.
type heldMail struct {
	*fakeClient
	hold          atomic.Bool
	held, release chan struct{}
}

func (c *heldMail) MailStatus(ctx context.Context) (mail.Status, error) {
	st, err := c.fakeClient.MailStatus(ctx)
	if c.hold.CompareAndSwap(true, false) {
		close(c.held)
		<-c.release
	}
	return st, err
}

// TestAnAnswerOfAnEarlierSessionIsDropped: a read of mail's state is held at
// the daemon while the person signs out and in again, under the same name.
// Mail is gone by then. The held answer, that it is set up, changes nothing.
func TestAnAnswerOfAnEarlierSessionIsDropped(t *testing.T) {
	for _, read := range []string{"the poll's", "the Mail menu's"} {
		t.Run(read, func(t *testing.T) {
			c := &heldMail{fakeClient: newFakeClient(), held: make(chan struct{}), release: make(chan struct{})}
			h, s := openHost(t, c, 160, 42)
			signIn(t, s)
			rows := []string{"Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity"}
			waitRows(t, s, rows...)
			s.WaitFor(t, "no read under way", func(string) bool { return onLoop(h, func() bool { return !h.polling && h.mail.statusRead }) })

			c.mu.Lock()
			none := c.mail
			c.mail = withMail().mail
			c.mu.Unlock()
			c.hold.Store(true)
			run(t, h, func() error {
				if read == "the poll's" {
					h.mailAskedAt = time.Time{}
					h.poll()
				} else {
					h.loadMail()
				}
				return nil
			})
			<-c.held
			c.mu.Lock()
			c.mail = none
			c.mu.Unlock()
			run(t, h, func() error { h.signOut("idle"); return nil })
			signIn(t, s)
			s.WaitFor(t, "signed in again", func(string) bool { return onLoop(h, func() bool { return h.signedIn }) })
			close(c.release)
			time.Sleep(200 * time.Millisecond) // the held answer comes
			if onLoop(h, func() bool { return h.mailWidgetDue || h.mail.status.SetUp }) {
				t.Error("an answer of the session before is taken")
			}
			if strings.Contains(s.String(), "┌ Mail") {
				t.Errorf("it showed the Mail widget:\n%s", s)
			}
			run(t, h, h.resetLayout)
			waitRows(t, s, rows...)
		})
	}
}

// TestAHandsChoiceStandsForTheSamePerson: a person who hid the Mail widget and
// signs in again has it hidden still.
func TestAHandsChoiceStandsForTheSamePerson(t *testing.T) {
	h, s := openHost(t, withMail(), 160, 42)
	signIn(t, s)
	one, two := "Host,Stacks,Certificates", "Network,Traffic,Ports"
	waitRows(t, s, one, two, "Activity,Mail")
	run(t, h, func() error { return h.toggleWidgetNamed("mailWidget") })
	waitRows(t, s, one, two, "Activity")
	run(t, h, func() error { h.signOut("idle"); return nil })
	signIn(t, s)
	s.WaitFor(t, "mail's state read again", func(string) bool { return onLoop(h, func() bool { return h.mailWidgetDue }) })
	waitRows(t, s, one, two, "Activity")
}

// TestARefusedResetChangesNothing: a layout Reset cannot take apart leaves the
// screen, and the places kept for it, as they were.
func TestARefusedResetChangesNothing(t *testing.T) {
	h, s := openHost(t, withStacks(), 160, 42)
	signIn(t, s)
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity")
	run(t, h, func() error { return h.widgetResized("networkWidget", 60) })
	run(t, h, func() error {
		h.layout = bytes.Replace(h.layout, []byte(widgetsEnd), nil, 1)
		return h.resetLayout()
	})
	run(t, h, func() error { return nil })
	if got := onLoop(h, func() float64 { return h.place["networkWidget"].size }); got != 60 {
		t.Errorf("a refused Reset left Network asking for %v; want 60", got)
	}
	if !onLoop(h, func() bool { return h.rowDragged["rowTwo"] }) {
		t.Error("a refused Reset forgot the border moved by hand")
	}
}

// TestASessionLeavesNoMailBehind: what one session read of mail is gone from
// the panels and the widget when it ends, and stays gone for a next one that
// may not read it, under the same name too. The widget shown by itself is back
// in the dock.
func TestASessionLeavesNoMailBehind(t *testing.T) {
	f := withMail()
	f.mail.queue = mail.QueueView{Waiting: 1, Failing: 1, Sample: []mail.QueuedView{{From: "ana@example.com", To: "bob@slow.example", Attempts: 5}}}
	c := &deniedMail{fakeClient: f}
	h, s := openHost(t, c, 170, 56)
	signIn(t, s)
	one, two := "Host,Stacks,Certificates", "Network,Traffic,Ports"
	waitRows(t, s, one, two, "Activity,Mail")
	s.WaitForText(t, "ana@exam")
	left := func() (n int) {
		return onLoop(h, func() int {
			m := &h.mail
			return m.domains.Len() + m.records.Len() + m.accounts.Len() + m.apps.Len() + h.wid.mailQueue.Len() + len(m.domainList) + len(m.accountList)
		})
	}
	s.WaitFor(t, "mail's lists read", func(string) bool { return left() > 3 })

	c.denied.Store(true)
	run(t, h, func() error { h.signOut("idle"); return nil })
	if n := left(); n != 0 {
		t.Errorf("%d rows of mail are left after the sign-out", n)
	}
	signIn(t, s)
	waitRows(t, s, one, two, "Activity")
	time.Sleep(200 * time.Millisecond) // the refused reads answer
	if n := left(); n != 0 || onLoop(h, func() bool { return h.mail.statusRead || h.mailWidgetDue }) {
		t.Errorf("a session that may not read mail has %d rows of it", n)
	}
	waitRows(t, s, one, two, "Activity")
}

// deniedMail is a daemon that refuses to say anything of mail once denied.
type deniedMail struct {
	*fakeClient
	denied atomic.Bool
}

func (c *deniedMail) MailStatus(ctx context.Context) (mail.Status, error) {
	if c.denied.Load() {
		return mail.Status{}, errors.New("this account may not do that")
	}
	return c.fakeClient.MailStatus(ctx)
}

// MailRecords waits as MailStatus does, for the DNS records dialog's read.
func (c *heldMail) MailRecords(ctx context.Context, domain string) (mail.RecordsAnswer, error) {
	r, err := c.fakeClient.MailRecords(ctx, domain)
	if c.hold.CompareAndSwap(true, false) {
		close(c.held)
		<-c.release
	}
	return r, err
}

// TestADialogOfAnEarlierSessionStaysShut: the DNS records are asked for, and
// the answer comes after the sign-out. No row is put on screen and no dialog
// opens.
func TestADialogOfAnEarlierSessionStaysShut(t *testing.T) {
	c := &heldMail{fakeClient: withMail(), held: make(chan struct{}), release: make(chan struct{})}
	h, s := openHost(t, c, 160, 42)
	signIn(t, s)
	s.WaitFor(t, "mail's state read", func(string) bool { return onLoop(h, func() bool { return h.mail.statusRead && !h.polling }) })
	c.hold.Store(true)
	run(t, h, h.openDNSRecords)
	<-c.held
	run(t, h, func() error { h.signOut("idle"); return nil })
	close(c.release)
	signIn(t, s)
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity,Mail")
	time.Sleep(100 * time.Millisecond) // the held answer comes
	if n := onLoop(h, func() int { return h.mail.dns.Len() + len(h.mail.dnsList) }); n != 0 {
		t.Errorf("%d rows of the DNS records of the session before", n)
	}
	waitRows(t, s, "Host,Stacks,Certificates", "Network,Traffic,Ports", "Activity,Mail")
}

// TestAnAnswerEndsWithItsSession: what runs off the loop, or later, answers
// only in the session that asked; a change in flight at the sign-out does not
// keep the next session from making one.
func TestAnAnswerEndsWithItsSession(t *testing.T) {
	h, s := openHost(t, newFakeClient(), 160, 42)
	// The dialog closes when it is sent; the session begins with the answer, and ends what was asked before.
	begin := func() {
		signIn(t, s)
		s.WaitFor(t, "the session", func(string) bool { return onLoop(h, func() bool { return h.signedIn }) })
	}
	begin()
	release, answered := make(chan struct{}), atomic.Int32{}
	ask := func() error {
		h.background(func(context.Context) error { <-release; return nil }, func(error) { answered.Add(1) })
		h.later(50*time.Millisecond, func() { answered.Add(1) })
		return nil
	}
	run(t, h, func() error { h.busy = true; return ask() })
	run(t, h, func() error { h.signOut("idle"); return nil })
	begin()
	if onLoop(h, func() bool { return h.busy }) {
		t.Error("the next session is told a change is in flight")
	}
	run(t, h, ask) // the same, asked now
	close(release)
	s.WaitFor(t, "this session's two answers", func(string) bool { return answered.Load() >= 2 })
	time.Sleep(150 * time.Millisecond)
	if n := answered.Load(); n != 2 {
		t.Errorf("%d answers; want this session's two alone", n)
	}
}

// TestAWidgetShownDuringAPollIsRead: a widget shown while a poll that began
// without it is under way is read at that poll's end, not at the next tick.
func TestAWidgetShownDuringAPollIsRead(t *testing.T) {
	c := &heldMail{fakeClient: withMail(), held: make(chan struct{}), release: make(chan struct{})}
	c.mail.queue = mail.QueueView{Waiting: 7, Sample: []mail.QueuedView{}}
	h, s := openHost(t, c, 170, 56)
	h.pollEvery = time.Hour // no tick helps
	signIn(t, s)
	s.WaitForText(t, "7 waiting")
	run(t, h, func() error { return h.toggleWidgetNamed("mailWidget") })
	run(t, h, func() error { return h.toggleWidgetNamed("hostWidget") })
	s.WaitFor(t, "no read under way", func(string) bool { return onLoop(h, func() bool { return !h.polling }) })
	c.mu.Lock()
	c.mail.queue.Waiting = 8
	c.mu.Unlock()

	hold, held := make(chan struct{}), make(chan struct{})
	run(t, h, func() error { // a poll under way
		h.polling = true
		h.background(func(context.Context) error { close(held); <-hold; return nil }, func(error) {
			h.polling = false
			if h.pollAgain {
				h.poll()
			}
		})
		return nil
	})
	<-held
	run(t, h, func() error { h.wid.mailReadAt = time.Time{}; return h.toggleWidgetNamed("mailWidget") })
	if !onLoop(h, func() bool { return h.pollAgain }) {
		t.Fatal("the widget shown is left to the next tick")
	}
	close(hold)
	s.WaitForText(t, "8 waiting")
}
