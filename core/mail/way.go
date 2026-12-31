package mail

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// THE WAY IN — the one app password by which the mail page reads and sends as
// a joined mailbox. It is made when the mailbox is joined, may do what webmail
// needs and no more, from this host alone, and ends at the mail server a day
// later whatever AutoPanel does; a pass replaces it before that. Its life
// follows the join's row and no session's.
//
// Every step that writes a join's row, the vault's entry for it, or an app
// password with the prefix holds boxMu for its whole length, its calls to the
// mail server included. Every write of the row names the row as it was read,
// so a step that finds it changed stops. A step's order leaves the row saying
// what is done: whatever stops it, a later pass finishes or ends it.
//
// An app password is made in two places and nowhere else: in the join's own
// call, right after its administrator's reading of the account by its
// address; and in a replacement, right after the proof that the account still
// holds the one the row names.
//
// Decision: docs/decisions/mail.md#webmails-way-in

const (
	// wayPrefix begins the description of every app password made here, and
	// the join's id follows. A person's may not begin so (isWay).
	wayPrefix = "AutoPanel webmail "
	wayLife   = 24 * time.Hour // from its making to its end at the mail server
	wayRenew  = 18 * time.Hour // from this age a pass replaces it: six hourly passes before its end
	wayRoom   = 2              // beside a person's: the one in use, and the next while it is made
)

// ErrBoxEnding: a join is ended for its user, and not yet undone at the mail
// server, which did not answer.
var ErrBoxEnding = errors.New("mail: the join is being ended")

