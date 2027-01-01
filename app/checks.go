package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/user"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
)

// HOST CHECKS — the host's posture, as findings that hold now: each one a
// cheap read by the root core, never a scan of the file system.
//
// Decision: docs/decisions/firewall.md#host-checks

// Check is one posture finding. ID is constant and is the panel's message;
// Detail is data for it (unit names, ports, a count), never prose.
type Check struct {
	ID       string `json:"id"`
	Severity string `json:"severity"` // "notice" or "alert"
	Detail   string `json:"detail"`
}

// The checks' severities.
const (
	notice = "notice"
	alert  = "alert"
)

// The host reads behind sys.checks. They are variables so a test gives its
// own: a test reads no real host file and runs no host tool.
var (
	readHostFile = os.ReadFile
	statHostFile = os.Stat
	runHostTool  = hostcmd.Run
)

// undoTimer is the transient timer an enable arms to turn the firewall off
// unless it is confirmed.
const undoTimer = "autopanel-firewall-undo.timer"

// checks answers the findings that hold now, alerts first. A read that fails
// leaves its check out: Host checks reports what it saw, and the failure goes
// to the log.
func (m *sysModule) checks(ctx context.Context, _ struct{}) ([]Check, error) {
	out := []Check{}
	add := func(id, severity, detail string) {
		out = append(out, Check{ID: id, Severity: severity, Detail: detail})
	}

	if _, err := statHostFile("/var/run/reboot-required"); err == nil {
		add("reboot-required", notice, "")
	}
	if units := failedUnits(ctx); len(units) > 0 {
		add("unit-failed", alert, strings.Join(units, ", "))
	}
	if killed := memoryKilled(ctx, time.Now()); killed != "" {
		add("memory-killed", alert, killed)
	}

	fw, fwErr := m.firewallRead(ctx)
	ports, _ := m.portRows(ctx, fw, fwErr)
	if fwErr == nil {
		switch {
		case fw.SetOn: // off now, and on at the next boot, SSH's rule or no
			add("firewall-set-on", alert, "")
		case fw.Manager == "none" || (fw.Manager != "unknown" && !fw.Active):
			add("firewall-off", alert, fw.Manager)
		}
		var partial []string
		for _, l := range fw.Limits {
			if l != sysinfo.LimitIPv6Unmanaged {
				partial = append(partial, l)
			}
		}
		if len(partial) > 0 {
			add("firewall-partial", notice, strings.Join(partial, ", "))
		}
		if fw.Manager == "ufw" && fw.Has(sysinfo.LimitIPv6Unmanaged) {
			add("ufw-ipv6-off", notice, "")
		}
	}
	var stale, gateBlocked []string
	for _, p := range ports {
		switch {
		case p.Firewall == sysinfo.VerdictStale:
			stale = append(stale, portKey(p))
		case p.Firewall == sysinfo.VerdictBlocked && strings.HasPrefix(p.Use, "AutoPanel: HTTP"):
			gateBlocked = append(gateBlocked, portKey(p))
		}
	}
	if len(stale) > 0 {
		add("firewall-stale", notice, strings.Join(stale, ", "))
	}
	if len(gateBlocked) > 0 {
		add("gate-port-blocked", alert, strings.Join(uniq(gateBlocked), ", "))
	}
	if out, err := runHostTool(ctx, hostcmd.Systemctl, "is-active", undoTimer); err == nil && strings.TrimSpace(string(out)) == "active" {
		add("firewall-unconfirmed", alert, "")
	}

	if dockerPresent(ctx) {
		add("docker-present", notice, "")
	}
	if members := groupMembers("docker"); len(members) > 0 {
		add("docker-group", alert, strings.Join(members, ", "))
	}
	if out, _ := runHostTool(ctx, hostcmd.Systemctl, "is-enabled", "podman.socket"); strings.TrimSpace(string(out)) == "enabled" {
		add("podman-system-socket", notice, "")
	}
	if sshdSays(ctx, "passwordauthentication", "yes") {
		add("ssh-password", alert, "")
	}
	if m.certRows != nil {
		out = append(out, certChecks(m.certRows(ctx), time.Now())...)
	}
	if m.mailFindings != nil {
		for _, f := range m.mailFindings(ctx) {
			severity := notice
			if f.Alert {
				severity = alert
			}
			add(f.ID, severity, f.Detail)
		}
	}
	if m.tunnelChecks != nil {
		out = append(out, m.tunnelChecks(ctx)...)
	}
	if m.deployChecks != nil {
		out = append(out, m.deployChecks(ctx)...)
	}
	if m.driveChecks != nil {
		out = append(out, m.driveChecks(ctx)...)
	}
	if m.busyChecks != nil {
		out = append(out, m.busyChecks(ctx)...)
	}
	if m.moreChecks != nil && fwErr == nil {
		out = append(out, m.moreChecks(ctx, fw)...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Severity == alert && out[j].Severity != alert })
	return out, nil
}

