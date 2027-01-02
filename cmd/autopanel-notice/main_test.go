package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/internal/notice"
)

func TestAReleaseWritesANoticeAHostBelieves(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	_, stranger, _ := ed25519.GenerateKey(nil)
	seed := base64.StdEncoding.EncodeToString(priv.Seed())
	keys := []ed25519.PublicKey{pub}
	now := time.Unix(1_800_000_000, 0)
	news := newsNaming(t, "v0.2.21")

	dir := t.TempDir()
	if err := write("v0.2.21", news, dir, seed+"\n", keys, now); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, notice.File))
	sig, _ := os.ReadFile(filepath.Join(dir, notice.SigFile))
	n, err := notice.Verify(raw, sig, keys)
	if err != nil || n.Version != "v0.2.21" || n.Published != now.Unix() || !strings.Contains(n.MailImage, "@sha256:") {
		t.Fatalf("the notice = %+v, %v", n, err)
	}

	for name, c := range map[string]struct{ version, seed string }{
		"another key":   {"v0.2.21", base64.StdEncoding.EncodeToString(stranger.Seed())},
		"no key":        {"v0.2.21", ""},
		"a broken key":  {"v0.2.21", seed[:20]},
		"a pre-release": {"v0.2.21-rc1", seed},
	} {
		dir := t.TempDir()
		err := write(c.version, news, dir, c.seed, keys, now)
		if err == nil || (len(c.seed) > 8 && strings.Contains(err.Error(), c.seed)) {
			t.Errorf("%s: %v", name, err)
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("%s left %v", name, left)
		}
	}
}

func TestAReleaseWithNoKeyCompiledInHasNoNotice(t *testing.T) {
	dir := t.TempDir()
	if err := write("v0.2.21", newsNaming(t, "v0.2.21"), dir, "", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("it left %v", left)
	}
}

// The news in the tree can always be published: a mistake in it is found by
// the tests and not by the release.
func TestTheNewsInTheTreeCanBePublished(t *testing.T) {
	items, err := readNews("../../release/news.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := notice.Encode(notice.Notice{Version: "v0.0.1", Published: 1, News: items}); err != nil {
		t.Fatal(err)
	}
	for i, it := range items {
		if it.Kind != "release" && it.Kind != "security" && it.Kind != "changelog" {
			t.Errorf("item %d is of no kind: %q", i, it.Kind)
		}
		if it.Title == "" || it.At <= 0 {
			t.Errorf("item %d lacks a title or a date: %+v", i, it)
		}
		if i > 0 && it.At > items[i-1].At {
			t.Errorf("item %d is newer than the one before it: the newest comes first", i)
		}
	}
}

// newsNaming is a file of news whose newest release is version.
func newsNaming(t *testing.T, version string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "news.json")
	if err := os.WriteFile(p, []byte(`[{"kind":"security","title":"A notice","body":["x"],"at":3},{"kind":"release","title":"AutoPanel `+version+` is out","body":["x"],"at":2},{"kind":"release","title":"AutoPanel v0.2.20 is out","body":["x"],"at":1}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestAReleaseIsAnnouncedAsItself: with no item of its own it would go out as
// the release before it.
func TestAReleaseIsAnnouncedAsItself(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	seed := base64.StdEncoding.EncodeToString(priv.Seed())
	for version, file := range map[string]string{
		"v0.2.22": newsNaming(t, "v0.2.21"), // an older item names it not
		"v0.2.20": newsNaming(t, "v0.2.21"), // nor does an older one do
		"v0.2.2":  newsNaming(t, "v0.2.21"), // the beginning of another
	} {
		dir := t.TempDir()
		if err := write(version, file, dir, seed, []ed25519.PublicKey{pub}, time.Unix(1_800_000_000, 0)); err == nil || !strings.Contains(err.Error(), version) {
			t.Errorf("%s went out as another: %v", version, err)
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("%s left %v", version, left)
		}
	}
	none := filepath.Join(t.TempDir(), "news.json")
	if err := os.WriteFile(none, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newsOf("v0.2.21", none); err == nil {
		t.Error("a release with no news went out")
	}
	if _, err := newsOf("v0.2.21", none+".not"); err == nil {
		t.Error("a file that is not there was read")
	}
	if items, err := newsOf("v0.2.21", newsNaming(t, "v0.2.21")); err != nil || len(items) != 3 {
		t.Errorf("its own: %v, %v", items, err)
	}
}
