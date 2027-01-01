package memory

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/memory"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
)

var ctx = context.Background()

// bench is a host of files, whose tools are answered by a test.
type bench struct {
	*Host
	t      *testing.T
	stacks map[string]string
	asked  []string // the tools' runs
	answer func(args string) (string, error)
}

func newBench(t *testing.T) *bench {
	b := &bench{t: t, stacks: map[string]string{"shop": "id1"}, answer: func(string) (string, error) {
		return "InvocationID=inv\nInactiveExitTimestamp=@1000\n", nil
	}}
	b.Host = New(func(context.Context) (map[string]string, error) { return b.stacks, nil })
	b.cgroups, b.bootID = t.TempDir(), filepath.Join(t.TempDir(), "boot_id")
	b.put(b.bootID, "the-boot\n")
	b.now = func() time.Time { return time.Unix(5000, 0) }
	b.uidOf = func(name string) (string, bool) { return "994", name == "ap-shop" }
	b.nameOf = func(uid string) string {
		return map[string]string{"994": "ap-shop", "995": "ap-gone", "1000": "johno"}[uid]
	}
	b.run = func(_ context.Context, tool hostcmd.Tool, args ...string) ([]byte, error) {
		line := tool.Path() + " " + strings.Join(args, " ")
		b.asked = append(b.asked, line)
		out, err := b.answer(line)
		return []byte(out), err
	}
	return b
}

func (b *bench) put(path, text string) {
	b.t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o600)); err != nil {
		b.t.Fatal(err)
	}
}

const shopSlice = "user.slice/user-994.slice/user@994.service/app.slice/"

// unit makes a unit's cgroup that holds so much.
func (b *bench) unit(dir string, current, peak, cache, killed int) {
	b.t.Helper()
	dir = filepath.Join(b.cgroups, dir)
	for file, text := range map[string]string{"memory.current": fmt.Sprintln(current), "memory.peak": fmt.Sprintln(peak), "memory.swap.current": "3\n", "memory.max": "128\n", "memory.high": "max\n",
		"memory.stat": fmt.Sprintf("anon 1\ninactive_file %d\nfile 9\n", cache), "memory.events": fmt.Sprintf("low 0\nhigh 7\nmax 2\noom 1\noom_kill %d\n", killed)} {
		b.put(filepath.Join(dir, file), text)
	}
}

