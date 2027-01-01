package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/yongjohnlee80/autopanel/core/mail"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/user"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/gate"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
)

// fakeHostReads gives sys.checks a host of the test's making: files that
// exist, and what each host tool prints.
func fakeHostReads(t *testing.T, files map[string]string, tools map[string]string) {
	t.Helper()
	r, s, x := readHostFile, statHostFile, runHostTool
	t.Cleanup(func() { readHostFile, statHostFile, runHostTool = r, s, x })
	readHostFile = func(p string) ([]byte, error) {
		if c, ok := files[p]; ok {
			return []byte(c), nil
		}
		return nil, fs.ErrNotExist
	}
	statHostFile = func(p string) (os.FileInfo, error) {
		if _, ok := files[p]; ok {
			return nil, nil
		}
		return nil, fs.ErrNotExist
	}
	runHostTool = func(_ context.Context, tool hostcmd.Tool, args ...string) ([]byte, error) {
		call := strings.Join(append([]string{tool.Path()}, args...), " ")
		if out, ok := tools[call]; ok {
			return []byte(out), nil
		}
		return nil, errors.New("exit status 1")
	}
}

func checkModule(fw sysinfo.Firewall, fwErr error, ls []sysinfo.Listener) *sysModule {
	return &sysModule{
		cfg: Config{HTTPAddr: ":80", HTTPSAddr: ":443"}, table: gate.NewTable[http.Handler](), counts: &counters{},
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		listeners: func(context.Context) ([]sysinfo.Listener, error) { return ls, nil },
		firewall:  func(context.Context) (sysinfo.Firewall, error) { return fw, fwErr },
	}
}

func ids(cs []Check) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.ID+"="+c.Detail)
	}
	return out
}

// TestHostChecksFindThePosture: a host with every finding this read knows,
// alerts first; a clean host has none.
func TestHostChecksFindThePosture(t *testing.T) {
	fakeHostReads(t, map[string]string{
		"/var/run/reboot-required": "",
		"/etc/group":               "root:x:0:\ndocker:x:998:johno,ci\n",
	}, map[string]string{
		"/usr/bin/systemctl --failed --plain --no-legend --no-pager": "a.service loaded failed failed A\nb.service loaded failed failed B\n",
		"/usr/bin/systemctl is-active " + undoTimer:                  "active\n",
		"/usr/bin/systemctl is-active docker.service docker.socket":  "active\ninactive\n",
		"/usr/bin/systemctl is-enabled podman.socket":                "enabled\n",
		"/usr/sbin/sshd -T": "port 22\npasswordauthentication yes\n",
	})
	fw := sysinfo.Firewall{Manager: "ufw", Active: true, Default: "deny", Limits: []string{sysinfo.LimitDocker, sysinfo.LimitIPv6Unmanaged},
		Rules: []sysinfo.Rule{{Action: "allow", Direction: "in", Family: "v4", Proto: "tcp", From: 8443, To: 8443, Modelled: true, Runtime: true, Seq4: 1, Raw: "allow 8443"}}}
	m := checkModule(fw, nil, []sysinfo.Listener{
		{Proto: "tcp", Address: "0.0.0.0", Port: 443, UID: sysinfo.NoUID},
		{Proto: "tcp", Address: "0.0.0.0", Port: 22, UID: 0, Process: "sshd"},
	})
	got, err := m.checks(context.Background(), struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"unit-failed=a.service, b.service", "gate-port-blocked=tcp/443", "firewall-unconfirmed=",
		"docker-group=johno, ci", "ssh-password=",
		"reboot-required=", "firewall-partial=docker-rules", "ufw-ipv6-off=", "firewall-stale=tcp/8443",
		"docker-present=", "podman-system-socket=",
	}
	if !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("checks =\n%q\nwant\n%q", ids(got), want)
	}

	fakeHostReads(t, map[string]string{"/etc/group": "docker:x:998:\n"}, map[string]string{
		"/usr/sbin/sshd -T": "passwordauthentication no\n",
	})
	clean := checkModule(sysinfo.Firewall{Manager: "ufw", Active: true, Default: "deny", Limits: []string{}}, nil, nil)
	if got, _ := clean.checks(context.Background(), struct{}{}); len(got) != 0 {
		t.Fatalf("a clean host: %q", ids(got))
	}
}

