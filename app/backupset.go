package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/yongjohnlee80/autopanel/core/audit"
	"github.com/yongjohnlee80/autopanel/core/backup"
	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	hostbackup "github.com/yongjohnlee80/autopanel/host/backup"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/sql/deployments"
	"github.com/yongjohnlee80/autopanel/store"
)

// asker is the terminal at which backups are set up: a place on the host and a
// credential are taken there, and by no verb.
type asker interface {
	Say(format string, args ...any)
	Ask(question string) (string, error)
	// Hidden is Ask with nothing shown of what is typed.
	Hidden(question string) (string, error)
}

// errNoAnswer is a terminal that ended.
var errNoAnswer = errors.New("no answer")

type terminal struct {
	tty *os.File
	in  *bufio.Reader
}

func (t terminal) Say(format string, args ...any) { fmt.Fprintf(t.tty, format+"\n", args...) }

func (t terminal) Ask(question string) (string, error) {
	fmt.Fprint(t.tty, question+" ")
	line, err := t.in.ReadString('\n')
	if err != nil {
		return "", errNoAnswer
	}
	return strings.TrimSpace(line), nil
}

func (t terminal) Hidden(question string) (string, error) {
	fmt.Fprint(t.tty, question+" ")
	b, err := term.ReadPassword(int(t.tty.Fd()))
	fmt.Fprintln(t.tty)
	if err != nil {
		return "", errNoAnswer
	}
	defer clear(b)
	return strings.TrimSpace(string(b)), nil
}

// repository is what setting up does with restic.
type repository interface {
	Make(ctx context.Context) (made bool, err error)
	backup.Keys
}

// backupSetUp is one setting up.
type backupSetUp struct {
	set backupSettings
	ask asker
	// fetch has restic there.
	fetch func(ctx context.Context) error
	repo  func(p hostbackup.Place, r hostbackup.Remote) repository
	// own is nil for a folder that is root's alone, with those above it.
	own func(folder string) error
	// drive is the bucket the drive uses, when it has one.
	drive func(ctx context.Context) (coredrive.Bucket, bool, error)
	now   func() time.Time
}

// backups is autopanel --backups set [--restic <file>].
func backups(args []string, stderr io.Writer) int {
	file := ""
	switch {
	case len(args) == 2 && args[1] == "set":
	case len(args) == 4 && args[1] == "set" && args[2] == "--restic":
		file = args[3]
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	if err := setBackups(file); err != nil {
		fmt.Fprintln(stderr, "autopanel --backups set:", err)
		return 1
	}
	return 0
}

func setBackups(file string) error {
	if os.Getuid() != 0 {
		return errors.New("only root can do this: run it with sudo")
	}
	ctx, cancel := context.WithTimeout(audit.WithActor(context.Background(), "root at a terminal"), time.Hour)
	defer cancel()
	if _, err := os.Stat(coreEnvFile); err == nil { // the store's engine, as the core has it
		if err := takeCoreEnvironment(ctx, coreEnvFile); err != nil {
			return err
		}
	}
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return errors.New("it asks its questions at a terminal")
	}
	defer tty.Close()
	head, err := store.Peek(ctx, storeConfig(cfg))
	if err != nil {
		return err
	}
	if newest, err := deployments.Newest(); err != nil || head != newest {
		return errors.Join(err, errors.New("the store is another version's: restart AutoPanel first"))
	}
	st, err := store.Open(ctx, storeConfig(cfg))
	if err != nil {
		return err
	}
	defer st.Close()
	release, err := lockBackups()
	if err != nil {
		return err
	}
	defer release()
	vault := &keyslot.Vault{}
	if err := unlockWithKeyfile(ctx, cfg, st, vault); err != nil {
		return fmt.Errorf("the vault does not open with this host's keyfile: %w", err)
	}
	set := backupSettings{st: st, vault: vault}
	s := backupSetUp{set: set, ask: terminal{tty, bufio.NewReader(tty)}, now: time.Now,
		repo: func(p hostbackup.Place, r hostbackup.Remote) repository {
			return set.restic(p, func(context.Context) (hostbackup.Remote, error) { return r, nil })
		},
		own: hostbackup.RootsOwn,
		fetch: func(ctx context.Context) error {
			if file != "" {
				return hostbackup.Take(file, runtime.GOARCH, hostbackup.Program)
			}
			if _, err := os.Stat(hostbackup.Program); err == nil {
				return nil // only root writes there, and it was held to its sum
			}
			return fetchRestic(ctx)
		},
		drive: func(ctx context.Context) (coredrive.Bucket, bool, error) {
			b, err := coredrive.NewBuckets(driveVault{st: st, vault: vault}, st.Drives(), nil, driveSwitch{st}).Settings(ctx)
			if errors.Is(err, coredrive.ErrNoBucket) {
				return coredrive.Bucket{}, false, nil
			}
			return b.Bucket, err == nil, err
		}}
	return s.run(ctx)
}

