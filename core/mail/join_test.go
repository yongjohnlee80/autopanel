package mail

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"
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

// TestAJoinIsOneMailboxAUserAndTheJoinsSayWhose: an administrator joins a
// user to a mail account. The list of accounts then says that the mailbox is
// joined, and the list of joins says whose it is: the accounts are every
// role's that reads mail, and a user's name is not. A user has one mailbox
// and a mailbox one user; a join names a user and an account that are there,
// and never the mail server's own administrator.
func TestAJoinIsOneMailboxAUserAndTheJoinsSayWhose(t *testing.T) {
	m, st := joinable(t)
	ctx := context.Background()
	got, err := m.join(ctx, JoinAsk{Address: "Ana@Example.net ", User: " mia"})
	if err != nil || got.ID == "" || got != (JoinView{ID: got.ID, Address: "ana@example.net", User: "mia", State: BoxJoined, Checked: true}) {
		t.Fatalf("the join: %+v, %v", got, err)
	}
	if len(st.boxes) != 1 || st.boxes[0].ID != got.ID || st.boxes[0].UserID != 7 || st.boxes[0].State != BoxJoined || st.boxes[0].Gen != 2 || st.boxes[0].WayID == "" || st.boxes[0].WayMade == 0 {
		t.Fatalf("the row: %+v; want mia's, joined, at its second generation, naming its app password", st.boxes)
	}
	list, err := m.accountList(ctx, DomainAsk{})
	if err != nil || len(list) != 2 {
		t.Fatalf("the list: %+v, %v", list, err)
	}
	for _, a := range list {
		want := map[string][2]string{"ana@example.net": {BoxJoined, got.ID}, "ben@example.net": {}}[a.Address]
		if a.Join != want[0] || a.JoinID != want[1] {
			t.Errorf("%s is listed with join %q, id %q; want %q, %q", a.Address, a.Join, a.JoinID, want[0], want[1])
		}
	}
	if js, err := m.joins(ctx, struct{}{}); err != nil || len(js) != 1 || js[0] != (JoinView{ID: got.ID, Address: "ana@example.net", User: "mia", State: BoxJoined, Checked: true}) {
		t.Fatalf("the joins: %+v, %v; want mia's of ana's mailbox, by the id the list gave, seen at the mail server", js, err)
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
	if list, _ := m.accountList(ctx, DomainAsk{}); len(list) != 1 || list[0].Address != "ana@example.net" || list[0].Join != "" {
		t.Fatalf("after the end the account is listed as %+v; want it there, and joined to nobody", list)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ana@example.net"}); !errors.Is(err, ErrNoBox) {
		t.Fatalf("ending a join that is not there: %v; want ErrNoBox", err)
	}
	if _, err := m.remove(ctx, RemoveAsk{}); errors.Is(err, ErrHasJoins) {
		t.Fatalf("removing mail once no mailbox is joined: %v", err)
	}
}

// down makes every call to the stand-in mail server fail, and answers how
// many calls it had been asked by then.
func down(m *Module) int {
	mem(m).Fail = func(string) error { return errors.New("the mail server does not answer") }
	return len(mem(m).Calls())
}

// TestTheJoinsAreListedWhateverTheMailServerDoes: a join stops its user's
// removal and mail's, so it is found in AutoPanel's own record: with its
// account gone from the mail server, with the account at another address,
// and with the mail server not answering at all.
func TestTheJoinsAreListedWhateverTheMailServerDoes(t *testing.T) {
	m, st := joinable(t)
	ctx := context.Background()
	if _, err := m.join(ctx, JoinAsk{Address: "ana@example.net", User: "mia"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.join(ctx, JoinAsk{Address: "ben@example.net", User: "noa"}); err != nil {
		t.Fatal(err)
	}
	// ana's account is removed behind AutoPanel's back, and ben's row says it
	// was joined at another address than its account has now.
	if err := mem(m).RemoveAccount(ctx, st.boxes[0].Account); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.boxes[1].Address = "was-ben@example.net"
	st.mu.Unlock()
	js, err := m.joins(ctx, struct{}{})
	if err != nil || len(js) != 2 {
		t.Fatalf("the joins: %+v, %v", js, err)
	}
	if js[0] != (JoinView{ID: st.boxes[0].ID, Address: "ana@example.net", User: "mia", State: BoxJoined, Gone: true, Checked: true}) {
		t.Errorf("the join of an account that is gone: %+v; want it marked gone", js[0])
	}
	if js[1] != (JoinView{ID: st.boxes[1].ID, Address: "was-ben@example.net", User: "noa", State: BoxBroken, Now: "ben@example.net", Checked: true}) {
		t.Errorf("the join of an account at another address now: %+v; want that address, and broken", js[1])
	}
	list, err := m.accountList(ctx, DomainAsk{})
	if err != nil || len(list) != 1 || list[0].Address != "ben@example.net" || list[0].Join != BoxBroken || list[0].JoinID != st.boxes[1].ID {
		t.Errorf("the accounts: %+v, %v; want ben's alone, its join said broken, by its id", list, err)
	}
	if _, err := m.remove(ctx, RemoveAsk{}); !errors.Is(err, ErrHasJoins) {
		t.Fatalf("removing mail while a join of an account that is gone is left: %v; want ErrHasJoins", err)
	}

	// The mail server down: the joins are still listed, as not checked. An end
	// by the user's name closes the join at once; what it made at the server
	// waits for the server, and a pass ends it then.
	down(m)
	js, err = m.joins(ctx, struct{}{})
	if err != nil || len(js) != 2 || js[0].User != "mia" || js[1].User != "noa" || js[0].Checked || js[0].Gone || js[1].Now != "" || js[1].State != BoxJoined {
		t.Fatalf("the joins with the mail server down: %+v, %v; want both, as the record has them, not checked", js, err)
	}
	for _, user := range []string{"mia", "noa"} {
		if _, err := m.unjoin(ctx, UnjoinAsk{User: user}); !errors.Is(err, ErrBoxEnding) {
			t.Fatalf("ending %s's join with the mail server down: %v; want ErrBoxEnding", user, err)
		}
		if got := m.WayIn(ctx, st.users[user]); got.Status != WayUnavailable || got.Secret != "" {
			t.Errorf("%s's mailbox while its join is being ended: %+v", user, got)
		}
	}
	if len(st.boxes) != 2 || st.boxes[0].State != BoxEnding || st.boxes[1].State != BoxEnding {
		t.Fatalf("after both ends, the server down: %+v", st.boxes)
	}
	mem(m).Fail = nil
	m.passBoxes(ctx, m.client(), func(what string, err error) { t.Errorf("the pass: %s: %v", what, err) })
	if len(st.boxes) != 0 {
		t.Fatalf("after the pass: %+v", st.boxes)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{}); !errors.Is(err, ErrNoBox) {
		t.Errorf("an end that names nothing: %v; want ErrNoBox", err)
	}
}

// TestAJoinIsEndedWhateverBecameOfItsAccount: a join whose account is gone at
// the mail server, and one left half ended, are ended all the same. With the
// server not answering a join is named by its id or its user, closed at once,
// and undone when the server is back.
func TestAJoinIsEndedWhateverBecameOfItsAccount(t *testing.T) {
	m, st := joinable(t)
	ctx := context.Background()
	if _, err := m.join(ctx, JoinAsk{Address: "ana@example.net", User: "mia"}); err != nil {
		t.Fatal(err)
	}
	// The account removed behind AutoPanel's back.
	if err := mem(m).RemoveAccount(ctx, st.boxes[0].Account); err != nil {
		t.Fatal(err)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ana@example.net"}); err != nil || len(st.boxes) != 0 {
		t.Fatalf("ending a join whose account is gone: %v, %+v", err, st.boxes)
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
	// With the mail server not answering, a join is ended by its id or by its
	// user. By its address alone it is not: which account is there now cannot
	// be asked, and is not guessed.
	j, err := m.join(ctx, JoinAsk{Address: "ben@example.net", User: "noa"})
	if err != nil {
		t.Fatal(err)
	}
	down(m)
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ben@example.net"}); !errors.Is(err, ErrBoxWhich) || len(st.boxes) != 1 {
		t.Fatalf("ending a join by its address alone with the mail server down: %v, %+v; want it refused, the user asked for", err, st.boxes)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{ID: j.ID}); !errors.Is(err, ErrBoxEnding) || len(st.boxes) != 1 || st.boxes[0].State != BoxEnding {
		t.Fatalf("ending a join by its id with the mail server down: %v, %+v", err, st.boxes)
	}
	mem(m).Fail = nil
	if _, err := m.unjoin(ctx, UnjoinAsk{ID: j.ID}); err != nil || len(st.boxes) != 0 {
		t.Fatalf("asking again with the server back: %v, %+v", err, st.boxes)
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
	js, err := m.joins(ctx, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, j := range js {
		if j.Address == "ana@example.net" {
			rows = append(rows, j.User+" gone="+strconv.FormatBool(j.Gone))
		}
	}
	slices.Sort(rows)
	if !slices.Equal(rows, []string{"mia gone=true", "noa gone=false"}) {
		t.Fatalf("the joins made at that address: %v", rows)
	}
	if list, _ := m.accountList(ctx, DomainAsk{}); len(list) != 2 {
		t.Fatalf("the accounts: %+v; want the two the mail server has, and no row for the one that is gone", list)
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
	// By the address alone once more. The mailbox there now is joined to no
	// one: nothing is ended. Mia's join was made at that address, of the
	// account before this one, and an address that names this mailbox does
	// not reach back to it.
	if _, err := m.unjoin(ctx, UnjoinAsk{Address: "ana@example.net"}); !errors.Is(err, ErrNoBox) {
		t.Fatalf("an end by the address of a mailbox that is joined to no one: %v; want ErrNoBox", err)
	}
	if got := whose(); len(got) != 1 || got["mia"] != "ana@example.net" {
		t.Fatalf("after that end: %v; want mia's join, of the account that was there before, left as it was", got)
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
		{ID: "stale-1", UserID: 7, UserName: "mia", Account: "gone-1", Address: "cyd@example.net", State: BoxJoined, Gen: 2},
		{ID: "stale-2", UserID: 8, UserName: "noa", Account: "gone-2", Address: "cyd@example.net", State: BoxBroken, Gen: 3},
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

// TestAJoinAndARemovalAreOneAtATime: a join, an account's removal and mail's
// removal are one at a time. With a join held between its look at the account
// and its row, a removal of that account and a removal of mail both wait, and
// then find the join: neither goes through under it.
func TestAJoinAndARemovalAreOneAtATime(t *testing.T) {
	m, st := joinable(t)
	ctx := context.Background()
	inside, release := make(chan struct{}), make(chan struct{})
	st.onUserID = func() { close(inside); <-release } // the join has seen the account, and has written no row
	joined, account, whole := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := m.join(ctx, JoinAsk{Address: "ana@example.net", User: "mia"})
		joined <- err
	}()
	<-inside
	st.onUserID = nil
	go func() {
		_, err := m.accountRemove(ctx, AccountAsk{Address: "ana@example.net"})
		account <- err
	}()
	go func() {
		_, err := m.remove(ctx, RemoveAsk{})
		whole <- err
	}()
	select {
	case err := <-account:
		t.Fatalf("the account's removal went through while it was being joined: %v", err)
	case err := <-whole:
		t.Fatalf("mail's removal went through while a mailbox was being joined: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-joined; err != nil {
		t.Fatalf("the join: %v", err)
	}
	if err := <-account; !errors.Is(err, ErrAccountJoined) {
		t.Errorf("the account's removal, after the join: %v; want ErrAccountJoined", err)
	}
	if err := <-whole; !errors.Is(err, ErrHasJoins) {
		t.Errorf("mail's removal, after the join: %v; want ErrHasJoins", err)
	}
	if len(st.boxes) != 1 {
		t.Fatalf("the joins: %+v", st.boxes)
	}
}

// TestAnEndByAddressDoesNotGuessWhatTheMailServerWouldSay: one address, two
// joins. Mia's was made at it, of an account that is gone. Noa's is of the
// account that has the address now, which it did not have when it was joined.
// With the mail server answering, an end by that address ends Noa's. With it
// not answering, the same request must not end Mia's instead: it is refused,
// and the user asked for.
func TestAnEndByAddressDoesNotGuessWhatTheMailServerWouldSay(t *testing.T) {
	for _, answers := range []bool{false, true} {
		m, st := joinable(t)
		ctx := context.Background()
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
			t.Fatal(err)
		}
		st.mu.Lock()
		st.boxes[1].Address = "was@example.net" // joined when its account had another address
		st.mu.Unlock()
		if !answers {
			down(m)
		}
		_, err := m.unjoin(ctx, UnjoinAsk{Address: "ana@example.net"})
		left := map[string]bool{}
		for _, b := range st.boxes {
			left[b.UserName] = true
		}
		switch {
		case answers && (err != nil || !left["mia"] || left["noa"]):
			t.Errorf("with the mail server answering: %v, left %v; want noa's ended, the join of the account there now", err, left)
		case !answers && (!errors.Is(err, ErrBoxWhich) || !left["mia"] || !left["noa"]):
			t.Errorf("with the mail server not answering: %v, left %v; want it refused and both joins left", err, left)
		}
	}
}

// TestAnEndByItsIdEndsThatJoinOrNothing: the id names one join for good. A
// join ended and made again, for the same user and the same account, has
// another id: an end that names the first, read a moment before, ends
// nothing. And an id is one user's: with another's name it ends nothing.
func TestAnEndByItsIdEndsThatJoinOrNothing(t *testing.T) {
	m, st := joinable(t)
	ctx := context.Background()
	first, err := m.join(ctx, JoinAsk{Address: "ana@example.net", User: "mia"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{ID: first.ID, User: "noa"}); !errors.Is(err, ErrNoBox) || len(st.boxes) != 1 {
		t.Fatalf("an end that names a join and another user: %v, %+v; want ErrNoBox", err, st.boxes)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{ID: first.ID, User: "mia"}); err != nil || len(st.boxes) != 0 {
		t.Fatalf("an end by its id and its user: %v, %+v", err, st.boxes)
	}
	again, err := m.join(ctx, JoinAsk{Address: "ana@example.net", User: "mia"})
	if err != nil || again.ID == first.ID {
		t.Fatalf("the same user joined to the same account again: %+v, %v; want another id than %q", again, err, first.ID)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{ID: first.ID, User: "mia"}); !errors.Is(err, ErrNoBox) || len(st.boxes) != 1 {
		t.Fatalf("an end that names the join before: %v, %+v; want ErrNoBox, and the join made again left", err, st.boxes)
	}
	if _, err := m.unjoin(ctx, UnjoinAsk{ID: again.ID}); err != nil || len(st.boxes) != 0 {
		t.Fatalf("an end by the id alone: %v, %+v", err, st.boxes)
	}
}