// TestHostChecksOnTheFirewallsState: off is an alert; a manager AutoPanel
// cannot read is not called off; more checks from other modules join in.
func TestHostChecksOnTheFirewallsState(t *testing.T) {
	fakeHostReads(t, nil, nil)
	ctx := context.Background()
	for _, c := range []struct {
		fw   sysinfo.Firewall
		want []string
	}{
		{sysinfo.Firewall{Manager: "ufw", Limits: []string{}}, []string{"firewall-off=ufw"}},
		{sysinfo.Firewall{Manager: "ufw", SetOn: true, Limits: []string{}}, []string{"firewall-set-on="}},
		{sysinfo.Firewall{Manager: "none", Limits: []string{}}, []string{"firewall-off=none"}},
		{sysinfo.Firewall{Manager: "unknown", Active: true, Limits: []string{}}, nil},
	} {
		got, _ := checkModule(c.fw, nil, nil).checks(ctx, struct{}{})
		if !reflect.DeepEqual(ids(got), c.want) {
			t.Errorf("%s: %q, want %q", c.fw.Manager, ids(got), c.want)
		}
	}
	m := checkModule(sysinfo.Firewall{}, errors.New("unreadable"), nil)
	m.moreChecks = func(context.Context, sysinfo.Firewall) []Check {
		return []Check{{ID: "cert-expiring", Severity: notice, Detail: "example.com"}}
	}
	if got, _ := m.checks(ctx, struct{}{}); len(got) != 0 {
		t.Errorf("an unreadable firewall gives the others nothing to judge: %q", ids(got))
	}
	m.firewall = func(context.Context) (sysinfo.Firewall, error) {
		return sysinfo.Firewall{Manager: "unknown", Active: true}, nil
	}
	if got, _ := m.checks(ctx, struct{}{}); !reflect.DeepEqual(ids(got), []string{"cert-expiring=example.com"}) {
		t.Errorf("one more check: %q", ids(got))
	}
}

// TestMailsFindingsAreHostChecks: what mail finds wrong is listed with the
// rest, an alert as an alert, and whether or not the firewall could be read.
func TestMailsFindingsAreHostChecks(t *testing.T) {
	fakeHostReads(t, nil, nil)
	for _, fwErr := range []error{nil, errors.New("the firewall could not be read")} {
		m := checkModule(sysinfo.Firewall{Manager: "unknown", Active: true, Limits: []string{}}, fwErr, nil)
		m.mailFindings = func(context.Context) []mail.Finding {
			return []mail.Finding{{ID: "mail-ptr", Detail: "192.0.2.10 → nothing, not mail.example.com"}, {ID: "mail-port-25", Alert: true}}
		}
		got, err := m.checks(context.Background(), struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"mail-port-25=", "mail-ptr=192.0.2.10 → nothing, not mail.example.com"}
		if !reflect.DeepEqual(ids(got), want) || got[0].Severity != alert || got[1].Severity != notice {
			t.Errorf("with the firewall read failing %v: %+v, want %q", fwErr != nil, got, want)
		}
	}
}

