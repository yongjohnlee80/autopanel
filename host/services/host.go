// Package services is the machine side of core/services: it makes a stack's
// user and directory, stages and commits its definition, writes its unit
// files, and asks that user's systemd and Podman to run them. Every command it
// runs is one of internal/hostcmd's tools, with arguments built from names and
// references the module has validated.
package services

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/budget"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
)

// Host runs stacks on this machine. It must run as root.
type Host struct {
	// root holds one directory per stack, each the home of that stack's user:
	// /var/lib/autopanel-services.
	root string
	// defs holds one folder per stack's definition, written by the
	// administrator: /etc/autopanel/stacks.
	defs string
	// subuid and subgid are the host's tables of subordinate ids.
	subuid, subgid string
	// runtime holds each user's runtime directory, by its number, and proc
	// the host's processes: /run/user and /proc.
	runtime, proc string
	// stopAt, in a test, plays the core stopping in an adoption: Adopt returns
	// after the step named ("recorded", "built", "aside"), leaving everything
	// as it is then. Adopt undoes nothing itself, so that is what a core that
	// stopped there leaves.
	stopAt string
}

// New is the host whose stacks live under root and are defined under defs.
func New(root, defs string) *Host {
	return &Host{root: root, defs: defs, subuid: "/etc/subuid", subgid: "/etc/subgid", runtime: "/run/user", proc: "/proc"}
}

// Podman is the host's Podman version.
func (h *Host) Podman(ctx context.Context) (major, minor int, err error) {
	out, err := hostcmd.Run(ctx, hostcmd.Podman, "--version")
	if errors.Is(err, hostcmd.ErrNoTool) {
		return 0, 0, services.ErrNoPodman
	}
	if err != nil {
		return 0, 0, err
	}
	major, minor, ok := parseVersion(string(out))
	if !ok {
		return 0, 0, fmt.Errorf("services: podman --version said %q", firstLine(string(out)))
	}
	return major, minor, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

// parseVersion reads "podman version 5.4.2".
func parseVersion(out string) (major, minor int, ok bool) {
	f := strings.Fields(firstLine(out))
	if len(f) == 0 {
		return 0, 0, false
	}
	parts := strings.Split(f[len(f)-1], ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	return major, minor, err1 == nil && err2 == nil
}

func (h *Host) home(name string) string { return filepath.Join(h.root, name) }

// StackDir is where a stack's definition and data live inside its home, under
// the stacks' root: its compose file's folder, as the containers see it.
func StackDir(root, name string) string { return filepath.Join(root, name, "stack") }

// staging is where a stack's definition is copied for a review and an apply:
// root's alone, outside the stack user's home, so that user cannot change a
// file after its hash was taken.
func (h *Host) staging(name string) string { return filepath.Join(h.root, ".staging", name) }

// ids are a user's numbers; ok is false for a user the host does not have.
func ids(name string) (uid, gid int, ok bool, err error) {
	u, err := user.Lookup(name)
	var unknown user.UnknownUserError
	if errors.As(err, &unknown) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return 0, 0, false, fmt.Errorf("services: user %s has no numeric ids", name)
	}
	return uid, gid, true, nil
}

// userSystemctl runs systemctl against a user's own systemd, as that user:
// runuser, with the user's runtime directory named, so systemctl finds the
// manager's private socket. systemctl's own way from root (-M <user>@) needs
// the user's D-Bus session bus, which a server need not have.
func userSystemctl(ctx context.Context, usr string, uid int, args ...string) ([]byte, error) {
	run := []string{"-u", usr, "--", "/usr/bin/env", "XDG_RUNTIME_DIR=/run/user/" + strconv.Itoa(uid), "/usr/bin/systemctl", "--user"}
	return hostcmd.Run(ctx, hostcmd.Runuser, append(run, args...)...)
}

// userPodman runs Podman as a user, in that user's home: its storage and its
// containers are the user's own.
func (h *Host) userPodman(ctx context.Context, name string, args ...string) ([]byte, error) {
	usr := services.UserOf(name)
	uid, _, ok, err := ids(usr)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("services: %s has no user %s", name, usr)
	}
	if err := h.namespace(ctx, name, uid); err != nil {
		return nil, err
	}
	run := []string{"-u", usr, "--", "/usr/bin/env", "-C", h.home(name), "XDG_RUNTIME_DIR=/run/user/" + strconv.Itoa(uid),
		"HOME=" + h.home(name), "/usr/bin/podman"}
	return hostcmd.Run(ctx, hostcmd.Runuser, append(run, args...)...)
}

