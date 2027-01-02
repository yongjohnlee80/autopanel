package stalwart

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// TestForwardedMailThatFailsAgainstStalwart: a message that could not be sent
// on is not lost: word of it stays in the mailbox that forwards, with a copy
// kept and without. On a throwaway machine, with what
// TestBootstrapAgainstStalwart needs, AUTOPANEL_TEST_STALWART_SMTPS, and
// AUTOPANEL_TEST_FORWARD_TO, the addresses that fail, each in its own way.
func TestForwardedMailThatFailsAgainstStalwart(t *testing.T) {
	name, url, smtps, dead := os.Getenv("AUTOPANEL_TEST_STALWART_FRESH"), os.Getenv("AUTOPANEL_TEST_STALWART"), os.Getenv("AUTOPANEL_TEST_STALWART_SMTPS"), strings.Fields(os.Getenv("AUTOPANEL_TEST_FORWARD_TO"))
	if name == "" || url == "" || smtps == "" || len(dead) == 0 {
		t.Skip("needs a fresh throwaway Stalwart and AUTOPANEL_TEST_FORWARD_TO")
	}
	ctx := context.Background()
	env := &podmanEnv{t: t, name: name, base: url, sealed: map[string][]byte{}}
	if err := (Product{}).Bootstrap(ctx, env); err != nil {
		t.Fatal(err)
	}
	s := Product{}.Client(url, func(context.Context) (string, error) { return string(env.sealed[provider.SealedAPIKey]), nil })
	ds, err := s.Domains(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The server tries for three days; here for half a minute, so that a host
	// that is away is given up while the test waits.
	var admin Admin
	if err := json.Unmarshal(env.sealed[sealedAdmin], &admin); err != nil {
		t.Fatal(err)
	}
	k := NewClient(url, Basic(admin.Username, admin.Secret))
	var schedules struct {
		List []struct{ ID, Name string } `json:"list"`
	}
	if err := k.call(ctx, "x:MtaDeliverySchedule/get", map[string]any{}, &schedules); err != nil {
		t.Fatal(err)
	}
	every := func(ms int) map[string]any {
		return map[string]any{"@type": "Custom", "intervals": map[string]any{"0": map[string]any{"duration": ms}}}
	}
	for _, q := range schedules.List {
		if q.Name == "remote" {
			if _, err := k.set(ctx, "MtaDeliverySchedule", map[string]any{"update": map[string]any{q.ID: map[string]any{
				"expiry": map[string]any{"@type": "Ttl", "expire": 30_000}, "notify": every(10_000), "retry": every(5_000)}}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := env.Restart(ctx); err != nil { // it reads them at a start
		t.Fatal(err)
	}
	type box struct{ id, address, secret string }
	add := func(local string) box {
		id, err := s.AddAccount(ctx, provider.NewAccount{Local: local, DomainID: ds[0].ID, Quota: 1 << 30, AppPasswords: 20})
		if err != nil {
			t.Fatal(err)
		}
		_, secret, err := s.AddAppPassword(ctx, id, "d", time.Now().Add(time.Hour), 20)
		if err != nil {
			t.Fatal(err)
		}
		return box{id, local + "@example.net", secret}
	}
	shown := map[string]bool{}
	subjects := func(b box) []string {
		c := NewClient(url, Basic(b.address, b.secret))
		var q struct {
			IDs []string `json:"ids"`
		}
		using := []string{"urn:ietf:params:jmap:core", "urn:ietf:params:jmap:mail"}
		if err := c.callUsing(ctx, using, "Email/query", map[string]any{"accountId": b.id}, &q); err != nil {
			t.Fatal(err)
		}
		var got struct {
			List []struct {
				Subject string `json:"subject"`
				Values  map[string]struct {
					Value string `json:"value"`
				} `json:"bodyValues"`
				Attached []struct {
					Type string `json:"type"`
					Size int    `json:"size"`
				} `json:"attachments"`
			} `json:"list"`
		}
		if err := c.callUsing(ctx, using, "Email/get", map[string]any{"accountId": b.id, "ids": q.IDs, "properties": []string{"subject", "bodyValues", "attachments"}, "fetchTextBodyValues": true}, &got); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range got.List {
			out = append(out, m.Subject)
			if m.Subject[:1] != "m" && !shown[m.Subject+b.address] {
				shown[m.Subject+b.address] = true
				for _, v := range m.Values {
					t.Logf("the report in %s, with %+v:\n%s", b.address, m.Attached, v.Value)
				}
			}
		}
		return out
	}
	n := 0
	send := func(from box, to, subject string) {
		n++
		raw, err := net.Dial("tcp", smtps)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		_ = raw.SetDeadline(time.Now().Add(30 * time.Second))
		fmt.Fprintf(raw, "PROXY TCP4 203.0.113.%d 203.0.113.250 40000 465\r\n", n)
		c, err := smtp.NewClient(tls.Client(raw, &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"}), "localhost")
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(c.Auth(smtp.PlainAuth("", from.address, from.secret, "localhost")), c.Mail(from.address), c.Rcpt(to)); err != nil {
			t.Fatal(err)
		}
		w, err := c.Data()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%d@x.test>\r\n\r\nhello\r\n", from.address, to, subject, time.Now().Format(time.RFC1123Z), time.Now().UnixNano())
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	// told: the report that the server gave up is there, and the copy.
	told := func(in []string, keep bool, subject string) bool {
		return slices.Contains(in, "Failed to deliver message") && slices.Contains(in, subject) == keep
	}
	type try struct {
		via     box
		writer  box
		to      string
		keep    bool
		subject string
	}
	var tries []try
	for i, to := range dead {
		for _, keep := range []bool{false, true} {
			v := try{add(fmt.Sprintf("via%d%v", i, keep)), add(fmt.Sprintf("writer%d%v", i, keep)), to, keep, fmt.Sprintf("m%d%v", i, keep)}
			if err := s.SetForward(ctx, v.via.id, provider.Forward{To: []string{to}, Keep: keep}); err != nil {
				t.Fatal(err)
			}
			send(v.writer, v.via.address, v.subject)
			tries = append(tries, v)
		}
	}
	// A disabled mailbox sends nothing on: what comes stays, and nothing fails.
	// Enabled again it goes on, with what comes from then on.
	off, offWriter := add("off"), add("offwriter")
	if err := errors.Join(s.SetForward(ctx, off.id, provider.Forward{To: dead[:1]}), s.SetDisabled(ctx, off.id, true)); err != nil {
		t.Fatal(err)
	}
	send(offWriter, off.address, "while-disabled")
	time.Sleep(10 * time.Second)
	if err := s.SetDisabled(ctx, off.id, false); err != nil {
		t.Fatal(err)
	}
	if got := subjects(off); !slices.Equal(got, []string{"while-disabled"}) {
		t.Errorf("a disabled mailbox with a forwarding that fails has %q", got)
	}
	send(offWriter, off.address, "enabled-again")
	time.Sleep(10 * time.Second)
	if got := subjects(off); len(got) != 2 || !slices.Contains(got, "while-disabled") || !slices.Contains(got, "Failed to deliver message") {
		t.Errorf("enabled again it has %q", got)
	}
	// And so with a rule that the owner wrote themselves.
	own := add("own")
	o := server{NewClient(url, Basic(own.address, own.secret))}
	const rule = "require [\"copy\", \"fileinto\"];\nredirect \"gone@nowhere.invalid\";\n"
	blob, err := o.c.upload(ctx, own.id, []byte(rule))
	if err == nil {
		err = o.c.sieveSet(ctx, own.id, map[string]any{"create": map[string]any{"s": map[string]any{"name": "mine", "blobId": blob}}, "onSuccessActivateScript": "#s"})
	}
	if err == nil {
		err = s.SetDisabled(ctx, own.id, true)
	}
	if err != nil {
		t.Fatal(err)
	}
	if st, err := s.Forward(ctx, own.id); err != nil || !st.Other || !st.Paused {
		t.Errorf("an owner's rule, disabled: %+v, %v", st, err)
	}
	send(offWriter, own.address, "own-while-disabled")
	time.Sleep(8 * time.Second)
	if err := s.SetDisabled(ctx, own.id, false); err != nil {
		t.Fatal(err)
	}
	send(offWriter, own.address, "own-enabled-again")
	time.Sleep(8 * time.Second)
	if got := subjects(own); !slices.Equal(got, []string{"own-while-disabled"}) { // the second was sent on, by a rule that keeps nothing
		t.Errorf("an owner's rule: the mailbox has %q", got)
	}
	scripts, err := s.(server).c.sieveScripts(ctx, own.id)
	if err != nil || len(scripts) != 1 || scripts[0].Name != "mine" || !scripts[0].IsActive {
		t.Errorf("the owner's scripts are %+v, %v", scripts, err)
	} else if text, err := o.c.blob(ctx, own.id, scripts[0].BlobID, maxScript); err != nil || string(text) != rule {
		t.Errorf("the owner's rule says %q, %v", text, err)
	}
	wait := 90 * time.Second
	if v, err := time.ParseDuration(os.Getenv("AUTOPANEL_TEST_FORWARD_WAIT")); err == nil {
		wait = v
	}
	for end := time.Now().Add(wait); ; time.Sleep(3 * time.Second) {
		missing := 0
		for _, v := range tries {
			if !told(subjects(v.via), v.keep, v.subject) {
				missing++
			}
		}
		if missing == 0 || time.Now().After(end) {
			break
		}
	}
	time.Sleep(15 * time.Second) // for a second report, which would come as quickly as the first
	for _, v := range tries {
		via, writer := subjects(v.via), subjects(v.writer)
		t.Logf("to %s, a copy kept %v: the mailbox has %q, who wrote it %q", v.to, v.keep, via, writer)
		reports := 0
		for _, m := range via {
			if m == "Failed to deliver message" {
				reports++
			}
		}
		if reports > 1 || len(writer) > 0 { // a report that was sent on fails, and is reported again
			t.Errorf("to %s, a copy kept %v: %d reports in the mailbox, %q with who wrote it", v.to, v.keep, reports, writer)
		}
		if !told(via, v.keep, v.subject) {
			t.Errorf("to %s, a copy kept %v: nobody is told that it was not sent on", v.to, v.keep)
		}
	}
}
