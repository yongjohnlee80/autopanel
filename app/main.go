// Package app is AutoPanel's modes as one function: --core runs the process
// that holds the store and the administrative rights, --gate the one that
// faces the internet, --call calls one verb on the core, --ui opens the admin
// TUI, --contracts prints every verb's contract with no daemon.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/core/forward"
	coresite "github.com/yongjohnlee80/autopanel/core/site"
	coretunnel "github.com/yongjohnlee80/autopanel/core/tunnel"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/yongjohnlee80/autopanel/core/backup"
	"github.com/yongjohnlee80/autopanel/core/gate"
	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/memory"
	"github.com/yongjohnlee80/autopanel/core/services"
	hostcontrol "github.com/yongjohnlee80/autopanel/host/control"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"golang.org/x/term"
)

const usage = `usage:
  autopanel --init [--user root]    make the root user, the master key and the service keyfile;
                                    the master passphrase is read from stdin (install.sh does this)
  autopanel --core                  run the core: the store, certificates and the control socket
                                    (configured from AUTOPANEL_* environment variables). It starts the gate
  autopanel --gate                  run the gate: the two listeners, configured by the core
  autopanel --call <verb> [json]    call one verb on the running core and print its JSON answer; asks the user,
                                    the passphrase and the two-factor code on the terminal. With - for json it is
                                    read from stdin, so that a secret in it is on no command line
  autopanel --call --token-file <file> <verb> [json]
                                    the same, logged in with the API token the file holds (0600, the caller's own)
  autopanel --site                  serve the sites' pages, read-only, on a unix socket for the gate
  autopanel --drive                 move and encrypt the drive's files, on a unix socket for the gate; asks the core
                                    for every right, and for the bucket and the key
  autopanel --mail                  answer the mail page: one member's mailbox at a time, on a unix socket for the
                                    gate; asks the core for each request whose it is
  autopanel --drive-check           try the bucket whose settings are on standard input (the core runs it)
  autopanel --site-build            in the site kit's container: render the bodies, then build the pages
  autopanel --site-index            in the site kit's container: the words of the public documents, for a search
  autopanel --site-theme-new <folder>
                                    write a theme to start from, for your sites' pages, in a new folder of yours
  autopanel --site-kit              print the image a site is built in (its name by digest), or nothing
  autopanel --ui                    open the admin TUI on the running core
  autopanel --backups set [--restic <file>]
                                    name the place the backups go to, as root at a terminal; it makes the
                                    recovery key. restic is fetched, or taken from the published file given
  autopanel --contracts             print every verb's contract (no daemon needed)
  autopanel --firewall-setup --ports 80,443
                                    install.sh's firewall step: on a host where no firewall is on, allow SSH
                                    and these ports, then turn it on
  autopanel --probation             install.sh's: a new core that brings the store up to date, says what version
                                    it is and does nothing else
  autopanel --alive                 install.sh's: the process and the version that answer on the control socket
  autopanel --settings | --store-head | --store-id | --store-can-keep | --store-keep <dir> | --store-restore <dir> <id>
                                    install.sh's: the store's newest schema script; and a PostgreSQL store kept
                                    in a folder, and put back from it
  autopanel --version
`

// Main runs one mode and returns the process's exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "--version":
		fmt.Fprintln(stdout, "autopanel", Version)
		return 0
	case "--contracts":
		return printContracts(stdout)
	case "--init":
		user := "root"
		if len(args) == 3 && args[1] == "--user" {
			user = args[2]
		} else if len(args) != 1 {
			fmt.Fprint(stderr, usage)
			return 2
		}
		cfg, err := LoadConfig()
		if err == nil {
			err = Init(context.Background(), cfg, user, os.Stdin)
		}
		if err != nil {
			fmt.Fprintln(stderr, "autopanel --init:", err)
			return 1
		}
		fmt.Fprintf(stdout, "initialized: user %q, master key sealed; keyfile %s\n", user, cfg.Keyfile)
		return 0
	case "--core":
		cfg, err := LoadConfig()
		if err == nil {
			err = Core(cfg, log)
		}
		if err != nil {
			log.Error("autopanel core stopped", "err", err)
			return 1
		}
		return 0
	case "--backups":
		return backups(args, stderr)
	case "--probation":
		cfg, err := LoadConfig()
		if err == nil {
			err = Probation(cfg, log)
		}
		if err != nil {
			log.Error("autopanel on probation stopped", "err", err)
			return 1
		}
		return 0
	case "--alive", "--settings", "--store-id", "--store-head", "--store-can-keep", "--store-keep", "--store-restore":
		return upgradeStep(args, stdout, stderr)
	case "--gate":
		if err := Gate(GateLinkSocket(), log); err != nil {
			log.Error("autopanel gate stopped", "err", err)
			return 1
		}
		return 0
	case "--site-build":
		return siteBuild(stdout, stderr)
	case "--site-index":
		return siteIndex(stderr)
	case "--site-theme-new":
		if len(args) != 2 {
			fmt.Fprint(stderr, usage)
			return 2
		}
		return siteThemeNew(args[1], stdout, stderr)
	case "--site-kit":
		fmt.Fprintln(stdout, siteKitImage())
		return 0
	case "--site":
		if err := Site(log); err != nil {
			log.Error("autopanel site stopped", "err", err)
			return 1
		}
		return 0
	case "--drive":
		if err := DriveProcess(log); err != nil {
			log.Error("autopanel drive stopped", "err", err)
			return 1
		}
		return 0
	case "--mail":
		if err := MailProcess(log); err != nil {
			log.Error("autopanel mail stopped", "err", err)
			return 1
		}
		return 0
	case "--drive-check":
		if err := driveCheck(os.Stdin); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	case "--call":
		tokenFile := ""
		if len(args) >= 3 && args[1] == "--token-file" {
			tokenFile, args = args[2], append([]string{args[0]}, args[3:]...)
		}
		if len(args) < 2 || len(args) > 3 {
			fmt.Fprint(stderr, usage)
			return 2
		}
		return call(args[1], args[2:], tokenFile, stdout, stderr)
	case "--ui":
		return runUI(stderr)
	case "--firewall-setup":
		return firewallSetup(args[1:], stdout, stderr)
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
}

