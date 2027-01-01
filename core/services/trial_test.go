package services

import (
	"context"
	"strings"
	"testing"
)

const trialled = `services:
  server:
    image: example.com/mail@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    user: "2000:2000"
    volumes:
      - ./data:/var/lib/mail
    ports:
      - "127.0.0.1:18480:8080"
    mem_limit: 250m
    read_only: true
    cap_drop:
      - ALL
    restart: unless-stopped
`

// TestATrialIsTheStackButForItsDataAndItsWayOut: every option is the stack's
// own; the data, the name and the network are the trial's; and nothing starts
// it again.
func TestATrialIsTheStackButForItsDataAndItsWayOut(t *testing.T) {
	us, err := trialUnits("mail", []byte(trialled), "stack.next")
	if err != nil || len(us) != 2 {
		t.Fatalf("%d units, %v", len(us), err)
	}
	st, _ := Parse([]byte(trialled), nil)
	own, _ := units("mail", st, nil)
	for i, u := range us {
		if u.Path == own[i].Path || !strings.Contains(u.Path, "mail_trial") {
			t.Errorf("its unit is %s", u.Path)
		}
		want := strings.ReplaceAll(own[i].Body, "stack mail,", "stack mail_trial,")
		want = strings.NewReplacer("NetworkName=mail\n", "NetworkName=mail_trial\nInternal=true\n", "ContainerName=mail-", "ContainerName=mail_trial-", "Network=mail.network", "Network=mail_trial.network",
			"Volume=%h/stack/", "Volume=%h/stack.next/", "\nRestart=always\n", "\nRestart=no\n", install, "").Replace(want)
		if u.Body != want {
			t.Errorf("the trial's unit:\n%s\nwant\n%s", u.Body, want)
		}
	}
	for what, compose := range map[string]string{
		"a named volume":  strings.Replace(trialled, "./data:", "data:", 1) + "volumes:\n  data:\n",
		"refused already": "services:\n  x:\n    image: a\n    privileged: true\n",
	} {
		if _, err := trialUnits("mail", []byte(compose), "stack.next"); err == nil {
			t.Errorf("%s was taken for a trial", what)
		}
	}
}

func TestOnlyAnOwnersStackIsTried(t *testing.T) {
	f := setup(t)
	if err := f.m.TrialStart(context.Background(), "shop", []byte(trialled), "stack.next"); err == nil {
		t.Error("a person's stack was tried")
	}
	if err := f.m.TrialStop(context.Background(), "shop", []byte(trialled), "stack.next"); err == nil {
		t.Error("a person's stack's trial was stopped")
	}
	if len(f.h.log) != 0 {
		t.Errorf("the host was asked %v", f.h.log)
	}
}

// TestAnOwnerKnowsWhetherItsStackWasStopped: what is stopped is, and what was
// ended and will start again is not.
func TestAnOwnerKnowsWhetherItsStackWasStopped(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.add("shop")
	is := func(want bool, when string) {
		t.Helper()
		if got, err := f.m.Stopped(ctx, "shop"); err != nil || got != want {
			t.Errorf("%s: %v, %v", when, got, err)
		}
	}
	is(false, "running")
	if err := f.m.Stop(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	is(true, "stopped")
	if err := f.m.Start(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	is(false, "started again")
	if _, err := f.m.Stopped(ctx, "none"); err == nil {
		t.Error("a stack that is not there was answered for")
	}
}