// portKey names a port row: "tcp/443", or "tcp/60000-60010" for a range.
func portKey(p Port) string {
	k := p.Proto
	if k == "" {
		k = "tcp+udp"
	}
	k += "/" + strconv.Itoa(p.Port)
	if p.To > p.Port {
		k += "-" + strconv.Itoa(p.To)
	}
	return k
}

func uniq(ss []string) []string {
	var out []string
	for _, s := range ss {
		if len(out) == 0 || out[len(out)-1] != s {
			out = append(out, s)
		}
	}
	return out
}

// unitKilled is the id of systemd's journal entry "A process of this unit has
// been killed by the OOM killer". It is what says so of a container too: a
// container's unit ends with the result "exit-code" (137), for Podman is its
// main process and is not what the kernel killed.
const unitKilled = "fe6faa94e7774663a0da52717891d8ef"

// killedMost bounds the entries that are read: a service that is killed at
// every start makes some thousands a day.
const killedMost = 2000

// lookupUser names a journal entry's user. A variable so a test gives its own.
var lookupUser = func(uid string) string {
	u, err := user.LookupId(uid)
	if err != nil {
		return ""
	}
	return u.Username
}

// memoryKilled names AutoPanel's own units and the stacks' containers of which
// the kernel killed a process for memory in the day before now: how many times
// each, and when last. Three at most, the one killed last first, and a count
// of the rest; "" for none.
func memoryKilled(ctx context.Context, now time.Time) string {
	out, err := runHostTool(ctx, hostcmd.Journalctl,
		// What another program wrote takes no place among the entries read.
		"MESSAGE_ID="+unitKilled, "_PID=1", "_UID=0", "+", "MESSAGE_ID="+unitKilled, "_SYSTEMD_USER_UNIT=init.scope",
		"--since", "@"+strconv.FormatInt(now.Add(-24*time.Hour).Unix(), 10),
		"--reverse", "-n", strconv.Itoa(killedMost), "-o", "json", "--output-fields=UNIT,USER_UNIT,_UID,_PID,_EXE,_SYSTEMD_UNIT,_SYSTEMD_USER_UNIT", "--no-pager")
	if err != nil {
		return ""
	}
	type killed struct {
		name  string
		times int
		last  time.Time
	}
	var units []*killed // by the last kill, newest first, as the journal is read
	by, users := map[string]*killed{}, map[string]string{}
	read := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		var e killEntry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		read++
		var name string
		var of bool
		switch {
		case e.bySystem():
			name, of = strings.CutSuffix(e.Unit, ".service")
			of = of && strings.HasPrefix(name, "autopanel-")
		case e.byUsers():
			who, seen := users[e.UID]
			if !seen {
				who = lookupUser(e.UID)
				users[e.UID] = who
			}
			// its slices say the same again, and are no service
			name, of = strings.CutSuffix(e.UserUnit, ".service")
			stack, ours := strings.CutPrefix(who, services.UserOf(""))
			service, its := strings.CutPrefix(name, stack+"-")
			// By the stack and its service: shop-west-http is west-http of the
			// stack shop, and http of the stack shop-west.
			name, of = stack+"/"+service, of && ours && its
		}
		us, err := strconv.ParseInt(e.At, 10, 64)
		if !of || err != nil || !unitName.MatchString(name) {
			continue
		}
		if by[name] == nil {
			by[name] = &killed{name: name, last: time.UnixMicro(us).UTC()}
			units = append(units, by[name])
		}
		by[name].times++
	}
	var said []string
	for i, u := range units {
		if i == 3 {
			said = append(said, "+"+strconv.Itoa(len(units)-3))
			break
		}
		times := strconv.Itoa(u.times)
		if read >= killedMost {
			times += "+"
		}
		said = append(said, u.name+" ×"+times+" ("+u.last.Format("2006-01-02 15:04")+" UTC)")
	}
	return strings.Join(said, ", ")
}

