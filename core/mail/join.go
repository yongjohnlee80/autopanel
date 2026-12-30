package mail

import (
	"context"
	"errors"
	"strings"

	"github.com/yongjohnlee80/autopanel/core/audit"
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
	// ErrBoxWhich: more than one join was made at the address, and the ask
	// does not say whose is meant.
	ErrBoxWhich = errors.New("mail: more than one join was made at that address")
)

// JoinAsk is mail.account.join's param.
type JoinAsk struct {
	Address string `json:"address"`
	User    string `json:"user"`
}

// JoinView is a join, as its verbs answer it.
type JoinView struct {
	Address string `json:"address"`
	User    string `json:"user"`
	State   string `json:"state"`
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
	b := Box{UserID: id, Account: a.ID, Address: a.Address, State: BoxJoining, Gen: 1, JoinedAt: m.now().Unix(), JoinedBy: audit.Actor(ctx)}
	if err := m.store.BoxJoin(ctx, b); err != nil {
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
	return JoinView{Address: a.Address, User: user, State: BoxJoined}, nil
}

// UnjoinAsk is mail.account.unjoin's param. User is the join's user, and may
// be left out when the address alone tells which join is meant.
type UnjoinAsk struct {
	Address string `json:"address"`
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
	b, err := m.pick(ctx, strings.ToLower(strings.TrimSpace(p.Address)), strings.TrimSpace(p.User))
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
// account may have been given another address there since it was joined. A
// user has one join, so the user's name with the address names it exactly.
//
//   - With a user: that user's join, when it is of that address: made at it,
//     or its account is the one the mail server has there now.
//   - With an address alone: the join of the account the mail server has
//     there now; with none, the one join that was made at that address. Two
//     such joins are not chosen between: the user is asked for.
func (m *Module) pick(ctx context.Context, address, user string) (Box, error) {
	boxes, err := m.store.Boxes(ctx)
	if err != nil {
		return Box{}, err
	}
	if user != "" {
		for _, b := range boxes {
			if b.UserName != user {
				continue
			}
			if b.Address == address || m.nowAt(ctx, address) == b.Account {
				return b, nil
			}
		}
		return Box{}, ErrNoBox
	}
	if id := m.nowAt(ctx, address); id != "" {
		for _, b := range boxes {
			if b.Account == id {
				return b, nil
			}
		}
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

// nowAt is the mail server's id of the mailbox now at address: "" when it
// has none there, when the address is of no mail domain, and when the server
// cannot be asked. It is asked only to tell joins apart, and an end goes on
// without its answer.
func (m *Module) nowAt(ctx context.Context, address string) string {
	c, err := m.ready(ctx)
	if err != nil {
		return ""
	}
	local, domain, err := m.address(ctx, address)
	if err != nil {
		return ""
	}
	a, _, err := m.find(ctx, c, local, domain)
	if err != nil {
		return ""
	}
	return a.ID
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
