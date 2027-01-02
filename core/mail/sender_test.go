package mail

import (
	"context"
	"errors"
	"testing"
)

// TestThePassHoldsSenders: a server of an earlier AutoPanel gets the rule at
// the next pass, and what keeps it from it is a host check.
func TestThePassHoldsSenders(t *testing.T) {
	ctx := context.Background()
	m, st, v, _, _, _ := newTestModule(t)
	v.m[sealedKey] = []byte(prod(m).Key)
	st.state = &State{Host: "mail.example.net", CreatedAt: 1, Bootstrapped: 1}
	s := prod(m).Server
	said := func() (string, string) {
		out := m.syncAll(ctx, *st.state)
		for id, f := range findings(m) {
			if (id == "mail-sender" || id == "mail-sender-rule") && f.Alert {
				return out.Sender, id + " " + f.Detail
			}
		}
		return out.Sender, ""
	}
	if held, err := s.SenderHeld(ctx); held || err != nil {
		t.Fatalf("before any pass: %v, %v", held, err)
	}
	for range 2 {
		if got, check := said(); got != senderHeld || check != "" {
			t.Errorf("a pass: %q, %q", got, check)
		}
	}
	if held, _ := s.SenderHeld(ctx); !held {
		t.Error("the server has no rule after a pass")
	}
	s.SenderRule = true
	if got, check := said(); got != senderTheirs || check != "mail-sender-rule " {
		t.Errorf("the administrator's own rule: %q, %q", got, check)
	}
	s.SenderRule = false
	s.Fail = func(op string) error {
		if op == "SenderHeld" {
			return errors.New("the server\nis away")
		}
		return nil
	}
	if got, check := said(); got != "the server is away" || check != "mail-sender the server is away" {
		t.Errorf("a server that fails: %q, %q", got, check)
	}
	// A key that no longer signs in is mail-access's to tell.
	s.Fail = nil
	v.m[sealedKey] = []byte("another")
	if got, check := said(); got != "" || check != "" {
		t.Errorf("with a lost key: %q, %q", got, check)
	}
}
