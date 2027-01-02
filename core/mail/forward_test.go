package mail

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	"github.com/yongjohnlee80/autopanel/core/mail/provider/memory"
)

// TestThePassRenewsForwarding: what an earlier AutoPanel set is renewed by the
// first pass that can, and looked for no more once every mailbox was seen.
func TestThePassRenewsForwarding(t *testing.T) {
	ctx := context.Background()
	m, st, v, _, _, _ := newTestModule(t)
	v.m[sealedKey] = []byte(prod(m).Key)
	st.state = &State{Host: "mail.example.net", CreatedAt: 1, Bootstrapped: 1}
	s := prod(m).Server
	d, err := s.AddDomain(ctx, "example.net")
	if err != nil {
		t.Fatal(err)
	}
	s.OldForwards = map[string]bool{}
	for _, l := range []string{"ana", "ben"} {
		id, err := s.AddAccount(ctx, provider.NewAccount{Local: l, DomainID: d.ID})
		if err == nil {
			err = s.SetForward(ctx, id, provider.Forward{To: []string{l + "@example.org"}})
		}
		if err != nil {
			t.Fatal(err)
		}
		s.OldForwards[id] = true
		if l == "ben" { // disabled under an earlier AutoPanel
			if err := s.SetDisabled(ctx, id, true); err != nil {
				t.Fatal(err)
			}
			s.GoesOn = map[string]bool{id: true}
		}
	}
	n := 0
	s.Fail = func(op string) error {
		if op == "SetDisabled" { // a person may have enabled it since the pass's list
			t.Error("the pass disables a mailbox")
		}
		if op != "RenewForward" {
			return nil
		}
		if n++; n == 1 { // one mailbox, in the first pass
			return errors.New("the server is away")
		}
		return nil
	}
	out := m.syncAll(ctx, *st.state)
	if len(st.still) != 1 {
		t.Errorf("still forwarding: %q", st.still)
	}
	if len(s.OldForwards) != 1 || !strings.Contains(strings.Join(out.Errors, "\n"), "forwarding") {
		t.Errorf("the first pass leaves %d old ones and says %q", len(s.OldForwards), out.Errors)
	}
	m.syncAll(ctx, *st.state)
	if len(s.OldForwards) != 0 || n != 3 {
		t.Errorf("the second leaves %d; %d mailboxes were asked in both, want 3", len(s.OldForwards), n)
	}
	before := n
	m.syncAll(ctx, *st.state)
	if n != before {
		t.Errorf("a third looks at %d mailboxes again", n-before)
	}
}

