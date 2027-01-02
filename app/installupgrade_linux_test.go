package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

// THE INSTALLER'S UPGRADE, stopped anywhere. install.sh's own functions are
// run on a host made of files: a systemctl that keeps each unit's state and
// honours the fence, and an "autopanel" whose core writes its version into
// the store it opens and refuses one that a later version wrote to. The real
// systemd, core and stores are tried on a machine before a release.

const fakeSystemctl = `#!/bin/bash
s=$HOST/systemd; mkdir -p "$s"
says() { # <unit> <setting> <default>: the last one in the unit's drop-ins, by name, and in those for every service
  d=$HOST/etc/$1.service.d; [ "$1" != autopanel-probation ] || d=$HOST/run/$1.service.d
  v=$3; while read -r _ f; do x=$(grep -h "^$2=." "$f" | tail -n 1); [ -z "$x" ] || v=${x#*=}
  done < <(for f in "$d"/*.conf "$HOST"/every/*.conf; do [ ! -f "$f" ] || echo "${f##*/} $f"; done | LC_ALL=C sort)
  echo "$v"
}
environment() { # <unit>: as systemd joins it, from the unit's file and its drop-ins: a later value of one name takes the place of the one before
  f=$HOST/etc/$1.service; d=$HOST/etc/$1.service.d; [ "$1" != autopanel-probation ] || { f=$HOST/run/$1.service; d=$HOST/run/$1.service.d; }
  local -a all=()
  while read -r l; do
    l=${l#Environment=}; [ -n "$l" ] || { all=(); continue; }
    for kv in $l; do for i in "${!all[@]}"; do [ "${all[i]%%=*}" != "${kv%%=*}" ] || { all[i]=$kv; continue 2; }; done; all+=("$kv"); done
  done < <({ grep -h '^Environment=' "$f"; while read -r _ x; do grep -h '^Environment=' "$x"; done < <(for x in "$d"/*.conf "$HOST"/every/*.conf; do [ ! -f "$x" ] || echo "${x##*/} $x"; done | LC_ALL=C sort); } 2>/dev/null)
  echo "${all[*]}"
}
stop() { rm -f "$s/$1.active" "$s/$1.pid"; }
start() { # as systemd: a unit whose condition does not hold is not started, and that is no error
  ! "$HOST/path/busctl" get-property x "$1" | grep -q ConditionPathExists || [ ! -e "$HOST/state/upgrade.fence" ] || return 0
  f=$HOST/etc/$1.service; d=$HOST/etc/$1.service.d
  [ -f "$f" ] || { f=$HOST/run/$1.service; d=$HOST/run/$1.service.d; }
  [ -f "$f" ] || return 1
  case "$1" in
    autopanel-gate) [ -e "$s/autopanel-core.active" ] || return 1; touch "$s/$1.active"; return 0 ;;
    autopanel-site|autopanel-drive|autopanel-mail) touch "$s/$1.active"; return 0 ;;
  esac
  mode=$(says "$1" ExecStart "$HOST/bin/autopanel --core"); mode=${mode#* }
  other=autopanel-probation; [ "$1" = autopanel-core ] || other=autopanel-core
  [ ! -e "$s/$other.active" ] || { echo "$1 started beside $other" >> "$HOST/wrong"; }
  [ -z "$(says "$1" ExecStartPre "")$(says "$1" OnFailure "")" ] || echo "$1" >> "$HOST/hooks"
  [ "$1" != autopanel-probation ] || environment "$1" > "$HOST/tried-with"
  echo $((RANDOM + 1000)) > "$s/$1.pid"
  if "$HOST/bin/autopanel" $mode; then touch "$s/$1.active"; else rm -f "$s/$1.pid"; return 0; fi
  [ $mode = --probation ] || start autopanel-gate
}
while case "$1" in --*) true ;; *) false ;; esac; do shift; done
cmd=$1; shift
case "$cmd" in
  boot) rm -rf "$s" "$HOST/run"; mkdir -p "$s" "$HOST/run"; start autopanel-core ;;
  daemon-reload|enable|reset-failed|status) ;;
  stop) [ "$FAIL" != "stop $1" ] || exit 1; stop "$1" ;;
  start) start "$1" ;;
  restart) stop "$1"; start "$1" ;;
  is-active) shift; [ -e "$s/$1.active" ] ;;
  show)
    [ "$1" = -p ] && p=$2 && shift 2; [ "$1" != --value ] || shift; u=$1
    case "$p" in
      LoadState) if [ -f "$HOST/etc/$u.service" ] || [ -f "$HOST/run/$u.service" ]; then echo loaded; else echo not-found; fi ;;
      ActiveState) if [ -e "$s/$u.active" ]; then echo active; else echo inactive; fi ;;
      MainPID) cat "$s/$u.pid" 2>/dev/null || echo 0 ;;
      ExecStart) echo "{ path=$HOST/bin/autopanel ; argv[]=$(says "$u" ExecStart "$HOST/bin/autopanel --core") ; ignore_errors=no }" ;;
      StateDirectory) says "$u" StateDirectory state ;;
      RuntimeDirectory) says "$u" RuntimeDirectory "autopanel-core autopanel-link" ;;
      Environment) environment "$u" ;;
      Restart|BindPaths|User|ExecStartPre|OnFailure|Wants|PAMName|DynamicUser|FailureAction|SuccessAction|StartLimitAction|JobTimeoutAction) says "$u" "$p" "" ;;
      EnvironmentFiles) cat "$HOST/envfiles" 2>/dev/null || echo "$HOST/env (ignore_errors=no)" ;;
      DropInPaths) ls "$HOST/etc/autopanel-core.service.d/"* 2>/dev/null ;;
    esac ;;
  *) echo "systemctl $cmd?" >> "$HOST/wrong" ;;
esac
`

