package mail

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/yongjohnlee80/autopanel/core/audit"
	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// THE JOIN'S VERBS — an administrator joins a user to a mail account, and
// ends the join. For now a join is its row and nothing more: the mailbox's
// app password, which the mail page will read and send with, is made in the
// step after this one, between the row's two writes. So the states a row
// passes through are already the ones that step needs.
//
// A join, its end, the removal of a mail account and the removal of mail are
// one at a time (boxMu): an account is not removed while it is being joined,
// and mail is not removed between a join's look and its row.

var (
	// ErrAccountJoined: the mail account is joined to a user.
	ErrAccountJoined = errors.New("mail: the account is joined to a user")
	// ErrHasJoins: mail still has a mailbox joined to a user.
	ErrHasJoins = errors.New("mail: a mailbox is still joined to a user")
	// ErrBoxWhich: the address alone does not say which join is meant: more
	// than one was made at it, or the mail server did not answer which
	// account is there now.
	ErrBoxWhich = errors.New("mail: the address alone does not say which join is meant")
)

// JoinAsk is mail.account.join's param.
type JoinAsk struct {
	Address string `json:"address"`
	User    string `json:"user"`
}

// JoinView is a join, as its verbs answer it. ID is the join's own name, which
// no other join has or will have: an end that names it ends that join or
// nothing. Address is the address the join was made at. Checked: the mail
// server answered for this view; then Gone says it lists no such mailbox (it
// was removed there, or is its administrator's now), and Now is the
// account's address when it is no longer that one. Without Checked neither
// is known.
type JoinView struct {
	ID      string `json:"id"`
	Address string `json:"address"`
	User    string `json:"user"`
	State   string `json:"state"`
	Now     string `json:"now,omitempty"`
	Gone    bool   `json:"gone,omitempty"`
	Checked bool   `json:"checked"`
}

// stateOf is a join's state as it is said: the row's, and broken for a join
// whose account has another address now than the one it was joined at. That
// account is not the mailbox that was joined, and the join opens nothing.
// Nothing here writes it: the pass that checks a join does, in its own step.
func stateOf(b Box, now string) string {
	if now != b.Address && b.State == BoxJoined {
		return BoxBroken
	}
	return b.State
}

