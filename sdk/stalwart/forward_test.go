package stalwart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// TestTheForwardScriptIsReadBackAsItWasWritten: every list of one to five
// addresses, with a copy kept or not, is read back as it was written; a
// script with one byte changed is not AutoPanel's.
func TestTheForwardScriptIsReadBackAsItWasWritten(t *testing.T) {
	all := []string{"a@example.org", "b.c+d@mail.example.com", "E=f@example.net", "g-h@x.example.org", "i@example.co.uk"}
	for n := 1; n <= 2*len(all); n++ {
		shape, n := forwardNow, n
		if n > len(all) { // and the shape it had before
			shape, n = forwardV1, n-len(all)
		}
		for _, keep := range []bool{true, false} {
			f := provider.Forward{To: all[:n], Keep: keep}
			script := shape.script(f)
			got, old, ok := parseForward(script)
			if !ok || old != (shape == forwardV1) || !slices.Equal(got.To, f.To) || got.Keep != keep {
				t.Fatalf("%d addresses, keep %v: read back %+v, %v\n%s", n, keep, got, ok, script)
			}
			if strings.Count(script, "redirect :copy") != n || strings.Contains(script, "discard;") == keep {
				t.Fatalf("the script:\n%s", script)
			}
			for i := range script {
				changed := script[:i] + string(script[i]^1) + script[i+1:]
				// A changed byte either makes it no script of AutoPanel's, or
				// (inside an address) another plain address: never a quote,
				// a backslash or a space that could end the string.
				if g, _, ok := parseForward(changed); ok {
					if shape.script(g) != changed || len(g.To) != n {
						t.Fatalf("a script changed at byte %d was read as AutoPanel's:\n%s", i, changed)
					}
					for _, to := range g.To {
						if strings.ContainsAny(to, "\"\\ \n") {
							t.Fatalf("a script changed at byte %d holds the address %q", i, to)
						}
					}
				}
			}
		}
	}
	for what, script := range map[string]string{
		"nothing":                   "",
		"another script":            "require [\"fileinto\"];\nfileinto \"Junk\";\n",
		"the marker alone":          strings.SplitAfter(forwardNow.head, "\n")[0],
		"no address":                forwardNow.head + forwardEnd,
		"a command after the end":   generateForward(provider.Forward{To: all[:1], Keep: true}) + "redirect \"x@evil.example\";\n",
		"a command inside":          forwardNow.head + forwardNow.line + all[0] + forwardLineEnd + "    redirect \"x@evil.example\";\n" + forwardEnd,
		"a line of the older shape": forwardNow.head + forwardV1.line + all[0] + forwardLineEnd + forwardEnd,
		"no last newline":           strings.TrimSuffix(generateForward(provider.Forward{To: all[:1], Keep: true}), "\n"),
		"discard before a redirect": forwardNow.head + forwardDiscard + forwardNow.line + all[0] + forwardLineEnd + forwardEnd,
	} {
		if f, _, ok := parseForward(script); ok {
			t.Errorf("%s was read as AutoPanel's: %+v", what, f)
		}
	}
}

// sieveStalwart is Stalwart's JMAP for Sieve, for one account: its scripts,
// their blobs, and the interpreter's limits.
type sieveStalwart struct {
	t       *testing.T
	scripts map[string]*sieveScript
	blobs   map[string]string
	seq     int
	limits  map[string]any // x:SieveUserInterpreter's singleton; nil: none answered
	failGet bool           // the limits cannot be read
	// The account is disabled; its scripts cannot be read.
	disabled, failScripts bool
	sets                  int // how often its scripts were changed
}

func newSieveStalwart(t *testing.T) *sieveStalwart {
	return &sieveStalwart{t: t, scripts: map[string]*sieveScript{}, blobs: map[string]string{}}
}

func (f *sieveStalwart) add(name, text string, active bool) {
	f.seq++
	id, blob := fmt.Sprintf("s%d", f.seq), fmt.Sprintf("b%d", f.seq)
	f.blobs[blob] = text
	f.scripts[id] = &sieveScript{ID: id, Name: name, BlobID: blob, IsActive: active}
}

func (f *sieveStalwart) active() (name, text string) {
	for _, s := range f.scripts {
		if s.IsActive {
			return s.Name, f.blobs[s.BlobID]
		}
	}
	return "", ""
}

