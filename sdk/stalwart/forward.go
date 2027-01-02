package stalwart

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// FORWARDING — an account's mail sent on to addresses outside. Stalwart has
// no forwarding field: it is a Sieve redirect in the account's own script.
// AutoPanel writes one script, of one fixed shape, and reads back only that
// shape; a script it did not write is never changed. Decision:
// docs/decisions/mail.md, "Forwarding".

// forwardScript is the name of the script AutoPanel writes.
const forwardScript = "autopanel-forward"

// forwardPaused begins its name while the account is disabled; random
// characters follow, for one that the owner took would keep it from being
// paused. It is not active then, and the name tells it from one that somebody
// switched off in the mail server, which enabling the account must not switch
// on. Any other script of such a name is the owner's.
const forwardPaused = "autopanel-forward-paused-"

// A note is what AutoPanel keeps beside a script of the account's own that it
// switched off with the account: which one it was, by its id. So enabling
// switches on that one, and never one its owner had off. The script itself is
// not touched. A note is a script that does nothing and is never active.
//
// The owner can give a script of theirs any name and any text but one that is
// known for a note only when it is one: whatever is not, is theirs, and stops
// with the account like any other. A note's name ends in random characters, for
// a name that is taken already would keep one from being written.
const (
	noteName = "autopanel-paused-"
	noteHead = "# autopanel: while the account is disabled, its own script "
	noteTail = " is switched off. Enabling it in Mail > Accounts switches that on again.\nkeep;\n"
)

// note is one that was read back: its own id, and the script's it names.
type note struct{ id, of string }

// notes are AutoPanel's among an account's scripts.
func (s server) notes(ctx context.Context, accountID string, scripts []sieveScript) (out []note, err error) {
	for _, sc := range scripts {
		if sc.IsActive || !strings.HasPrefix(sc.Name, noteName) {
			continue
		}
		raw, err := s.c.blob(ctx, accountID, sc.BlobID, maxScript)
		if err != nil {
			return nil, err
		}
		rest, head := strings.CutPrefix(string(raw), noteHead)
		of, tail := strings.CutSuffix(rest, noteTail)
		if head && tail && idForm.MatchString(of) {
			out = append(out, note{sc.ID, of})
		}
	}
	return out, nil
}

// forwardShape is what AutoPanel's script says around the addresses. An older
// one is still read as AutoPanel's, and written anew (RenewForward).
type forwardShape struct{ head, line string }

var (
	forwardNow = forwardShape{
		head: "# autopanel-forward v2: written by AutoPanel. Change it from Mail > Accounts, not here.\n" +
			"require [\"copy\", \"envelope\", \"redirect-dsn\", \"spamtestplus\", \"relational\", \"comparator-i;ascii-numeric\"];\n" +
			// Only what the server did not mark as spam is sent on: forwarded spam is
			// sent by us. A message marked as spam falls to the implicit keep. So does
			// one with no sender on its envelope, a mail server's own report: the
			// report of a message that could not be sent on would be sent after it.
			"if allof(not envelope :is \"from\" \"\", not spamtest :value \"ge\" :comparator \"i;ascii-numeric\" :percent \"50\") {\n",
		// Stalwart reports a redirect that failed only when it is asked to.
		line: "    redirect :copy :notify \"FAILURE,DELAY\" \"",
	}
	// Until v0.2.24. What it could not send on was lost without a word.
	forwardV1 = forwardShape{
		head: "# autopanel-forward v1: written by AutoPanel. Change it from Mail > Accounts, not here.\n" +
			"require [\"copy\", \"spamtestplus\", \"relational\", \"comparator-i;ascii-numeric\"];\n" +
			"if not spamtest :value \"ge\" :comparator \"i;ascii-numeric\" :percent \"50\" {\n",
		line: "    redirect :copy \"",
	}
)

const (
	forwardLineEnd = "\";\n"
	forwardDiscard = "    discard;\n"
	forwardEnd     = "}\n"
)

// generateForward is the script that forwards to f.To.
func generateForward(f provider.Forward) string { return forwardNow.script(f) }

// script is f in this shape. An address reaches it only inside a quoted
// string, and the caller has refused any with a quote, a backslash or a
// control character.
func (sh forwardShape) script(f provider.Forward) string {
	var b strings.Builder
	b.WriteString(sh.head)
	for _, to := range f.To {
		b.WriteString(sh.line + to + forwardLineEnd)
	}
	if !f.Keep {
		b.WriteString(forwardDiscard)
	}
	b.WriteString(forwardEnd)
	return b.String()
}

