package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/yongjohnlee80/golib/dao"
	"github.com/yongjohnlee80/golib/server/rpc"

	"github.com/yongjohnlee80/autopanel/core/gate"
	hostcontrol "github.com/yongjohnlee80/autopanel/host/control"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/store"
)

// aliveSince is the protocol sys.alive arrived in.
const aliveSince = 17

var errOnProbation = errors.New("app: an upgrade is under way")

// Alive is sys.alive's answer.
type Alive struct {
	Version   string `json:"version"`
	Probation bool   `json:"probation"`
}

// aliveVerb says which version answers, to a caller who has not logged in:
// the installer has no passphrase. It is on the control socket alone, which
// only this process's own user may open.
func aliveVerb(probation bool) module.Verb {
	return module.Handle(module.Contract{Verb: "sys.alive", Open: true, Discloses: module.Plain, Since: aliveSince, Result: "{version, probation}",
		Doc: "The version that answers, before any login; probation is true for a new one that install.sh has not made to stand yet."},
		func(context.Context, struct{}) (Alive, error) {
			return Alive{Version: Version, Probation: probation}, nil
		})
}

// probationModule is every verb of a core on probation: sys.alive, and each
// other by its name, refused.
type probationModule struct{}

func (probationModule) Name() string { return "probation" }

func (probationModule) Errors() []module.PublicError {
	return []module.PublicError{{Err: errOnProbation, Code: -32294, Name: "sys.on_probation",
		Message: "AutoPanel is being upgraded, and the new version is not in use yet; try again in a minute"}}
}

func (probationModule) Verbs() []module.Verb {
	out := []module.Verb{aliveVerb(true)}
	for _, m := range contractModules() {
		for _, v := range m.Verbs() {
			if v.Verb == "sys.alive" {
				continue
			}
			out = append(out, module.Verb{Contract: module.Contract{Verb: v.Verb, Open: true, Since: v.Since, Doc: "Refused on probation."},
				Call: func(context.Context, []any) (any, error) { return nil, errOnProbation }})
		}
	}
	return out
}

// Probation is a new core's first start under install.sh: it brings the
// store's schema up to date, reads what a start reads, and says what version
// it is. It never becomes a working core. Nothing else of a start is here:
// nothing left half done is settled, no pass runs, no unit is started, the
// gate has no socket to ask on, and nothing outside this host is asked or
// told, so that an upgrade taken back leaves only the store to put back.
//
// Decision: docs/decisions/updates.md#a-new-core-is-first-asked-what-it-is-and-does-nothing-else
func Probation(cfg Config, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return probation(ctx, cfg, log)
}

func probation(ctx context.Context, cfg Config, log *slog.Logger) error {
	if cfg.Email == "" {
		return errors.New("AUTOPANEL_ACME_EMAIL is required: the ACME account's contact")
	}
	if hostcontrol.InUse(cfg.Socket) {
		return fmt.Errorf("an AutoPanel is already running on %s", cfg.Socket)
	}
	st, err := store.Open(ctx, storeConfig(cfg))
	if err != nil {
		return err
	}
	defer st.Close()
	holder := leaseHolder()
	if err := st.Lease(ctx, holder); err != nil {
		return err
	}
	defer func() { _ = st.Release(context.Background(), holder) }()
	// What would keep the core from starting, short of anything it does.
	if _, err := coreRoutes(ctx, cfg, st); err != nil {
		return fmt.Errorf("loading routes: %w", err)
	}
	if err := unlockWithKeyfile(ctx, cfg, st, &keyslot.Vault{}); errors.Is(err, store.ErrNotInitialized) {
		return err
	}
	ctl, err := hostcontrol.Listen(cfg.Socket, log, hostcontrol.Access{}, probationModule{})
	if err != nil {
		return err
	}
	log.Info("autopanel on probation", "version", Version, "socket", cfg.Socket, "store", st.Engine())
	renewed := make(chan error, 1)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { err := renewLease(ctx, st, holder); cancel(); renewed <- err }()
	if err := ctl.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	cancel()
	return <-renewed
}

func storeConfig(cfg Config) store.Config {
	return store.Config{Engine: cfg.Engine, Path: filepath.Join(cfg.StateDir, "autopanel.db"), DSN: cfg.DSN}
}

// leaseHolder is who holds the store: the host, not the process, so that a
// restart after a crash takes its own lease back at once.
func leaseHolder() string {
	if h, _ := os.Hostname(); h != "" {
		return h
	}
	return "autopanel"
}