func (f *sieveStalwart) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/jmap/upload/acc/":
		raw, _ := io.ReadAll(r.Body)
		f.seq++
		blob := fmt.Sprintf("b%d", f.seq)
		f.blobs[blob] = string(raw)
		_ = json.NewEncoder(w).Encode(map[string]any{"blobId": blob})
		return
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/jmap/download/acc/"):
		blob := strings.Split(strings.TrimPrefix(r.URL.Path, "/jmap/download/acc/"), "/")[0]
		text, ok := f.blobs[blob]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, text)
		return
	case r.Method != http.MethodPost || r.URL.Path != "/jmap/":
		http.NotFound(w, r)
		return
	}
	var req struct {
		MethodCalls [][]json.RawMessage `json:"methodCalls"`
	}
	raw, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(raw, &req); err != nil || len(req.MethodCalls) != 1 {
		f.t.Fatalf("a request that is no single method call: %s", raw)
	}
	var method string
	var args map[string]any
	_ = json.Unmarshal(req.MethodCalls[0][0], &method)
	_ = json.Unmarshal(req.MethodCalls[0][1], &args)
	answer := func(name string, out any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": []any{[]any{name, out, "c"}}})
	}
	switch method {
	case "x:SieveUserInterpreter/get":
		if f.failGet {
			answer("error", map[string]any{"type": "serverFail", "description": "no"})
			return
		}
		list := []any{}
		if f.limits != nil {
			list = append(list, f.limits)
		}
		answer(method, map[string]any{"list": list})
	case "x:Account/get":
		perms := map[string]any{"@type": "Merge", "disabledPermissions": map[string]bool{permAuthenticate: f.disabled}}
		answer(method, map[string]any{"list": []any{map[string]any{"id": "acc", "permissions": perms}}})
	case "x:Account/set":
		p, _ := args["update"].(map[string]any)["acc"].(map[string]any)["permissions"].(map[string]any)
		off, _ := p["disabledPermissions"].(map[string]any)
		f.disabled = off[permAuthenticate] == true
		answer(method, map[string]any{"updated": map[string]any{"acc": nil}})
	case "SieveScript/get":
		if f.failScripts {
			answer("error", map[string]any{"type": "serverFail", "description": "no"})
			return
		}
		if args["accountId"] != "acc" {
			f.t.Fatalf("SieveScript/get for %v", args["accountId"])
		}
		list := []*sieveScript{}
		for _, s := range f.scripts {
			list = append(list, s)
		}
		answer(method, map[string]any{"list": list})
	case "SieveScript/set":
		f.sets++
		out := map[string]any{}
		if create, ok := args["create"].(map[string]any); ok {
			for key, v := range create {
				c := v.(map[string]any)
				f.seq++
				id := fmt.Sprintf("s%d", f.seq)
				f.scripts[id] = &sieveScript{ID: id, Name: c["name"].(string), BlobID: c["blobId"].(string)}
				out["created"] = map[string]any{key: map[string]any{"id": id}}
				if args["onSuccessActivateScript"] == "#"+key {
					args["onSuccessActivateScript"] = id
				}
			}
		}
		if update, ok := args["update"].(map[string]any); ok {
			for id, v := range update {
				s, ok := f.scripts[id]
				if !ok {
					out["notUpdated"] = map[string]any{id: map[string]any{"type": "notFound"}}
					continue
				}
				if s.BlobID = v.(map[string]any)["blobId"].(string); v.(map[string]any)["name"] != nil {
					s.Name = v.(map[string]any)["name"].(string)
				}
				out["updated"] = map[string]any{id: nil}
			}
		}
		if destroy, ok := args["destroy"].([]any); ok {
			for _, v := range destroy {
				id := v.(string)
				if s, ok := f.scripts[id]; ok && s.IsActive {
					out["notDestroyed"] = map[string]any{id: map[string]any{"type": "scriptIsActive"}}
					continue
				}
				delete(f.scripts, id)
				out["destroyed"] = []string{id}
			}
		}
		if id, ok := args["onSuccessActivateScript"].(string); ok && out["notUpdated"] == nil {
			for _, s := range f.scripts {
				s.IsActive = s.ID == id
			}
		}
		if args["onSuccessDeactivateScript"] == true {
			for _, s := range f.scripts {
				s.IsActive = false
			}
		}
		answer(method, out)
	default:
		answer("error", map[string]any{"type": "unknownMethod", "description": method})
	}
}