// parseForward reads a script back, and whether it is of an older shape. ok
// only when it is, byte for byte, what AutoPanel writes or wrote for what it
// answers: one changed by hand is not AutoPanel's.
func parseForward(script string) (f provider.Forward, old, ok bool) {
	if f, ok = forwardNow.parse(script); ok {
		return f, false, true
	}
	f, ok = forwardV1.parse(script)
	return f, ok, ok
}

func (sh forwardShape) parse(script string) (f provider.Forward, ok bool) {
	rest, found := strings.CutPrefix(script, sh.head)
	if !found {
		return f, false
	}
	f.Keep = true
	for {
		line, after, found := strings.Cut(rest, "\n")
		if !found {
			return provider.Forward{}, false
		}
		line += "\n"
		switch {
		case strings.HasPrefix(line, sh.line) && strings.HasSuffix(line, forwardLineEnd):
			to := line[len(sh.line) : len(line)-len(forwardLineEnd)]
			if !plainAddress(to) {
				return provider.Forward{}, false
			}
			f.To = append(f.To, to)
		case line == forwardDiscard:
			f.Keep = false
		case line == forwardEnd:
			if len(f.To) == 0 || sh.script(f) != script {
				return provider.Forward{}, false
			}
			return f, true
		default:
			return provider.Forward{}, false
		}
		rest = after
	}
}

// plainAddress reports whether to may stand inside the script's quoted
// string: one @, and no quote, backslash, space or control character. The
// core checks an address's form; this is the script's own last word, for
// what it writes and for what it reads back.
func plainAddress(to string) bool {
	if strings.Count(to, "@") != 1 || len(to) > 254 {
		return false
	}
	for _, r := range to {
		if r <= 0x20 || r == 0x7f || r == '"' || r == '\\' || r > 0x7e {
			return false
		}
	}
	return true
}

// sieveCaps are the capabilities a Sieve method needs.
var sieveCaps = []string{"urn:ietf:params:jmap:core", "urn:ietf:params:jmap:sieve"}

// sieveScript is one of an account's scripts.
type sieveScript struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	BlobID   string `json:"blobId"`
	IsActive bool   `json:"isActive"`
}

// sieveScripts are the account's Sieve scripts.
func (c *Client) sieveScripts(ctx context.Context, accountID string) ([]sieveScript, error) {
	var got struct {
		List []sieveScript `json:"list"`
	}
	err := c.callUsing(ctx, sieveCaps, "SieveScript/get", map[string]any{"accountId": accountID}, &got)
	return got.List, err
}

// sieveSet is one SieveScript/set on the account.
func (c *Client) sieveSet(ctx context.Context, accountID string, args map[string]any) error {
	args["accountId"] = accountID
	var a setAnswer
	if err := c.callUsing(ctx, sieveCaps, "SieveScript/set", args, &a); err != nil {
		return err
	}
	return a.refused("SieveScript/set")
}

// blob reads one of the account's blobs, of at most max bytes.
func (c *Client) blob(ctx context.Context, accountID, blobID string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/jmap/download/"+url.PathEscape(accountID)+"/"+url.PathEscape(blobID)+"/script", nil)
	if err != nil {
		return nil, err
	}
	raw, status, err := c.do(req, max)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("mail: reading a script: Stalwart answered %d", status)
	}
	return raw, nil
}

// upload stores data as a blob of the account's and answers its ID.
func (c *Client) upload(ctx context.Context, accountID string, data []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/jmap/upload/"+url.PathEscape(accountID)+"/", bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/sieve")
	raw, status, err := c.do(req, 64<<10)
	if err != nil {
		return "", err
	}
	var up struct {
		BlobID string `json:"blobId"`
	}
	if status != http.StatusOK || json.Unmarshal(raw, &up) != nil || up.BlobID == "" {
		return "", fmt.Errorf("mail: storing a script: Stalwart answered %d", status)
	}
	return up.BlobID, nil
}

// do sends req with the client's credential and reads at most max bytes of
// the answer.
func (c *Client) do(req *http.Request, max int64) ([]byte, int, error) {
	auth, err := c.auth(req.Context())
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", auth)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, resp.StatusCode, ErrUnauthorized
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(raw)) > max {
		return nil, resp.StatusCode, fmt.Errorf("mail: Stalwart's answer is larger than %d bytes", max)
	}
	return raw, resp.StatusCode, nil
}