func (b *bench) units() map[string]memory.Seen {
	b.t.Helper()
	got, err := b.Units(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	out := map[string]memory.Seen{}
	for _, s := range got {
		out[s.Component] = s
	}
	return out
}

func TestEveryRunningUnitIsReadAndSystemdAskedOnce(t *testing.T) {
	b := newBench(t)
	b.unit("system.slice/autopanel-core.service", 50, 60, 20, 1)
	b.unit("system.slice/ssh.service", 1, 1, 1, 0)
	b.unit("system.slice/autopanel-gate.slice", 1, 1, 1, 0)
	b.unit(shopSlice+"shop-web.service", 10, 11, 30, 0) // more cache than it is charged now: read a moment apart
	b.unit(shopSlice+"dbus.service", 1, 1, 1, 0)
	b.stacks["new"] = "id2" // it has no user yet

	got := b.units()
	if names := slices.Sorted(maps.Keys(got)); !reflect.DeepEqual(names, []string{"core", "service:shop/web@id1"}) {
		t.Fatalf("read %q", names)
	}
	core := got["core"]
	if core.Cgroup == 0 || core.Cgroup == got["service:shop/web@id1"].Cgroup {
		t.Errorf("the cgroups' numbers: %d, %d", core.Cgroup, got["service:shop/web@id1"].Cgroup)
	}
	core.Cgroup = 0
	want := memory.Seen{Base: memory.Base{Component: "core", Boot: "the-boot", Invocation: "inv", Began: 1000, At: 5000, Peak: 60, Killed: 1, Held: 7, Ceiling: 128}, Current: 50, Working: 30, Swap: 3}
	if core != want {
		t.Errorf("got %+v\nwant %+v", core, want)
	}
	if w := got["service:shop/web@id1"].Working; w != 0 {
		t.Errorf("a working set of %d", w)
	}
	if want := []string{"/usr/bin/systemctl show --timestamp=unix -p InvocationID,InactiveExitTimestamp autopanel-core.service",
		"/usr/sbin/runuser -u ap-shop -- /usr/bin/env XDG_RUNTIME_DIR=/run/user/994 /usr/bin/systemctl --user show --timestamp=unix -p InvocationID,InactiveExitTimestamp shop-web.service"}; !reflect.DeepEqual(b.asked, want) {
		t.Errorf("asked %q", b.asked)
	}
	b.units()
	if len(b.asked) != 2 {
		t.Errorf("the same starts are asked again: %q", b.asked[2:])
	}

	// Another start has another cgroup. What systemd does not say is asked again.
	dir := filepath.Join(b.cgroups, "system.slice/autopanel-core.service")
	if err := errors.Join(os.Rename(dir, dir+".gone"), os.RemoveAll(filepath.Join(b.cgroups, shopSlice))); err != nil {
		t.Fatal(err)
	}
	b.unit("system.slice/autopanel-core.service", 5, 6, 1, 0)
	b.asked, b.answer = nil, func(string) (string, error) { return "", errors.New("systemd is busy") }
	for range 2 {
		if s := b.units()["core"]; s.Began != 0 || s.Invocation != "" || s.Peak != 6 {
			t.Errorf("a start nobody tells of: %+v", s)
		}
	}
	b.answer = func(string) (string, error) { return "InvocationID=next\nInactiveExitTimestamp=\n", nil }
	b.units()
	if len(b.asked) != 3 || len(b.known) != 0 {
		t.Errorf("asked %d times, known %v", len(b.asked), b.known)
	}
}

func TestWhatIsNotThereIsNoFailureAndWhatCannotBeReadIs(t *testing.T) {
	b := newBench(t)
	b.unit("system.slice/autopanel-core.service", 50, 60, 20, 0)
	dir := filepath.Join(b.cgroups, "system.slice/autopanel-core.service")
	for _, file := range []string{"memory.peak", "memory.swap.current"} { // an older kernel
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
	}
	if s := b.units()["core"]; !s.NoPeak || s.Peak != 0 || s.Swap != 0 || s.Current != 50 {
		t.Errorf("no memory.peak: %+v", s)
	}
	for _, file := range []string{"memory.current", "memory.stat", "memory.events", "memory.peak", "memory.swap.current", "memory.max", "memory.high"} {
		b.unit("system.slice/autopanel-core.service", 50, 60, 20, 0)
		b.put(filepath.Join(dir, file), "oom_kill many\n")
		if _, err := b.Units(ctx); err == nil {
			t.Errorf("%s with no number was read", file)
		}
	}
	for _, file := range []string{"memory.current", "memory.stat", "memory.events", "memory.max", "memory.high"} { // the unit ends while it is read
		b.unit("system.slice/autopanel-core.service", 50, 60, 20, 0)
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
		if got := b.units(); len(got) != 0 {
			t.Errorf("without %s: %+v", file, got)
		}
	}
	b.Stacks = func(context.Context) (map[string]string, error) { return nil, errors.New("the store is away") }
	if _, err := b.Units(ctx); err == nil {
		t.Error("no stacks, and no failure")
	}
	b.bootID += ".none"
	if _, err := b.Units(ctx); err == nil {
		t.Error("no boot's id, and no failure")
	}
}

// line is a journal entry at a second, by who wrote it.
func line(at int, cursor, id, by, unit, more string) string {
	who := map[string]string{
		"system":  `"_PID":"1","_UID":"0","UNIT":"%s","INVOCATION_ID":"inv-` + cursor + `"`,
		"shop":    `"_PID":"7","_UID":"994","_EXE":"/usr/lib/systemd/systemd","_SYSTEMD_UNIT":"user@994.service","_SYSTEMD_USER_UNIT":"init.scope","USER_UNIT":"%s","USER_INVOCATION_ID":"inv-` + cursor + `"`,
		"gone":    `"_PID":"7","_UID":"995","_EXE":"/usr/lib/systemd/systemd","_SYSTEMD_UNIT":"user@995.service","_SYSTEMD_USER_UNIT":"init.scope","USER_UNIT":"%s","USER_INVOCATION_ID":"i"`,
		"person":  `"_PID":"7","_UID":"1000","_EXE":"/usr/lib/systemd/systemd","_SYSTEMD_UNIT":"user@1000.service","_SYSTEMD_USER_UNIT":"init.scope","USER_UNIT":"%s","USER_INVOCATION_ID":"i"`,
		"program": `"_PID":"99","_UID":"0","_SYSTEMD_UNIT":"other.service","UNIT":"%s","INVOCATION_ID":"i"`,
		"forger":  `"_PID":"99","_UID":"994","_EXE":"/tmp/systemd","_SYSTEMD_UNIT":"user@994.service","_SYSTEMD_USER_UNIT":"init.scope","USER_UNIT":"%s","USER_INVOCATION_ID":"i"`,
	}[by]
	return fmt.Sprintf(`{"__CURSOR":"%s","__REALTIME_TIMESTAMP":"%d000000","MESSAGE_ID":"%s",`+who+`%s}`+"\n", cursor, at, id, unit, more)
}

// journal answers as journalctl does: the tail, the entry at a cursor, or what is found.
func (b *bench) journal(tail, there, found string) {
	b.answer = func(args string) (string, error) {
		switch {
		case strings.Contains(args, "MESSAGE_ID="):
			return found, nil
		case strings.Contains(args, "--cursor"):
			return there, nil
		}
		return tail, nil
	}
}

func TestTheJournalTellsWhatSystemdWroteOfOurUnits(t *testing.T) {
	b := newBench(t)
	tail := line(4990, "tail", "other", "program", "x.service", "")
	b.journal(tail, "", line(4000, "a", wasKilled, "system", "autopanel-core.service", "")+
		line(4001, "b", endedBad, "system", "autopanel-core.service", `,"UNIT_RESULT":"oom-kill"`)+
		line(4002, "c", endedWell, "system", "autopanel-build-1.service", "")+
		line(4003, "d", wasKilled, "shop", "shop-web.service", "")+
		line(4004, "e", endedBad, "shop", "shop-web.service", `,"UNIT_RESULT":"exit-code"`)+
		line(4005, "f", wasKilled, "shop", "app.slice", "")+
		line(4005, "f2", wasKilled, "shop", "other-web.service", "")+
		line(4006, "g", wasKilled, "system", "ssh.service", "")+
		line(4007, "h", wasKilled, "program", "autopanel-core.service", "")+
		line(4008, "i", wasKilled, "forger", "shop-web.service", "")+
		line(4009, "j", wasKilled, "gone", "gone-web.service", "")+
		line(4010, "k", wasKilled, "person", "shop-web.service", "")+
		`{"MESSAGE_ID":["not","text"]}`+"\n")
	got, err := b.Journal(ctx, "")
	want := memory.Found{Cursor: "tail",
		Kills: []memory.Kill{{Component: "core", Invocation: "inv-a", At: 4000, Entry: "a"}, {Component: "service:shop/web@id1", Invocation: "inv-d", At: 4003, Entry: "d"}},
		Ends: []memory.Ended{{Component: "core", Invocation: "inv-b", End: 4001, Result: memory.ForMemory}, {Component: "build-1", Invocation: "inv-c", End: 4002, Result: "success"},
			{Component: "service:shop/web@id1", Invocation: "inv-e", End: 4004, Result: "exit-code"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, want)
	}
	ids := "MESSAGE_ID=" + wasKilled + " MESSAGE_ID=" + endedWell + " MESSAGE_ID=" + endedBad
	if last := b.asked[len(b.asked)-1]; !strings.HasSuffix(last, ids+" _PID=1 _UID=0 + "+ids+" _SYSTEMD_USER_UNIT=init.scope --since @-81400") {
		t.Errorf("asked %q", last)
	}
}

// TestACursorThatIsGoneLeavesAGap: journalctl does not say that it is gone.
func TestACursorThatIsGoneLeavesAGap(t *testing.T) {
	b := newBench(t)
	tail := line(4990, "tail", "other", "program", "x.service", "")
	at := "s=1;t=" + fmt.Sprintf("%x", 3000*1000000) + ";x=2"

	b.journal(tail, line(3000, at, "other", "program", "x.service", ""), "")
	if got, err := b.Journal(ctx, at); err != nil || got.Gap != nil || got.Cursor != "tail" {
		t.Errorf("a cursor that is there: %+v, %v", got, err)
	}
	if last := b.asked[len(b.asked)-1]; !strings.HasSuffix(last, " --after-cursor "+at+" -n 5000") {
		t.Errorf("asked %q", last)
	}
	for name, tc := range map[string]struct {
		there string
		want  *memory.Gap
	}{
		"the oldest entry is later":    {line(3600, "oldest", "other", "program", "x.service", ""), &memory.Gap{Since: 3000, Until: 3600}},
		"nothing answers":              {"", &memory.Gap{Since: 3000, Until: 5000}},
		"another entry of that second": {line(3000, "beside", "other", "program", "x.service", ""), nil},
	} {
		b.journal(tail, tc.there, "")
		got, err := b.Journal(ctx, at)
		if err != nil || !reflect.DeepEqual(got.Gap, tc.want) || got.Cursor != "tail" {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		if last := b.asked[len(b.asked)-1]; !strings.HasSuffix(last, " --since @3000") {
			t.Errorf("%s: asked %q", name, last)
		}
	}
	if cursorTime("s=1;x=2") != 0 {
		t.Error("a cursor with no time has one")
	}
}

// TestMoreThanOneReadGoesOnWhereItStopped: at the most entries, and where the
// tool's output was cut.
func TestMoreThanOneReadGoesOnWhereItStopped(t *testing.T) {
	b := newBench(t)
	tail := line(4990, "tail", "other", "program", "x.service", "")
	b.journal(tail, "", line(4000, "a", wasKilled, "system", "autopanel-core.service", "")+line(4001, "b", wasKilled, "system", "autopanel-core.service", "")+`{"__CURSOR":"c","__REAL`)
	if got, err := b.Journal(ctx, ""); err != nil || got.Cursor != "b" || len(got.Kills) != 2 {
		t.Errorf("cut: %+v, %v", got, err)
	}
	var many strings.Builder
	for i := range most {
		many.WriteString(line(4000, fmt.Sprint("e", i), wasKilled, "system", "autopanel-core.service", ""))
	}
	b.journal(tail, line(4000, "e", "other", "program", "x.service", ""), many.String())
	if got, err := b.Journal(ctx, "e"); err != nil || got.Cursor != fmt.Sprint("e", most-1) || len(got.Kills) != most {
		t.Errorf("the most: %q, %d, %v", got.Cursor, len(got.Kills), err)
	}
}

func TestAJournalThatCannotBeReadIsAFailure(t *testing.T) {
	b := newBench(t)
	if _, err := b.Journal(ctx, ""); err == nil {
		t.Error("an empty journal was read")
	}
	tail := line(4990, "tail", "other", "program", "x.service", "")
	for _, fails := range []string{"-n 1", "--cursor", "MESSAGE_ID="} {
		b.journal(tail, tail, "")
		was := b.answer
		b.answer = func(args string) (string, error) {
			if strings.Contains(args, fails) {
				return "", errors.New("no")
			}
			return was(args)
		}
		if _, err := b.Journal(ctx, "tail"); err == nil {
			t.Errorf("%s failed, and nothing was said", fails)
		}
	}
	b.journal(tail, tail, "")
	b.Stacks = func(context.Context) (map[string]string, error) { return nil, errors.New("the store is away") }
	if _, err := b.Journal(ctx, ""); err == nil {
		t.Error("no stacks, and no failure")
	}
}