// TestForwardingIsOneScriptOfAutoPanelsOwn drives the provider's side
// against Stalwart's Sieve methods: set, read back, replace in place, turn
// off; never more addresses than the server runs redirects for; and never a
// change beside a script the owner wrote or changed.
func TestForwardingIsOneScriptOfAutoPanelsOwn(t *testing.T) {
	ctx := context.Background()
	f := newSieveStalwart(t)
	s := newServer(t, f)
	st, err := s.Forward(ctx, "acc")
	if err != nil || len(st.To) != 0 || st.Other || st.Max != 1 {
		t.Fatalf("an account with no script, a server with its defaults: %+v, %v", st, err)
	}
	if err := s.SetForward(ctx, "acc", provider.Forward{}); err != nil || len(f.scripts) != 0 {
		t.Fatalf("turning off what was never on: %v", err)
	}
	one := provider.Forward{To: []string{"me@example.org"}, Keep: true}
	if err := s.SetForward(ctx, "acc", one); err != nil {
		t.Fatal(err)
	}
	if name, text := f.active(); name != forwardScript || text != generateForward(one) || len(f.scripts) != 1 {
		t.Fatalf("the active script: %q\n%s", name, text)
	}
	if st, err := s.Forward(ctx, "acc"); err != nil || !slices.Equal(st.To, one.To) || !st.Keep || st.Other {
		t.Fatalf("read back: %+v, %v", st, err)
	}
	// Replaced in place: still one script, still active.
	away := provider.Forward{To: []string{"other@example.org"}}
	if err := s.SetForward(ctx, "acc", away); err != nil {
		t.Fatal(err)
	}
	if name, text := f.active(); name != forwardScript || text != generateForward(away) || len(f.scripts) != 1 {
		t.Fatalf("after replacing it: %q, %d scripts\n%s", name, len(f.scripts), text)
	}
	// The server runs one redirect: two addresses are refused, and nothing changes.
	two := provider.Forward{To: []string{"a@example.org", "b@example.org"}, Keep: true}
	if err := s.SetForward(ctx, "acc", two); !errors.Is(err, provider.ErrTooManyForwards) {
		t.Fatalf("two addresses on a server that runs one redirect: %v", err)
	}
	if _, text := f.active(); text != generateForward(away) {
		t.Fatal("a refused change changed the script")
	}
	// Raised by its administrator: the lesser of the two limits, never more
	// than AutoPanel's own five.
	for _, tc := range []struct {
		redirects, out, want int
	}{{5, 5, 5}, {3, 2, 2}, {2, 9, 2}, {50, 50, provider.MaxForwards}, {0, 3, 0}, {4, 0, 0}} {
		f.limits = map[string]any{"id": "singleton", "maxRedirects": tc.redirects, "maxOutMessages": tc.out}
		if st, err := s.Forward(ctx, "acc"); err != nil || st.Max != tc.want {
			t.Errorf("maxRedirects %d, maxOutMessages %d: Max %d, %v; want %d", tc.redirects, tc.out, st.Max, err, tc.want)
		}
	}
	// The messages a script may send, with the redirects left at their default.
	f.limits = map[string]any{"id": "singleton", "maxOutMessages": 0}
	if st, err := s.Forward(ctx, "acc"); err != nil || st.Max != 0 {
		t.Errorf("maxOutMessages 0 alone: Max %d, %v; want 0", st.Max, err)
	}
	f.limits = map[string]any{"id": "singleton", "maxRedirects": 5, "maxOutMessages": 5}
	if err := s.SetForward(ctx, "acc", two); err != nil {
		t.Fatalf("two addresses once the server runs five: %v", err)
	}
	for _, bad := range []string{"a\"; discard; redirect \"x@evil.example", "a b@example.org", "a\\@example.org", "nobody", "a@b@example.org", "a\n@example.org"} {
		if err := s.SetForward(ctx, "acc", provider.Forward{To: []string{bad}, Keep: true}); !errors.As(err, new(*provider.Refusal)) {
			t.Errorf("the address %q was written into a script: %v", bad, err)
		}
	}
	// When the limits cannot be read nothing is set: never a guess.
	f.failGet = true
	if err := s.SetForward(ctx, "acc", one); err == nil {
		t.Fatal("forwarding was set without knowing how many redirects the server runs")
	}
	if _, err := s.Forward(ctx, "acc"); err == nil {
		t.Fatal("forwarding was read without the server's limits")
	}
	f.failGet = false
	// Off: deactivated, then destroyed.
	if err := s.SetForward(ctx, "acc", provider.Forward{}); err != nil || len(f.scripts) != 0 {
		t.Fatalf("turning it off: %v, %d scripts left", err, len(f.scripts))
	}

	// A script of the owner's own is the active one: nothing is read as
	// AutoPanel's, and nothing is changed, set or turned off.
	f.add("vacation", "require [\"vacation\"];\nvacation \"away\";\n", true)
	if st, err := s.Forward(ctx, "acc"); err != nil || !st.Other || len(st.To) != 0 {
		t.Fatalf("beside the owner's script: %+v, %v", st, err)
	}
	var refusal *provider.Refusal
	for _, change := range []provider.Forward{one, {}} {
		if err := s.SetForward(ctx, "acc", change); !errors.As(err, &refusal) {
			t.Fatalf("a change beside the owner's script: %v", err)
		}
	}
	if name, _ := f.active(); name != "vacation" || len(f.scripts) != 1 {
		t.Fatalf("the owner's script was touched: %q, %d scripts", name, len(f.scripts))
	}
	// A script of AutoPanel's name that someone changed by hand is not
	// replaced either, active or not.
	g := newSieveStalwart(t)
	s = newServer(t, g)
	for _, active := range []bool{true, false} {
		g.scripts = map[string]*sieveScript{}
		g.add(forwardScript, generateForward(one)+"keep;\n", active)
		if st, err := s.Forward(ctx, "acc"); err != nil || !st.Other || len(st.To) != 0 {
			t.Fatalf("a changed script (active %v): %+v, %v", active, st, err)
		}
		if err := s.SetForward(ctx, "acc", away); !errors.As(err, &refusal) {
			t.Fatalf("a changed script (active %v) was replaced: %v", active, err)
		}
	}
	// AutoPanel's own script, left inactive (someone deactivated it): not
	// forwarding, and AutoPanel's to set again.
	g.scripts = map[string]*sieveScript{}
	g.add(forwardScript, generateForward(one), false)
	if st, err := s.Forward(ctx, "acc"); err != nil || st.Other || len(st.To) != 0 {
		t.Fatalf("AutoPanel's script, inactive: %+v, %v", st, err)
	}
	if err := s.SetForward(ctx, "acc", away); err != nil {
		t.Fatal(err)
	}
	if name, text := g.active(); name != forwardScript || text != generateForward(away) || len(g.scripts) != 1 {
		t.Fatalf("set again: %q, %d scripts", name, len(g.scripts))
	}
}