// redirectLimit is how many redirects the server runs for one message of a
// user's script: the lesser of its redirect limit and its limit on messages a
// script sends. One, unless an administrator raised them.
func (c *Client) redirectLimit(ctx context.Context) (int, error) {
	var got struct {
		List []struct {
			MaxRedirects   *int `json:"maxRedirects"`
			MaxOutMessages *int `json:"maxOutMessages"`
		} `json:"list"`
	}
	if err := c.call(ctx, "x:SieveUserInterpreter/get", map[string]any{"ids": []string{"singleton"}, "properties": []string{"maxRedirects", "maxOutMessages"}}, &got); err != nil {
		return 0, err
	}
	n := 1 // the server's default
	if len(got.List) == 1 {
		if r := got.List[0].MaxRedirects; r != nil {
			n = *r
		}
		if out := got.List[0].MaxOutMessages; out != nil && *out < n {
			n = *out
		}
	}
	return max(min(n, provider.MaxForwards), 0), nil
}

// maxScript is the most of a script that is read back: AutoPanel's own is
// far smaller, and a larger one is not AutoPanel's.
const maxScript = 16 << 10

// forwardState reads how the account forwards: by AutoPanel's script when it
// is the active one and is what AutoPanel writes; other when another script
// is active, or the one of AutoPanel's name was changed by hand.
func (s server) forwardState(ctx context.Context, accountID string) (st provider.ForwardState, ours *sieveScript, old bool, err error) {
	scripts, err := s.c.sieveScripts(ctx, accountID)
	if err != nil {
		return st, nil, false, err
	}
	var active *sieveScript
	for i := range scripts {
		if scripts[i].IsActive {
			active = &scripts[i]
		}
		if scripts[i].Name == forwardScript {
			ours = &scripts[i]
		}
	}
	if st.Max, err = s.c.redirectLimit(ctx); err != nil {
		return st, nil, false, err
	}
	if active != nil && active != ours {
		st.Other = true
		return st, ours, false, nil
	}
	for i := 0; ours == nil && i < len(scripts); i++ {
		if !strings.HasPrefix(scripts[i].Name, forwardPaused) { // none is active here
			continue
		}
		raw, err := s.c.blob(ctx, accountID, scripts[i].BlobID, maxScript)
		if err != nil {
			return st, nil, false, err
		}
		if _, _, ok := parseForward(string(raw)); ok {
			ours = &scripts[i]
		}
	}
	if active == nil {
		notes, err := s.notes(ctx, accountID, scripts)
		if err != nil {
			return st, ours, false, err
		}
		if len(notes) > 0 {
			st.Other, st.Paused = true, true
			return st, ours, false, nil
		}
	}
	if ours == nil {
		return st, nil, false, nil
	}
	// The script's text is read only now: it is AutoPanel's by name, and
	// either active or the only candidate to replace.
	raw, err := s.c.blob(ctx, accountID, ours.BlobID, maxScript)
	if err != nil {
		return st, ours, false, err
	}
	f, old, ok := parseForward(string(raw))
	switch {
	case !ok:
		st.Other = true // of AutoPanel's name, and not what AutoPanel writes
	case ours.IsActive:
		st.Forward = f
	case ours.Name != forwardScript:
		st.Forward, st.Paused = f, true
	}
	return st, ours, old, nil
}

func (s server) Forward(ctx context.Context, accountID string) (provider.ForwardState, error) {
	st, _, _, err := s.forwardState(ctx, accountID)
	return st, refused(err)
}

// RenewForward implements provider.Server: AutoPanel's script of an older shape,
// or one that is not paused as the account now is, is written as SetForward
// writes it. In one write: one of a disabled account is not active in between.
func (s server) RenewForward(ctx context.Context, accountID string, goesOn bool) (bool, error) {
	a, _, err := s.c.Account(ctx, accountID)
	if err != nil {
		return false, refused(err)
	}
	return s.pauseForward(ctx, accountID, a.Disabled && !goesOn)
}

