package mail

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
)

// joinable is mail set up, with two mailboxes and two users to join them to.
func joinable(t *testing.T) (*Module, *fakeStore) {
	t.Helper()
	m, st, v, _, _, _ := newTestModule(t)
	st.state = &State{Host: "mail.example.net", CreatedAt: 1, Bootstrapped: 1}
	st.domains = []string{"example.net"}
	st.users = map[string]int64{"mia": 7, "noa": 8}
	v.m[sealedKey] = []byte(prod(m).Key)
	ctx := context.Background()
	if _, err := mem(m).AddDomain(ctx, "example.net"); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"ana@example.net", "ben@example.net"} {
		if _, err := m.accountAdd(ctx, AccountAsk{Address: address}); err != nil {
			t.Fatal(err)
		}
	}
	return m, st
}

// TestAJoinIsOneMailboxAUserAndTheListSaysWhose: an administrator joins a
// user to a mail account. The list of accounts then says whose each mailbox
// is. A user has one mailbox and a mailbox one user; a join names a user and
// an account that are there, and never the mail server's own administrator.
func TestAJoinIsOneMailboxAUserAndTheListSaysWhose(t *testing.T) {
	m, st := joinable(t)
	ctx := context.Background()
	got, err := m.join(ctx, JoinAsk{Address: "Ana@Example.net ", User: " mia"})
	if err != nil || got != (JoinView{Address: "ana@example.net", User: "mia", State: BoxJoined}) {
		t.Fatalf("the join: %+v, %v", got, err)
	}
	if len(st.boxes) != 1 || st.boxes[0].UserID != 7 || st.boxes[0].State != BoxJoined || st.boxes[0].Gen != 2 || st.boxes[0].WayID != "" {
		t.Fatalf("the row: %+v; want mia's, joined, at its second generation, with no app password yet", st.boxes)
	}
	list, err := m.accountList(ctx, DomainAsk{})
	if err != nil || len(list) != 2 {
		t.Fatalf("the list: %+v, %v", list, err)
	}
	for _, a := range list {
		switch a.Address {
		case "ana@example.net":
			if a.User != "mia" || a.Join != BoxJoined || a.Gone {
				t.Errorf("the joined mailbox is listed as %q, %q, gone %v", a.User, a.Join, a.Gone)
			}
		default:
			if a.User != "" || a.Join != "" || a.Gone {
				t.Errorf("%s is listed as %q, %q, gone %v; it is there, and joined to nobody", a.Address, a.User, a.Join, a.Gone)
			}
		}
	}
	// A list of one domain does not show a join of another as gone.
	if list, err := m.accountList(ctx, DomainAsk{Domain: "example.org"}); err != nil || len(list) != 0 {
		t.Errorf("a list of a domain with no accounts: %+v, %v", list, err)
	}
	mem(m).AddAdmin("admin", domainIDOf(t, m, "example.net"))
	for what, c := range map[string]struct {
		ask  JoinAsk
		want error
	}{
		"a second mailbox for one user":       {JoinAsk{Address: "ben@example.net", User: "mia"}, ErrBoxTaken},
		"a second user for one mailbox":       {JoinAsk{Address: "ana@example.net", User: "noa"}, ErrBoxTaken},
		"a user that is not there":            {JoinAsk{Address: "ben@example.net", User: "zoe"}, ErrNoSuchUser},
		"an account that is not there":        {JoinAsk{Address: "cyd@example.net", User: "noa"}, ErrNoAccount},
		"the mail server's own administrator": {JoinAsk{Address: "admin@example.net", User: "noa"}, ErrAdminAccount},
		"an address of no mail domain":        {JoinAsk{Address: "ana@example.org", User: "noa"}, ErrBadAddress},
	} {
		if _, err := m.join(ctx, c.ask); !errors.Is(err, c.want) {
			t.Errorf("%s: %v; want %v", what, err, c.want)
		}
	}
	if len(st.boxes) != 1 {
		t.Fatalf("a refused join left a row: %+v", st.boxes)
	}
}