// killEntry is a journal entry as memoryKilled reads it. Any program can write
// one with these units and systemd's message id. The fields that begin with an
// underscore are the journal's own, and say who wrote it.
type killEntry struct {
	Unit       string `json:"UNIT"`
	UserUnit   string `json:"USER_UNIT"`
	UID        string `json:"_UID"`
	PID        string `json:"_PID"`
	Exe        string `json:"_EXE"`
	InUnit     string `json:"_SYSTEMD_UNIT"`
	InUserUnit string `json:"_SYSTEMD_USER_UNIT"`
	At         string `json:"__REALTIME_TIMESTAMP"` // microseconds
}

// bySystem reports whether the system's systemd wrote it.
func (e killEntry) bySystem() bool { return e.PID == "1" && e.UID == "0" && e.UserUnit == "" }

// byUsers reports whether the systemd of the user UID wrote it: the program
// itself, in the scope it has for itself. What that user may have its own
// systemd say stays the user's to say.
func (e killEntry) byUsers() bool {
	return e.Unit == "" && e.InUnit == "user@"+e.UID+".service" && e.InUserUnit == "init.scope" && strings.HasSuffix(e.Exe, "/systemd/systemd")
}

// unitName is a name a check may repeat.
var unitName = regexp.MustCompile(`^[a-z0-9][a-zA-Z0-9_.@/-]{0,149}$`)

// failedUnits are the system units systemd reports failed, three at most and
// a count of the rest.
func failedUnits(ctx context.Context) []string {
	out, err := runHostTool(ctx, hostcmd.Systemctl, "--failed", "--plain", "--no-legend", "--no-pager")
	if err != nil {
		return nil
	}
	var units []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) > 0 {
			units = append(units, f[0])
		}
	}
	if len(units) > 3 {
		units = append(units[:3], "+"+strconv.Itoa(len(units)-3))
	}
	return units
}

// dockerPresent reports whether Docker is installed or running. systemctl
// exits non-zero when either unit is not active; its lines still say which.
func dockerPresent(ctx context.Context) bool {
	if _, err := statHostFile("/usr/bin/docker"); err == nil {
		return true
	}
	out, _ := runHostTool(ctx, hostcmd.Systemctl, "is-active", "docker.service", "docker.socket")
	for _, line := range strings.Split(string(out), "\n") {
		if line == "active" {
			return true
		}
	}
	return false
}

// groupMembers are the members /etc/group names for group.
func groupMembers(group string) []string {
	raw, err := readHostFile("/etc/group")
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Split(line, ":")
		if len(f) == 4 && f[0] == group && f[3] != "" {
			return strings.Split(f[3], ",")
		}
	}
	return nil
}

// sshdSays reports whether sshd's effective configuration (sshd -T) sets key
// to value. A host without sshd, or a configuration sshd will not print, says
// nothing.
func sshdSays(ctx context.Context, key, value string) bool {
	out, err := runHostTool(ctx, hostcmd.Sshd, "-T")
	if err != nil {
		return false
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), " "); ok && k == key {
			return v == value
		}
	}
	return false
}

func (m *sysModule) checkVerbs() []module.Verb {
	return []module.Verb{
		module.Handle(module.Contract{Verb: "sys.checks", Public: true, Discloses: module.Plain, Since: 7, Result: "[{id, severity, detail}]",
			Doc: "The host's posture findings that hold now, alerts first: each a constant id, its severity, and data for its message."}, m.checks),
	}
}