// TestAnOlderScriptIsWrittenAnew: forwarding that an earlier AutoPanel set is
// read as it was, and renewed to the same addresses; what is off, new or the
// owner's own is left.
func TestAnOlderScriptIsWrittenAnew(t *testing.T) {
	ctx := context.Background()
	for _, f := range []provider.Forward{{To: []string{"a@example.org"}}, {To: []string{"a@example.org"}, Keep: true}} {
		g := newSieveStalwart(t)
		s := newServer(t, g)
		g.add(forwardScript, forwardV1.script(f), true)
		if st, err := s.Forward(ctx, "acc"); err != nil || st.Other || !slices.Equal(st.To, f.To) || st.Keep != f.Keep {
			t.Fatalf("an older script: %+v, %v", st, err)
		}
		if did, err := s.RenewForward(ctx, "acc", false); !did || err != nil {
			t.Fatalf("renewed: %v, %v", did, err)
		}
		if name, text := g.active(); name != forwardScript || text != generateForward(f) || len(g.scripts) != 1 {
			t.Errorf("after it: %q, %d scripts\n%s", name, len(g.scripts), text)
		}
		if did, err := s.RenewForward(ctx, "acc", false); did || err != nil {
			t.Errorf("a second time: %v, %v", did, err)
		}
	}
	for what, put := range map[string]func(g *sieveStalwart){
		"none": func(*sieveStalwart) {},
		"off": func(g *sieveStalwart) {
			g.add(forwardScript, forwardV1.script(provider.Forward{To: []string{"a@example.org"}}), false)
		},
		"the owner's own": func(g *sieveStalwart) { g.add("vacation", "keep;\n", true) },
		"an older one, then theirs": func(g *sieveStalwart) {
			g.add(forwardScript, forwardV1.script(provider.Forward{To: []string{"a@example.org"}})+"keep;\n", true)
		},
	} {
		g := newSieveStalwart(t)
		put(g)
		_, before := g.active()
		if did, err := newServer(t, g).RenewForward(ctx, "acc", false); did || err != nil {
			t.Errorf("%s: %v, %v", what, did, err)
		}
		if _, after := g.active(); after != before {
			t.Errorf("%s: changed to\n%s", what, after)
		}
	}
	g := newSieveStalwart(t)
	g.failGet = true
	g.add(forwardScript, forwardV1.script(provider.Forward{To: []string{"a@example.org"}}), true)
	if did, err := newServer(t, g).RenewForward(ctx, "acc", false); did || err == nil {
		t.Errorf("a server that does not answer: %v, %v", did, err)
	}
}

