// Command autopanel-notice writes a release's notice and its signature
// (internal/notice). The release workflow runs it once the tarballs are built:
//
//	AUTOPANEL_NOTICE_KEY=… autopanel-notice -version v0.2.20 -news release/news.json -out bin
//
// The key is an Ed25519 private key's seed in base64, read from the
// environment and never printed. Its public half has to be one the binaries
// of this release carry; any other is refused, for no host would believe it.
//
//	autopanel-notice -version v0.2.20 -news release/news.json -dry-run
//
// looks at the news alone, with no key: a release whose news is another's stops
// before anything of it is published.
//
//	autopanel-notice -verify bin
//
// checks the two files in a directory as a host does.
package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/internal/notice"
	"github.com/yongjohnlee80/autopanel/sdk/stalwart"
)

func main() {
	version := flag.String("version", "", "the release's tag, vX.Y.Z")
	news := flag.String("news", "release/news.json", "the news items, newest first")
	out := flag.String("out", "bin", "the directory the two files are written to")
	verify := flag.String("verify", "", "check the two files in this directory, and write nothing")
	dry := flag.Bool("dry-run", false, "look at the news for this version, and write nothing")
	flag.Parse()
	var err error
	switch {
	case *verify != "":
		err = check(*verify, notice.Keys())
	case *dry:
		_, err = newsOf(*version, *news)
	default:
		err = write(*version, *news, *out, os.Getenv("AUTOPANEL_NOTICE_KEY"), notice.Keys(), time.Now())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "autopanel-notice:", err)
		os.Exit(1)
	}
}

// write makes the notice of version and signs it with the key whose seed is
// given. A build with no key compiled in has nothing to sign for: it says so
// and writes nothing.
func write(version, newsFile, out, seed string, keys []ed25519.PublicKey, now time.Time) error {
	if len(keys) == 0 {
		fmt.Fprintln(os.Stderr, "autopanel-notice: no key is compiled in, so this release has no notice")
		return nil
	}
	key, err := private(seed, keys)
	if err != nil {
		return err
	}
	items, err := newsOf(version, newsFile)
	if err != nil {
		return err
	}
	raw, err := notice.Encode(notice.Notice{Version: version, Published: now.Unix(), MailImage: stalwart.Image, News: items})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, notice.File), raw, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, notice.SigFile), notice.Sign(raw, key), 0o644); err != nil {
		return err
	}
	return check(out, keys)
}

// private is the key of seed, when its public half is one of keys.
func private(seed string, keys []ed25519.PublicKey) (ed25519.PrivateKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(seed))
	if err != nil || len(b) != ed25519.SeedSize { // the error would quote the key
		return nil, errors.New("AUTOPANEL_NOTICE_KEY is not an Ed25519 seed in base64")
	}
	key := ed25519.NewKeyFromSeed(b)
	for _, k := range keys {
		if k.Equal(key.Public()) {
			return key, nil
		}
	}
	return nil, errors.New("AUTOPANEL_NOTICE_KEY is not the key of any public key in internal/notice/keys.go")
}

func readNews(file string) ([]notice.Item, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	items := []notice.Item{}
	if err := json.Unmarshal(b, &items); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return items, nil
}

// newsOf is the news a release of version goes out with: its newest item of the
// kind release has to name that version. Without one of its own, a release
// would be announced as the one before it.
func newsOf(version, file string) ([]notice.Item, error) {
	items, err := readNews(file)
	if err != nil {
		return nil, err
	}
	for _, it := range items { // newest first
		if it.Kind == "release" {
			if !slices.Contains(strings.Fields(it.Title), version) {
				return nil, fmt.Errorf("%s: the newest release it tells of is %q, and not %s", file, it.Title, version)
			}
			return items, nil
		}
	}
	return nil, fmt.Errorf("%s tells of no release, and not of %s", file, version)
}

// check reads the two files in dir as a host does.
func check(dir string, keys []ed25519.PublicKey) error {
	raw, err := os.ReadFile(filepath.Join(dir, notice.File))
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(filepath.Join(dir, notice.SigFile))
	if err != nil {
		return err
	}
	n, err := notice.Verify(raw, sig, keys)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s, %d items, signed\n", notice.File, n.Version, len(n.News))
	return nil
}