// namespace has the user's Podman namespace made when it is missing. A
// user's Podman keeps one process alive that holds the user namespace every
// later command joins. Making that namespace takes newuidmap, which is
// set-uid, and the core runs with no new privileges: a command the core
// starts itself can join a namespace and cannot make one. After a boot
// nothing has made it for a user that runs no container (the site's builder
// runs none between builds), so the user's own systemd makes it here. It
// outlives the unit that made it: Podman moves it to a scope of its own.
//
// Decision: docs/decisions/services.md#each-stack-is-its-own-user-under-rootless-podman
func (h *Host) namespace(ctx context.Context, name string, uid int) error {
	if namespaceUp(filepath.Join(h.runtime, strconv.Itoa(uid)), h.proc, uid) {
		return nil
	}
	_, err := h.Transient(ctx, name, budget.Namespace.Props(), "/usr/bin/podman", "unshare", "/usr/bin/true")
	return err
}

// namespaceUp reports whether the Podman of the user uid has its namespace:
// the process its runtime directory names as holding it is alive and is that
// user's. A file left by a process that is gone, or a number another user's
// process has since taken, is no namespace.
func namespaceUp(runtime, proc string, uid int) bool {
	b, ok := readOwn(runtime, pidFileMax, "libpod", "tmp", "pause.pid")
	if !ok {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return false
	}
	fi, err := os.Stat(filepath.Join(proc, strconv.Itoa(pid)))
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == uid
}

// pidFileMax is more than the digits of any process number and a newline: a
// longer file is not one Podman wrote.
const pidFileMax = 32

// readOwn reads the small file that names lead to below dir, a directory whose
// user may write everything in it while this process is root. So it follows
// no link on the way, waits for nothing it opens, takes a regular file only
// (by what it opened, not by a look before), and reads no more than limit
// bytes. A link to a device, a FIFO, a directory or a huge file in the
// file's place is no file: it costs the core neither memory nor time.
func readOwn(dir string, limit int, names ...string) ([]byte, bool) {
	const open = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Open(dir, open|syscall.O_DIRECTORY, 0)
	for i := 0; err == nil && i < len(names); i++ {
		how := open | syscall.O_DIRECTORY
		if i == len(names)-1 {
			how = open | syscall.O_NONBLOCK | syscall.O_NOCTTY
		}
		parent := fd
		fd, err = syscall.Openat(parent, names[i], how, 0)
		syscall.Close(parent)
	}
	if err != nil {
		return nil, false
	}
	f := os.NewFile(uintptr(fd), names[len(names)-1])
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	return b, err == nil && len(b) <= limit
}

// EnsureUser makes the stack's user (with its sub-id ranges and a systemd of
// its own that runs without a login) and its directory.
func (h *Host) EnsureUser(ctx context.Context, name string) error {
	usr, home := services.UserOf(name), h.home(name)
	// The services' directory lets each user reach its own, and list nothing.
	if err := os.MkdirAll(h.root, 0o711); err != nil {
		return err
	}
	if err := os.Chmod(h.root, 0o711); err != nil {
		return err
	}
	uid, _, ok, err := ids(usr)
	if err != nil {
		return err
	}
	if !ok {
		if _, err := hostcmd.Run(ctx, hostcmd.Useradd, "--system", "--create-home", "--home-dir", home, "--shell", "/usr/sbin/nologin", usr); err != nil {
			return err
		}
		if uid, _, ok, err = ids(usr); err != nil || !ok {
			return fmt.Errorf("services: user %s was not made: %v", usr, err)
		}
	}
	if err := os.Chmod(home, 0o700); err != nil {
		return err
	}
	if err := h.subIDs(ctx, usr); err != nil {
		return err
	}
	return linger(ctx, usr, uid)
}