// TestADisabledAccountSendsNothingOn: its forwarding is paused, as it was set,
// and goes on when the account is enabled; what AutoPanel did not write or
// pause stays as it is.
func TestADisabledAccountSendsNothingOn(t *testing.T) {
	ctx := context.Background()
	one, two := provider.Forward{To: []string{"a@example.org"}, Keep: true}, provider.Forward{To: []string{"b@example.org"}}
	for name, text := range map[string]string{"as it is written now": generateForward(one), "an older one": forwardV1.script(one)} {
		g := newSieveStalwart(t)
		s := newServer(t, g)
		g.add(forwardScript, text, true)
		want := func(what string, f provider.Forward, paused bool) {
			t.Helper()
			st, err := s.Forward(ctx, "acc")
			if err != nil || st.Other || st.Paused != paused || !slices.Equal(st.To, f.To) || st.Keep != f.Keep || len(g.scripts) != 1 || g.disabled != paused {
				t.Fatalf("%s, %s: %+v, %v, %d scripts", name, what, st, err, len(g.scripts))
			}
			if _, active := g.active(); (active != "") == paused {
				t.Fatalf("%s, %s: the active script is %q", name, what, active)
			}
		}
		for range 2 {
			if err := s.SetDisabled(ctx, "acc", true); err != nil {
				t.Fatal(err)
			}
			want("disabled", one, true)
		}
		if did, err := s.RenewForward(ctx, "acc", false); did || err != nil {
			t.Errorf("%s: a paused one is an older one: %v, %v", name, did, err)
		}
		if err := s.SetForward(ctx, "acc", two); err != nil {
			t.Fatal(err)
		}
		want("set while it is disabled", two, true)
		if err := s.SetDisabled(ctx, "acc", false); err != nil {
			t.Fatal(err)
		}
		want("enabled", two, false)
		if err := s.SetDisabled(ctx, "acc", true); err != nil {
			t.Fatal(err)
		}
		if err := s.SetForward(ctx, "acc", provider.Forward{}); err != nil || len(g.scripts) != 0 {
			t.Fatalf("%s: turned off while it is disabled: %v, %d scripts", name, err, len(g.scripts))
		}
		if err := s.SetForward(ctx, "acc", one); err != nil {
			t.Fatal(err)
		}
		want("set for the first time while it is disabled", one, true)
	}
	// An earlier AutoPanel let it go on: the pass's look pauses it, in one write,
	// and leaves the account as a person has it at that moment.
	for _, text := range []string{generateForward(one), forwardV1.script(one)} {
		for _, disabled := range []bool{true, false} {
			g := newSieveStalwart(t)
			s := newServer(t, g)
			g.add(forwardScript, text, true)
			g.disabled = disabled
			sets := g.sets
			did, err := s.RenewForward(ctx, "acc", false)
			if old := text != generateForward(one); err != nil || did != (old || disabled) || g.disabled != disabled || g.sets-sets > 1 {
				t.Errorf("disabled %v, an older one %v: %v, %v, disabled now %v, %d writes", disabled, old, did, err, g.disabled, g.sets-sets)
			}
			if st, err := s.Forward(ctx, "acc"); err != nil || st.Paused != disabled || !slices.Equal(st.To, one.To) {
				t.Errorf("disabled %v: %+v, %v", disabled, st, err)
			}
			if did, err := s.RenewForward(ctx, "acc", false); did || err != nil {
				t.Errorf("disabled %v, a second time: %v, %v", disabled, did, err)
			}
		}
	}
	// One that is to go on is renewed, and not paused; nor is the owner's own.
	for name, text := range map[string]string{forwardScript: forwardV1.script(one), "mine": "redirect \"me@home.example\";\n"} {
		g := newSieveStalwart(t)
		s := newServer(t, g)
		g.add(name, text, true)
		g.disabled = true
		if _, err := s.RenewForward(ctx, "acc", true); err != nil {
			t.Fatal(err)
		}
		if n, now := g.active(); n != name || name == "mine" && now != text || name != "mine" && now != generateForward(one) {
			t.Errorf("%s goes on: %q is active\n%s", name, n, now)
		}
	}
	// Somebody switched AutoPanel's script off: it stays so.
	g := newSieveStalwart(t)
	g.add(forwardScript, generateForward(one), false)
	for _, disabled := range []bool{true, false} {
		if err := newServer(t, g).SetDisabled(ctx, "acc", disabled); err != nil || g.disabled != disabled {
			t.Errorf("switched off by somebody: %v", err)
		}
		if n, _ := g.active(); n != "" || len(g.scripts) != 1 {
			t.Errorf("switched off by somebody, disabled %v: the active script is %q, of %d", disabled, n, len(g.scripts))
		}
	}
	// The sign-in stops though the forwarding cannot be, and that is said.
	g = newSieveStalwart(t)
	g.add(forwardScript, generateForward(one), true)
	g.failScripts = true
	if err := newServer(t, g).SetDisabled(ctx, "acc", true); err == nil || !strings.Contains(err.Error(), "forwarding is as it was") || !g.disabled {
		t.Errorf("its scripts cannot be read: %v, disabled %v", err, g.disabled)
	}
}