// joins lists the joins from AutoPanel's own record. The mail server is asked
// what became of each account, and the list is answered without it when it
// does not answer: a join stops its user's removal and mail's, so it must be
// findable, and endable, with the mail server down.
func (m *Module) joins(ctx context.Context, _ struct{}) ([]JoinView, error) {
	boxes, err := m.store.Boxes(ctx)
	if err != nil {
		return nil, err
	}
	var accounts []provider.Account
	checked := false
	if c, err := m.ready(ctx); err == nil {
		if as, err := c.Accounts(ctx); err == nil {
			accounts, checked = as, true
		}
	}
	out := make([]JoinView, 0, len(boxes))
	for _, b := range boxes {
		v := JoinView{ID: b.ID, Address: b.Address, User: b.UserName, State: b.State, Checked: checked}
		if checked {
			i := slices.IndexFunc(accounts, func(a provider.Account) bool { return a.ID == b.Account && !a.Admin })
			if i < 0 {
				v.Gone = true
			} else if now := accounts[i].Address; now != b.Address {
				v.Now, v.State = now, stateOf(b, now)
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// join joins the user of that name to the account at that address.
func (m *Module) join(ctx context.Context, p JoinAsk) (JoinView, error) {
	c, err := m.ready(ctx)
	if err != nil {
		return JoinView{}, err
	}
	local, domain, err := m.address(ctx, p.Address)
	if err != nil {
		return JoinView{}, err
	}
	m.boxMu.Lock()
	defer m.boxMu.Unlock()
	a, _, err := m.find(ctx, c, local, domain)
	if err != nil {
		return JoinView{}, err
	}
	user := strings.TrimSpace(p.User)
	id, found, err := m.store.UserID(ctx, user)
	if err != nil {
		return JoinView{}, err
	}
	if !found {
		return JoinView{}, ErrNoSuchUser
	}
	b, err := m.store.BoxJoin(ctx, Box{UserID: id, Account: a.ID, Address: a.Address, State: BoxJoining, JoinedAt: m.now().Unix(), JoinedBy: audit.Actor(ctx)})
	if err != nil {
		return JoinView{}, err
	}
	// What a join needs at the mail server is made here, once there is any.
	moved, err := m.store.BoxStep(ctx, b, BoxJoined, "", 0)
	if err != nil {
		return JoinView{}, err
	}
	if !moved {
		return JoinView{}, ErrNoBox // ended by another hand between the two writes: nothing is left to finish
	}
	return JoinView{ID: b.ID, Address: a.Address, User: user, State: BoxJoined, Checked: true}, nil
}

// UnjoinAsk is mail.account.unjoin's param: the join's id, its user, its
// address, or any of them together. The id names one join and no other, ever;
// a user has one join at a time, so the user names it too.
type UnjoinAsk struct {
	ID      string `json:"id,omitempty"`
	Address string `json:"address,omitempty"`
	User    string `json:"user,omitempty"`
}

// unjoin ends a join. It needs nothing of the mail server: a join whose
// account is gone there, or has another address now, is ended all the same.
func (m *Module) unjoin(ctx context.Context, p UnjoinAsk) (struct{}, error) {
	if _, ok, err := m.store.State(ctx); err != nil {
		return struct{}{}, err
	} else if !ok {
		return struct{}{}, ErrNotSetUp
	}
	m.boxMu.Lock()
	defer m.boxMu.Unlock()
	id, address, user := strings.TrimSpace(p.ID), strings.ToLower(strings.TrimSpace(p.Address)), strings.TrimSpace(p.User)
	if id == "" && address == "" && user == "" {
		return struct{}{}, ErrNoBox
	}
	b, err := m.pick(ctx, id, address, user)
	if err != nil {
		return struct{}{}, err
	}
	// Ending first, and the end after: what the join made at the mail server
	// is destroyed between the two, once there is any. A row left at "ending"
	// is ended by asking again.
	if b.State != BoxEnding {
		moved, err := m.store.BoxStep(ctx, b, BoxEnding, b.WayID, b.WayMade)
		if err != nil {
			return struct{}{}, err
		}
		if !moved {
			return struct{}{}, ErrNoBox
		}
		b.State, b.Gen = BoxEnding, b.Gen+1
	}
	if ended, err := m.store.BoxEnd(ctx, b); err != nil {
		return struct{}{}, err
	} else if !ended {
		return struct{}{}, ErrNoBox
	}
	return struct{}{}, nil
}

// pick is the join an end names. An address alone does not always name one:
// an account removed at the mail server and made again at the same address
// is another account, and each may have been joined in its time; and an
// account may have been given another address there since it was joined.
//
//   - With an id: that join, and no other. A user given with it must be its
//     user. An end that names a join read a moment ago ends that join or
//     nothing: one ended and made again since has another id.
//   - With a user: that user's join. An address given too must be that
//     join's: made at it, or its account is the one the mail server has there
//     now. The user alone asks the mail server nothing.
//   - With an address alone, the mail server must answer. A mailbox it has
//     there now is the one meant: its join is ended, and when it has none
//     nothing is, though another account was joined at that address before
//     it. That join is another mailbox's, and is named by its user or its
//     id. With no mailbox there, the one join that was made at that address
//     is meant; two are not chosen between. When the server does not answer,
//     what it would have said is not guessed, and the user is asked for: the
//     same address would otherwise name one join with the server up and
//     another with it down.
func (m *Module) pick(ctx context.Context, id, address, user string) (Box, error) {
	boxes, err := m.store.Boxes(ctx)
	if err != nil {
		return Box{}, err
	}
	if id != "" {
		for _, b := range boxes {
			if b.ID == id && (user == "" || b.UserName == user) {
				return b, nil
			}
		}
		return Box{}, ErrNoBox
	}
	if user != "" {
		for _, b := range boxes {
			if b.UserName != user {
				continue
			}
			if address == "" || b.Address == address {
				return b, nil
			}
			if now, known := m.nowAt(ctx, address); known && now == b.Account {
				return b, nil
			}
		}
		return Box{}, ErrNoBox
	}
	now, known := m.nowAt(ctx, address)
	if !known {
		return Box{}, ErrBoxWhich
	}
	if now != "" {
		for _, b := range boxes {
			if b.Account == now {
				return b, nil
			}
		}
		// A mailbox is there and is joined to no one. A join made at this
		// address before it is another account's, which may be gone or live
		// on at another address: an address that names this mailbox does not
		// end that one.
		return Box{}, ErrNoBox
	}
	var at []Box
	for _, b := range boxes {
		if b.Address == address {
			at = append(at, b)
		}
	}
	switch len(at) {
	case 0:
		return Box{}, ErrNoBox
	case 1:
		return at[0], nil
	}
	return Box{}, ErrBoxWhich
}

// nowAt is the mail server's id of the mailbox now at address, and whether
// the server said: "" and known when it has no mailbox there (or the address
// is of no mail domain), and not known when it could not be asked or did not
// answer. The two are never taken for each other.
func (m *Module) nowAt(ctx context.Context, address string) (id string, known bool) {
	local, domain, err := m.address(ctx, address)
	if err != nil {
		return "", errors.Is(err, ErrBadAddress) // no mail domain's address: no mailbox there, and no need to ask
	}
	c, err := m.ready(ctx)
	if err != nil {
		return "", false
	}
	a, _, err := m.find(ctx, c, local, domain)
	switch {
	case err == nil:
		return a.ID, true
	case errors.Is(err, ErrNoAccount), errors.Is(err, ErrAdminAccount), errors.Is(err, ErrBadAddress):
		return "", true // the server answered: no mailbox of a member's is there
	}
	return "", false
}

// joinOf is the join of the account with that id at the mail server, if it
// has one.
func (m *Module) joinOf(ctx context.Context, account string) (Box, bool, error) {
	boxes, err := m.store.Boxes(ctx)
	if err != nil {
		return Box{}, false, err
	}
	for _, b := range boxes {
		if b.Account == account {
			return b, true, nil
		}
	}
	return Box{}, false, nil
}