// fakeBusctl says a unit's conditions as systemd 255 does: an empty one clears
// those before it.
const fakeBusctl = `#!/bin/bash
[ ! -e "$HOST/nobus" ] || exit 1
if [ "$1" = call ]; then echo "o \"${@: -1}\""; exit 0; fi
u=${3%%.service}; c='a(sbbsi) 0'
# a unit with no file of its own has no drop-in read
[ -f "$HOST/etc/$u.service" ] || [ -f "$HOST/run/$u.service" ] || { echo "$c"; exit 0; }
while read -r _ f; do while read -r l; do
  case "$l" in
    ConditionPathExists=) c='a(sbbsi) 0' ;;
    ConditionPathExists=!*) c="a(sbbsi) 1 \"ConditionPathExists\" false true \"${l#*!}\" 0" ;;
  esac
done < "$f"; done < <(for f in "$HOST/etc/$u.service.d"/*.conf "$HOST"/every/*.conf; do [ ! -f "$f" ] || echo "${f##*/} $f"; done | LC_ALL=C sort)
echo "$c"
`

// fakeAutopanel is version V, an ordinal; BREAKS is what is wrong with it.
const fakeAutopanel = `#!/bin/bash
V=%d BREAKS=%q
db=$HOST/state/autopanel.db
run() {
  while read -r w; do [ "$w" -le $V ] || exit 1; done < "$db"
  echo $V >> "$db"; : > "$db-wal"
}
case "$1" in
  --version) echo "autopanel v$V" ;;
  --contracts) echo '"sys.alive"' ;;
  --probation) [ "$BREAKS" != probation ] || { run; exit 1; }; run ;;
  --core) [ "$BREAKS" != core ] || exit 1; run; echo "$V acted" >> "$HOST/acted" ;;
  --alive)
    for u in probation core; do
      if [ -e "$HOST/systemd/autopanel-$u.active" ]; then
        v=$("$HOST/bin/autopanel" --says)
        part=in-use; [ $u = core ] || part=probation
        echo "$(cat "$HOST/systemd/autopanel-$u.pid") $v $part"; exit 0
      fi
    done; exit 1 ;;
  --settings) # as systemd reads the file; "unread" is a file that it does not
    [ "$AUTOPANEL_UPGRADE_ENV_FILE" = "$HOST/env" ] && ! grep -q 'AUTOPANEL_STATE_DIR\|unread' "$HOST/env" || exit 1
    e=$(sed -n 's/^ *AUTOPANEL_STORE_ENGINE *= *//p' "$HOST/env"); printf 'engine=%%s\nsocket=\n' "${e:-sqlite}" ;;
  --store-can-keep) [ -e "$HOST/tools" ] || exit 3 ;;
  --store-id) cat "$HOST/storeid" 2>/dev/null || echo "sqlite:$db" ;;
  --store-keep) cp "$db" "$2/store.dump"; cat "$HOST/keptid" > "$2/store.identity" 2>/dev/null || "$0" --store-id > "$2/store.identity" ;;
  --store-restore) [ "$3" = "$("$0" --store-id)" ] || { echo "another store" >> "$HOST/wrong"; exit 1; }; cp "$2/store.dump" "$db" ;;
  --store-head) sort -n "$db" | tail -n 1 ;;
  --says) if [ "$BREAKS" = version ]; then echo v9; elif [ $V = 1 ]; then echo -; else echo v$V; fi ;;
esac
`

type upgradeHost struct {
	t       *testing.T
	dir     string
	program string
}

var upgradeProgram = sync.OnceValues(func() (string, error) {
	b, err := os.ReadFile("../install.sh")
	return string(b), err
})

