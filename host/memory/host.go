// Package memory reads what the units hold in memory from their cgroups, and
// what became of them from systemd's journal.
//
// Decision: docs/decisions/memory.md
package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/yongjohnlee80/autopanel/core/memory"
	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
)

// Host is the host's units and its journal.
type Host struct {
	// Stacks are the stacks there are, each name with its id.
	Stacks func(ctx context.Context) (map[string]string, error)

	cgroups, bootID string // where they are; a test gives its own
	run             func(ctx context.Context, tool hostcmd.Tool, args ...string) ([]byte, error)
	uidOf           func(name string) (uid string, ok bool)
	nameOf          func(uid string) string
	now             func() time.Time

	known map[string]start // by a unit's cgroup: what systemd said of it, asked once
}

type start struct {
	cgroup     uint64
	invocation string
	began      int64
}

// New is this host's. Its methods are one caller's at a time.
func New(stacks func(context.Context) (map[string]string, error)) *Host {
	return &Host{Stacks: stacks, cgroups: "/sys/fs/cgroup", bootID: "/proc/sys/kernel/random/boot_id", run: hostcmd.Run, now: time.Now, known: map[string]start{},
		uidOf: func(name string) (string, bool) {
			u, err := user.Lookup(name)
			if err != nil {
				return "", false
			}
			return u.Uid, true
		},
		nameOf: func(uid string) string {
			u, err := user.LookupId(uid)
			if err != nil {
				return ""
			}
			return u.Username
		}}
}

const ownPrefix, unitSuffix = "autopanel-", ".service"

// unitName is a name that is kept and may be told.
var unitName = regexp.MustCompile(`^[a-z0-9][a-zA-Z0-9_.-]{0,149}$`)

// own is the component of a unit of AutoPanel's own.
func own(unit string) (string, bool) {
	name, ok := strings.CutSuffix(unit, unitSuffix)
	name, ours := strings.CutPrefix(name, ownPrefix)
	return name, ok && ours && unitName.MatchString(name)
}

// service is a stack's service by its unit: shop-west-http is west-http of the
// stack shop, and http of the stack shop-west.
func service(stack, unit string) (string, bool) {
	name, ok := strings.CutSuffix(unit, unitSuffix)
	name, its := strings.CutPrefix(name, stack+"-")
	return name, ok && its && unitName.MatchString(name)
}

// Units reads every unit of AutoPanel's and every stack's that runs now. One
// that ends while it is read is left out: its end is the journal's to tell.
func (h *Host) Units(ctx context.Context) ([]memory.Seen, error) {
	raw, err := os.ReadFile(h.bootID)
	if err != nil {
		return nil, err
	}
	boot := strings.TrimSpace(string(raw))
	stacks, err := h.Stacks(ctx)
	if err != nil {
		return nil, err
	}
	var out []memory.Seen
	running := map[string]bool{}
	read := func(slice, component, unit, uid, usr string) error {
		dir := filepath.Join(slice, unit)
		s, err := h.read(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENODEV):
			return nil
		case err != nil:
			return fmt.Errorf("%s: %w", unit, err)
		}
		running[dir] = true
		st, ok := h.known[dir]
		if !ok || st.cgroup != s.Cgroup {
			delete(h.known, dir)
			if st, ok = h.ask(ctx, unit, uid, usr); ok { // else it is asked again the next time
				st.cgroup = s.Cgroup
				h.known[dir] = st
			}
		}
		s.Component, s.Boot, s.Invocation, s.Began = component, boot, st.invocation, st.began
		out = append(out, s)
		return nil
	}
	system := filepath.Join(h.cgroups, "system.slice")
	for _, unit := range units(system) {
		if component, ok := own(unit); ok {
			if err := read(system, component, unit, "", ""); err != nil {
				return nil, err
			}
		}
	}
	for stack, id := range stacks {
		usr := services.UserOf(stack)
		uid, ok := h.uidOf(usr)
		if !ok {
			continue
		}
		slice := filepath.Join(h.cgroups, "user.slice", "user-"+uid+".slice", "user@"+uid+unitSuffix, "app.slice")
		for _, unit := range units(slice) {
			if name, ok := service(stack, unit); ok {
				if err := read(slice, memory.Service(stack, name, id), unit, uid, usr); err != nil {
					return nil, err
				}
			}
		}
	}
	for dir := range h.known {
		if !running[dir] {
			delete(h.known, dir)
		}
	}
	return out, nil
}

// units are the services with a cgroup in slice; none when it has none.
func units(slice string) (out []string) {
	entries, _ := os.ReadDir(slice)
	for _, e := range entries {
		if e.IsDir() && strings.HasSuffix(e.Name(), unitSuffix) {
			out = append(out, e.Name())
		}
	}
	return out
}

