// Package stalwart is AutoPanel's SDK for Stalwart: provider.Product and
// provider.Server for Stalwart v1, managed through its JMAP management API.
// It alone knows Stalwart's image, ports, first start, objects and quirks;
// core/mail knows none of them.
//
// Pinned: Stalwart v1.4.0. What it does that the code relies on was tested
// against that version on a throwaway machine (docs/decisions/mail.md).
//
// Decision: docs/decisions/mail.md#mails-rules-name-no-mail-server
package stalwart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
)

// Image is the Stalwart AutoPanel runs, pinned by digest. A new Stalwart is a
// new AutoPanel release, and a host that has mail is moved to it by an
// administrator (mail.update). Stalwart changes its settings at its first
// start from v1.2.4 on: an older image is not started on data a newer one has
// opened.
const Image = "docker.io/stalwartlabs/stalwart@sha256:268bd7156574885e3ef61bda9875a3cf264210461a006930543af978854c1353" // v1.4.0

// moves are the images a stack may be moved from to Image. A pair is here only
// once a server with stored mail was taken over by Image and its way back was
// seen: the same major version is a label and no proof.
var moves = map[string]string{
	"docker.io/stalwartlabs/stalwart@sha256:f772aa6ef8cd8018969fa491640f1436b0270eb14e2c219b5f37f1a77020837e": "v1.1.0",
}

// inside are Stalwart's own ports in its container, by mail's port names:
// high ports, so it binds nothing below 1024.
var inside = map[string]int{"smtp": 2525, "submissions": 4465, "submission": 5587, "imaps": 9993}

// manageInside is Stalwart's management API in its container.
const manageInside = 8080

// Product is Stalwart as AutoPanel runs it.
type Product struct{}

var _ provider.Product = Product{}

func (Product) Name() string { return "Stalwart" }

// Service is the compose service Compose writes.
func (Product) Service() string { return "stalwart" }

func (Product) Image() string            { return Image }
func (Product) Version() string          { return "v1.4.0" }
func (Product) Moves() map[string]string { return maps.Clone(moves) }

// Compose is the definition AutoPanel writes: Stalwart pinned, as user 2000
// (keep-id: its files are the stack user's on the host), with a read-only
// root, its three writable folders as data, every port on loopback only, and
// one capability, which the binary carries as a file capability and without
// which the kernel refuses to run it (Stalwart binds no port below 1024).
func (Product) Compose(st provider.Stack) []byte {
	ports, manage, image := st.Ports, st.Manage, Image
	if st.Image != "" {
		image = st.Image
	}
	memory := memoryNow
	if st.Earlier {
		memory = memoryEarlier
	}
	var b strings.Builder
	b.WriteString(`# Mail: Stalwart, written by AutoPanel. It is changed from Mail, not by hand.
services:
  stalwart:
    image: ` + image + `
    user: "2000:2000"
`)
	if st.Recovery != "" {
		// a repair's one start: the recovery administrator, by reference
		b.WriteString(`    environment:
      ` + recoveryVariable + `: "` + st.Recovery + `"
`)
	}
	b.WriteString(`    volumes:
      - ./etc:/etc/stalwart
      - ./data:/var/lib/stalwart
      - ./log:/var/log/stalwart
    ports:
`)
	for _, p := range ports {
		b.WriteString(`      - "127.0.0.1:` + strconv.Itoa(p.Loopback) + ":" + strconv.Itoa(inside[p.Name]) + `"
`)
	}
	b.WriteString(`      - "127.0.0.1:` + strconv.Itoa(manage) + ":" + strconv.Itoa(manageInside) + `"
    mem_limit: ` + strconv.Itoa(memory) + `m
    read_only: true
    tmpfs:
      - /tmp
    cap_drop:
      - ALL
    cap_add:
      - NET_BIND_SERVICE
    restart: unless-stopped
`)
	return []byte(b.String())
}

// x86v2 are the flags of x86-64-v2 as /proc/cpuinfo names them (pni is SSE3).
var x86v2 = []string{"pni", "ssse3", "sse4_1", "sse4_2", "popcnt", "cx16", "lahf_lm"}

// CPU: Stalwart's x86 build needs x86-64-v2, and exits at once on less.
func (Product) CPU(arch string, flags map[string]bool) error {
	if arch != "amd64" {
		return nil
	}
	var missing []string
	for _, f := range x86v2 {
		if !flags[f] {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("Stalwart needs x86-64-v2, and the processor lacks %s (on a virtual machine, set its CPU type to host or x86-64-v2)", strings.Join(missing, ", "))
	}
	return nil
}

// bannerPassword is the line of Stalwart's first-start banner that holds the
// one-time password: "   password: <it>".
var bannerPassword = regexp.MustCompile(`^\s*password:\s*(\S+)\s*$`)

func (Product) FirstCredential(line string) (string, bool) {
	if m := bannerPassword.FindStringSubmatch(line); m != nil {
		return m[1], true
	}
	return "", false
}

// passwordLine is the banner line, wherever it sits in a log line.
var passwordLine = regexp.MustCompile(`(?i)(password:\s*)\S+`)

// Mask hides the one-time password in Stalwart's log lines.
func (Product) Mask(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = passwordLine.ReplaceAllString(l, "${1}[hidden]")
	}
	return out
}