// stackUser is the stack's user, with its numbers.
func stackUser(name string) (usr string, uid, gid int, err error) {
	usr = services.UserOf(name)
	uid, gid, ok, err := ids(usr)
	if err == nil && !ok {
		err = fmt.Errorf("services: %s has no user %s", name, usr)
	}
	return usr, uid, gid, err
}

// Install writes the unit files and has the user's systemd read them.
func (h *Host) Install(ctx context.Context, u services.Unit) error {
	usr, uid, gid, err := stackUser(u.Name)
	if err != nil {
		return err
	}
	if err := writeFiles(h.home(u.Name), uid, gid, u.Files); err != nil {
		return err
	}
	_, err = userSystemctl(ctx, usr, uid, "daemon-reload")
	return err
}

// DeleteUnits removes unit files and has the user's systemd forget them. A
// file that is gone already is no error.
func (h *Host) DeleteUnits(ctx context.Context, name string, paths []string) error {
	usr, uid, _, err := stackUser(name)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(h.home(name))
	if err != nil {
		return err
	}
	defer root.Close()
	for _, p := range paths {
		c := path.Clean(p)
		if !strings.HasPrefix(c, ".config/containers/systemd/") {
			return fmt.Errorf("services: %q is not a unit file", p)
		}
		if err := root.Remove(c); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_, err = userSystemctl(ctx, usr, uid, "daemon-reload")
	return err
}

var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// pullTime bounds one pull: an image is hundreds of megabytes.
const pullTime = 10 * time.Minute

// HasImage reports whether the stack's user holds the image ref.
func (h *Host) HasImage(ctx context.Context, name, ref string) (bool, error) {
	_, err := h.userPodman(ctx, name, "image", "exists", ref)
	if code, ok := hostcmd.ExitCode(err); ok && code == 1 {
		return false, nil
	}
	return err == nil, err
}

// pull runs "podman pull" as a transient unit of the stack user's own systemd,
// and waits for it. Run as the core's own child it would count against the
// core's memory limit; the unit has one of its own.
func (h *Host) pull(ctx context.Context, name, ref string, c *services.Credential) error {
	props := budget.Pull.Props()
	if c == nil {
		_, err := h.Transient(ctx, name, props, "/usr/bin/podman", "pull", "--quiet", ref)
		return err
	}
	file, err := h.authFile(name, ref, *c)
	if err != nil {
		return fmt.Errorf("services: handing Podman the credential of %s: %w", firstLine(ref), err)
	}
	defer os.Remove(file)
	// The unit takes the file away as it ends, also when the core is not there
	// any more to do it.
	_, err = h.Transient(ctx, name, append(props, "ExecStopPost=/usr/bin/rm -f "+file), "/usr/bin/podman", "pull", "--quiet", "--authfile", file, ref)
	return err
}

// authFile writes one registry's credential as Podman reads one, for the
// stack's user alone, in its runtime directory: memory, never the disk. The
// name is new and random, and the file is made where nothing is, so what the
// user puts there is not followed.
func (h *Host) authFile(name, ref string, c services.Credential) (string, error) {
	_, uid, gid, err := stackUser(name)
	if err != nil {
		return "", err
	}
	registry, _, _ := strings.Cut(ref, "/")
	return writeAuthFile(h.runtimeDir(uid), uid, gid, registry, c)
}

func writeAuthFile(dir string, uid, gid int, registry string, c services.Credential) (string, error) {
	b, err := authJSON(registry, c)
	if err != nil {
		return "", err
	}
	defer clear(b)
	var r [12]byte
	if _, err := rand.Read(r[:]); err != nil {
		return "", err
	}
	dropAuthFiles(dir) // one a core left that stopped before the pull's unit was there
	file := filepath.Join(dir, authPrefix+hex.EncodeToString(r[:])+".json")
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.Write(b)
	if err == nil && os.Geteuid() == 0 {
		err = f.Chown(uid, gid)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(file)
		return "", err
	}
	return file, nil
}

func (h *Host) runtimeDir(uid int) string { return "/run/user/" + strconv.Itoa(uid) }

const authPrefix = "autopanel-pull-"

// dropAuthFiles removes the credentials' files in dir that are older than a pull
// may take. A younger one can be another pull's of the same stack: keeping what
// a deploy applied can pull while the next change does.
func dropAuthFiles(dir string) {
	old, _ := filepath.Glob(filepath.Join(dir, authPrefix+"*.json"))
	for _, f := range old {
		if fi, err := os.Lstat(f); err == nil && time.Since(fi.ModTime()) > pullTime {
			_ = os.Remove(f)
		}
	}
}

func authJSON(registry string, c services.Credential) ([]byte, error) {
	type auth struct {
		Auth string `json:"auth"`
	}
	return json.Marshal(map[string]map[string]auth{"auths": {registry: {base64.StdEncoding.EncodeToString([]byte(c.User + ":" + c.Secret))}}})
}

// Transient runs argv as a transient unit of the stack user's own systemd and
// waits for it, answering what it printed. The unit is collected when it
// ends, its control group killed with it, so nothing it started outlives it.
// props are the unit's properties (systemd-run -p), such as MemoryMax. One that
// was ended for memory is ErrMemory: the command itself had no time to say so.
func (h *Host) Transient(ctx context.Context, name string, props []string, argv ...string) ([]byte, error) {
	usr, uid, _, err := stackUser(name)
	if err != nil {
		return nil, err
	}
	home := h.home(name)
	args := []string{"-u", usr, "--", "/usr/bin/env", "-C", home,
		"XDG_RUNTIME_DIR=/run/user/" + strconv.Itoa(uid), "HOME=" + home,
		"/usr/bin/systemd-run", "--user", "--wait", "--collect", "--pipe", "--working-directory=" + home,
		"--setenv=HOME=" + home}
	for _, p := range props {
		args = append(args, "-p", p)
	}
	out, err := hostcmd.Run(ctx, hostcmd.Runuser, append(append(args, "--"), argv...)...)
	return out, transientError(err, props)
}

// ErrMemory is a command that was ended because it needed more memory than it
// may use.
var ErrMemory = errors.New("services: it needed more memory than it may use, and was ended")

// transientError is a transient unit's error in words of its command. systemd
// says why the unit ended and tells its own story around it: the reason is
// taken from there, and the rest is left out.
func transientError(err error, props []string) error {
	var f *hostcmd.Failure
	if !errors.As(err, &f) {
		return err
	}
	var said []string
	memory := false
	for _, l := range strings.Split(f.Said, "\n") {
		memory = memory || l == "Finished with result: oom-kill"
		if !slices.ContainsFunc(unitLines, func(p string) bool { return strings.HasPrefix(l, p) }) {
			said = append(said, l)
		}
	}
	if memory {
		limit := ""
		for _, p := range props {
			if v, ok := strings.CutPrefix(p, "MemoryMax="); ok {
				limit = " (" + v + ")"
			}
		}
		return fmt.Errorf("%w%s", ErrMemory, limit)
	}
	return &hostcmd.Failure{Tool: f.Tool, Err: f.Err, Said: strings.TrimSpace(strings.Join(said, "\n"))}
}

// unitLines are how the lines begin that systemd-run writes around a command.
var unitLines = []string{"Running as unit: ", "Finished with result: ", "Main processes terminated with: ", "Service runtime: ", "CPU time consumed: ", "Memory peak: ", "Memory swap peak: ", "IP traffic ", "IO bytes "}

// Pull pulls ref as the stack's user, with the credential its registry asks
// for unless that is nil, and answers the digest it resolved.
func (h *Host) Pull(ctx context.Context, name, ref string, c *services.Credential) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, pullTime)
	defer cancel()
	if err := h.pull(ctx, name, ref, c); err != nil {
		return "", err
	}
	out, err := h.userPodman(ctx, name, "image", "inspect", "--format", "{{.Digest}}", ref)
	if err != nil {
		return "", err
	}
	d := strings.TrimSpace(string(out))
	if !digestRE.MatchString(d) {
		return "", fmt.Errorf("services: the image %s has no digest", firstLine(ref))
	}
	return d, nil
}