// sealedWay is what the vault holds for a joined mailbox: the secret, with
// the row's generation it was made for and the app password's id.
type sealedWay struct {
	Gen    int64  `json:"gen"`
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

// waySecret is the vault's name for the way in of a user's mailbox.
func waySecret(userID int64) string { return "way/" + strconv.FormatInt(userID, 10) }

// wayName is the description of the app password made for a join.
func wayName(b Box) string { return wayPrefix + b.ID }

// isWay reports whether an app password is one made here, for any join. A
// description alone does not say so, since a person could once give any: the
// mail server also holds it to a scope, which no person's here has, and the
// prefix is followed by a join's id.
func isWay(p provider.AppPassword) bool {
	id, ok := strings.CutPrefix(p.Device, wayPrefix)
	if raw, err := hex.DecodeString(id); !ok || err != nil || len(raw) != 16 {
		return false
	}
	return p.Scoped
}

// persons is how many of an account's app passwords are not made here.
func persons(ps []provider.AppPassword) (n int) {
	for _, p := range ps {
		if !isWay(p) {
			n++
		}
	}
	return n
}

// destroyWays destroys the account's app passwords made here, but the one
// kept, and answers how many it has of a person's. One the mail server does
// not say it destroyed is not taken as done.
func destroyWays(ctx context.Context, c provider.Server, account, kept string) (others int, err error) {
	ps, err := c.AppPasswords(ctx, account)
	if err != nil {
		return 0, err
	}
	for _, p := range ps {
		if isWay(p) && p.ID != kept {
			if err := c.RevokeAppPassword(ctx, account, p.ID); err != nil {
				return 0, err
			}
		}
	}
	return persons(ps), nil
}

// makeWay makes the app password of the join b for the row's generation gen,
// seals it, and answers its id and when it was made. The caller has just read
// the account, or has the proof that it is the join's; others is how many app
// passwords of a person's it has, which take none of the room made here.
func (m *Module) makeWay(ctx context.Context, c provider.Server, b Box, gen int64, others int) (id string, made int64, err error) {
	from, err := m.host.Forwarder(ctx, Stack+"-"+m.product.Service())
	if err != nil {
		return "", 0, err
	}
	now := m.now().Truncate(time.Second)
	p, secret, err := c.AddScopedAppPassword(ctx, b.Account, wayName(b), provider.Scope{Use: provider.UseWebmail, From: from}, now.Add(wayLife), max(others, AppPasswordLimit)+wayRoom)
	if err != nil {
		return "", 0, serverErr(err)
	}
	if !strongSecret(secret) {
		// Not sealed: the row never names it, and the next step destroys it.
		return "", 0, errors.Join(ErrWeakSecret, c.RevokeAppPassword(ctx, b.Account, p.ID))
	}
	raw, err := json.Marshal(sealedWay{Gen: gen, ID: p.ID, Secret: secret})
	if err != nil {
		return "", 0, err
	}
	defer clear(raw)
	if err := m.vault.Put(ctx, waySecret(b.UserID), raw); err != nil {
		return "", 0, err
	}
	return p.ID, now.Unix(), nil
}

// moveBox writes the row b on to state with that app password, and answers it as
// it is then. False: the row is no longer b, and the step that asked stops.
func (m *Module) moveBox(ctx context.Context, b Box, state, wayID string, wayMade int64) (Box, bool, error) {
	moved, err := m.store.BoxStep(ctx, b, state, wayID, wayMade)
	if err != nil || !moved {
		return b, false, err
	}
	b.State, b.WayID, b.WayMade, b.Gen = state, wayID, wayMade, b.Gen+1
	return b, true, nil
}

// finishJoin makes the first app password of a join whose row was just
// written, for the account its administrator just read. boxMu is held. When
// it fails the row stays joining: nothing takes it up again, the pass marks
// it broken, and an administrator ends it.
func (m *Module) finishJoin(ctx context.Context, c provider.Server, b Box) (Box, error) {
	others, err := destroyWays(ctx, c, b.Account, "") // left by a join before this one
	if err != nil {
		return b, serverErr(err)
	}
	id, made, err := m.makeWay(ctx, c, b, b.Gen+1, others)
	if err != nil {
		return b, err
	}
	b, moved, err := m.moveBox(ctx, b, BoxJoined, id, made)
	if err == nil && !moved {
		err = ErrNoBox // ended by another hand between the two writes
	}
	return b, err
}

// checkBox checks a joined mailbox, and replaces its app password when it is
// due. boxMu is held. The proof that the account is the one that was joined:
// it has the row's address, is no administrator's, and holds the app password
// the row names, ended or not. Without it the join is broken, and nothing is
// made for it. A mail server that does not answer proves nothing and breaks
// nothing.
func (m *Module) checkBox(ctx context.Context, c provider.Server, b Box) error {
	a, err := c.Account(ctx, b.Account)
	if err != nil && !errors.Is(err, provider.ErrNoAccount) {
		return err
	}
	proven := err == nil && a.Address == b.Address && !a.Admin && b.WayID != ""
	if proven {
		ps, err := c.AppPasswords(ctx, b.Account)
		if err != nil {
			return err
		}
		p, held := pick(ps, b.WayID)
		proven = held && isWay(p) && p.Device == wayName(b)
	}
	if !proven {
		_, _, err := m.moveBox(ctx, b, BoxBroken, b.WayID, b.WayMade)
		return err
	}
	// The one before, or one a replacement made and never recorded.
	others, err := destroyWays(ctx, c, b.Account, b.WayID)
	if err != nil {
		return err
	}
	due := !m.now().Before(time.Unix(b.WayMade, 0).Add(wayRenew))
	if !due {
		way, err := m.sealedWayOf(ctx, b)
		if errors.Is(err, ErrLocked) {
			return err // it cannot be said whether it is there
		}
		due = err != nil || way.Gen != b.Gen || way.ID != b.WayID
	}
	if !due {
		return nil
	}
	// The new one beside the old, which is destroyed last: wherever this
	// stops, the account holds the one the row names.
	old := b.WayID
	id, made, err := m.makeWay(ctx, c, b, b.Gen+1, others)
	if err != nil {
		return err
	}
	b, moved, err := m.moveBox(ctx, b, BoxJoined, id, made)
	if err != nil || !moved {
		return err
	}
	return c.RevokeAppPassword(ctx, b.Account, old)
}

// sealedWayOf is the vault's entry for a join; an error when there is none
// that reads.
func (m *Module) sealedWayOf(ctx context.Context, b Box) (sealedWay, error) {
	raw, err := m.vault.Get(ctx, waySecret(b.UserID))
	if err != nil {
		return sealedWay{}, err
	}
	defer clear(raw)
	var way sealedWay
	if err := json.Unmarshal(raw, &way); err != nil {
		return sealedWay{}, errors.New("mail: a mailbox's sealed way in does not read")
	}
	return way, nil
}

// endBox undoes a join whose row says ending, and deletes the row. boxMu is
// held. Each of its acts is safe to do again.
func (m *Module) endBox(ctx context.Context, c provider.Server, b Box) error {
	switch _, err := c.Account(ctx, b.Account); {
	case errors.Is(err, provider.ErrNoAccount): // its app passwords went with it
	case err != nil:
		return err
	default:
		if _, err := destroyWays(ctx, c, b.Account, ""); err != nil {
			return err
		}
	}
	if err := m.vault.Delete(ctx, waySecret(b.UserID)); err != nil && !errors.Is(err, ErrNoSecret) {
		return err
	}
	_, err := m.store.BoxEnd(ctx, b)
	return err
}

// passBoxes looks at every join once: one left joining is broken, one ending
// is ended, one joined is checked. fail is told what could not be done, and of
// each mailbox whose app password should have been replaced by now.
func (m *Module) passBoxes(ctx context.Context, c provider.Server, fail func(what string, err error)) {
	boxes, err := m.store.Boxes(ctx)
	if err != nil {
		fail("the joined mailboxes", err)
		return
	}
	for _, seen := range boxes {
		if err := m.passBox(ctx, c, seen.UserID); err != nil {
			fail(seen.Address+" webmail", err)
		}
		b, ok, err := m.store.BoxOf(ctx, seen.UserID)
		if err != nil || !ok || b.State != BoxJoined {
			continue
		}
		if age := m.now().Sub(time.Unix(b.WayMade, 0)); age >= wayLife {
			fail(b.Address+" webmail", errors.New("its app password has ended and could not be replaced: the mailbox's page is unavailable until it is"))
		} else if age >= wayRenew {
			fail(b.Address+" webmail", fmt.Errorf("its app password could not be replaced yet; it ends in %d hours, and the mailbox's page with it", int((wayLife-age+time.Hour-1)/time.Hour)))
		}
	}
}

// passBox takes the row of one user as it is once the lock is had.
func (m *Module) passBox(ctx context.Context, c provider.Server, userID int64) error {
	m.boxMu.Lock()
	defer m.boxMu.Unlock()
	b, ok, err := m.store.BoxOf(ctx, userID)
	if err != nil || !ok {
		return err
	}
	switch b.State {
	case BoxJoining:
		_, _, err = m.moveBox(ctx, b, BoxBroken, b.WayID, b.WayMade)
	case BoxEnding:
		err = m.endBox(ctx, c, b)
	case BoxJoined:
		err = m.checkBox(ctx, c, b)
	}
	return err
}

// BoxAnswer is what the mail page's process is told of a user's mailbox for
// one request. Secret is the mailbox's app password: used for that request,
// then dropped.
type BoxAnswer struct {
	Status  string `json:"status"`
	Account string `json:"account,omitempty"` // the mail server's account id
	Address string `json:"address,omitempty"`
	Secret  string `json:"secret,omitempty"`
}

// BoxAnswer's statuses that are the mailbox's own; the caller adds those of
// the session.
const (
	WayOK          = "ok"
	WayNoMailbox   = "no-mailbox"
	WayBroken      = "broken"
	WayDisabled    = "disabled"
	WayUnavailable = "unavailable"
)

// WayIn answers how a user's mailbox is entered now. It takes no lock and
// remembers nothing: the row, the account and the secret are each read at the
// request, and the row once more as the last act. That second reading is the
// decision: a step that wrote the row since the first (an unjoin, a break, a
// replacement) refuses this one, whatever the vault still held.
func (m *Module) WayIn(ctx context.Context, userID int64) BoxAnswer {
	b, ok, err := m.store.BoxOf(ctx, userID)
	switch {
	case err != nil:
		return BoxAnswer{Status: WayUnavailable}
	case !ok:
		return BoxAnswer{Status: WayNoMailbox}
	case b.State == BoxBroken:
		return BoxAnswer{Status: WayBroken}
	case b.State != BoxJoined: // being made or being ended
		return BoxAnswer{Status: WayUnavailable}
	case !m.now().Before(time.Unix(b.WayMade, 0).Add(wayLife)):
		return BoxAnswer{Status: WayUnavailable}
	}
	c, err := m.ready(ctx)
	if err != nil {
		return BoxAnswer{Status: WayUnavailable}
	}
	a, err := c.Account(ctx, b.Account)
	switch {
	case errors.Is(err, provider.ErrNoAccount), err == nil && (a.Address != b.Address || a.Admin):
		return BoxAnswer{Status: WayBroken} // the pass writes it so
	case err != nil:
		return BoxAnswer{Status: WayUnavailable}
	case a.Disabled:
		return BoxAnswer{Status: WayDisabled}
	}
	way, err := m.sealedWayOf(ctx, b)
	if err != nil || way.Secret == "" || way.Gen != b.Gen || way.ID != b.WayID {
		return BoxAnswer{Status: WayUnavailable}
	}
	if last, ok, err := m.store.BoxOf(ctx, userID); err != nil || !ok || last != b {
		return BoxAnswer{Status: WayUnavailable}
	}
	return BoxAnswer{Status: WayOK, Account: a.ID, Address: a.Address, Secret: way.Secret}
}