// TestADisabledMailboxForwardsOnOnlyFromBefore: which ones do is written down
// before anything is paused, whole or not at all; what people do ends it; and
// one that is disabled from then on is never among them.
func TestADisabledMailboxForwardsOnOnlyFromBefore(t *testing.T) {
	ctx := context.Background()
	begin := func() (*Module, *fakeStore, *memory.Server, map[string]string) {
		m, st, v, _, _, _ := newTestModule(t)
		v.m[sealedKey] = []byte(prod(m).Key)
		st.state = &State{Host: "mail.example.net", CreatedAt: 1, Bootstrapped: 1}
		s := prod(m).Server
		d, err := s.AddDomain(ctx, "example.net")
		if err != nil {
			t.Fatal(err)
		}
		st.domains = []string{"example.net"}
		ids := map[string]string{}
		for _, l := range []string{"gone", "also", "here", "quiet"} {
			id, err := s.AddAccount(ctx, provider.NewAccount{Local: l, DomainID: d.ID})
			if err == nil && l != "quiet" {
				err = s.SetForward(ctx, id, provider.Forward{To: []string{l + "@example.org"}})
			}
			if err == nil && l != "here" {
				err = s.SetDisabled(ctx, id, true)
			}
			if err != nil {
				t.Fatal(err)
			}
			ids[l] = id
			s.GoesOn = map[string]bool{ids["gone"]: true, ids["also"]: true} // as an earlier AutoPanel left them
		}
		return m, st, s, ids
	}
	still := func(m *Module) (out []string) {
		t.Helper()
		views, err := m.accountList(ctx, DomainAsk{})
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range views {
			if v.ForwardStill {
				out = append(out, strings.TrimSuffix(v.Address, "@example.net"))
			}
			if v.ForwardStill && (v.ForwardPaused || !v.Disabled) {
				t.Errorf("%+v", v)
			}
		}
		slices.Sort(out)
		return out
	}
	set := func(m *Module, who string, disabled bool) {
		t.Helper()
		if _, err := m.accountSet(ctx, AccountSet{Address: who + "@example.net", Disabled: &disabled}); err != nil {
			t.Fatal(err)
		}
	}
	m, st, s, _ := begin()
	m.syncAll(ctx, *st.state)
	if got := still(m); !slices.Equal(got, []string{"also", "gone"}) {
		t.Fatalf("after the upgrade: %q", got)
	}
	set(m, "here", true) // from now on it stops with it
	m.forwardsRenewed, m.forwardsSeen = false, nil
	m.syncAll(ctx, *st.state) // the next start of the core, or the next upgrade
	if got := still(m); !slices.Equal(got, []string{"also", "gone"}) {
		t.Errorf("a mailbox disabled since: %q", got)
	}
	set(m, "gone", true) // disabled again
	set(m, "also", false)
	set(m, "also", true)
	if got := still(m); len(got) != 0 || len(st.still) != 0 {
		t.Errorf("disabled again, and enabled and disabled: %q, %q", got, st.still)
	}

	// Setting its forwarding, and removing it, end it too.
	m, st, _, _ = begin()
	m.syncAll(ctx, *st.state)
	if _, err := m.accountSet(ctx, AccountSet{Address: "gone@example.net", Forward: &ForwardView{To: []string{"new@example.org"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.accountRemove(ctx, AccountAsk{Address: "also@example.net"}); err != nil {
		t.Fatal(err)
	}
	if got := still(m); len(got) != 0 || len(st.still) != 0 {
		t.Errorf("set anew, and removed: %q, %q", got, st.still)
	}

	// While it cannot be written down nothing is paused.
	m, st, s, _ = begin()
	st.stillErr = errors.New("away")
	s.Fail = func(o string) error {
		if o == "RenewForward" {
			t.Error("the pass goes on without the list")
		}
		return nil
	}
	m.syncAll(ctx, *st.state)
	s.Fail, st.stillErr = nil, nil
	m.syncAll(ctx, *st.state)
	if got := still(m); !slices.Equal(got, []string{"also", "gone"}) {
		t.Errorf("written down by the second pass: %q", got)
	}

	// One that cannot be read holds up no other, and nothing of it is stopped.
	for _, who := range []string{"gone", "quiet"} { // one that forwards, and one that does not
		m, st, s, ids := begin()
		s.OldForwards = map[string]bool{ids["gone"]: true, ids["also"]: true, ids["here"]: true}
		s.Unread = map[string]bool{ids[who]: true}
		m.syncAll(ctx, *st.state)
		if s.OldForwards[ids["also"]] || s.OldForwards[ids["here"]] || !slices.Contains(st.still, ids[who]) || !s.GoesOn[ids["gone"]] {
			t.Errorf("%s cannot be read: old ones %v, still %q, going on %v", who, s.OldForwards, st.still, s.GoesOn)
		}
		s.Unread = nil
		m.syncAll(ctx, *st.state)
		if got := still(m); !slices.Equal(got, []string{"also", "gone"}) || len(s.OldForwards) != 0 {
			t.Errorf("%s can be read again: %q, old ones %v", who, got, s.OldForwards)
		}
	}

	// Disabled before the first pass, and its forwarding could not be stopped:
	// it is not from before, and the pass stops it.
	m, st, s, ids := begin()
	s.Fail = func(o string) error {
		if o == "SetDisabled" {
			return errors.New("away")
		}
		return nil
	}
	yes := true
	if _, err := m.accountSet(ctx, AccountSet{Address: "here@example.net", Disabled: &yes}); err == nil {
		t.Fatal("it is disabled")
	}
	s.Fail = nil
	if err := s.SetDisabled(ctx, ids["here"], true); err != nil {
		t.Fatal(err)
	}
	s.GoesOn[ids["here"]] = true // half of it was done
	m.syncAll(ctx, *st.state)
	if got := still(m); !slices.Equal(got, []string{"also", "gone"}) || s.GoesOn[ids["here"]] {
		t.Errorf("disabled by half before the first pass: %q, it goes on: %v", got, s.GoesOn[ids["here"]])
	}

	// One that was paused, and the note of it did not end, stays paused.
	delete(s.GoesOn, ids["gone"])
	m.forwardsRenewed, m.forwardsSeen = false, nil
	m.syncAll(ctx, *st.state)
	if !slices.Equal(st.still, []string{ids["also"]}) || s.GoesOn[ids["gone"]] {
		t.Errorf("paused, and still noted: %q", st.still)
	}

	// The others cannot be read: an account is disabled all the same.
	m, st, s, ids = begin()
	s.Fail = func(o string) error {
		if o == "Forward" {
			return errors.New("away")
		}
		return nil
	}
	if _, err := m.accountSet(ctx, AccountSet{Address: "here@example.net", Disabled: &yes}); err != nil || slices.Contains(st.still, ids["here"]) {
		t.Errorf("disabled while another cannot be read: %v, %q", err, st.still)
	}
}