// linger has usr's systemd run without a login, now and after a boot, and
// waits for it. It is safe to run again.
func linger(ctx context.Context, usr string, uid int) error {
	if _, err := hostcmd.Run(ctx, hostcmd.Loginctl, "enable-linger", usr); err != nil {
		return err
	}
	if err := waitFor(ctx, 30*time.Second, func() bool {
		_, err := hostcmd.Run(ctx, hostcmd.Systemctl, "is-active", "--quiet", "user@"+strconv.Itoa(uid)+".service")
		return err == nil
	}); err != nil {
		return fmt.Errorf("services: the systemd of user %s did not start: %w", usr, err)
	}
	return nil
}

// waitFor polls ok until it holds, ctx ends or the time is up.
func waitFor(ctx context.Context, d time.Duration, ok func() bool) error {
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			return errors.New("timed out")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return nil
}

// subIDs gives usr a range of subordinate user and group ids, which rootless
// Podman maps a container's users onto. useradd gives a system user none.
func (h *Host) subIDs(ctx context.Context, usr string) error {
	uids, err := os.ReadFile(h.subuid)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	gids, err := os.ReadFile(h.subgid)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	start, has := nextSubID(usr, string(uids), string(gids))
	if has {
		return nil
	}
	r := strconv.Itoa(start) + "-" + strconv.Itoa(start+subIDCount-1)
	_, err = hostcmd.Run(ctx, hostcmd.Usermod, "--add-subuids", r, "--add-subgids", r, usr)
	return err
}

