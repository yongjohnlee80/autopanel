package notice

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
)

func pair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func sample() Notice {
	return Notice{Version: "v0.2.21", Published: 1_800_000_000, MailImage: "docker.io/x/y@sha256:00",
		News: []Item{{Kind: "release", Title: "v0.2.21 is out", Body: []string{"One line."}, At: 1_800_000_000}}}
}

func TestANoticeIsBelievedOnlyWhenAKnownKeySignedThoseBytes(t *testing.T) {
	one, oneKey := pair(t)
	two, twoKey := pair(t)
	_, stranger := pair(t)
	raw, err := Encode(sample())
	if err != nil {
		t.Fatal(err)
	}
	keys := []ed25519.PublicKey{one, two}
	for name, k := range map[string]ed25519.PrivateKey{"the first key": oneKey, "the second key": twoKey} {
		if n, err := Verify(raw, Sign(raw, k), keys); err != nil || n.Version != "v0.2.21" || len(n.News) != 1 {
			t.Errorf("signed by %s: %+v, %v", name, n, err)
		}
	}
	altered := bytes.Replace(raw, []byte("v0.2.21"), []byte("v0.2.22"), 1)
	for name, c := range map[string]struct {
		raw, sig []byte
		keys     []ed25519.PublicKey
	}{
		"another key":         {raw, Sign(raw, stranger), keys},
		"other bytes":         {altered, Sign(raw, oneKey), keys},
		"no signature":        {raw, nil, keys},
		"a cut signature":     {raw, Sign(raw, oneKey)[:40], keys},
		"not base64":          {raw, []byte("<html>not found</html>"), keys},
		"no key compiled in":  {raw, Sign(raw, oneKey), nil},
		"a key of no size":    {raw, Sign(raw, oneKey), []ed25519.PublicKey{one[:10]}},
		"unsigned and broken": {[]byte("{"), Sign(raw, oneKey), keys},
	} {
		if n, err := Verify(c.raw, c.sig, c.keys); !errors.Is(err, ErrSignature) || n.Version != "" {
			t.Errorf("%s: %+v, %v; want it refused for its signature", name, n, err)
		}
	}
}

func TestASignedFileThatIsNoNoticeIsDroppedWhole(t *testing.T) {
	pub, priv := pair(t)
	change := func(f func(*Notice)) Notice { n := sample(); f(&n); return n }
	for name, n := range map[string]Notice{
		"a pre-release":  change(func(n *Notice) { n.Version = "v0.2.21-rc1" }),
		"no version":     change(func(n *Notice) { n.Version = "" }),
		"no date":        change(func(n *Notice) { n.Published = 0 }),
		"too many items": change(func(n *Notice) { n.News = make([]Item, MaxItems+1) }),
		"too long":       change(func(n *Notice) { n.News[0].Title = strings.Repeat("x", MaxBytes) }),
	} {
		if _, err := Encode(n); !errors.Is(err, ErrShape) {
			t.Errorf("%s was written: %v", name, err)
		}
	}
	if _, err := Encode(change(func(n *Notice) { n.News = make([]Item, MaxItems) })); err != nil {
		t.Errorf("a notice at the bound: %v", err)
	}
	for name, raw := range map[string]string{
		"too long":       `{"version":"v0.2.21","published":1}` + strings.Repeat(" ", MaxBytes),
		"not JSON":       `hello`,
		"more after it":  `{"version":"v0.2.21","published":1}{}`,
		"another's file": `{"name":"x"}`,
	} {
		if _, err := Verify([]byte(raw), Sign([]byte(raw), priv), []ed25519.PublicKey{pub}); !errors.Is(err, ErrShape) {
			t.Errorf("%s: %v", name, err)
		}
	}
	more := `{"version":"v0.2.21","published":1,"later":{"field":true}}`
	if _, err := Verify([]byte(more), Sign([]byte(more), priv), []ed25519.PublicKey{pub}); err != nil {
		t.Errorf("a field a later release adds: %v", err)
	}
}

func TestTheLaterNoticeIsTheOneHeld(t *testing.T) {
	at := func(v string, when int64) Notice { return Notice{Version: v, Published: when} }
	for _, c := range []struct {
		n, held Notice
		want    bool
	}{
		{at("v0.2.20", 2), Notice{}, true},
		{at("v0.2.20", 3), at("v0.2.21", 2), true}, // the date first
		{at("v0.2.21", 2), at("v0.2.20", 3), false},
		{at("v0.2.10", 2), at("v0.2.9", 2), true}, // then the version, as numbers
		{at("v0.2.9", 2), at("v0.2.10", 2), false},
		{at("v0.2.20", 2), at("v0.2.20", 2), false},
	} {
		if got := c.n.After(c.held); got != c.want {
			t.Errorf("%v after %v = %v", c.n, c.held, got)
		}
	}
}

func TestWhatIsNewerThanTheRunningBuild(t *testing.T) {
	for _, c := range []struct {
		release, running string
		want             bool
	}{
		{"v0.2.20", "v0.2.19", true},
		{"v0.2.20", "v0.2.20", false},
		{"v0.2.20", "v0.2.21", false},
		{"v0.3.0", "v0.2.99", true},
		{"v1.0.0", "v0.9.9", true},
		{"v0.2.20", "v0.2.20-rc1", true},
		{"v0.2.20", "v0.2.20-3-gabc1234", false},
		{"v0.2.20", "v0.2.20-3-gabc1234-dirty", false},
		{"v0.2.20", "v0.2.20-dirty", false},
		{"v0.2.20", "v0.2.19-3-gabc1234", true},
		{"v0.2.20", "dev", false},
		{"v0.2.20", "abc1234", false},
		{"v0.2.20", "", false},
		{"nonsense", "v0.2.19", false},
	} {
		if got := Newer(c.release, c.running); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.release, c.running, got)
		}
	}
}

func TestAVersionIsAReleasesOrNone(t *testing.T) {
	for _, v := range []string{"", "v", "0.2.1", "v0.2", "v0.2.1.4", "v0.2.x", "v0.2.+1", "v0.2.-1", "v0.02.1", "v0.2.1 ", "v0.2.99999999999"} {
		if Released(v) {
			t.Errorf("%q was taken for a release", v)
		}
	}
}

func TestTheCompiledKeysAreWhole(t *testing.T) {
	if len(Keys()) != len(published) || len(published) > 2 {
		t.Fatalf("%d of %d compiled keys can be read; two are the most", len(Keys()), len(published))
	}
}