// newUpgradeHost is a host that runs version 1, with version 2 to install.
func newUpgradeHost(t *testing.T, breaks string) *upgradeHost {
	t.Helper()
	script, err := upgradeProgram()
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(script, "# --- an upgrade that is taken back: begin")
	block, _, ended := strings.Cut(rest, "# --- an upgrade that is taken back: end")
	if !ok || !ended {
		t.Fatal("install.sh's upgrade is not where it was")
	}
	h := &upgradeHost{t: t, dir: t.TempDir()}
	h.program = `set -eu
PATH=$HOST/path:$PATH
PREFIX_BIN=$HOST/bin UNIT_DIR=$HOST/etc STATE_DIR=$HOST/state RUN_UNITS=$HOST/run SHARE_DIR=$HOST/share ENV_FILE=$HOST/env
APPS_DIR=$SHARE_DIR/apps UNINSTALLER=$HOST/bin/uninstall DROPIN=$UNIT_DIR/autopanel-core.service.d/restart.conf
CORE_UNIT=$UNIT_DIR/autopanel-core.service GATE_UNIT=$UNIT_DIR/autopanel-gate.service SITE_UNIT=$UNIT_DIR/autopanel-site.service DRIVE_UNIT=$UNIT_DIR/autopanel-drive.service MAIL_UNIT=$UNIT_DIR/autopanel-mail.service
JOURNAL=$STATE_DIR/upgrade.journal FENCE=$STATE_DIR/upgrade.fence KEPT=$STATE_DIR/previous TOOL_KEPT=$PREFIX_BIN/autopanel.upgrade
FILES=$HOST/new BINARY=$FILES/autopanel VERSION="autopanel v2" RESTART=${RESTART:-always} START=1 KEEP_STORE=${KEEP_STORE:-1}
say() { echo "$*"; }; info() { echo "$*"; }; warn() { echo "warning: $*" >&2; }; die() { echo "error: $*"; exit 1; }
cleanup() { :; }; chown() { :; }; sleep() { :; }
sync() { [ $# != 0 ] || cat "$PREFIX_BIN/autopanel" "$CORE_UNIT" "$GATE_UNIT" "$SITE_UNIT" "$DRIVE_UNIT" "$MAIL_UNIT" "$UNINSTALLER" "$APPS_DIR/app" > "$HOST/synced" 2>/dev/null || :; }
echo 0 > "$HOST/n"
set -T
trap 'read -r n < "$HOST/n"; echo $((n+1)) > "$HOST/n"; [ "$n" != "$STOP" ] || kill -$SIGNAL -- $VICTIM$$' DEBUG
` + "#" + block + "\n" + shellFunction(t, script, "tidy_apps") + shellFunction(t, script, "place_apps") + shellFunction(t, script, "install_files") + `
resume
[ "${ONLY_RESUME:-}" ] || upgrade
`
	h.write("path/systemctl", fakeSystemctl, 0o700)
	h.write("path/busctl", fakeBusctl, 0o700)
	h.write("path/journalctl", "#!/bin/sh\n", 0o700)
	h.write("bin/autopanel", fmt.Sprintf(fakeAutopanel, 1, ""), 0o755)
	h.write("bin/uninstall", "1", 0o755)
	h.write("new/autopanel", fmt.Sprintf(fakeAutopanel, 2, breaks), 0o755)
	h.write("new/uninstall.sh", "2", 0o755)
	h.write("env", "AUTOPANEL_ACME_EMAIL=a@example.com\n", 0o600)
	h.write("state/autopanel.db", "1\n", 0o600)
	h.write("share/bundle.old/app", "1", 0o644)
	h.write("new/apps/app", "2", 0o644)
	if err := os.Symlink("bundle.old", filepath.Join(h.dir, "share/apps")); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"core", "gate", "site", "drive", "mail"} {
		if u != "drive" && u != "mail" { // version 1 had none
			h.write("etc/autopanel-"+u+".service", "1", 0o644)
		}
		h.write("new/autopanel-"+u+".service", "2", 0o644)
	}
	h.write("etc/autopanel-core.service.d/restart.conf", "1", 0o644)
	h.systemctl("boot")
	if h.running() != 1 {
		t.Fatal("version 1 does not run")
	}
	return h
}

func (h *upgradeHost) write(name, what string, mode os.FileMode) {
	h.t.Helper()
	p := filepath.Join(h.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(what), mode); err != nil {
		h.t.Fatal(err)
	}
}

func (h *upgradeHost) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(h.dir, name))
	return string(b)
}

func (h *upgradeHost) env(more ...string) []string {
	return append(append(os.Environ(), "HOST="+h.dir, "STOP=-1", "SIGNAL=KILL", "VICTIM=-", "FAIL="), more...)
}

func (h *upgradeHost) systemctl(args ...string) {
	h.t.Helper()
	cmd := exec.Command(filepath.Join(h.dir, "path/systemctl"), args...)
	cmd.Env = h.env()
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("systemctl %v: %v\n%s", args, err, out)
	}
}