const (
	subIDCount = 65536
	subIDFirst = 100000
)

// nextSubID reads the sub-id tables ("name:start:count" lines): has says usr
// is in both already; start is the first id above every range in either.
func nextSubID(usr string, tables ...string) (start int, has bool) {
	start, has = subIDFirst, true
	for _, table := range tables {
		found := false
		for _, line := range strings.Split(table, "\n") {
			f := strings.Split(strings.TrimSpace(line), ":")
			if len(f) != 3 {
				continue
			}
			first, err1 := strconv.Atoi(f[1])
			count, err2 := strconv.Atoi(f[2])
			if err1 != nil || err2 != nil {
				continue
			}
			if f[0] == usr {
				found = true
			}
			if end := first + count; end > start {
				start = end
			}
		}
		has = has && found
	}
	return start, has
}

// writeFiles writes files under home as the service's user's. home is opened
// as a root no path can leave: the directory is the service's own, so a link
// planted in it must not send a write by root elsewhere.
func writeFiles(home string, uid, gid int, files []services.File) error {
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range files {
		name := path.Clean(f.Path)
		if name == "." || path.IsAbs(name) || strings.HasPrefix(name, "../") {
			return fmt.Errorf("services: %q is not a path inside the service's directory", f.Path)
		}
		// Each directory on the way, made 0700 and the user's.
		dir := ""
		for _, part := range strings.Split(path.Dir(name), "/") {
			if part == "." {
				continue
			}
			dir = path.Join(dir, part)
			if err := root.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			if err := root.Lchown(dir, uid, gid); err != nil {
				return err
			}
		}
		// Written beside its place, then moved into it: the unit never reads
		// half a file.
		tmp := name + ".autopanel-new"
		_ = root.Remove(tmp)
		w, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = w.Write(f.Body)
		if err == nil {
			err = w.Chown(uid, gid)
		}
		if err == nil {
			err = w.Chmod(f.Mode.Perm())
		}
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = root.Rename(tmp, name)
		}
		if err != nil {
			_ = root.Remove(tmp)
			return err
		}
	}
	return nil
}

// Start asks for the units to start and does not wait for them. Running says
// how it went.
func (h *Host) Start(ctx context.Context, name string, units []string) error {
	return h.up(ctx, name, "start", units)
}

// up starts or restarts units, with the user's systemd brought up first: the
// uninstaller's --apply stops it, and a reinstall starts from there.
func (h *Host) up(ctx context.Context, name, verb string, units []string) error {
	if len(units) == 0 {
		return nil
	}
	usr, uid, _, err := stackUser(name)
	if err != nil {
		return err
	}
	if err := linger(ctx, usr, uid); err != nil {
		return err
	}
	if verb == "restart" {
		// One that systemd gave up on is not started again until this is
		// forgotten. A unit that did not fail has nothing to forget.
		_, _ = userSystemctl(ctx, usr, uid, append([]string{"reset-failed"}, units...)...)
	}
	_, err = userSystemctl(ctx, usr, uid, append([]string{"--no-block", verb}, units...)...)
	return err
}

