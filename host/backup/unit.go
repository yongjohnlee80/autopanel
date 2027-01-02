package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/internal/budget"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
)

// Unit is the one unit restic runs in. Its name is fixed: two runs cannot be at
// once, one that outlived the core can be ended by it, and the path of its
// credentials, which a transient unit does not expand, is known.
const Unit = "autopanel-backup.service"

var (
	// ErrMemory is restic ended for the memory it needed.
	ErrMemory = errors.New("backup: it needed more memory than it may use, and was ended")
	// ErrNoRepository is a place with none in it.
	ErrNoRepository = errors.New("backup: there is no repository in this place")
	// ErrLocked is a repository that something else works on.
	ErrLocked = errors.New("backup: something else is at work on the repository")
	// ErrKey is a key that does not open the repository.
	ErrKey = errors.New("backup: the key does not open the repository")
	// errUnread is a copy that lacks a file it could not read.
	errUnread = errors.New("backup: not every file could be read")
)

// codes are restic's exit codes that say more than that it failed.
var codes = map[int]error{3: errUnread, 10: ErrNoRepository, 11: ErrLocked, 12: ErrKey}

// in is where the unit finds its secrets.
const in = "/run/credentials/" + Unit + "/"

// Restic runs restic, each time in a unit whose root is empty but for restic,
// the repository or the way to it, and what the one command may see.
type Restic struct {
	Place Place
	// Secrets are the repository's key and, for a bucket, its credential.
	Secrets func(ctx context.Context) (key []byte, remote Remote, err error)
	// Runtime is where they lie while the unit runs, in memory and root's alone;
	// Cache is restic's.
	Runtime, Cache string

	// Get fetches restic when it is not there; nil leaves that to somebody else.
	Get func(ctx context.Context) error

	// Nil but in a test.
	own     func(folder string) error
	run     func(ctx context.Context, tool hostcmd.Tool, args ...string) ([]byte, error)
	program string
	roots   string // the certificates
}

// job is one command of restic's.
type job struct {
	args []string
	see  []string // bound to be read, at their own paths
	// write are bound to be written too.
	write []string
	// with are more secrets, by the file's name that in gives the path of.
	with map[string][]byte
	most time.Duration
	// back is a copy that is put back: it may give files their owners and modes,
	// and limits are what it may use of memory.
	back   bool
	limits budget.Process
}