// TestTheOwnersScriptStopsWithTheAccount: it is switched off and on again, and
// nothing of it is changed; what the owner or somebody else did stays done.
func TestTheOwnersScriptStopsWithTheAccount(t *testing.T) {
	ctx := context.Background()
	const theirs = "redirect \"me@home.example\";\n"
	begin := func() (*sieveStalwart, server, string) {
		g := newSieveStalwart(t)
		g.add("mine", theirs, true)
		g.add("holiday", "keep;\n", false)
		id := ""
		for _, s := range g.scripts {
			if s.Name == "mine" {
				id = s.ID
			}
		}
		return g, newServer(t, g), id
	}
	set := func(s server, disabled bool) {
		t.Helper()
		if err := s.SetDisabled(ctx, "acc", disabled); err != nil {
			t.Fatal(err)
		}
	}
	want := func(g *sieveStalwart, s server, what, active string, scripts int, paused bool) {
		t.Helper()
		if n, _ := g.active(); n != active || len(g.scripts) != scripts {
			t.Errorf("%s: %q is active, of %d scripts; want %q of %d", what, n, len(g.scripts), active, scripts)
		}
		if st, err := s.Forward(ctx, "acc"); err != nil || st.Paused != paused || st.Other != (active != "" || paused) {
			t.Errorf("%s: %+v, %v", what, st, err)
		}
	}
	g, s, id := begin()
	set(s, true)
	want(g, s, "disabled", "", 3, true)
	set(s, true)
	want(g, s, "disabled twice", "", 3, true)
	var refusal *provider.Refusal
	if err := s.SetForward(ctx, "acc", provider.Forward{To: []string{"a@example.org"}}); !errors.As(err, &refusal) {
		t.Errorf("forwarding set beside it: %v", err)
	}
	if did, err := s.RenewForward(ctx, "acc", false); did || err != nil {
		t.Errorf("the pass's look: %v, %v", did, err)
	}
	set(s, false)
	want(g, s, "enabled", "mine", 2, false)
	if sc := g.scripts[id]; sc == nil || g.blobs[sc.BlobID] != theirs {
		t.Errorf("the owner's script is %+v", sc)
	}
	set(s, false)
	want(g, s, "enabled twice", "mine", 2, false)

	// Disabled by an earlier AutoPanel, which let it go on: the pass stops it.
	g.disabled = true
	if did, err := s.RenewForward(ctx, "acc", false); !did || err != nil {
		t.Errorf("the pass: %v, %v", did, err)
	}
	want(g, s, "after the pass", "", 3, true)

	// It was removed meanwhile; or another was switched on.
	delete(g.scripts, id)
	set(s, false)
	want(g, s, "removed while it was off", "", 1, false)
	g, s, _ = begin()
	set(s, true)
	for _, sc := range g.scripts {
		sc.IsActive = sc.Name == "holiday"
	}
	set(s, false)
	want(g, s, "another switched on", "holiday", 2, false)
	// And that one, disabled again, is the one that comes back.
	set(s, true)
	for _, sc := range g.scripts { // somebody switches the first on meanwhile
		sc.IsActive = sc.Name == "mine"
	}
	set(s, true)
	want(g, s, "disabled with an older note", "", 3, true)
	set(s, false)
	want(g, s, "enabled after it", "mine", 2, false)
}

