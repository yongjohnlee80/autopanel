package stalwart

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// senderFake plays the objects the rule on senders is made of. A script is
// run by from a reload, or a start, on alone.
type senderFake struct {
	stage   any // x:MtaStageData's script; nil: Stalwart's own value
	scripts map[string]map[string]any
	calls   []string
	fail    string // the method that is refused
	spare   int    // how often that one is taken first
	runs    string // what the script said at the last reload
}

func (f *senderFake) takes(method string) bool {
	return strings.HasPrefix(method, "x:SieveSystemScript/") || strings.HasPrefix(method, "x:MtaStageData/") || method == "x:Action/set"
}

func (f *senderFake) answer(method string, args map[string]any) any {
	f.calls = append(f.calls, strings.TrimPrefix(method, "x:"))
	if f.fail == method && f.spare > 0 {
		f.spare--
	} else if f.fail == method {
		return map[string]any{"notCreated": map[string]any{"s": map[string]any{"type": "forbidden"}, "a": map[string]any{"type": "forbidden"}}, "notUpdated": map[string]any{"singleton": map[string]any{"type": "forbidden"}, "s1": map[string]any{"type": "forbidden"}}}
	}
	if f.scripts == nil {
		f.scripts = map[string]map[string]any{}
	}
	switch method {
	case "x:MtaStageData/get":
		at := f.stage
		if at == nil {
			at = map[string]any{"else": "false"}
		}
		return map[string]any{"list": []any{map[string]any{"script": at}}}
	case "x:MtaStageData/set":
		f.stage = args["update"].(map[string]any)["singleton"].(map[string]any)["script"]
		return map[string]any{"updated": map[string]any{"singleton": nil}}
	case "x:SieveSystemScript/get":
		list := []any{}
		for _, s := range f.scripts {
			list = append(list, s)
		}
		return map[string]any{"list": list}
	case "x:SieveSystemScript/set":
		out := map[string]any{"created": map[string]any{}, "updated": map[string]any{}}
		for key, v := range object(args["create"]) {
			s := object(v)
			s["id"] = fmt.Sprint("s", len(f.scripts)+1)
			s["contents"] = strings.TrimSpace(s["contents"].(string))
			f.scripts[s["id"].(string)] = s
			out["created"].(map[string]any)[key] = map[string]any{"id": s["id"]}
		}
		for id, v := range object(args["update"]) {
			for k, x := range object(v) {
				f.scripts[id][k] = x
			}
			out["updated"].(map[string]any)[id] = nil
		}
		return out
	}
	for _, s := range f.scripts {
		if s["name"] == senderName {
			f.runs, _ = s["contents"].(string)
		}
	}
	return map[string]any{"created": map[string]any{"a": map[string]any{"id": "x"}}}
}

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }

func senderClient(t *testing.T, f *senderFake) *Client {
	t.Helper()
	srv := httptest.NewServer(&fakeBootstrap{setUp: true, keys: 1, sender: senderFake{}, restarted: func() bool { return true }})
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ MethodCalls [][]json.RawMessage }
		_ = json.NewDecoder(r.Body).Decode(&req)
		var method string
		var args map[string]any
		_ = json.Unmarshal(req.MethodCalls[0][0], &method)
		_ = json.Unmarshal(req.MethodCalls[0][1], &args)
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": []any{[]any{method, f.answer(method, args), "c"}}})
	})
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, Bearer(func(context.Context) (string, error) { return "k", nil }))
}