// read reads one cgroup.
func (h *Host) read(dir string) (s memory.Seen, err error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return s, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return s, errors.New("the cgroup has no number")
	}
	s.Cgroup, s.At = st.Ino, h.now().Unix()
	if s.Peak, err = number(dir, "memory.peak"); errors.Is(err, fs.ErrNotExist) {
		s.NoPeak = true // a kernel before 5.19, or a cgroup that is gone: the next read says which
	} else if err != nil {
		return s, err
	}
	if s.Current, err = number(dir, "memory.current"); err != nil {
		return s, err
	}
	if s.Ceiling, err = limit(dir, "memory.max"); err != nil {
		return s, err
	}
	if s.High, err = limit(dir, "memory.high"); err != nil {
		return s, err
	}
	stat, err := table(dir, "memory.stat")
	if err != nil {
		return s, err
	}
	s.Working = max(0, s.Current-stat["inactive_file"])
	events, err := table(dir, "memory.events")
	if err != nil {
		return s, err
	}
	s.Killed, s.Held = int(events["oom_kill"]), int(events["high"])
	if s.Swap, err = number(dir, "memory.swap.current"); errors.Is(err, fs.ErrNotExist) {
		err = nil // a kernel that keeps no account of swap
	}
	return s, err
}

// limit reads a limit: 0 for "max", which is none.
func limit(dir, file string) (int64, error) {
	raw, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return 0, err
	}
	if text := strings.TrimSpace(string(raw)); text != "max" {
		return strconv.ParseInt(text, 10, 64)
	}
	return 0, nil
}

func number(dir, file string) (int64, error) {
	raw, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
}

// table reads a file of "name number" lines.
func table(dir, file string) (map[string]int64, error) {
	raw, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for line := range strings.Lines(string(raw)) {
		if name, n, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			if out[name], err = strconv.ParseInt(n, 10, 64); err != nil {
				return nil, fmt.Errorf("%s: %w", file, err)
			}
		}
	}
	return out, nil
}

// ask asks systemd which start of a unit runs, and since when. The cgroup's own
// times do not say it: they move when something is made in it.
func (h *Host) ask(ctx context.Context, unit, uid, usr string) (st start, ok bool) {
	show := []string{"show", "--timestamp=unix", "-p", "InvocationID,InactiveExitTimestamp", unit}
	var out []byte
	var err error
	if uid == "" {
		out, err = h.run(ctx, hostcmd.Systemctl, show...)
	} else { // as host/services asks a stack user's systemd
		out, err = h.run(ctx, hostcmd.Runuser, append([]string{"-u", usr, "--", "/usr/bin/env", "XDG_RUNTIME_DIR=/run/user/" + uid, hostcmd.Systemctl.Path(), "--user"}, show...)...)
	}
	if err != nil {
		return start{}, false
	}
	for line := range strings.Lines(string(out)) {
		switch name, v, _ := strings.Cut(strings.TrimSpace(line), "="); name {
		case "InvocationID":
			st.invocation = v
		case "InactiveExitTimestamp":
			st.began, _ = strconv.ParseInt(strings.TrimPrefix(v, "@"), 10, 64)
		}
	}
	if st.invocation == "" || st.began <= 0 { // half an answer is none
		return start{}, false
	}
	return st, true
}

// The ids of systemd's entries that are read.
const (
	wasKilled = "fe6faa94e7774663a0da52717891d8ef" // a process of this unit has been killed by the OOM killer
	endedWell = "7ad2d189f7e94e70a38c781354912448" // deactivated successfully
	endedBad  = "d9b373ed55a64feb8242e02dbe79a49c" // failed with result ...
)

// entry is a journal entry. Any program can write one with systemd's ids and a
// unit's name. The fields that begin with an underscore are the journal's own,
// and say who wrote it.
type entry struct {
	ID             string `json:"MESSAGE_ID"`
	Unit           string `json:"UNIT"`
	UserUnit       string `json:"USER_UNIT"`
	Invocation     string `json:"INVOCATION_ID"`
	UserInvocation string `json:"USER_INVOCATION_ID"`
	Result         string `json:"UNIT_RESULT"`
	UID            string `json:"_UID"`
	PID            string `json:"_PID"`
	Exe            string `json:"_EXE"`
	InUnit         string `json:"_SYSTEMD_UNIT"`
	InUserUnit     string `json:"_SYSTEMD_USER_UNIT"`
	Micros         string `json:"__REALTIME_TIMESTAMP"`
	Cursor         string `json:"__CURSOR"`
}

const fields = "--output-fields=MESSAGE_ID,UNIT,USER_UNIT,INVOCATION_ID,USER_INVOCATION_ID,UNIT_RESULT,_UID,_PID,_EXE,_SYSTEMD_UNIT,_SYSTEMD_USER_UNIT"

func (e entry) at() int64 {
	us, _ := strconv.ParseInt(e.Micros, 10, 64)
	return us / 1e6
}

// bySystem reports whether the system's systemd wrote it.
func (e entry) bySystem() bool { return e.PID == "1" && e.UID == "0" && e.UserUnit == "" }

// byUsers reports whether the systemd of the user UID wrote it: the program
// itself, in the scope it has for itself. What that user may have its own
// systemd say stays the user's to say.
func (e entry) byUsers() bool {
	return e.Unit == "" && e.InUnit == "user@"+e.UID+unitSuffix && e.InUserUnit == "init.scope" && strings.HasSuffix(e.Exe, "/systemd/systemd")
}

