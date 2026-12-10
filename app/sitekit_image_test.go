package app

import (
	"bytes"
	"strings"
	"testing"
)

// TestTheKitsImageIsTheReleasesUnlessTheHostNamesAnother: a release's binary
// names the image it published, by digest; AUTOPANEL_SITE_KIT names another;
// a build that names none builds no site. --site-kit prints which.
func TestTheKitsImageIsTheReleasesUnlessTheHostNamesAnother(t *testing.T) {
	released := "ghcr.io/example/autopanel-site-kit@sha256:" + strings.Repeat("a", 64)
	other := "registry.example.com/kit@sha256:" + strings.Repeat("b", 64)
	was := SiteKit
	t.Cleanup(func() { SiteKit = was })

	printed := func() string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := Main([]string{"--site-kit"}, &out, &errOut); code != 0 || errOut.Len() != 0 {
			t.Fatalf("--site-kit: exit %d, %q", code, errOut.String())
		}
		return out.String()
	}

	t.Setenv("AUTOPANEL_SITE_KIT", "")
	SiteKit = ""
	if got := siteKitImage(); got != "" || printed() != "\n" {
		t.Fatalf("a build that names no image: %q, printed %q", got, printed())
	}
	SiteKit = released
	if got := siteKitImage(); got != released || printed() != released+"\n" {
		t.Fatalf("a release's binary: %q, printed %q", got, printed())
	}
	t.Setenv("AUTOPANEL_SITE_KIT", "  "+other+" ")
	if got := siteKitImage(); got != other || printed() != other+"\n" {
		t.Fatalf("the host names another: %q, printed %q", got, printed())
	}
	if !strings.Contains(usage, "--site-kit") {
		t.Fatal("the usage does not name --site-kit")
	}
}