// Restart is Start for units that may be running.
func (h *Host) Restart(ctx context.Context, name string, units []string) error {
	return h.up(ctx, name, "restart", units)
}

// notLoaded is systemctl's exit code for a unit it does not have.
const notLoaded = 5

// Stop stops the units, and waits for them. A stack with no user has nothing
// to stop, and a unit systemd does not have is stopped already: an apply that
// failed before it wrote a unit leaves that unit's name on record.
func (h *Host) Stop(ctx context.Context, name string, units []string) error {
	usr := services.UserOf(name)
	uid, _, ok, err := ids(usr)
	if err != nil || !ok || len(units) == 0 {
		return err
	}
	_, err = userSystemctl(ctx, usr, uid, append([]string{"stop"}, units...)...)
	if code, ok := hostcmd.ExitCode(err); !ok || code != notLoaded {
		return err
	}
	// One of them is not loaded, and systemctl stopped none: each on its own.
	for _, u := range units {
		_, err := userSystemctl(ctx, usr, uid, "stop", u)
		if code, ok := hostcmd.ExitCode(err); err != nil && (!ok || code != notLoaded) {
			return err
		}
	}
	return nil
}

// Uninstall ends the user's systemd, and every unit with it, and deletes the user.
// With purge the directory goes too; without, it is kept as root's, under a
// name no later service takes. Every step tolerates the one before having
// already happened: an uninstall that was interrupted is run again.
func (h *Host) Uninstall(ctx context.Context, name string, purge bool) error {
	usr, home := services.UserOf(name), h.home(name)
	uid, _, ok, err := ids(usr)
	if err != nil {
		return err
	}
	if ok {
		_, _ = hostcmd.Run(ctx, hostcmd.Loginctl, "disable-linger", usr)
		_, _ = hostcmd.Run(ctx, hostcmd.Loginctl, "terminate-user", usr)
		_ = waitFor(ctx, 20*time.Second, func() bool {
			_, err := hostcmd.Run(ctx, hostcmd.Systemctl, "is-active", "--quiet", "user@"+strconv.Itoa(uid)+".service")
			return err != nil
		})
		// A process of the user's started outside its systemd (by an
		// administrator, with runuser) is not ended with it. None may outlive
		// the user: it would hold its ports under a number that is nobody's.
		// pkill exits 1 when there is none.
		_, _ = hostcmd.Run(ctx, hostcmd.Pkill, "-KILL", "-U", strconv.Itoa(uid))
		if _, err := hostcmd.Run(ctx, hostcmd.Userdel, usr); err != nil {
			// A process of the user's that outlived its systemd: userdel's
			// --force deletes the user regardless.
			if _, err := hostcmd.Run(ctx, hostcmd.Userdel, "--force", usr); err != nil {
				return err
			}
		}
	}
	if err := os.RemoveAll(h.staging(name)); err != nil {
		return err
	}
	if _, err := os.Lstat(home); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if purge {
		return os.RemoveAll(home)
	}
	// Kept, but root's and closed: the deleted user's number may be given to
	// another user later.
	if err := os.Lchown(home, 0, 0); err != nil {
		return err
	}
	if err := os.Chmod(home, 0o700); err != nil {
		return err
	}
	// What is kept is the service's own: its configuration and its data.
	// Podman's store is the image, pulled again by the next deploy, and is
	// hundreds of megabytes.
	for _, podmans := range []string{".local/share/containers", ".cache"} {
		if err := os.RemoveAll(filepath.Join(home, podmans)); err != nil {
			return err
		}
	}
	return os.Rename(home, home+".removed-"+strconv.FormatInt(time.Now().Unix(), 10))
}

// Running is each unit's state as the user's systemd reports it, by unit.
func (h *Host) Running(ctx context.Context, name string, units []string) (map[string]services.Running, error) {
	usr := services.UserOf(name)
	uid, _, ok, err := ids(usr)
	if err != nil {
		return nil, err
	}
	out := map[string]services.Running{}
	if !ok {
		for _, u := range units {
			out[u] = services.Running{Active: "absent"}
		}
		return out, nil
	}
	if len(units) == 0 {
		return out, nil
	}
	args := append([]string{"show", "--timestamp=unix", "-p", "Id,ActiveState,SubState,MemoryCurrent,NRestarts,ActiveEnterTimestamp,CPUUsageNSec,InvocationID,Job"}, units...)
	text, err := userSystemctl(ctx, usr, uid, args...)
	if err != nil {
		return nil, err
	}
	return parseShow(string(text)), nil
}

