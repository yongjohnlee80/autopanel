package mail

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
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
	}
	n := 0
	s.Fail = func(op string) error {
		if op != "RenewForward" {
			return nil
		}
		if n++; n == 1 { // one mailbox, in the first pass
			return errors.New("the server is away")
		}
		return nil
	}
	out := m.syncAll(ctx, *st.state)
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