// most bounds the entries of one read: a service that is killed at each start
// makes some hundreds between two rounds. The rest is the next read's.
const most = 5000

// Journal reads what systemd wrote after cursor of AutoPanel's units and the
// stacks'. With no cursor it begins a day ago.
//
// journalctl says nothing of a cursor that is gone: it goes on from the oldest
// entry there is. So the entry at the cursor is asked for first, and when it is
// another, what lies between may not have been seen.
func (h *Host) Journal(ctx context.Context, cursor string) (f memory.Found, err error) {
	tail, err := h.entries(ctx, "-n", "1")
	if err != nil {
		return f, err
	}
	if len(tail) == 0 {
		return f, errors.New("the journal is empty")
	}
	// -n counts from a cursor on, and from the end with --since: there the
	// output's own bound is the only one, and it cuts a line (entries).
	from := []string{"--since", "@" + strconv.FormatInt(h.now().Add(-24*time.Hour).Unix(), 10)}
	if cursor != "" {
		from = []string{"--after-cursor", cursor, "-n", strconv.Itoa(most)}
		there, err := h.entries(ctx, "--cursor", cursor, "-n", "1")
		if err != nil {
			return f, err
		}
		if len(there) == 0 || there[0].Cursor != cursor {
			g := memory.Gap{Since: cursorTime(cursor), Until: h.now().Unix()}
			if len(there) != 0 {
				g.Until = there[0].at()
			}
			if g.Until > g.Since {
				f.Gap = &g
			}
			from = []string{"--since", "@" + strconv.FormatInt(g.Since, 10)}
		}
	}
	ids := []string{"MESSAGE_ID=" + wasKilled, "MESSAGE_ID=" + endedWell, "MESSAGE_ID=" + endedBad}
	match := append(append(append([]string{}, ids...), "_PID=1", "_UID=0", "+"), append(ids, "_SYSTEMD_USER_UNIT=init.scope")...)
	found, cut, err := h.lines(ctx, append(match, from...)...)
	if err != nil {
		return f, err
	}
	stacks, err := h.Stacks(ctx)
	if err != nil {
		return f, err
	}
	names := map[string]string{}
	for _, e := range found {
		component, invocation, ok := h.of(e, stacks, names)
		if !ok || invocation == "" {
			continue
		}
		switch e.ID {
		case wasKilled:
			f.Kills = append(f.Kills, memory.Kill{Component: component, Invocation: invocation, At: e.at(), Entry: e.Cursor})
		case endedWell, endedBad:
			result := e.Result
			if e.ID == endedWell {
				result = "success"
			}
			f.Ends = append(f.Ends, memory.Ended{Component: component, Invocation: invocation, End: e.at(), Result: result})
		}
	}
	// The tail was asked first: what was written since is read again the next
	// time, and kept once. With more than one read's, it goes on from there.
	f.Cursor = tail[0].Cursor
	if n := len(found); n > 0 && (cut || n >= most) {
		f.Cursor = found[n-1].Cursor
	}
	return f, nil
}

// of is the component an entry speaks of, when systemd wrote it and the unit
// is AutoPanel's or a stack's. names are the users already looked up.
func (h *Host) of(e entry, stacks, names map[string]string) (component, invocation string, ok bool) {
	switch {
	case e.bySystem():
		component, ok = own(e.Unit)
		return component, e.Invocation, ok
	case e.byUsers():
		usr, seen := names[e.UID]
		if !seen {
			usr = h.nameOf(e.UID)
			names[e.UID] = usr
		}
		stack, ours := strings.CutPrefix(usr, services.UserOf(""))
		id, there := stacks[stack]
		name, its := service(stack, e.UserUnit)
		return memory.Service(stack, name, id), e.UserInvocation, ours && there && its
	}
	return "", "", false
}

func (h *Host) entries(ctx context.Context, args ...string) ([]entry, error) {
	out, _, err := h.lines(ctx, args...)
	return out, err
}

// lines are the entries journalctl prints for args. cut is true when what it
// printed was more than is read of a tool: the last line is then no whole one.
func (h *Host) lines(ctx context.Context, args ...string) (out []entry, cut bool, err error) {
	raw, err := h.run(ctx, hostcmd.Journalctl, append([]string{"--no-pager", "-o", "json", fields}, args...)...)
	if err != nil {
		return nil, false, err
	}
	cut = len(raw) > 0 && raw[len(raw)-1] != '\n'
	for line := range bytes.Lines(raw) {
		var e entry
		if json.Unmarshal(line, &e) == nil { // a field that is no text makes it nobody's of ours
			out = append(out, e)
		}
	}
	return out, cut, nil
}

// cursorTime is when a cursor's entry was written: its field t, microseconds in
// hexadecimal; 0 when it has none.
func cursorTime(cursor string) int64 {
	for _, f := range strings.Split(cursor, ";") {
		if hex, ok := strings.CutPrefix(f, "t="); ok {
			us, _ := strconv.ParseInt(hex, 16, 64)
			return us / 1e6
		}
	}
	return 0
}