// TestAJoinedMailboxIsNotRemovedAndNeitherIsMail: a join is ended before its
// account is removed, and before mail is. Ending it leaves the account and
// its mail.
func TestAJoinedMailboxIsNotRemovedAndNeitherIsMail(t *testing.T) {
	m, st := joinable(t)
	ctx := context.Background()
	if _, err := m.join(ctx, JoinAsk{Address: "ana@example.net", User: "mia"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.accountRemove(ctx, AccountAsk{Address: "ana@example.net"}); !errors.Is(err, ErrAccountJoined) {
		t.Fatalf("removing a joined account: %v; want ErrAccountJoined", err)
	}
	if _, err := m.accountRemove(ctx, AccountAsk{Address: "ben@example.net"}); err != nil {
		t.Fatalf("removing an account joined to nobody: %v", err)
	}
	if _, err := m.remove(ctx, RemoveAsk{}); !errors.Is(err, ErrHasJoins) {
		t.Fatalf("removing mail while a mailbox is joined: %v; want ErrHasJoins", err)
	}
	if _, ok, _ := st.State(ctx); !ok {
		t.Fatal("mail's record is gone though its removal was refused")
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: " ANA@example.net"}); err != nil {
		t.Fatalf("ending the join: %v", err)
	}
	if len(st.boxes) != 0 {
		t.Fatalf("after the end: %+v", st.boxes)
	}
	if list, _ := m.accountList(ctx, DomainAsk{}); len(list) != 1 || list[0].Address != "ana@example.net" || list[0].User != "" {
		t.Fatalf("after the end the account is listed as %+v; want it there, and nobody's", list)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ana@example.net"}); !errors.Is(err, ErrNoBox) {
		t.Fatalf("ending a join that is not there: %v; want ErrNoBox", err)
	}
	if _, err := m.remove(ctx, RemoveAsk{}); errors.Is(err, ErrHasJoins) {
		t.Fatalf("removing mail once no mailbox is joined: %v", err)
	}
}

// TestAJoinIsEndedWhateverBecameOfItsAccount: ending a join asks the mail
// server nothing. A join whose account is gone there, and one left half
// ended, are ended all the same.
func TestAJoinIsEndedWhateverBecameOfItsAccount(t *testing.T) {
	m, st := joinable(t)
	ctx := context.Background()
	if _, err := m.join(ctx, JoinAsk{Address: "ana@example.net", User: "mia"}); err != nil {
		t.Fatal(err)
	}
	// The account removed behind AutoPanel's back. Its join is still listed,
	// as gone: it stops its user's removal and mail's, and the list is where an
	// administrator finds which join that is.
	if err := mem(m).RemoveAccount(ctx, st.boxes[0].Account); err != nil {
		t.Fatal(err)
	}
	gone := func(domain string) []AccountView {
		t.Helper()
		list, err := m.accountList(ctx, DomainAsk{Domain: domain})
		if err != nil {
			t.Fatal(err)
		}
		var out []AccountView
		for _, a := range list {
			if a.Gone {
				out = append(out, a)
			}
		}
		return out
	}
	if got := gone(""); len(got) != 1 || got[0].Address != "ana@example.net" || got[0].User != "mia" || got[0].Join != BoxJoined {
		t.Fatalf("the join of an account that is gone is listed as %+v; want ana's, mia's, gone", got)
	}
	if got := gone("example.org"); len(got) != 0 {
		t.Fatalf("a list of another domain has %+v", got)
	}
	if _, err := m.remove(ctx, RemoveAsk{}); !errors.Is(err, ErrHasJoins) {
		t.Fatalf("removing mail while a join of an account that is gone is left: %v; want ErrHasJoins", err)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ana@example.net"}); err != nil || len(st.boxes) != 0 {
		t.Fatalf("ending a join whose account is gone: %v, %+v", err, st.boxes)
	}
	if got := gone(""); len(got) != 0 {
		t.Fatalf("after its end the join is still listed: %+v", got)
	}
	// One left at "ending": asking again ends it.
	if _, err := m.join(ctx, JoinAsk{Address: "ben@example.net", User: "noa"}); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.boxes[0].State, st.boxes[0].Gen = BoxEnding, st.boxes[0].Gen+1
	st.mu.Unlock()
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ben@example.net"}); err != nil || len(st.boxes) != 0 {
		t.Fatalf("ending a join left half ended: %v, %+v", err, st.boxes)
	}
}