// parseShow reads systemctl show's blocks of "Key=value" lines, one block per
// unit, by each block's Id. A property a unit has no value for is "[not set]"
// or empty, and reads as zero.
func parseShow(out string) map[string]services.Running {
	units := map[string]services.Running{}
	for _, block := range strings.Split(out, "\n\n") {
		var r services.Running
		id := ""
		for _, line := range strings.Split(block, "\n") {
			k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
			switch k {
			case "Id":
				id = v
			case "ActiveState":
				r.Active = v
			case "SubState":
				r.Sub = v
			case "MemoryCurrent":
				r.MemoryBytes, _ = strconv.ParseUint(v, 10, 64)
			case "InvocationID":
				r.Invocation = v
			case "Job": // the job's number, and nothing or 0 with none
				r.Queued = v != "" && v != "0"
			case "NRestarts":
				r.Restarts, _ = strconv.Atoi(v)
			case "ActiveEnterTimestamp":
				r.Since, _ = strconv.ParseInt(strings.TrimPrefix(v, "@"), 10, 64)
			case "CPUUsageNSec":
				r.CPUNanos, _ = strconv.ParseUint(v, 10, 64)
			}
		}
		if id != "" {
			units[id] = r
		}
	}
	return units
}

// Health is each container's health, by its name, as Podman's listing says it
// in a status such as "Up 2 minutes (healthy)".
func (h *Host) Health(ctx context.Context, name string) (map[string]string, error) {
	if _, _, ok, err := ids(services.UserOf(name)); err != nil || !ok {
		return map[string]string{}, err
	}
	out, err := h.userPodman(ctx, name, "ps", "--all", "--format", "{{.Names}}\t{{.Status}}")
	if err != nil {
		return nil, err
	}
	return parseHealth(string(out)), nil
}

func parseHealth(out string) map[string]string {
	health := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		n, status, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		for _, word := range []string{"healthy", "unhealthy", "starting"} {
			if strings.HasSuffix(strings.TrimSpace(status), "("+word+")") {
				health[n] = word
			}
		}
	}
	return health
}

// Logs are the newest journal lines of the stack's user, or of one of its
// containers: nothing of another user's.
func (h *Host) Logs(ctx context.Context, name, container string, limit int) ([]string, error) {
	uid, _, ok, err := ids(services.UserOf(name))
	if err != nil || !ok {
		return nil, err
	}
	args := []string{"_UID=" + strconv.Itoa(uid)}
	if container != "" {
		args = append(args, "CONTAINER_NAME="+container)
	}
	out, err := hostcmd.Run(ctx, hostcmd.Journalctl, append(args, "-n", strconv.Itoa(limit), "--no-pager", "-o", "short-iso")...)
	if err != nil {
		return nil, err
	}
	return logLines(string(out)), nil
}

