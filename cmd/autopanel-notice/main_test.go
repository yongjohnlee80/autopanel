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
	const news = "../../release/news.json"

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
	if err := write("v0.2.21", "../../release/news.json", dir, "", nil, time.Now()); err != nil {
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
