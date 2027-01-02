package stalwart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// THE SENDER A MESSAGE SHOWS — Stalwart holds who is signed in to their own
// addresses in the envelope alone, which nobody is shown. A script of its own
// that runs once a message is in holds the From header to the envelope.
//
// Decision: docs/decisions/mail.md#who-is-signed-in-sends-under-their-own-address

// senderName is the script's name, and senderRule what it says: one From
// header with one address, and that is the envelope's. Two are refused, for a
// mail app shows whichever it likes. A group, "a name: an address;", is refused
// with its one address too, for the name may be another's address: outside a
// quoted name there is no colon and no semicolon. A Sender header is held to
// the same address, for some mail apps show it first. A message of another
// server's has nobody signed in, and is none of the script's business.
const (
	senderName = "autopanel-sender"
	senderRule = `require ["variables", "envelope", "reject", "regex", "relational", "comparator-i;ascii-numeric"];
if not string :is "${env.authenticated_as}" "" {
  if anyof (
    not header :count "eq" :comparator "i;ascii-numeric" "from" "1",
    not address :count "eq" :comparator "i;ascii-numeric" "from" "1",
    not address :all :comparator "i;unicode-casemap" :is "from" "${envelope.from}",
    not string :regex "${header.from.raw}" "^([^\":;]|\"([^\"\\\\]|\\\\.)*\")*$",
    allof(exists "sender", anyof(
      not header :count "eq" :comparator "i;ascii-numeric" "sender" "1",
      not address :count "eq" :comparator "i;ascii-numeric" "sender" "1",
      not address :all :comparator "i;unicode-casemap" :is "sender" "${envelope.from}",
      not string :regex "${header.sender.raw}" "^([^\":;]|\"([^\"\\\\]|\\\\.)*\")*$"
    ))
  ) {
    reject "550 5.7.1 The From header must name the address this is sent from, and no other; so must Sender.";
    stop;
  }
}`

	// What the script is described as: until Stalwart runs by it, and after. So
	// one that was written and not yet taken is known for what it is, whoever
	// stopped in between.
	senderPlaced = "AutoPanel: being put in place"
	senderHolds  = "AutoPanel: who is signed in sends under their own address"
)

// stage is which script runs once a message is in: an expression of Stalwart's.
type stage struct {
	Match map[string]json.RawMessage `json:"match,omitempty"`
	Else  string                     `json:"else"`
}

var ourStage = stage{Else: "'" + senderName + "'"}

func (s stage) is(o stage) bool { return len(s.Match) == 0 && len(o.Match) == 0 && s.Else == o.Else }

// none reports whether no script runs there, which is Stalwart's own value.
func (s stage) none() bool { return len(s.Match) == 0 && (s.Else == "" || s.Else == "false") }

type systemScript struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Contents    string `json:"contents"`
	IsActive    bool   `json:"isActive"`
}

// senderState reads which script runs, and the one of AutoPanel's name; nil
// when there is none.
func (c *Client) senderState(ctx context.Context) (at stage, ours *systemScript, err error) {
	var got struct {
		List []struct {
			Script stage `json:"script"`
		} `json:"list"`
	}
	if err := c.call(ctx, "x:MtaStageData/get", map[string]any{"ids": []string{"singleton"}, "properties": []string{"script"}}, &got); err != nil {
		return at, nil, err
	}
	if len(got.List) != 1 {
		return at, nil, errors.New("mail: x:MtaStageData/get: not the one object there is")
	}
	var all struct {
		List []systemScript `json:"list"`
	}
	if err := c.call(ctx, "x:SieveSystemScript/get", map[string]any{"ids": nil, "properties": []string{"id", "name", "description", "contents", "isActive"}}, &all); err != nil {
		return at, nil, err
	}
	for i, s := range all.List {
		if strings.EqualFold(s.Name, senderName) { // Stalwart's names are of any case
			ours = &all.List[i]
		}
	}
	return got.List[0].Script, ours, nil
}

// good reports whether the script says what it has to.
func (s *systemScript) good() bool {
	return s != nil && s.IsActive && strings.TrimSpace(s.Contents) == senderRule // Stalwart trims it
}

// SenderHeld reports whether the script is there and the server runs by it.
func (c *Client) SenderHeld(ctx context.Context) (bool, error) {
	at, ours, err := c.senderState(ctx)
	if err == nil && !at.is(ourStage) && !at.none() {
		err = provider.ErrSenderRule
	}
	return err == nil && at.is(ourStage) && ours.good() && ours.Description == senderHolds, err
}

// placeSender writes the script and the stage that runs it, and answers the
// script's id: they hold from the server's next start, or its next reload.
// Another's script at that stage is left: provider.ErrSenderRule.
func (c *Client) placeSender(ctx context.Context) (id string, err error) {
	at, ours, err := c.senderState(ctx)
	if err != nil {
		return "", err
	}
	if !at.is(ourStage) && !at.none() {
		return "", provider.ErrSenderRule
	}
	// The script before the stage that names it.
	want := map[string]any{"name": senderName, "description": senderPlaced, "isActive": true, "contents": senderRule}
	if ours == nil {
		made, err := c.set(ctx, "SieveSystemScript", map[string]any{"create": map[string]any{"s": want}})
		if err != nil {
			return "", fmt.Errorf("the script: %w", err)
		}
		var got struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(made.Created["s"], &got) != nil || got.ID == "" {
			return "", errors.New("mail: x:SieveSystemScript/set: no id of the script that was made")
		}
		id = got.ID
	} else if id = ours.ID; !ours.good() || ours.Description != senderPlaced {
		if _, err := c.set(ctx, "SieveSystemScript", map[string]any{"update": map[string]any{id: want}}); err != nil {
			return "", fmt.Errorf("the script: %w", err)
		}
	}
	if !at.is(ourStage) {
		if _, err := c.set(ctx, "MtaStageData", map[string]any{"update": map[string]any{"singleton": map[string]any{"script": ourStage}}}); err != nil {
			return "", fmt.Errorf("the stage: %w", err)
		}
	}
	return id, nil
}

// senderTaken notes that the server runs by the script.
func (c *Client) senderTaken(ctx context.Context, id string) error {
	_, err := c.set(ctx, "SieveSystemScript", map[string]any{"update": map[string]any{id: map[string]any{"description": senderHolds}}})
	return err
}

// HoldSender puts the script there and has the server run by it from now on.
// Mail does not stop for it.
func (c *Client) HoldSender(ctx context.Context) error {
	id, err := c.placeSender(ctx)
	if err != nil {
		return err
	}
	if err := c.reload(ctx); err != nil {
		return fmt.Errorf("having it taken: %w", err)
	}
	return c.senderTaken(ctx, id)
}

// reloadTimeout is longer than any other request's: a reload answers after
// fifteen seconds.
const reloadTimeout = time.Minute

// reload has Stalwart take its settings as they are now.
func (c *Client) reload(ctx context.Context) error {
	slow := *c
	slow.http = &http.Client{Timeout: reloadTimeout}
	_, err := slow.set(ctx, "Action", map[string]any{"create": map[string]any{"a": map[string]any{"@type": "ReloadSettings"}}})
	return err
}