// coreRoutes is the core's own routing table, from the store. Each of
// AutoPanel's sites is a route the core makes, never stored: it cannot be
// edited in the Routes panel, nor outlive its site.
func coreRoutes(ctx context.Context, cfg Config, st *store.Store) (*gate.Snapshot[http.Handler], error) {
	rs, err := st.Routes().All(ctx)
	if err != nil {
		return nil, err
	}
	sites, err := st.Sites().Sites(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range sites {
		rs = append(rs, gate.SiteRoutes(s.ID, s.Host, s.ContentHost)...)
	}
	return hostgate.Build(rs, cfg.Trusted, nil) // the core's copy says which names are held; it carries nothing
}

// The exit codes of the installer's questions, beside 0 and 1.
const (
	exitNoTools = 3 // PostgreSQL's tools are not installed
	exitShared  = 4 // the schema is not AutoPanel's alone
)

// coreEnvVar names the core's environment file to upgradeStep.
const coreEnvVar = "AUTOPANEL_UPGRADE_ENV_FILE"

// takeCoreEnvironment makes this process's environment the one systemd gives
// the core from file. systemd reads the file, for a program of its own that
// prints it: what it takes for a name, a value, a quote or a continued line is
// then what the core gets, and no second reader has to agree with it.
func takeCoreEnvironment(ctx context.Context, file string) error {
	out, err := runHostTool(ctx, hostcmd.SystemdRun, "--quiet", "--wait", "--pipe", "--collect", "-p", "EnvironmentFile="+file, "/usr/bin/env", "-0")
	if err != nil {
		return fmt.Errorf("what systemd reads in %s: %w", file, err)
	}
	given := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	os.Clearenv()
	for _, kv := range given {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return fmt.Errorf("what systemd reads in %s is not understood", file)
		}
		switch {
		case k == "AUTOPANEL_STATE_DIR", k == "STATE_DIRECTORY", k == "RUNTIME_DIRECTORY":
			return fmt.Errorf("%s sets %s, which the core's unit has to say", file, k)
		case strings.HasPrefix(k, "PG"):
			// The core would take it into its connection, and PostgreSQL's tools,
			// which copy the store, are not given it.
			return fmt.Errorf("%s sets %s: what it says belongs in AUTOPANEL_POSTGRES_DSN", file, k)
		}
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	return nil
}

// upgradeStep is what install.sh asks of the binary in an upgrade. Each reads
// the configuration as the core does.
func upgradeStep(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1+map[string]int{"--store-keep": 1, "--store-restore": 2}[args[0]] {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if file := os.Getenv(coreEnvVar); file != "" {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		err := takeCoreEnvironment(ctx, file)
		cancel()
		if err != nil {
			fmt.Fprintf(stderr, "autopanel %s: %v\n", args[0], err)
			return 1
		}
	}
	cfg, err := LoadConfig()
	if err == nil {
		err = upgradeAnswer(cfg, args, stdout)
	}
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "autopanel %s: %v\n", args[0], err)
	switch {
	case errors.Is(err, store.ErrNoTools):
		return exitNoTools
	case errors.Is(err, store.ErrShared):
		return exitShared
	}
	return 1
}

func upgradeAnswer(cfg Config, args []string, stdout io.Writer) error {
	timeout := time.Hour // a large store is copied whole
	if args[0] == "--alive" {
		timeout = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	switch args[0] {
	case "--alive":
		pid, a, err := alive(ctx, cfg.Socket)
		if err == nil {
			as := "in-use"
			if a.Probation {
				as = "probation"
			}
			fmt.Fprintln(stdout, pid, a.Version, as)
		}
		return err
	case "--settings":
		socket := os.Getenv("AUTOPANEL_SOCKET")
		if cfg.Engine != dao.DialectSQLite && cfg.Engine != dao.DialectPostgres {
			return fmt.Errorf("AUTOPANEL_STORE_ENGINE: %q is no store there is", cfg.Engine)
		}
		if strings.ContainsAny(socket, "\r\n") {
			return errors.New("AUTOPANEL_SOCKET is more than one line")
		}
		fmt.Fprintf(stdout, "engine=%s\nsocket=%s\n", cfg.Engine, socket)
		return nil
	case "--store-id":
		id, err := store.Identity(ctx, storeConfig(cfg))
		if err == nil {
			fmt.Fprintln(stdout, id)
		}
		return err
	case "--store-head":
		head, err := store.Peek(ctx, storeConfig(cfg))
		if err == nil {
			fmt.Fprintln(stdout, head)
		}
		return err
	case "--store-can-keep":
		return store.CanCheckpoint(ctx, storeConfig(cfg))
	}
	if cfg.Engine != dao.DialectPostgres {
		return errors.New("only a PostgreSQL store is kept this way; a SQLite store is a file, and is copied")
	}
	if args[0] == "--store-keep" {
		return store.Checkpoint(ctx, storeConfig(cfg), args[1])
	}
	return store.RestoreCheckpoint(ctx, storeConfig(cfg), args[1], args[2])
}

// alive answers which process holds the control socket and what it says it
// is. The version "-" is a core from before it could say: it answered, and
// not what it is.
func alive(ctx context.Context, socket string) (pid int, a Alive, err error) {
	if pid, err = hostcontrol.ServerPID(ctx, socket); err != nil {
		return 0, a, err
	}
	c, err := hostcontrol.Dial(ctx, socket)
	if err != nil {
		return 0, a, err
	}
	defer c.Close()
	err = c.Call(ctx, "sys.alive", nil, &a)
	var refused *rpc.Error
	if errors.As(err, &refused) && refused.Code == rpc.CodeMethodNotFound {
		return pid, Alive{Version: "-"}, nil
	}
	return pid, a, err
}