func TestTheRuleOnSendersIsPutInPlaceOnce(t *testing.T) {
	ctx := context.Background()
	f := &senderFake{scripts: map[string]map[string]any{"s0": {"id": "s0", "name": "somebody's", "contents": "keep;", "isActive": true}}}
	c := senderClient(t, f)
	if held, err := c.SenderHeld(ctx); held || err != nil {
		t.Errorf("a server that has none: %v, %v", held, err)
	}
	if err := c.HoldSender(ctx); err != nil {
		t.Fatal(err)
	}
	if held, err := c.SenderHeld(ctx); !held || err != nil || f.runs != senderRule || len(f.scripts) != 2 {
		t.Errorf("after it: %v, %v, %d scripts; it runs %q", held, err, len(f.scripts), f.runs)
	}

	// What was changed in the server is put right, in the same script.
	for name, spoil := range map[string]func(){
		"the script is another": func() { f.scripts["s2"]["contents"] = "keep;" },
		"it is switched off":    func() { f.scripts["s2"]["isActive"] = false },
		"its name in capitals":  func() { f.scripts["s2"]["name"] = "AutoPanel-Sender"; f.scripts["s2"]["isActive"] = false },
		"no script is run":      func() { f.stage = nil },
	} {
		spoil()
		if held, err := c.SenderHeld(ctx); held || err != nil {
			t.Errorf("%s: %v, %v", name, held, err)
		}
		f.runs = ""
		if err := c.HoldSender(ctx); err != nil || f.runs != senderRule || len(f.scripts) != 2 {
			t.Errorf("%s: %v, %d scripts; it runs %q", name, err, len(f.scripts), f.runs)
		}
		if held, err := c.SenderHeld(ctx); !held || err != nil {
			t.Errorf("%s, mended: %v, %v", name, held, err)
		}
	}
}

// TestARuleThatWasNotTakenIsNotHeld: each step that is refused leaves a server
// that says it is not held, so the next try does it again.
func TestARuleThatWasNotTakenIsNotHeld(t *testing.T) {
	ctx := context.Background()
	for _, method := range []string{"x:SieveSystemScript/set", "x:MtaStageData/set", "x:Action/set"} {
		f := &senderFake{fail: method}
		c := senderClient(t, f)
		if err := c.HoldSender(ctx); err == nil {
			t.Errorf("%s was refused, and nothing was said", method)
		}
		f.fail = ""
		if held, err := c.SenderHeld(ctx); held || err != nil {
			t.Errorf("after %s was refused: %v, %v", method, held, err)
		}
		if err := c.HoldSender(ctx); err != nil || f.runs != senderRule || len(f.scripts) != 1 {
			t.Errorf("again after %s: %v, %d scripts", method, err, len(f.scripts))
		}
	}
}

func TestAnAdministratorsOwnRuleIsLeft(t *testing.T) {
	ctx := context.Background()
	for _, own := range []map[string]any{{"else": "'theirs'"}, {"else": "false", "match": map[string]any{"0": map[string]any{"if": "x", "then": "'theirs'"}}},
		{"else": "'" + senderName + "'", "match": map[string]any{"0": map[string]any{"if": "x", "then": "'theirs'"}}}} {
		f := &senderFake{stage: own}
		c := senderClient(t, f)
		if held, err := c.SenderHeld(ctx); held || !errors.Is(err, provider.ErrSenderRule) {
			t.Errorf("%v: %v, %v", own, held, err)
		}
		if err := c.HoldSender(ctx); !errors.Is(err, provider.ErrSenderRule) || len(f.scripts) != 0 {
			t.Errorf("%v: %v, %d scripts", own, err, len(f.scripts))
		}
	}
}

// TestTheProvidersWordsForTheRule: what core/mail is told, which knows no
// Stalwart: held, somebody else's, or refused.
func TestTheProvidersWordsForTheRule(t *testing.T) {
	ctx := context.Background()
	f := &senderFake{fail: "x:SieveSystemScript/set"}
	s := server{senderClient(t, f)}
	var refusal *provider.Refusal
	if err := s.HoldSender(ctx); !errors.As(err, &refusal) {
		t.Errorf("refused: %v", err)
	}
	f.fail = ""
	if err := s.HoldSender(ctx); err != nil {
		t.Error(err)
	}
	if held, err := s.SenderHeld(ctx); !held || err != nil {
		t.Errorf("held: %v, %v", held, err)
	}
	f.stage = map[string]any{"else": "'theirs'"}
	if held, err := s.SenderHeld(ctx); held || !errors.Is(err, provider.ErrSenderRule) {
		t.Errorf("somebody else's: %v, %v", held, err)
	}
}