// TestAServiceKilledForMemoryIsSaid: the kernel's kills of a day are an alert,
// for AutoPanel's own units and for the stacks' containers, whose units end
// with the result "exit-code" and never say it otherwise. The entries are as
// systemd 255 writes them.
func TestAServiceKilledForMemoryIsSaid(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	call := "/usr/bin/journalctl MESSAGE_ID=fe6faa94e7774663a0da52717891d8ef _PID=1 _UID=0 + MESSAGE_ID=fe6faa94e7774663a0da52717891d8ef _SYSTEMD_USER_UNIT=init.scope --since @" + strconv.FormatInt(now.Add(-24*time.Hour).Unix(), 10) +
		" --reverse -n 2000 -o json --output-fields=UNIT,USER_UNIT,_UID,_PID,_EXE,_SYSTEMD_UNIT,_SYSTEMD_USER_UNIT --no-pager"
	old := lookupUser
	t.Cleanup(func() { lookupUser = old })
	lookupUser = func(uid string) string {
		return map[string]string{"994": "ap-mail", "995": "ap-shop", "996": "ap-shop-west", "1000": "someone"}[uid]
	}
	// by is an entry as a systemd of uid writes it, its fields changed by with.
	by := func(unit, uid string, ago time.Duration, with map[string]string) string {
		e := map[string]string{"_UID": uid, "_EXE": "/usr/lib/systemd/systemd", "_BOOT_ID": "x", "__REALTIME_TIMESTAMP": strconv.FormatInt(now.Add(-ago).UnixMicro(), 10)}
		if uid == "0" {
			e["UNIT"], e["_PID"], e["_SYSTEMD_UNIT"] = unit, "1", "init.scope"
		} else {
			e["USER_UNIT"], e["_PID"], e["_SYSTEMD_UNIT"], e["_SYSTEMD_USER_UNIT"] = unit, "978", "user@"+uid+".service", "init.scope"
		}
		for k, v := range with {
			if e[k] = v; v == "" {
				delete(e, k)
			}
		}
		b, _ := json.Marshal(e)
		return string(b)
	}
	entry := func(unit, uid string, ago time.Duration) string { return by(unit, uid, ago, nil) }
	for name, tc := range map[string]struct {
		entries []string
		want    string
	}{
		"none": {nil, ""},
		"a container, and its slices with it": {[]string{
			entry("app.slice", "994", time.Hour), entry("-.slice", "994", time.Hour), entry("mail-stalwart.service", "994", time.Hour),
			entry("user@994.service", "0", time.Hour), entry("mail-stalwart.service", "994", 2*time.Hour)},
			"mail/stalwart ×2 (2027-01-01 11:00 UTC)"},
		"AutoPanel's own":                                 {[]string{entry("autopanel-core.service", "0", time.Minute)}, "autopanel-core ×1 (2027-01-01 11:59 UTC)"},
		"not AutoPanel's":                                 {[]string{entry("nginx.service", "0", time.Minute), entry("mail-stalwart.service", "1000", time.Minute)}, ""},
		"written by another program of root's":            {[]string{by("autopanel-core.service", "0", time.Minute, map[string]string{"_PID": "4242", "_SYSTEMD_UNIT": "nginx.service"})}, ""},
		"written by a container, or a job of the stack's": {[]string{by("mail-stalwart.service", "994", time.Minute, map[string]string{"_SYSTEMD_USER_UNIT": "mail-stalwart.service"})}, ""},
		"by another program in systemd's own scope":       {[]string{by("mail-stalwart.service", "994", time.Minute, map[string]string{"_EXE": "/usr/bin/logger"})}, ""},
		"outside any user's systemd":                      {[]string{by("mail-stalwart.service", "994", time.Minute, map[string]string{"_SYSTEMD_UNIT": "cron.service"})}, ""},
		"in another user's systemd":                       {[]string{by("mail-stalwart.service", "994", time.Minute, map[string]string{"_SYSTEMD_UNIT": "user@995.service"})}, ""},
		"another stack's unit":                            {[]string{entry("mail-stalwart.service", "995", time.Minute)}, ""},
		"AutoPanel's own, said by a stack's user":         {[]string{by("", "994", time.Minute, map[string]string{"USER_UNIT": "", "UNIT": "autopanel-core.service"}), entry("autopanel-core.service", "994", time.Minute)}, ""},
		"two stacks whose units have one name": {[]string{entry("shop-west-http.service", "995", time.Minute), entry("shop-west-http.service", "996", 2*time.Minute), entry("shop-west-http.service", "996", 3*time.Minute)},
			"shop/west-http ×1 (2027-01-01 11:59 UTC), shop-west/http ×2 (2027-01-01 11:58 UTC)"},
		"more than three": {[]string{entry("shop-1.service", "995", 1*time.Minute), entry("shop-2.service", "995", 2*time.Minute),
			entry("shop-3.service", "995", 3*time.Minute), entry("shop-4.service", "995", 4*time.Minute), entry("shop-5.service", "995", 5*time.Minute)},
			"shop/1 ×1 (2027-01-01 11:59 UTC), shop/2 ×1 (2027-01-01 11:58 UTC), shop/3 ×1 (2027-01-01 11:57 UTC), +2"},
		"a name that is none, and half a line": {[]string{entry("shop-a\u202eb.service", "995", time.Minute), `{"USER_UNIT":"mail-st`}, ""},
	} {
		fakeHostReads(t, nil, map[string]string{call: strings.Join(tc.entries, "\n") + "\n"})
		if got := memoryKilled(context.Background(), now); got != tc.want {
			t.Errorf("%s: %q, and it is to be %q", name, got, tc.want)
		}
	}
	many := strings.Repeat(entry("mail-stalwart.service", "994", time.Hour)+"\n", killedMost)
	fakeHostReads(t, nil, map[string]string{call: many})
	if got := memoryKilled(context.Background(), now); got != "mail/stalwart ×2000+ (2027-01-01 11:00 UTC)" {
		t.Errorf("as many as are read: %q", got)
	}
	fakeHostReads(t, nil, nil) // a journal that can't be read
	if got := memoryKilled(context.Background(), now); got != "" {
		t.Errorf("with no journal: %q", got)
	}
}

// TestAJournalsUserIsNamed: an entry's user is named as the host names it, and
// one the host does not know has no name, so that it is taken for no stack's.
func TestAJournalsUserIsNamed(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got := lookupUser(me.Uid); got != me.Username {
		t.Errorf("the user %s is named %q, want %q", me.Uid, got, me.Username)
	}
	if got := lookupUser("4294967293"); got != "" {
		t.Errorf("a user that nobody is is named %q", got)
	}
}
