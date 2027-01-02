package module

import (
	"context"
	"encoding/json"
	"testing"
)

// TestWhatAParamCarriesIsWhatTheHandlerGets: a body's key is found however it
// was written, whenever the decoder would fill the field from it; of several
// that differ in case the one that counts is the decoder's; and a body that is
// no object carries nothing, and the handler refuses it.
func TestWhatAParamCarriesIsWhatTheHandlerGets(t *testing.T) {
	type ask struct {
		Address string `json:"address"`
		Forward *struct {
			To []string `json:"to"`
		} `json:"forward,omitempty"`
		Disabled *bool `json:"disabled,omitempty"`
	}
	c := Contract{Verb: "mail.account.set", Fresh: true, FreshFor: []string{"forward"}}
	for body, want := range map[string]struct {
		fresh   bool
		address string
		refused bool
	}{
		`{"address":"a","disabled":true}`:                                 {address: "a"},
		`{"address":"a","forward":{"to":["x"]}}`:                          {fresh: true, address: "a"},
		`{"address":"a","forward":{"to":[]}}`:                             {fresh: true, address: "a"},
		`{"address":"a","FORWARD":{"to":["x"]}}`:                          {fresh: true, address: "a"},
		`{"address":"a","forward":null,"Forward":{"to":["x"]}}`:           {fresh: true, address: "a"},
		`{"address":"a","forward":{"to":["x"]},"forward":null}`:           {address: "a"}, // the later of two, here and there
		`{"address":"a","forward":null,"forward":{"to":["x"]}}`:           {fresh: true, address: "a"},
		`{"address":"a","forward":null}`:                                  {address: "a"}, // to the handler, a null isn't there
		`{"address":"a","ADDRESS":"b","Address":"c"}`:                     {address: "a"},
		"{\"address\":\"a\",\"addre\u017f\u017f\":\"b\"}":                 {address: "b"}, // a long s is an s to the decoder
		`{"address":"a","disabled":true,"note":{"forward":{"to":["x"]}}}`: {address: "a", refused: true},
		`[{"address":"a","forward":{"to":["x"]}}]`:                        {refused: true},
		`{"address":"a","":{"to":["x"]}}`:                                 {address: "a", refused: true},
		`"forward"`:                                                       {refused: true},
	} {
		var p any
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if got := c.NeedsFresh([]any{p}); got != want.fresh {
			t.Errorf("%s asks for a code: %v", body, got)
		}
		var a ask
		err := Decode(p, &a)
		if (err != nil) != want.refused {
			t.Errorf("%s, decoded: %v", body, err)
		}
		if err != nil {
			continue
		}
		if a.Forward != nil && !want.fresh {
			t.Errorf("%s: the handler gets a forwarding that nobody looked for", body)
		}
		if got, _ := Carried(p, "address").(string); got != want.address || a.Address != want.address {
			t.Errorf("%s: the address is %q here and %q to the handler, want %q", body, got, a.Address, want.address)
		}
	}
	enable := Contract{Verb: "mail.account.set", Fresh: true, FreshFor: []string{"forward", "disabled=false"}}
	for body, want := range map[string]bool{
		`{"address":"a","disabled":false}`:                    true,
		`{"address":"a","disabled":true}`:                     false,
		`{"address":"a"}`:                                     false,
		`{"address":"a","disabled":null}`:                     false, // to the handler, a null isn't there
		`{"address":"a","DISABLED":false}`:                    true,
		`{"address":"a","Disabled":true,"disabled":false}`:    true, // the last in order counts, as it does to the decoder
		`{"address":"a","Disabled":false,"disabled":true}`:    false,
		`{"address":"a","disabled":false,"Disabled":null}`:    true,
		`{"address":"a","Disabled":false,"disabled":null}`:    true, // the null takes it away there, and asking does no harm
		`{"address":"a","Disabled":null,"disabled":true}`:     false,
		`{"address":"a","Disabled":true,"disabled":null}`:     false,
		`{"address":"a","disabled":true,"disabled":false}`:    true,
		`{"address":"a","di\u017fabled":false}`:               true, // a long s is an s to the decoder
		`{"address":"a","disabled":true,"forward":{"to":[]}}`: true,
		`{"address":"a","disabled":0}`:                        true, // no bool, and refused by the handler
		`{"address":"a","disabled":"true"}`:                   true,
		`{"address":"a","disabled=false":true}`:               false, // no key of the param's, and refused
	} {
		var p any
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if got := enable.NeedsFresh([]any{p}); got != want {
			t.Errorf("%s asks for a code: %v", body, got)
		}
		var a ask
		if err := Decode(p, &a); err == nil && a.Disabled != nil && !*a.Disabled && !want {
			t.Errorf("%s: the handler enables what nobody gave a code for", body)
		}
	}
	if got := enable.FreshKeys(); len(got) != 2 || got[0] != "forward" || got[1] != "disabled" {
		t.Errorf("the keys it asks for: %q", got)
	}
	kelvin := Contract{Fresh: true, FreshFor: []string{"keep"}}
	if !kelvin.NeedsFresh([]any{map[string]any{"\u212aeep": true}}) { // the Kelvin sign is a k to the decoder
		t.Error("a key with the Kelvin sign got past")
	}
	type both struct {
		ask
		*Contract
		Quiet  string `json:"-"`
		Plain  int
		hidden int
	}
	v := Handle(Contract{}, func(context.Context, both) (int, error) { return 0, nil })
	for key, want := range map[string]bool{"address": true, "forward": true, "verb": true, "Plain": true, "": false, "to": false, "Forward": false, "Quiet": false, "-": false, "hidden": false} {
		if v.Takes(key) != want {
			t.Errorf("the param has a key %q: %v", key, !want)
		}
	}
	for what, v := range map[string]Verb{"no struct": Handle(Contract{}, func(context.Context, []string) (int, error) { return 0, nil }), "no Handle": {}} {
		if v.Takes("a") {
			t.Errorf("a param that is %s has keys", what)
		}
	}
	for _, c := range []struct {
		c      Contract
		params []any
		want   bool
	}{
		{Contract{}, nil, false},
		{Contract{Fresh: true}, nil, true},
		{Contract{Fresh: true}, []any{map[string]any{}}, true},
		{Contract{Fresh: true, FreshFor: []string{"forward"}}, nil, false},
		{Contract{Fresh: true, FreshFor: []string{"forward"}}, []any{map[string]any{"": "x"}}, false},
		{Contract{Fresh: true, FreshFor: []string{"a", "forward"}}, []any{map[string]any{"forward": false}}, true},
	} {
		if got := c.c.NeedsFresh(c.params); got != c.want {
			t.Errorf("%+v with %v: %v", c.c, c.params, got)
		}
	}
}