// TestAnEndNamesItsJoinExactly: an address does not always name one join. An
// account removed at the mail server and made again at the same address is
// another account, and each may have been joined in its time; and an account
// may have another address now than the one it was joined at. The user's name
// with the address ends that user's join and no other.
func TestAnEndNamesItsJoinExactly(t *testing.T) {
	m, st := joinable(t)
	ctx := context.Background()
	whose := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, b := range st.boxes {
			out[b.UserName] = b.Address
		}
		return out
	}
	// mia is joined to ana's mailbox, which is then removed at the mail server
	// and made again at the same address, and that one is joined to noa.
	if _, err := m.join(ctx, JoinAsk{Address: "ana@example.net", User: "mia"}); err != nil {
		t.Fatal(err)
	}
	if err := mem(m).RemoveAccount(ctx, st.boxes[0].Account); err != nil {
		t.Fatal(err)
	}
	if _, err := m.accountAdd(ctx, AccountAsk{Address: "ana@example.net"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.join(ctx, JoinAsk{Address: "ana@example.net", User: "noa"}); err != nil {
		t.Fatalf("joining the account made again at the address of one that is gone: %v", err)
	}
	if got := whose(); len(got) != 2 {
		t.Fatalf("the joins: %v; want mia's of the account that is gone and noa's of the one there now", got)
	}
	list, err := m.accountList(ctx, DomainAsk{})
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, a := range list {
		if a.Address == "ana@example.net" {
			rows = append(rows, a.User+" gone="+strconv.FormatBool(a.Gone))
		}
	}
	slices.Sort(rows)
	if !slices.Equal(rows, []string{"mia gone=true", "noa gone=false"}) {
		t.Fatalf("the list's rows at that address: %v", rows)
	}

	// Another user's name ends nothing.
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ana@example.net", User: "zoe"}); !errors.Is(err, ErrNoBox) {
		t.Fatalf("an end that names a user with no join: %v; want ErrNoBox", err)
	}
	// By the address alone: the join of the account the mail server has there
	// now, and not the one made at that address before it.
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ana@example.net"}); err != nil {
		t.Fatal(err)
	}
	if got := whose(); len(got) != 1 || got["mia"] != "ana@example.net" {
		t.Fatalf("after the end by address: %v; want noa's ended and mia's, of the account that is gone, left", got)
	}
	// With its user: the join of the account that is gone, and noa's stays.
	if _, err := m.join(ctx, JoinAsk{Address: "ana@example.net", User: "noa"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ana@example.net", User: "mia"}); err != nil {
		t.Fatal(err)
	}
	if got := whose(); len(got) != 1 || got["noa"] != "ana@example.net" {
		t.Fatalf("after mia's join was ended: %v; want noa's alone", got)
	}
	// An account that has another address now than the one it was joined at:
	// its user's join is ended by the address it has now.
	st.mu.Lock()
	st.boxes[0].Address = "was-ana@example.net"
	st.mu.Unlock()
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ben@example.net", User: "noa"}); !errors.Is(err, ErrNoBox) {
		t.Fatalf("an end that names the user and another account's address: %v; want ErrNoBox", err)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ana@example.net", User: "noa"}); err != nil || len(st.boxes) != 0 {
		t.Fatalf("ending the join of an account by the address it has now: %v, %+v", err, st.boxes)
	}

	// Two joins made at one address, both of accounts that are gone: the
	// address alone is not chosen between them.
	st.mu.Lock()
	st.boxes = []Box{
		{UserID: 7, UserName: "mia", Account: "gone-1", Address: "cyd@example.net", State: BoxJoined, Gen: 2},
		{UserID: 8, UserName: "noa", Account: "gone-2", Address: "cyd@example.net", State: BoxBroken, Gen: 3},
	}
	st.mu.Unlock()
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "cyd@example.net"}); !errors.Is(err, ErrBoxWhich) {
		t.Fatalf("an end by an address two joins were made at: %v; want ErrBoxWhich", err)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "cyd@example.net", User: "noa"}); err != nil {
		t.Fatal(err)
	}
	if got := whose(); len(got) != 1 || got["mia"] != "cyd@example.net" {
		t.Fatalf("after noa's was ended: %v; want mia's alone", got)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "cyd@example.net"}); err != nil || len(st.boxes) != 0 {
		t.Fatalf("the one join left at the address, by the address alone: %v, %+v", err, st.boxes)
	}
}