// run asks, tries what was answered, and keeps it in one step at its end: until
// then the place there was, its credential and its recovery key stay as they are.
func (s backupSetUp) run(ctx context.Context) error {
	a := s.ask
	old, had, err := s.set.place(ctx)
	if err != nil {
		return err
	}
	if had {
		a.Say("The copies go to %s now, until this is done.", old)
	}
	p, remote, err := s.where(ctx)
	if err != nil {
		return err
	}
	a.Say("Fetching restic %s, which makes the copies …", hostbackup.Version)
	if err := s.fetch(ctx); err != nil {
		return fmt.Errorf("restic is not there: %w (a host with no way out is given the published file: --restic <file>)", err)
	}
	// What opens the repository is kept before there is one. It is this host's,
	// wherever its copies go.
	if _, err := s.set.key(ctx); errors.Is(err, store.ErrNoSecret) {
		if err := s.set.st.PutSecret(ctx, s.set.vault, backupKey, []byte(backup.NewKey())); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	repo := s.repo(p, remote)
	made, err := repo.Make(ctx)
	switch {
	case errors.Is(err, hostbackup.ErrKey):
		return fmt.Errorf("there are copies in %s that this host's key does not open: another AutoPanel's, or this one's before it was installed anew. Name an empty place", p)
	case err != nil:
		return err
	case made:
		a.Say("The copies will go to %s. They are encrypted before they leave this host.", p)
	default:
		a.Say("There are copies of this host in %s already. They stay, and new ones are added.", p)
	}
	next := placed{Place: p, Since: s.now().Unix()}
	same := had && !made && old.String() == p.String()
	if same {
		next.Recovery, next.Since = old.Recovery, old.Since
	}
	if next.Recovery.Confirmed == 0 {
		if next.Recovery, err = s.recovery(ctx, repo); err != nil {
			return err
		}
	}
	if p.Folder == "" {
		b, err := json.Marshal(remote)
		if err != nil {
			return err
		}
		next.Remote = backupRemote + runID()
		if err := s.set.st.PutSecret(ctx, s.set.vault, next.Remote, b); err != nil {
			return err
		}
	}
	if err := s.set.setPlace(ctx, next); err != nil {
		return err
	}
	if !same { // when it was looked after is told of the place, and this is another
		if err := s.set.SetCare(ctx, backup.Care{}); err != nil {
			return err
		}
	}
	if old.Remote != "" {
		if err := s.set.st.DeleteSecret(ctx, old.Remote); err != nil {
			a.Say("The credential from before is still sealed in the vault, and of no use any more: %v", err)
		}
	}
	a.Say("")
	a.Say("Backups are set. Make the first one now: sudo autopanel --call backup.run")
	return nil
}

// where asks for the place, until it is one.
func (s backupSetUp) where(ctx context.Context) (p hostbackup.Place, remote hostbackup.Remote, err error) {
	a := s.ask
	a.Say("Where do the copies go?")
	a.Say("  1  to a bucket (S3), at a provider or on another machine")
	a.Say("  2  to a folder on another disk of this host: no help when the host is lost")
	for {
		n, err := a.Ask("1 or 2:")
		if err != nil {
			return p, remote, err
		}
		if n == "2" {
			if p, err = s.folder(); err == nil {
				return p, remote, nil
			}
		} else if n == "1" {
			if p, remote, err = s.bucket(ctx); err == nil {
				return p, remote, nil
			}
		} else {
			continue
		}
		if errors.Is(err, errNoAnswer) || ctx.Err() != nil {
			return p, remote, err
		}
		a.Say("%v", err)
	}
}

func (s backupSetUp) folder() (p hostbackup.Place, err error) {
	if p.Folder, err = s.ask.Ask("The folder, from / on:"); err != nil {
		return p, err
	}
	if err := p.Check(); err != nil {
		return p, err
	}
	return p, s.own(p.Folder)
}

func (s backupSetUp) bucket(ctx context.Context) (p hostbackup.Place, r hostbackup.Remote, err error) {
	for _, q := range []struct {
		to     *string
		words  string
		hidden bool
	}{
		{&p.Endpoint, "Its address, such as https://s3.example.com:", false}, {&p.Bucket, "The bucket's name:", false},
		{&p.Prefix, "A folder in it (Enter for none):", false}, {&p.Region, "Its region (Enter for none):", false},
		{&r.KeyID, "The access key's id:", false}, {&r.Secret, "The secret (not shown):", true},
	} {
		ask := s.ask.Ask
		if q.hidden {
			ask = s.ask.Hidden
		}
		if *q.to, err = ask(q.words); err != nil {
			return p, r, err
		}
	}
	p.Endpoint = strings.TrimSuffix(p.Endpoint, "/")
	if err := p.Check(); err != nil {
		return p, r, err
	}
	if r.KeyID == "" || r.Secret == "" {
		return p, r, errors.New("a bucket needs both, the key's id and the secret")
	}
	d, has, err := s.drive(ctx)
	if err != nil {
		return p, r, err
	}
	if has && sameBucket(p, d) {
		return p, r, errors.New("the drive keeps its files in this bucket. The copies need one of their own, or losing it loses both")
	}
	return p, r, nil
}

func hostOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// recovery makes the recovery key, shows it once, and has its end typed.
func (s backupSetUp) recovery(ctx context.Context, repo repository) (backup.Recovery, error) {
	key, k, err := backup.NewRecovery(ctx, repo, s.now().Unix())
	if err != nil {
		return k, err
	}
	a := s.ask
	a.Say("")
	a.Say("This is the recovery key. It is shown once, now, and kept nowhere on this host:")
	a.Say("")
	a.Say("    %s", key)
	a.Say("")
	a.Say("When this host is lost, nothing else opens the copies. Write it down, or keep it in a")
	a.Say("password manager, and not on this host.")
	for range 3 {
		last, err := a.Ask("Type its last four letters to show that you have it:")
		if err != nil {
			break
		}
		if k.Is(last) {
			return k.Confirm(ctx, repo, s.now().Unix())
		}
		a.Say("Those are not its last four.")
	}
	a.Say("It is not confirmed. Once you have it: sudo autopanel --call backup.recovery.confirm '{\"last\":\"…\"}'")
	return k, nil
}