// TestAnOwnersScriptThatLooksLikeANote: its name keeps none from being
// switched off, and gets none removed.
func TestAnOwnersScriptThatLooksLikeANote(t *testing.T) {
	ctx := context.Background()
	const away = "redirect \"me@home.example\";\n"
	for name, text := range map[string]string{
		"by its name":               away,
		"by its first words":        noteHead + "x" + noteTail + away,
		"naming none that could be": noteHead + "x\"\n" + away + "#" + noteTail,
	} {
		g := newSieveStalwart(t)
		s := newServer(t, g)
		g.add(noteName+"x", text, true)
		g.add(noteName+"y", text, false)
		for _, disabled := range []bool{true, true, false} {
			if err := s.SetDisabled(ctx, "acc", disabled); err != nil {
				t.Fatal(err)
			}
			n, _ := g.active()
			if disabled && (n != "" || len(g.scripts) != 3) || !disabled && (n != noteName+"x" || len(g.scripts) != 2) {
				t.Errorf("%s, disabled %v: %q is active, of %d scripts", name, disabled, n, len(g.scripts))
			}
		}
		for _, sc := range g.scripts {
			if g.blobs[sc.BlobID] != text {
				t.Errorf("%s: %s says %q now", name, sc.Name, g.blobs[sc.BlobID])
			}
		}
	}
	// Two notes, of which one names a script that is there no more.
	for _, first := range []bool{true, false} {
		g := newSieveStalwart(t)
		g.add("mine", away, false)
		id := ""
		for _, sc := range g.scripts {
			id = sc.ID
		}
		names := []string{id, "s99"}
		if first {
			slices.Reverse(names)
		}
		for i, of := range names {
			g.add(fmt.Sprint(noteName, i), noteHead+of+noteTail, false)
		}
		if err := newServer(t, g).SetDisabled(ctx, "acc", false); err != nil {
			t.Fatal(err)
		}
		if n, _ := g.active(); n != "mine" || len(g.scripts) != 1 {
			t.Errorf("two notes: %q is active, of %d scripts", n, len(g.scripts))
		}
	}
}

// TestAPausedScriptsNameCannotBeTaken: an owner's script of such a name is
// theirs, and AutoPanel's forwarding is paused and goes on beside it.
func TestAPausedScriptsNameCannotBeTaken(t *testing.T) {
	ctx := context.Background()
	f := provider.Forward{To: []string{"a@example.org"}}
	g := newSieveStalwart(t)
	s := newServer(t, g)
	g.add(forwardScript, generateForward(f), true)
	g.add(forwardPaused, "redirect \"me@home.example\";\n", false)
	g.add(forwardPaused+"x", generateForward(f)+"keep;\n", false)
	for _, disabled := range []bool{true, true, false} {
		if err := s.SetDisabled(ctx, "acc", disabled); err != nil {
			t.Fatal(err)
		}
		st, err := s.Forward(ctx, "acc")
		if n, _ := g.active(); err != nil || (n == forwardScript) == disabled || st.Other || st.Paused != disabled || !slices.Equal(st.To, f.To) || len(g.scripts) != 3 {
			t.Errorf("disabled %v: %q is active, %+v, %v, %d scripts", disabled, n, st, err, len(g.scripts))
		}
	}
	// Theirs, active, stops too.
	g = newSieveStalwart(t)
	s = newServer(t, g)
	g.add(forwardPaused+"x", "redirect \"me@home.example\";\n", true)
	if err := s.SetDisabled(ctx, "acc", true); err != nil {
		t.Fatal(err)
	}
	if n, _ := g.active(); n != "" {
		t.Errorf("an owner's script %q goes on", n)
	}
}