// logLines splits a journal's text into lines a terminal can show: printable
// characters only, 400 at most.
func logLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		line = strings.Map(func(r rune) rune {
			if r == '\t' {
				return ' '
			}
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, line)
		if r := []rune(line); len(r) > 400 {
			line = string(r[:400])
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// seenFormat is a container as Seen reads it: its name, the id of the image it
// runs, its health check, and its health.
const seenFormat = `{{.Name}}\t{{.Image}}\t{{if .Config.Healthcheck}}{{range .Config.Healthcheck.Test}}{{.}} {{end}}{{end}}\t{{if .State.Health}}{{.State.Health.Status}}{{end}}`

// Seen compares by the image's id, not its digest: one image can be in the
// store under several digests, and a container names one of them.
func (h *Host) Seen(ctx context.Context, name string, images map[string]string) (map[string]services.Seen, error) {
	ids := map[string]string{}
	names := make([]string, 0, len(images))
	for c, ref := range images {
		names = append(names, c)
		if _, ok := ids[ref]; ok {
			continue
		}
		out, err := h.userPodman(ctx, name, "image", "inspect", "--format", "{{.Id}}", ref)
		if err != nil {
			return nil, err
		}
		ids[ref] = strings.TrimSpace(string(out))
	}
	sort.Strings(names)
	// A container that is not there makes this fail, and those that are there
	// are printed all the same.
	out, err := h.userPodman(ctx, name, append([]string{"container", "inspect", "--format", seenFormat}, names...)...)
	if _, failed := hostcmd.ExitCode(err); err != nil && !failed {
		return nil, err
	}
	return parseSeen(string(out), images, ids), nil
}

func parseSeen(out string, images, ids map[string]string) map[string]services.Seen {
	seen := map[string]services.Seen{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 4 {
			continue
		}
		ref, ok := images[f[0]]
		if !ok {
			continue
		}
		test := strings.TrimSpace(f[2])
		seen[f[0]] = services.Seen{Asked: f[1] != "" && f[1] == ids[ref], Check: test != "" && test != "NONE", Health: f[3]}
	}
	return seen
}

// Installed reads unit files as they are in the stack user's home; one that is
// not there, or is no plain file, is left out.
func (h *Host) Installed(_ context.Context, name string, paths []string) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range paths {
		// The home is the stack user's to write: what is not a plain file in a
		// unit's place is no unit, and is not waited for.
		if b, ok := readOwn(h.home(name), unitMax, strings.Split(p, "/")...); ok {
			out[p] = string(b)
		}
	}
	return out, nil
}

// unitMax is more than any unit AutoPanel writes.
const unitMax = 1 << 20

// keptTag begins the tags Keep gives.
const keptTag = "autopanel-kept-"

// Keep names each image in its own repository. Under any other name the unit's
// "repository@digest" would not find it: an image has a digest only in the
// repositories it has a name in, and a pull takes the tag it had away.
func (h *Host) Keep(ctx context.Context, name string, images []string, creds services.Creds) error {
	want := map[string]bool{}
	for _, ref := range images {
		kept, ok := keptName(ref)
		if !ok {
			return fmt.Errorf("services: %q names no digest", ref)
		}
		if want[kept] {
			continue
		}
		want[kept] = true
		from := ref
		if has, err := h.HasImage(ctx, name, ref); err != nil {
			return err
		} else if !has {
			if from, err = h.byDigest(ctx, name, ref); err != nil {
				return err
			}
		}
		if from == "" { // gone from the storage: the registry may still have it
			c, err := creds(ctx, ref)
			if err != nil {
				return err
			}
			if err := h.pull(ctx, name, ref, c); err != nil {
				return err
			}
			from = ref
		}
		if _, err := h.userPodman(ctx, name, "image", "tag", from, kept); err != nil {
			return err
		}
	}
	out, err := h.userPodman(ctx, name, "images", "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		return err
	}
	for _, ref := range strings.Fields(string(out)) {
		if want[ref] || !isKept(ref) {
			continue
		}
		if _, err := h.userPodman(ctx, name, "image", "untag", ref, ref); err != nil {
			return err
		}
	}
	return nil
}

// keptName is the name an image, "repository@sha256:…", is kept under.
func keptName(ref string) (string, bool) {
	repo, digest, ok := strings.Cut(ref, "@sha256:")
	if !ok || repo == "" || len(digest) < 32 {
		return "", false
	}
	return repo + ":" + keptTag + digest[:32], true
}

func isKept(ref string) bool {
	return strings.HasPrefix(ref[strings.LastIndex(ref, ":")+1:], keptTag)
}

// byDigest is the id of an image that lost its name, "" for none.
func (h *Host) byDigest(ctx context.Context, name, ref string) (string, error) {
	out, err := h.userPodman(ctx, name, "images", "--all", "--no-trunc", "--format", "{{.Digest}} {{.ID}}")
	if err != nil {
		return "", err
	}
	_, digest, _ := strings.Cut(ref, "@")
	for _, line := range strings.Split(string(out), "\n") {
		if d, id, ok := strings.Cut(line, " "); ok && d == digest {
			return strings.TrimSpace(id), nil
		}
	}
	return "", nil
}