// TestASetUpWithoutTheRuleIsNotDone: new mail does not go up without it, and
// the next try ends what this one began.
func TestASetUpWithoutTheRuleIsNotDone(t *testing.T) {
	for name, fails := range map[string]senderFake{
		"the script is refused":                 {fail: "x:SieveSystemScript/set"},
		"its word that it was taken is refused": {fail: "x:SieveSystemScript/set", spare: 1},
	} {
		env := &fakeEnv{sealed: map[string][]byte{}, printed: true}
		fake := &fakeBootstrap{restarted: func() bool { return env.restarts > 0 }, sender: fails}
		srv := httptest.NewServer(fake)
		env.base = srv.URL
		err := (Product{}).Bootstrap(context.Background(), env)
		if err == nil || !strings.Contains(err.Error(), "the rule on senders") || fake.keys != 0 {
			t.Errorf("%s: %v, %d keys", name, err, fake.keys)
		}
		fake.sender.fail = ""
		err = (Product{}).Bootstrap(context.Background(), env)
		srv.Close()
		if err != nil || fake.keys != 1 || len(fake.sender.scripts) != 1 {
			t.Errorf("%s, and again: %v, %d keys, %d scripts", name, err, fake.keys, len(fake.sender.scripts))
		}
	}
}

// TestSendersAgainstStalwart: what the rule refuses and what it lets through,
// by SMTP as a mail app sends, on a throwaway machine. It needs the same as
// TestBootstrapAgainstStalwart, and AUTOPANEL_TEST_STALWART_SMTPS, the address
// of its submissions port.
func TestSendersAgainstStalwart(t *testing.T) {
	name, url, smtps := os.Getenv("AUTOPANEL_TEST_STALWART_FRESH"), os.Getenv("AUTOPANEL_TEST_STALWART"), os.Getenv("AUTOPANEL_TEST_STALWART_SMTPS")
	if name == "" || url == "" || smtps == "" {
		t.Skip("needs a fresh throwaway Stalwart: AUTOPANEL_TEST_STALWART_FRESH, AUTOPANEL_TEST_STALWART and AUTOPANEL_TEST_STALWART_SMTPS")
	}
	ctx := context.Background()
	env := &podmanEnv{t: t, name: name, base: url, sealed: map[string][]byte{}}
	if err := (Product{}).Bootstrap(ctx, env); err != nil {
		t.Fatal(err)
	}
	s := Product{}.Client(url, func(context.Context) (string, error) { return string(env.sealed[provider.SealedAPIKey]), nil })
	if held, err := s.SenderHeld(ctx); !held || err != nil {
		t.Fatalf("new mail is set up without the rule: %v, %v", held, err)
	}
	ds, err := s.Domains(ctx)
	if err != nil {
		t.Fatal(err)
	}
	add := func(local string) (id, secret string) {
		id, err := s.AddAccount(ctx, provider.NewAccount{Local: local, DomainID: ds[0].ID, Quota: 1 << 30, AppPasswords: 20})
		if err != nil {
			t.Fatal(err)
		}
		_, secret, err = s.AddAppPassword(ctx, id, "d", time.Now().Add(time.Hour), 20)
		if err != nil {
			t.Fatal(err)
		}
		return id, secret
	}
	ana, secret := add("ana")
	if err := s.SetAliases(ctx, ana, []provider.Alias{{Local: "sales", DomainID: ds[0].ID}}); err != nil {
		t.Fatal(err)
	}
	n := 0
	send := func(envelope, head string) error {
		n++
		to := fmt.Sprint("r", n) // the server holds one sender to some messages an hour to one address
		add(to)
		raw, err := net.Dial("tcp", smtps)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		_ = raw.SetDeadline(time.Now().Add(30 * time.Second))
		fmt.Fprintf(raw, "PROXY TCP4 203.0.113.%d 203.0.113.250 40000 465\r\n", n) // as the gate says who connects
		c, err := smtp.NewClient(tls.Client(raw, &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"}), "localhost")
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(c.Auth(smtp.PlainAuth("", "ana@example.net", secret, "localhost")), c.Mail(envelope), c.Rcpt(to+"@example.net")); err != nil {
			t.Fatal(err)
		}
		w, err := c.Data()
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		fmt.Fprintf(&b, "%sTo: %s@example.net\r\nSubject: s\r\nDate: %s\r\nMessage-ID: <%d@x.test>\r\n\r\nhi\r\n", head, to, time.Now().Format(time.RFC1123Z), time.Now().UnixNano())
		_, _ = w.Write(b.Bytes())
		return w.Close()
	}
	const me = "ana@example.net"
	for head, envelope := range map[string]string{
		"From: Ana <ana@example.net>\r\n":                            me,
		"From: ANA@Example.NET\r\n":                                  me,
		"From: =?utf-8?q?An=C3=A1?= <ana@example.net>\r\n":           me,
		"From: \"Smith, Ana\" <ana@example.net>\r\n":                 me,
		"From: sales@example.net\r\n":                                "sales@example.net",
		"From: \"Re: Ana; \\\"Bee\\\"\" <ana@example.net>\r\n":       me,
		"From: =?utf-8?q?An=C3=A1=3A_b?= <ana@example.net>\r\n":      me,
		"From: =?utf-8?q?An=C3=A1=22_b?= <ana@example.net>\r\n":      me,
		"From: Ana\r\n <ana@example.net>\r\n":                        me,
		"From: ana@example.net\r\nSender: Ana <ana@example.net>\r\n": me,
	} {
		if err := send(envelope, head); err != nil {
			t.Errorf("%q from %s is refused: %v", head, envelope, err)
		}
	}
	for _, head := range []string{
		"From: ben@example.net\r\n",
		"From: The Boss <boss@example.org>\r\n",
		"From:\r\n boss@example.org\r\n",
		"From : boss@example.org\r\nFrom: ana@example.net\r\n",
		"From: boss@example.org, ana@example.net\r\n",
		"From: boss@example.org\r\nFrom: ana@example.net\r\n",
		"From: ana@example.net\r\nFrom: boss@example.org\r\n",
		"From: team: ana@example.net, boss@example.org;\r\n",
		"From: boss@example.org <>, ana@example.net\r\n",
		"From: boss@example.org ana@example.net\r\n",
		"From: <boss@example.org> <ana@example.net>\r\n",
		"From: boss@example.org: ana@example.net;\r\n",
		"From: boss@example.org: ana@example.net\r\n",
		"From: boss@example.org: ana@example.net; (c)\r\n",
		"From: \"x\\\"\" boss@example.org: ana@example.net;\r\n",
		"From: \" boss@example.org: ana@example.net;\r\n",
		"From: ana@example.net\r\nSender: boss@example.org\r\n",
		"From: ana@example.net\r\nSender: boss@example.org: ana@example.net;\r\n",
		"From: ana@example.net\r\nSender: ana@example.net\r\nSender: boss@example.org\r\n",
		"From: ana@example.net\r\nSender: boss@example.org, ana@example.net\r\n",
		"From: sales@example.net\r\n", // her own alias, and not what the envelope says
		"",
	} {
		if err := send(me, head); err == nil || !strings.Contains(err.Error(), "5.7.1") {
			t.Errorf("%q goes out from %s: %v", head, me, err)
		}
	}
	// What an administrator takes away comes back, while the server runs.
	k := NewClient(url, Bearer(func(context.Context) (string, error) { return string(env.sealed[provider.SealedAPIKey]), nil }))
	if _, err := k.set(ctx, "MtaStageData", map[string]any{"update": map[string]any{"singleton": map[string]any{"script": stage{Else: "false"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := k.reload(ctx); err != nil {
		t.Fatal(err)
	}
	if err := send(me, "From: ben@example.net\r\n"); err != nil {
		t.Errorf("without the rule it is refused all the same: %v", err)
	}
	if err := s.HoldSender(ctx); err != nil {
		t.Fatal(err)
	}
	if err := send(me, "From: ben@example.net\r\n"); err == nil {
		t.Error("with the rule put back it goes out")
	}
}