func (Product) Client(base string, apiKey func(context.Context) (string, error)) provider.Server {
	return server{c: NewClient(base, Bearer(apiKey))}
}

// sealedAdmin is the permanent administrator x:Bootstrap answers: kept for a
// lost API key, never used otherwise.
const sealedAdmin = "admin"

func (Product) Sealed() []string { return []string{sealedAdmin, provider.SealedAPIKey} }

// Bootstrap: the one-time password Stalwart printed sets it up, which answers
// with the permanent administrator (sealed at once); a restart ends the
// one-time password; the administrator moves the listeners to the ports and
// the trust the gate needs, gives the server its settings for memory and makes
// AutoPanel's API key (sealed); a restart applies them.
//
// A sealed administrator that the server refuses is one of two: its server was
// set up and not started since, or it is of a server that is gone.
// neverSetUp tells them apart.
func (Product) Bootstrap(ctx context.Context, env provider.Env) error {
	set := env.Settings()
	var admin Admin
	if raw, err := env.Sealed(ctx, sealedAdmin); err == nil {
		_ = json.Unmarshal(raw, &admin) // set up already, by an earlier try
	} else if !errors.Is(err, provider.ErrNoSecret) {
		return err
	}
	fresh := admin.Secret == ""
	if !fresh {
		var err error
		if fresh, err = neverSetUp(ctx, env, admin); err != nil {
			return err
		}
	}
	if fresh {
		once, err := env.FirstCredential(ctx)
		if err != nil {
			return fmt.Errorf("the one-time password: %w", err)
		}
		c := NewClient(env.Base(), Basic("admin", once))
		admin, err = c.SetUp(ctx, Bootstrap{Hostname: set.Host, Domain: set.FirstDomain})
		if err != nil {
			return fmt.Errorf("setting Stalwart up: %w", err)
		}
		raw, _ := json.Marshal(admin)
		if err := env.Seal(ctx, sealedAdmin, raw); err != nil {
			return fmt.Errorf("sealing the administrator: %w", err)
		}
		if err := env.Restart(ctx); err != nil {
			return err
		}
	}
	c := NewClient(env.Base(), Basic(admin.Username, admin.Secret))
	if _, err := c.Domains(ctx); err != nil {
		return fmt.Errorf("signing in as the administrator: %w", err)
	}
	forwarder, err := env.Forwarder(ctx)
	if err != nil {
		return fmt.Errorf("the forwarder's address: %w", err)
	}
	if err := c.ConfigureListeners(ctx, Listeners, forwarder); err != nil {
		return fmt.Errorf("the listeners: %w", err)
	}
	if err := c.Tune(ctx); err != nil {
		return fmt.Errorf("the settings for memory: %w", err)
	}
	if id, err := c.placeSender(ctx); err != nil {
		return fmt.Errorf("the rule on senders: %w", err)
	} else if err := c.senderTaken(ctx, id); err != nil { // by the restart below, without which this is done again
		return fmt.Errorf("the rule on senders: %w", err)
	}
	if has, err := hasKey(ctx, env); err != nil {
		return fmt.Errorf("the API key: %w", err)
	} else if !has {
		_, key, err := c.CreateAPIKey(ctx, keyDescription)
		if err != nil {
			return fmt.Errorf("the API key: %w", err)
		}
		if err := env.Seal(ctx, provider.SealedAPIKey, []byte(key)); err != nil {
			return fmt.Errorf("sealing the API key: %w", err)
		}
	}
	return env.Restart(ctx) // the listeners, the settings for memory and the rule on senders apply at a start
}

// hasKey reports whether an API key is sealed and is this server's: one that
// it refuses is of a server before it, whichever try of this set-up finds it.
func hasKey(ctx context.Context, env provider.Env) (bool, error) {
	key, err := env.Sealed(ctx, provider.SealedAPIKey)
	if errors.Is(err, provider.ErrNoSecret) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	_, err = NewClient(env.Base(), Bearer(func(context.Context) (string, error) { return string(key), nil })).Domains(ctx)
	if errors.Is(err, ErrUnauthorized) {
		return false, nil
	}
	return err == nil, err
}

// neverSetUp reports whether the server is one that the sealed administrator
// is not of: it refuses them, also after a start, and prints at each of its
// starts the one-time password that only a server that was never set up
// prints. One that printed none was set up before it started, by somebody
// else: it is not started again to be asked the same.
func neverSetUp(ctx context.Context, env provider.Env, admin Admin) (bool, error) {
	refused := func() (bool, error) {
		_, err := NewClient(env.Base(), Basic(admin.Username, admin.Secret)).Domains(ctx)
		if err == nil {
			return false, nil
		}
		err = fmt.Errorf("signing in as the administrator: %w", err)
		if !errors.Is(err, ErrUnauthorized) {
			return false, err
		}
		if _, once := env.FirstCredential(ctx); errors.Is(once, provider.ErrNoCredential) {
			return false, fmt.Errorf("%w; and it is not a new server: %w", err, once)
		} else if once != nil {
			return false, fmt.Errorf("%w; and whether it is a new server could not be read: %w", err, once)
		}
		return true, nil
	}
	if is, err := refused(); err != nil || !is {
		return false, err
	}
	if err := env.Restart(ctx); err != nil {
		return false, fmt.Errorf("starting the mail server again: %w", err)
	}
	return refused()
}