// contractModules are the modules whose verbs --contracts lists. Built with no
// store: a contract is data, and listing one runs nothing.
func contractModules() []module.Module {
	return append(controlModules(&auth.Module{}, gate.NewModule(nil, nil, nil), forward.NewModule(nil, nil, nil, nil), coretunnel.NewModule(nil, nil, nil), &certsModule{}, &sysModule{}, firewallModule{},
		servicesModule{services.NewModule(nil, nil)}, &mail.Module{}, &apiModule{}, coresite.NewModule(nil, nil), coredrive.NewModule(nil, nil, nil), memory.NewModule(nil, nil, nil), backup.NewModule(nil, nil, nil, nil, nil)),
		&linkModule{}, apiLink{&apiModule{}})
}

func printContracts(stdout io.Writer) int {
	var cs []module.Contract
	for _, m := range contractModules() {
		for _, v := range m.Verbs() {
			cs = append(cs, v.Contract)
		}
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].Verb < cs[j].Verb })
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cs); err != nil {
		return 1
	}
	return 0
}

func dial(ctx context.Context) (*hostcontrol.Client, error) {
	cfg, err := LoadConfig()
	if err != nil {
		return nil, err
	}
	c, err := hostcontrol.Dial(ctx, cfg.Socket)
	if err != nil && os.Getuid() != 0 && (errors.Is(err, fs.ErrPermission) || strings.Contains(err.Error(), "permission denied")) {
		return nil, fmt.Errorf("%w\nthe control socket is root's: run it with sudo", err)
	}
	return c, err
}

// Gate runs the gate process until SIGINT or SIGTERM, on the core's link
// socket at path. The core there must run as root, or as this user (a
// development run).
func Gate(path string, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return hostgate.Run(ctx, LinkDialer(path), log)
}

// LinkDialer dials the core's link socket at path.
func LinkDialer(path string) hostgate.Dialer {
	return func(ctx context.Context) (hostgate.Caller, error) {
		c, err := hostcontrol.Dial(ctx, path, 0, os.Getuid())
		if err != nil {
			return nil, err
		}
		return c, nil
	}
}

// callParam is a call's param: what the command line gives, or with "-" what
// stdin holds, since a command line is kept by process listings and the shell's
// history. The login's questions are asked on the terminal itself, so both can be used.
func callParam(rest []string, stdin *os.File) (param any, err error) {
	if len(rest) == 0 {
		return nil, nil
	}
	b := []byte(rest[0])
	if rest[0] == "-" {
		if term.IsTerminal(int(stdin.Fd())) {
			return nil, errors.New("- reads the param from stdin: give it a file (< param.json)")
		}
		if b, err = io.ReadAll(stdin); err != nil {
			return nil, fmt.Errorf("reading the param: %w", err)
		}
		defer clear(b)
	}
	if err := json.Unmarshal(b, &param); err != nil {
		return nil, fmt.Errorf("the param is not JSON: %w", err)
	}
	return param, nil
}

func call(verb string, rest []string, tokenFile string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute) // the login prompt is inside it
	defer cancel()
	param, err := callParam(rest, os.Stdin)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	c, err := dial(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "connecting to AutoPanel: %v\n", err)
		return 1
	}
	defer c.Close()
	if tokenFile != "" {
		if _, err := tokenLogin(ctx, c, tokenFile); err != nil {
			fmt.Fprintln(stderr, "token login:", err)
			return 1
		}
	} else if _, err := login(ctx, c); err != nil {
		fmt.Fprintln(stderr, "login:", err)
		return 1
	}
	if verb == attestVerb && param == nil {
		if param, err = codeAgain(); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if asksAgain[verb] {
		if param, err = passphraseAgain(verb, param); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	var out any
	if err := c.Call(ctx, verb, param, &out); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
	return 0
}

// runUI opens the admin TUI (ui.go).
var runUI func(stderr io.Writer) int