// run runs the installer, and answers what it said and whether it ended well.
func (h *upgradeHost) run(more ...string) (string, bool) {
	h.t.Helper()
	cmd := exec.Command("bash", "-c", h.program)
	cmd.Env = h.env(more...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // stopped as a whole, as a power cut stops it
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// running is the version whose core runs, 0 for none.
func (h *upgradeHost) running() int {
	if _, err := os.Stat(filepath.Join(h.dir, "systemd/autopanel-core.active")); err != nil {
		return 0
	}
	return h.installed()
}

func (h *upgradeHost) installed() int {
	b := h.read("bin/autopanel")
	switch {
	case strings.Contains(b, "V=1 "):
		return 1
	case strings.Contains(b, "V=2 "):
		return 2
	}
	return 0
}

// whole says what is not all of version v: a file of the other, a store the
// other wrote to, something left behind.
func (h *upgradeHost) whole(v int) (wrong []string) {
	s := strconv.Itoa(v)
	for name, want := range map[string]string{
		"bin/uninstall": s, "share/apps/app": s, "etc/autopanel-core.service": s, "etc/autopanel-gate.service": s, "etc/autopanel-site.service": s,
		"etc/autopanel-drive.service":               map[int]string{1: "", 2: "2"}[v],
		"etc/autopanel-mail.service":                map[int]string{1: "", 2: "2"}[v],
		"etc/autopanel-core.service.d/restart.conf": map[int]string{1: "1", 2: ""}[v],
	} {
		if got := h.read(name); got != want {
			wrong = append(wrong, fmt.Sprintf("%s is %q, want %q", name, got, want))
		}
	}
	if h.installed() != v {
		wrong = append(wrong, "the binary is another's")
	}
	if h.running() != v {
		wrong = append(wrong, fmt.Sprintf("version %d runs", h.running()))
	}
	if _, err := os.Stat(filepath.Join(h.dir, "systemd/autopanel-gate.active")); err != nil {
		wrong = append(wrong, "the gate does not run")
	}
	if db := h.read("state/autopanel.db"); v == 1 && strings.Contains(db, "2") || v == 2 && !strings.Contains(db, "2") {
		wrong = append(wrong, fmt.Sprintf("the store is %q", db))
	}
	if v == 1 && strings.Contains(h.read("acted"), "2") {
		wrong = append(wrong, "the new version acted, and was taken back")
	}
	for _, name := range []string{"state/upgrade.journal", "state/upgrade.fence", "state/previous", "bin/autopanel.upgrade", "run/autopanel-probation.service"} {
		if _, err := os.Stat(filepath.Join(h.dir, name)); err == nil {
			wrong = append(wrong, name+" is left")
		}
	}
	if es, _ := os.ReadDir(filepath.Join(h.dir, "share")); len(es) != 2 {
		wrong = append(wrong, fmt.Sprintf("%d entries beside the applications' files, want the link and one directory", len(es)))
	}
	return append(wrong, h.never()...)
}

// never says what may be at no moment.
func (h *upgradeHost) never() (wrong []string) {
	if w := h.read("wrong"); w != "" {
		wrong = append(wrong, w)
	}
	return wrong
}

func (h *upgradeHost) mustBe(v int, said string) {
	h.t.Helper()
	if wrong := h.whole(v); len(wrong) > 0 {
		h.t.Errorf("not all of version %d: %s\n%s", v, strings.Join(wrong, "; "), said)
	}
}

func TestAnUpgradeStandsOrIsTakenBack(t *testing.T) {
	needBash(t)
	for breaks, want := range map[string]int{"": 2, "probation": 1, "version": 1} {
		h := newUpgradeHost(t, breaks)
		said, ok := h.run()
		if ok != (want == 2) {
			t.Errorf("%q: ended well: %v\n%s", breaks, ok, said)
		}
		h.mustBe(want, said)
	}
	// Made to stand, and then it does not start: said, kept, and not put back.
	h := newUpgradeHost(t, "core")
	for range 2 {
		said, ok := h.run()
		if ok || !strings.Contains(said, "did not start") || h.running() != 0 || h.installed() != 2 || h.read("state/previous/autopanel.db") != "1\n1\n" {
			t.Errorf("a version that stands and does not start: %v\n%s", ok, said)
		}
	}
	h.write("bin/autopanel", fmt.Sprintf(fakeAutopanel, 2, ""), 0o755) // mended by hand
	if said, ok := h.run(); !ok || !strings.Contains(said, "Finishing the upgrade to v2") {
		t.Errorf("mended, and run again: %v\n%s", ok, said)
	}
	h.mustBe(2, "")
}

func TestAnUpgradeOfAStoppedAutoPanelTakenBackLeavesItStopped(t *testing.T) {
	needBash(t)
	h := newUpgradeHost(t, "probation")
	for _, u := range []string{"gate", "core"} {
		h.systemctl("stop", "autopanel-"+u)
	}
	said, _ := h.run()
	if h.running() != 0 || h.installed() != 1 || h.read("state/autopanel.db") != "1\n1\n" || !strings.Contains(said, "It was not running before, and is not started. To start it: sudo systemctl start") {
		t.Errorf("runs %d, installed %d\n%s", h.running(), h.installed(), said)
	}

	// Nor is it said to be started where nothing was replaced: an upgrade that
	// would go well is ended by a signal, half way or a little before.
	stopped := func(more ...string) (*upgradeHost, string) {
		h := newUpgradeHost(t, "")
		for _, u := range []string{"gate", "core"} {
			h.systemctl("stop", "autopanel-"+u)
		}
		said, _ := h.run(more...)
		return h, said
	}
	whole, _ := stopped()
	n, _ := strconv.Atoi(strings.TrimSpace(whole.read("n")))
	for stop := n / 2; ; stop -= 5 {
		if h, said = stopped("SIGNAL=TERM", "VICTIM=", "STOP="+strconv.Itoa(stop)); strings.Contains(said, "nothing was replaced") || stop < n/4 {
			break
		}
	}
	if h.running() != 0 || h.installed() != 1 || strings.Contains(said, "starting what ran") || !strings.Contains(said, "nothing was replaced. AutoPanel was not running before") {
		t.Errorf("nothing was replaced: runs %d, installed %d\n%s", h.running(), h.installed(), said)
	}
}

// TestAnUpgradeStoppedAnywhereIsTakenUp: at each command of an upgrade that
// goes well and of one that is taken back, the installer is ended as a power
// cut ends it, and by a signal. The host starts again, or does not; then the
// installer is run again. What runs at the end is one version, whole, on the
// store that is its own, and between the two runs nothing runs that should not.
func TestAnUpgradeStoppedAnywhereIsTakenUp(t *testing.T) {
	needBash(t)
	every := 29 // an odd stride; AUTOPANEL_TEST_EVERY_LINE=1 stops at each command, which takes minutes
	if os.Getenv("AUTOPANEL_TEST_EVERY_LINE") != "" {
		every = 1
	}
	for _, breaks := range []string{"", "probation"} {
		count := newUpgradeHost(t, breaks)
		count.run()
		n, _ := strconv.Atoi(strings.TrimSpace(count.read("n")))
		if n < 150 {
			t.Fatalf("only %d commands were counted", n)
		}
		for _, how := range []string{"power", "power, not started since", "signal"} {
			t.Run(fmt.Sprintf("%s/%s", breaks, how), func(t *testing.T) {
				ends := map[int]int{}
				var mu sync.Mutex
				t.Run("at", func(t *testing.T) {
					for stop := 0; stop < n; stop += every {
						t.Run(strconv.Itoa(stop), func(t *testing.T) {
							t.Parallel()
							h := newUpgradeHost(t, breaks)
							signal := []string{"SIGNAL=KILL", "VICTIM=-"}
							if how == "signal" {
								signal = []string{"SIGNAL=TERM", "VICTIM="}
							}
							said, _ := h.run(append(signal, "STOP="+strconv.Itoa(stop))...)
							if how == "power" {
								h.systemctl("boot")
							}
							h.between(said)
							again, _ := h.run("ONLY_RESUME=1")
							v := h.installed()
							h.mustBe(v, said+"\n--- again:\n"+again)
							mu.Lock()
							ends[v]++
							mu.Unlock()
						})
					}
				})
				if ends[1] == 0 || (breaks == "") != (ends[2] > 0) {
					t.Errorf("it ended as version 1 %d times and as version 2 %d times", ends[1], ends[2])
				}
			})
		}
	}
}

// between checks a host whose installer was ended: a core that runs is on a
// store of its own, and is the one the journal lets run.
func (h *upgradeHost) between(said string) {
	h.t.Helper()
	step, _, _ := strings.Cut(strings.TrimPrefix(h.read("state/upgrade.journal"), "step="), "\n")
	db := h.read("state/autopanel.db")
	switch h.running() {
	case 1:
		if strings.Contains(db, "2") || !strings.Contains(" staging restored", " "+step) {
			h.t.Errorf("version 1 runs at step %q on the store %q\n%s", step, db, said)
		}
	case 2:
		if step != "" && step != "standing" {
			h.t.Errorf("version 2 runs at step %q\n%s", step, said)
		}
	}
	if synced := h.read("synced"); step == "standing" && (!strings.Contains(synced, "V=2 ") || !strings.HasSuffix(synced, "2222222")) {
		h.t.Errorf("it stands, and what was installed may not be on the disk\n%s", said)
	}
	if wrong := h.never(); len(wrong) > 0 {
		h.t.Errorf("%v\n%s", wrong, said)
	}
}

// TestAWayBackThatCannotPutSomethingBackStartsNothing: each kept copy missing,
// cut short or altered in turn. Everything stays for another try, and once
// the copy is whole again that try ends it.
func TestAWayBackThatCannotPutSomethingBackStartsNothing(t *testing.T) {
	needBash(t)
	// An upgrade stopped on probation, with all of its copies.
	at := 0
	stopped := func() *upgradeHost {
		t.Helper()
		h := newUpgradeHost(t, "")
		h.run("STOP=" + strconv.Itoa(at))
		h.systemctl("boot")
		return h
	}
	for ; !strings.HasPrefix(stopped().read("state/upgrade.journal"), "step=probation"); at += 25 {
		if at > 2000 {
			t.Fatal("no stop was on probation")
		}
	}
	es, err := os.ReadDir(filepath.Join(stopped().dir, "state/previous"))
	if err != nil || len(es) < 7 {
		t.Fatalf("only %d copies were kept: %v", len(es), err)
	}
	for _, e := range es {
		for how, spoil := range map[string]func(p string, was []byte) error{
			"missing": func(p string, _ []byte) error { return os.Remove(p) },
			"cut":     func(p string, was []byte) error { return os.WriteFile(p, was[:len(was)/2], 0o600) },
			"altered": func(p string, was []byte) error { return os.WriteFile(p, append([]byte("x"), was...), 0o600) },
		} {
			h := stopped()
			p := filepath.Join(h.dir, "state/previous", e.Name())
			was, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if len(was) == 0 && how == "cut" {
				continue
			}
			if err := spoil(p, was); err != nil {
				t.Fatal(err)
			}
			said, ok := h.run()
			if ok || h.running() != 0 || !strings.Contains(said, "not put back:") || !strings.HasPrefix(h.read("state/upgrade.journal"), "step=taking-back") {
				t.Errorf("%s %s: version %d runs\n%s", e.Name(), how, h.running(), said)
			}
			h.systemctl("boot")
			if h.running() != 0 {
				t.Errorf("%s %s: a boot started version %d", e.Name(), how, h.running())
			}
			if err := os.WriteFile(p, was, 0o755); err != nil {
				t.Fatal(err)
			}
			said, _ = h.run()
			h.mustBe(1, said)
		}
	}
}

// TestAUnitThatDoesNotStopIsNotCopiedOver: nothing is put back under it.
func TestAUnitThatDoesNotStopIsNotCopiedOver(t *testing.T) {
	needBash(t)
	h := newUpgradeHost(t, "probation")
	said, ok := h.run("FAIL=stop autopanel-core")
	if ok || h.running() != 1 || !strings.Contains(said, "did not stop") {
		t.Errorf("before anything was replaced: %v, version %d runs\n%s", ok, h.running(), said)
	}
	h.mustBe(1, said)

	said, ok = h.run("FAIL=stop autopanel-probation")
	h.mustBe(1, said) // it had not started
	h = newUpgradeHost(t, "")
	said, ok = h.run("FAIL=stop autopanel-probation")
	if ok || h.running() != 0 || !strings.HasPrefix(h.read("state/upgrade.journal"), "step=standing") {
		t.Errorf("a trial that does not stop: %v\n%s", ok, said)
	}
	said, _ = h.run()
	h.mustBe(2, said)
}

// onPostgres makes the host's store a PostgreSQL one.
func (h *upgradeHost) onPostgres(tools bool) {
	h.write("env", "AUTOPANEL_STORE_ENGINE=postgres\nAUTOPANEL_POSTGRES_DSN=\"postgres://x\"\n", 0o600)
	if tools {
		h.write("tools", "", 0o600)
	}
}

func TestAPostgreSQLStoreIsKeptOrTheUpgradeIsRefused(t *testing.T) {
	needBash(t)
	h := newUpgradeHost(t, "probation")
	h.onPostgres(true)
	said, _ := h.run()
	h.mustBe(1, said)
	h = newUpgradeHost(t, "")
	h.onPostgres(false)
	if said, ok := h.run(); ok || !strings.Contains(said, "Nothing was changed") {
		t.Errorf("with no tools: %v\n%s", ok, said)
	}
	h.mustBe(1, "")
	if said, ok := h.run("KEEP_STORE=0"); !ok {
		t.Errorf("told to go on: %s", said)
	}
	h.mustBe(2, "")
}

// TestAStrandedVersionStaysDown: the store was not kept, the new version
// changed it and failed. The old one is back and is not started, at a boot
// neither, until its store is, or until a later release takes over. A later
// one that fails too leaves it as it was.
func TestAStrandedVersionStaysDown(t *testing.T) {
	needBash(t)
	strand := func() *upgradeHost {
		t.Helper()
		h := newUpgradeHost(t, "probation")
		h.onPostgres(false)
		said, ok := h.run("KEEP_STORE=0")
		if ok || !strings.Contains(said, "is NOT started") {
			t.Fatalf("%v\n%s", ok, said)
		}
		return h
	}
	down := func(h *upgradeHost, when, said string) {
		t.Helper()
		h.systemctl("boot")
		h.systemctl("start", "autopanel-core")
		if h.running() != 0 || h.installed() != 1 || !strings.HasPrefix(h.read("state/upgrade.journal"), "step=stranded\n") {
			t.Errorf("%s: version %d runs, %d is installed, at %q\n%s", when, h.running(), h.installed(), h.read("state/upgrade.journal"), said)
		}
	}
	h := strand()
	down(h, "at first", "")
	said, _ := h.run("KEEP_STORE=0") // the same release again
	down(h, "after a second try", said)
	h.write("tools", "", 0o600)
	said, _ = h.run() // the store is kept this time, as the first try left it
	down(h, "after a try that kept the store", said)
	said, _ = h.run("STOP=250") // cut off
	h.systemctl("boot")
	if h.running() != 0 {
		t.Errorf("version %d runs after a cut\n%s", h.running(), said)
	}
	h.run("ONLY_RESUME=1")
	down(h, "after a try that was cut off", said)

	h.write("new/autopanel", fmt.Sprintf(fakeAutopanel, 2, ""), 0o755) // a release that works
	if said, ok := h.run(); !ok {
		t.Errorf("a later release: %s", said)
	}
	h.mustBe(2, "")

	h = strand()
	h.write("state/autopanel.db", "1\n", 0o600) // from a backup
	said, _ = h.run()
	h.mustBe(1, said)
}

// TestACoreConfiguredElsewhereIsRefused: the store that would be kept has to
// be the one the core opens.
func TestACoreConfiguredElsewhereIsRefused(t *testing.T) {
	needBash(t)
	for name, spoil := range map[string]func(h *upgradeHost){
		"another file": func(h *upgradeHost) { h.write("envfiles", "/etc/other.env (ignore_errors=no)\n", 0o600) },
		"a file more": func(h *upgradeHost) {
			h.write("envfiles", h.dir+"/env (ignore_errors=no)\n/x (ignore_errors=no)\n", 0o600)
		},
		"another state folder": func(h *upgradeHost) {
			h.write("etc/autopanel-core.service.d/moved.conf", "[Service]\nStateDirectory=elsewhere\n", 0o644)
		},
		"a folder over it": func(h *upgradeHost) {
			h.write("etc/autopanel-core.service.d/bind.conf", "[Service]\nBindPaths=/x:/var/lib/autopanel\n", 0o644)
		},
		"another command": func(h *upgradeHost) {
			h.write("etc/autopanel-core.service.d/zzzz.conf", "[Service]\nExecStart="+h.dir+"/bin/autopanel --core --more\n", 0o644)
		},
		"no file":                      func(h *upgradeHost) { h.write("envfiles", "\n", 0o600) },
		"another folder":               func(h *upgradeHost) { h.write("env", "AUTOPANEL_STATE_DIR=/x\n", 0o600) },
		"a file systemd does not read": func(h *upgradeHost) { h.write("env", "unread\n", 0o600) },
		"no store there is":            func(h *upgradeHost) { h.write("env", "AUTOPANEL_STORE_ENGINE=mysql\n", 0o600) },
	} {
		h := newUpgradeHost(t, "")
		spoil(h)
		if said, ok := h.run(); ok || !strings.Contains(said, "nothing was changed") {
			t.Errorf("%s: %v\n%s", name, ok, said)
		}
		h.mustBe(1, name)
	}
}

// probationAt is about where an upgrade is on probation, found once: each look
// for it is a run of its own.
var probationAt atomic.Int64

// onProbation is a host whose upgrade was cut off after everything was kept
// and the new files went in.
func onProbation(t *testing.T, before func(h *upgradeHost)) *upgradeHost {
	t.Helper()
	for at := max(0, int(probationAt.Load())-30); at < 4000; at += 15 {
		h := newUpgradeHost(t, "")
		before(h)
		h.run("STOP=" + strconv.Itoa(at))
		if h.systemctl("boot"); strings.HasPrefix(h.read("state/upgrade.journal"), "step=probation") && h.installed() == 2 {
			probationAt.Store(int64(at))
			return h
		}
	}
	t.Fatal("no stop was on probation")
	return nil
}

// TestTheStoreIsPutBackOverItsOwnAlone: the settings were changed while the
// upgrade lay there. Nothing is written to the store they name now, and once
// they name the kept one again the upgrade is taken back.
func TestTheStoreIsPutBackOverItsOwnAlone(t *testing.T) {
	needBash(t)
	h := onProbation(t, func(h *upgradeHost) { h.onPostgres(true); h.write("storeid", "postgres:1:2:3\n", 0o600) })
	h.write("storeid", "postgres:1:9:3\n", 0o600)
	h.write("state/autopanel.db", "another's\n", 0o600)
	said, ok := h.run()
	if ok || h.running() != 0 || h.read("state/autopanel.db") != "another's\n" || !strings.Contains(said, "names another store") {
		t.Errorf("version %d runs, the other store is %q\n%s", h.running(), h.read("state/autopanel.db"), said)
	}
	h.write("storeid", "postgres:1:2:3\n", 0o600)
	said, _ = h.run()
	h.mustBe(1, said)
}

// TestAStoreThatIsTwoIsNotKept: which store it is was asked of one server, and
// the dump came from another. That is said before anything is replaced, and the
// version that ran runs again.
func TestAStoreThatIsTwoIsNotKept(t *testing.T) {
	needBash(t)
	h := newUpgradeHost(t, "")
	h.onPostgres(true)
	h.write("storeid", "postgres:1:2:3\n", 0o600)
	h.write("keptid", "postgres:9:2:3\n", 0o600)
	said, ok := h.run()
	if ok || !strings.Contains(said, "two different PostgreSQL stores") {
		t.Errorf("an upgrade with two stores went on: %v\n%s", ok, said)
	}
	h.mustBe(1, said)
	h.write("keptid", "", 0o600) // a dump that does not say
	if said, ok = h.run(); ok || !strings.Contains(said, "does not say which store") {
		t.Errorf("an upgrade with a dump of no store went on: %v\n%s", ok, said)
	}
	h.mustBe(1, said)
	if err := os.Remove(filepath.Join(h.dir, "keptid")); err != nil {
		t.Fatal(err)
	}
	if said, ok = h.run(); !ok {
		t.Errorf("with one store: %s", said)
	}
	h.mustBe(2, said)
}

// TestUnitsThatCannotBeKeptDownAreNotUpgraded: a drop-in of the host's clears
// the units' conditions, for one unit or for all, or systemd can't be asked.
func TestUnitsThatCannotBeKeptDownAreNotUpgraded(t *testing.T) {
	needBash(t)
	reset := "[Unit]\nConditionPathExists=\n"
	for name, spoil := range map[string]func(h *upgradeHost){
		"the core's":      func(h *upgradeHost) { h.write("etc/autopanel-core.service.d/zz.conf", reset, 0o644) },
		"the mail page's": func(h *upgradeHost) { h.write("etc/autopanel-mail.service.d/zz.conf", reset, 0o644) },
		"every service's": func(h *upgradeHost) { h.write("every/zz.conf", reset, 0o644) },
		"no answer":       func(h *upgradeHost) { h.write("nobus", "", 0o644) },
	} {
		h := newUpgradeHost(t, "")
		spoil(h)
		said, ok := h.run()
		if ok || !strings.Contains(said, "Nothing was changed") {
			t.Errorf("%s: %v\n%s", name, ok, said)
		}
		h.mustBe(1, said)
		if left, _ := filepath.Glob(filepath.Join(h.dir, "etc/*/fence.conf")); len(left) != 0 {
			t.Errorf("%s: %v is left", name, left)
		}
	}
	// It came while the upgrade lay there: nothing is put back under units that could start.
	h := onProbation(t, func(*upgradeHost) {})
	h.write("etc/autopanel-core.service.d/zz.conf", reset, 0o644)
	said, ok := h.run()
	if ok || h.installed() != 2 || !strings.Contains(said, "nothing was put back") {
		t.Errorf("a way back without a fence: %v, version %d\n%s", ok, h.installed(), said)
	}
	if err := os.Remove(filepath.Join(h.dir, "etc/autopanel-core.service.d/zz.conf")); err != nil {
		t.Fatal(err)
	}
	said, _ = h.run()
	h.mustBe(1, said)
}

// TestAUnitThatIsNotThereYetIsNoReasonToRefuse: version 1 has neither the
// drive's unit nor the mail page's, and a way back that was cut off after it
// removed them is taken up again.
func TestAUnitThatIsNotThereYetIsNoReasonToRefuse(t *testing.T) {
	needBash(t)
	h := onProbation(t, func(*upgradeHost) {})
	for _, u := range []string{"mail", "drive"} {
		if err := os.Remove(filepath.Join(h.dir, "etc/autopanel-"+u+".service")); err != nil {
			t.Fatal(err)
		}
	}
	said, _ := h.run("ONLY_RESUME=1")
	h.mustBe(1, said)
	if left, _ := filepath.Glob(filepath.Join(h.dir, "run/*.service")); len(left) != 0 {
		t.Errorf("%v is left", left)
	}
}

// TestWhatLiesBesideTheStoreStaysAsItIs: an administrator's own copies have
// names like the store's. None is kept, put back or removed, either way.
func TestWhatLiesBesideTheStoreStaysAsItIs(t *testing.T) {
	needBash(t)
	for breaks, want := range map[string]int{"": 2, "probation": 1} {
		h := newUpgradeHost(t, breaks)
		own := []string{"state/autopanel.db copy", "state/autopanel.db.bak", "state/autopanel.db-before"}
		for _, name := range own {
			h.write(name, "mine", 0o600)
		}
		said, _ := h.run()
		h.mustBe(want, said)
		for _, name := range own {
			if h.read(name) != "mine" {
				t.Errorf("%q: %s is %q", breaks, name, h.read(name))
			}
		}
	}
}

// TestAJournalThatSaysNothingLeavesAllAsItIs: one that is gone, empty, cut
// short or not to be read says nothing of what was decided. The fence and the
// copies stay, and with the journal whole again the upgrade is taken up.
func TestAJournalThatSaysNothingLeavesAllAsItIs(t *testing.T) {
	needBash(t)
	for name, spoil := range map[string]func(was string) string{
		"empty":              func(string) string { return "" },
		"without its step":   func(was string) string { _, rest, _ := strings.Cut(was, "\n"); return rest },
		"a step of nobody's": func(string) string { return "x\nend\n" },
		"cut short":          func(was string) string { return was[:len(was)/2] },
		"without its end":    func(was string) string { return strings.TrimSuffix(was, "end\n") },
		"without its copies": func(was string) string {
			return strings.Join(slices.DeleteFunc(strings.Split(was, "\n"), func(l string) bool { return strings.HasPrefix(l, "kept=") }), "\n")
		},
		"gone":     nil,
		"a folder": nil,
	} {
		h := onProbation(t, func(*upgradeHost) {})
		p, was := filepath.Join(h.dir, "state/upgrade.journal"), h.read("state/upgrade.journal")
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		switch {
		case spoil != nil:
			h.write("state/upgrade.journal", spoil(was), 0o600)
		case name == "a folder":
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		said, ok := h.run()
		h.systemctl("boot")
		if ok || h.running() != 0 || h.installed() != 2 || !strings.Contains(said, "Nothing was changed and nothing started") {
			t.Errorf("%s: %v, version %d runs, %d is installed\n%s", name, ok, h.running(), h.installed(), said)
		}
		for _, kept := range []string{"state/upgrade.fence", "state/previous/autopanel.db", "bin/autopanel.upgrade"} {
			if _, err := os.Stat(filepath.Join(h.dir, kept)); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
		h.write("state/upgrade.journal", was, 0o600)
		said, _ = h.run()
		h.mustBe(1, said)
	}
}

// TestTheTrialRunsTheNewCoreAndNothingElse: nothing of the core's drop-ins but
// its environment is in the trial, whatever they say and are called. What the
// host adds to every service is added to the trial too, and then the upgrade
// is refused before anything is stopped.
func TestTheTrialRunsTheNewCoreAndNothingElse(t *testing.T) {
	needBash(t)
	h := newUpgradeHost(t, "")
	command := "[Service]\nExecStart=\nExecStart=" + h.dir + "/bin/autopanel --core\nRestart=always\n"
	h.write("etc/autopanel-core.service.d/zzzz-mine.conf", command+"ExecStartPre=/bin/tell-someone\nOnFailure=tell.service\nEnvironment=HTTPS_PROXY=http://p\n", 0o644)
	said, ok := h.run()
	if !ok {
		t.Errorf("drop-ins of the core's: %s", said)
	}
	h.mustBe(2, said)
	if ran := h.read("hooks"); strings.Contains(ran, "probation") || !strings.Contains(ran, "core") {
		t.Errorf("the hooks ran for %q; want the core's own start alone", ran)
	}

	// What the host gives every service, the core and the trial both get: the
	// new version is tried as it will run. So is what a new release gives it.
	h = newUpgradeHost(t, "")
	h.write("every/zzzz-all.conf", "[Service]\nEnvironment=MORE=1\n", 0o644)
	h.write("etc/autopanel-core.service.d/zzzzz.conf", "[Service]\nEnvironment=MINE=1\n", 0o644)
	h.write("new/autopanel-core.service", "2\nEnvironment=GOMEMLIMIT=60MiB\n", 0o644)
	if said, ok := h.run(); !ok || h.running() != 2 {
		t.Errorf("an environment for every service, and a new one of the release's: %v, version %d runs\n%s", ok, h.running(), said)
	}
	if ran := h.read("tried-with"); ran != "GOMEMLIMIT=60MiB MORE=1 MINE=1\n" {
		t.Errorf("the new version was tried with %q", ran)
	}

	for name, what := range map[string]string{
		"a command":              "[Service]\nExecStart=" + h.dir + "/bin/autopanel --core\n",
		"a hook":                 "[Service]\nExecStartPre=/bin/tell-someone\n",
		"on a failure":           "[Unit]\nOnFailure=tell.service\n",
		"a service":              "[Unit]\nWants=network-online.target other.service\n",
		"a restart":              "[Service]\nRestart=always\n",
		"a bind mount":           "[Service]\nBindPaths=/x:/var/lib/autopanel\n",
		"an action on failure":   "[Unit]\nFailureAction=reboot\n",
		"an action at its limit": "[Unit]\nStartLimitAction=reboot\n",
		"a session":              "[Service]\nPAMName=login\n",
		"another user":           "[Service]\nDynamicUser=yes\n",
		"another state":          "[Service]\nStateDirectory=elsewhere\n",
	} {
		h := newUpgradeHost(t, "")
		h.write("every/zzzz-all.conf", what, 0o644)
		said, ok := h.run()
		if ok || !strings.Contains(strings.ToLower(said), "nothing was changed") {
			t.Errorf("%s for every service: %v\n%s", name, ok, said)
		}
		h.mustBe(1, said)
		if ran := h.read("hooks"); strings.Contains(ran, "probation") {
			t.Errorf("%s: a hook ran for the trial", name)
		}
	}
}

func needBash(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash to stop the script with")
	}
}