// do runs j and answers what restic printed. The unit has ended when it returns,
// also when ctx did first.
func (r *Restic) do(ctx context.Context, j job) ([]byte, error) {
	run := r.run
	if run == nil {
		run = hostcmd.Run
	}
	if err := r.Place.Check(); err != nil {
		return nil, err
	}
	if r.Place.Folder != "" {
		own := r.own
		if own == nil {
			own = RootsOwn
		}
		if err := own(r.Place.Folder); err != nil {
			return nil, err
		}
	}
	if err := r.there(ctx); err != nil {
		return nil, err
	}
	key, remote, err := r.Secrets(ctx)
	if err != nil {
		return nil, err
	}
	secrets := map[string][]byte{"key": key}
	maps.Copy(secrets, j.with)
	if r.Place.Folder == "" {
		if secrets["remote"], err = remote.file(); err != nil {
			return nil, err
		}
	}
	args, err := r.unit(j, secrets)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(r.Runtime, "secrets")
	if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o700), os.MkdirAll(r.Cache, 0o700)); err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	for name, v := range secrets {
		if err := os.WriteFile(filepath.Join(dir, name), v, 0o600); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, j.most)
	defer cancel()
	// The unit is ended, and systemd-run with it, not the other way round: restic
	// has systemd-run's own output, and a systemd-run that is killed is waited for
	// until restic has closed it, however long that is.
	own, end := context.WithTimeout(context.WithoutCancel(ctx), j.most+10*time.Minute)
	defer end()
	done, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		var err error
		defer func() { stopped <- err }()
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		for { // again, for the unit may just have been about to start
			err = r.stop(ctx)
			select {
			case <-done:
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
	out, err := run(own, hostcmd.SystemdRun, args...)
	close(done)
	serr := <-stopped
	if ctx.Err() != nil {
		return nil, errors.Join(ctx.Err(), serr, said(err))
	}
	return out, said(err)
}

// stop ends the unit, and waits for its end. None there is no failure.
func (r *Restic) stop(ctx context.Context) error {
	run := r.run
	if run == nil {
		run = hostcmd.Run
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	_, err := run(ctx, hostcmd.Systemctl, "stop", "--", Unit)
	if code, ok := hostcmd.ExitCode(err); ok && code == 5 { // it is not loaded
		return nil
	}
	return err
}

func (r *Restic) path() string {
	if r.program != "" {
		return r.program
	}
	return Program
}

// unit is systemd-run's command line for j.
func (r *Restic) unit(j job, secrets map[string][]byte) ([]string, error) {
	program := r.path()
	args := []string{"--wait", "--pipe", "--collect", "--service-type=exec", "--unit=" + Unit,
		"--description=AutoPanel: backups", "--setenv=LC_ALL=C",
		"--setenv=RESTIC_REPOSITORY=" + r.Place.String(), "--setenv=RESTIC_PASSWORD_FILE=" + in + "key",
		"--setenv=RESTIC_CACHE_DIR=" + r.Cache}
	limits, may := budget.Backup, "CAP_DAC_READ_SEARCH" // to read every file, and nothing more
	if j.back {
		limits, may = j.limits, "CAP_DAC_OVERRIDE CAP_CHOWN CAP_FOWNER CAP_FSETID CAP_SETFCAP CAP_MKNOD"
	}
	props := append(limits.Props(),
		"TemporaryFileSystem=/:ro", "PrivateTmp=yes", "PrivateDevices=yes", "NoNewPrivileges=yes",
		"CapabilityBoundingSet="+may,
		"ProtectProc=invisible", "ProtectKernelTunables=yes", "ProtectControlGroups=yes", "RestrictNamespaces=yes",
		"RestrictRealtime=yes", "LockPersonality=yes", "MemoryDenyWriteExecute=yes", "SystemCallArchitectures=native",
		"Nice=10", "IOSchedulingClass=idle",
		// restic is ended by its signal and puts its lock away; the rest is not
		// waited for.
		"TimeoutStopSec=30")
	see, write := append([]string{program}, j.see...), append([]string{r.Cache}, j.write...)
	if r.Place.Folder != "" {
		props = append(props, "PrivateNetwork=yes", "RestrictAddressFamilies=AF_UNIX")
		write = append(write, r.Place.Folder)
	} else {
		props = append(props, "RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6")
		args = append(args, "--setenv=AWS_SHARED_CREDENTIALS_FILE="+in+"remote")
		if r.Place.Region != "" {
			args = append(args, "--setenv=AWS_DEFAULT_REGION="+r.Place.Region)
		}
		roots, err := r.bundle()
		if err != nil {
			return nil, err
		}
		props = append(props, "BindReadOnlyPaths="+roots+":/etc/ssl/certs/ca-certificates.crt",
			"BindReadOnlyPaths=/etc/resolv.conf", "BindReadOnlyPaths=-/etc/hosts")
	}
	for _, p := range slices.Concat(see, write, []string{r.Runtime}) {
		if !plainPath(p) {
			return nil, fmt.Errorf("backup: %q cannot be given to a unit: a path of letters, digits and . _ @ + - alone", p)
		}
	}
	for _, p := range see {
		props = append(props, "BindReadOnlyPaths="+p)
	}
	for _, p := range write {
		props = append(props, "BindPaths="+p)
	}
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		props = append(props, "LoadCredential="+name+":"+filepath.Join(r.Runtime, "secrets", name))
	}
	for _, p := range props {
		args = append(args, "--property="+p)
	}
	return append(append(args, "--", program, "--quiet", "--json"), j.args...), nil
}

// bundles are where a distribution keeps the certificates it trusts, in one
// file.
var bundles = []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/ca-bundle.pem", "/etc/ssl/cert.pem"}

func (r *Restic) bundle() (string, error) {
	among := bundles
	if r.roots != "" {
		among = []string{r.roots}
	}
	for _, b := range among {
		if f, err := filepath.EvalSymlinks(b); err == nil && plainPath(f) {
			return f, nil
		}
	}
	return "", errors.New("backup: this host has no file of the certificates it trusts, which a bucket needs")
}

// said is a failed run's error in restic's words: systemd's are left out, but
// that it was ended for memory.
func said(err error) error {
	var f *hostcmd.Failure
	if !errors.As(err, &f) {
		return err
	}
	if slices.Contains(strings.Split(f.Said, "\n"), "Finished with result: oom-kill") {
		return ErrMemory
	}
	var words []string
	for l := range strings.Lines(f.Said) {
		var m struct {
			Type    string `json:"message_type"`
			Message string `json:"message"`
			Item    string `json:"item"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		switch l = strings.TrimSpace(l); {
		case json.Unmarshal([]byte(l), &m) != nil:
			if l != "" && !slices.ContainsFunc(unitLines, func(p string) bool { return strings.HasPrefix(l, p) }) {
				words = append(words, l)
			}
		case m.Type == "error":
			words = append(words, m.Error.Message)
		case m.Message != "":
			words = append(words, m.Message)
		}
	}
	code, _ := hostcmd.ExitCode(err)
	if known := codes[code]; known != nil {
		if len(words) == 0 {
			return known
		}
		return fmt.Errorf("%w: %s", known, cut(words[0]))
	}
	return &hostcmd.Failure{Tool: "restic", Err: f.Err, Said: strings.Join(words, "; ")}
}

func cut(s string) string {
	if len(s) > 300 {
		return strings.ToValidUTF8(s[:300], "") + " …"
	}
	return s
}

// unitLines are how the lines begin that systemd-run writes around a command.
var unitLines = []string{"Running as unit: ", "Finished with result: ", "Main processes terminated with: ", "Service runtime: ", "CPU time consumed: ", "Memory peak: ", "Memory swap peak: ", "IP traffic ", "IO bytes "}