func (s server) SetForward(ctx context.Context, accountID string, f provider.Forward) error {
	st, ours, _, err := s.forwardState(ctx, accountID)
	if err != nil {
		return refused(err)
	}
	if st.Other {
		return &provider.Refusal{Why: "a Sieve script AutoPanel did not write is the account's own: forwarding is set in that script, in the mail server"}
	}
	if len(f.To) == 0 {
		if ours == nil {
			return nil // nothing to turn off
		}
		if ours.IsActive {
			if err := s.c.sieveSet(ctx, accountID, map[string]any{"onSuccessDeactivateScript": true}); err != nil {
				return refused(err)
			}
		}
		return refused(s.c.sieveSet(ctx, accountID, map[string]any{"destroy": []string{ours.ID}}))
	}
	if len(f.To) > st.Max {
		return provider.ErrTooManyForwards
	}
	for _, to := range f.To {
		if !plainAddress(to) {
			return &provider.Refusal{Why: "an address that cannot be written into a script"}
		}
	}
	a, _, err := s.c.Account(ctx, accountID)
	if err != nil {
		return refused(err)
	}
	return s.writeForward(ctx, accountID, ours, f, a.Disabled)
}

// pauseForward pauses what the account sends on, or has it go on, and writes
// AutoPanel's script of an older shape anew. It reports whether there was
// anything to do.
func (s server) pauseForward(ctx context.Context, accountID string, pause bool) (bool, error) {
	st, ours, old, err := s.forwardState(ctx, accountID)
	switch {
	case err != nil:
		return false, refused(err)
	case st.Other || st.Paused && len(st.To) == 0:
		return s.pauseOwn(ctx, accountID, pause)
	case len(st.To) == 0 || !old && st.Paused == pause:
		return false, nil
	}
	return true, s.writeForward(ctx, accountID, ours, st.Forward, pause)
}

// pauseOwn switches off the script of the account's own that is active, with a
// note of which it was, or on again the one that a note names. Each is one
// call, which the server does whole or not.
func (s server) pauseOwn(ctx context.Context, accountID string, pause bool) (bool, error) {
	scripts, err := s.c.sieveScripts(ctx, accountID)
	if err != nil {
		return false, refused(err)
	}
	notes, err := s.notes(ctx, accountID, scripts)
	if err != nil {
		return false, refused(err)
	}
	active, old := "", make([]string, 0, len(notes)) // of an earlier time, or of a try that was ended
	for _, sc := range scripts {
		if sc.IsActive {
			active = sc.ID
		}
	}
	for _, n := range notes {
		old = append(old, n.id)
	}
	set := map[string]any{}
	switch {
	case pause && active == "", !pause && len(notes) == 0:
		return false, nil
	case pause:
		blob, err := s.c.upload(ctx, accountID, []byte(noteHead+active+noteTail))
		if err != nil {
			return false, refused(err)
		}
		set["create"] = map[string]any{"n": map[string]any{"name": noteName + strings.ToLower(rand.Text()), "blobId": blob}}
		set["onSuccessDeactivateScript"] = true
	case active == "": // else somebody chose another meanwhile
		for _, n := range notes {
			if !slices.Contains(old, n.of) && slices.ContainsFunc(scripts, func(sc sieveScript) bool { return sc.ID == n.of }) {
				set["onSuccessActivateScript"] = n.of // one that was removed is passed over
			}
		}
	}
	if len(old) > 0 {
		set["destroy"] = old
	}
	return true, refused(s.c.sieveSet(ctx, accountID, set))
}

// writeForward writes the script for f, in the place of ours when there is
// one, and makes it the active one, or a paused one.
func (s server) writeForward(ctx context.Context, accountID string, ours *sieveScript, f provider.Forward, paused bool) error {
	blob, err := s.c.upload(ctx, accountID, []byte(generateForward(f)))
	if err != nil {
		return refused(err)
	}
	script, name := map[string]any{"blobId": blob}, forwardScript
	if paused {
		if name = forwardPaused + strings.ToLower(rand.Text()); ours != nil && ours.Name != forwardScript {
			name = ours.Name // it is paused already
		}
	}
	id, set := "#s", map[string]any{}
	if ours == nil {
		script["name"], set["create"] = name, map[string]any{"s": script}
	} else {
		if id = ours.ID; ours.Name != name {
			script["name"] = name
		}
		set["update"] = map[string]any{id: script}
	}
	switch {
	case !paused:
		set["onSuccessActivateScript"] = id
	case ours != nil && ours.IsActive:
		set["onSuccessDeactivateScript"] = true
	}
	return refused(s.c.sieveSet(ctx, accountID, set))
}
