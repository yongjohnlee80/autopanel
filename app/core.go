package app

import (
	"context"
	"errors"
	"fmt"
	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	"github.com/yongjohnlee80/autopanel/core/forward"
	coresite "github.com/yongjohnlee80/autopanel/core/site"
	coretunnel "github.com/yongjohnlee80/autopanel/core/tunnel"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/yongjohnlee80/autopanel/core/backup"
	corefw "github.com/yongjohnlee80/autopanel/core/firewall"
	"github.com/yongjohnlee80/autopanel/core/gate"
	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/memory"
	"github.com/yongjohnlee80/autopanel/core/services"
	hostcontrol "github.com/yongjohnlee80/autopanel/host/control"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	hostmail "github.com/yongjohnlee80/autopanel/host/mail"
	hostmemory "github.com/yongjohnlee80/autopanel/host/memory"
	hostservices "github.com/yongjohnlee80/autopanel/host/services"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
	"github.com/yongjohnlee80/autopanel/internal/keyslot"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
	"github.com/yongjohnlee80/autopanel/sdk/stalwart"
	"github.com/yongjohnlee80/autopanel/store"
)

// THE CORE — the process that holds the store, the vault, the ACME account
// and every administrative right. It listens on two unix sockets and on no
// network (a test holds that): the control socket, for the panel and the CLI,
// and the link socket, for the gate process. The gate is the core's to run.

// unlockWithKeyfile opens the master key with the service keyfile. A store
// with no keyslots is refused: run --init first.
func unlockWithKeyfile(ctx context.Context, cfg Config, st *store.Store, vault *keyslot.Vault) error {
	slot, err := st.ServiceSlot(ctx)
	if err != nil {
		return err
	}
	kf, err := keyslot.ReadKeyfile(cfg.Keyfile)
	if err != nil {
		return err
	}
	mk, err := keyslot.OpenService(slot, kf)
	if err != nil {
		return err
	}
	return vault.Unlock(mk)
}

// GateControl is how the core runs the gate process: it starts it once its
// own sockets answer, and restarts or stops it on request.
type GateControl interface {
	Start(ctx context.Context) error
	Restart(ctx context.Context) error
	Stop(ctx context.Context) error
}

// unitGate runs the gate as a systemd unit. The unit has no [Install] section,
// so nothing but the core starts it.
type unitGate struct{ unit string }

func (g unitGate) Start(ctx context.Context) error {
	_, err := hostcmd.Run(ctx, hostcmd.Systemctl, "start", g.unit)
	return err
}

func (g unitGate) Restart(ctx context.Context) error {
	_, err := hostcmd.Run(ctx, hostcmd.Systemctl, "restart", g.unit)
	return err
}

func (g unitGate) Stop(ctx context.Context) error {
	_, err := hostcmd.Run(ctx, hostcmd.Systemctl, "stop", g.unit)
	return err
}

// serviceHost is the machine the core deploys services on. A variable so a
// test gives its own: a test makes no user and starts no unit.
var serviceHost = func(cfg Config) services.Host {
	if os.Getuid() != 0 {
		return notRoot{}
	}
	return hostservices.New(cfg.Services, cfg.Stacks)
}

// errNotRoot is a core that runs as another user than root: a development
// run. It serves the panel, and can deploy nothing.
var errNotRoot = errors.New("services: this core does not run as root")

// notRoot is the services' host for such a core. It lists what the store
// holds, with nothing running.
type notRoot struct{}

func (notRoot) Podman(context.Context) (int, int, error)              { return 0, 0, errNotRoot }
func (notRoot) Available(context.Context) ([]string, error)           { return nil, nil }
func (notRoot) Stage(context.Context, string) ([]byte, []byte, error) { return nil, nil, errNotRoot }
func (notRoot) StageDraft(context.Context, string, []byte) error      { return errNotRoot }
func (notRoot) StagePaths(context.Context, string, []string) ([]services.Input, []string, []string, error) {
	return nil, nil, nil, errNotRoot
}
func (notRoot) Look(context.Context, string, []string) (map[string]bool, []string, error) {
	return nil, nil, errNotRoot
}
func (notRoot) Changed(context.Context, string, services.Manifest, time.Time) bool { return false }
func (notRoot) EnsureUser(context.Context, string) error                           { return errNotRoot }
func (notRoot) Commit(context.Context, string, services.Commit) error              { return errNotRoot }
func (notRoot) Install(context.Context, services.Unit) error                       { return errNotRoot }
func (notRoot) DeleteUnits(context.Context, string, []string) error                { return errNotRoot }
func (notRoot) HasImage(context.Context, string, string) (bool, error)             { return false, errNotRoot }
func (notRoot) Pull(context.Context, string, string, *services.Credential) (string, error) {
	return "", errNotRoot
}
func (notRoot) Start(context.Context, string, []string) error                 { return errNotRoot }
func (notRoot) Stop(context.Context, string, []string) error                  { return errNotRoot }
func (notRoot) Restart(context.Context, string, []string) error               { return errNotRoot }
func (notRoot) Uninstall(context.Context, string, bool) error                 { return errNotRoot }
func (notRoot) Logs(context.Context, string, string, int) ([]string, error)   { return nil, errNotRoot }
func (notRoot) Health(context.Context, string) (map[string]string, error)     { return nil, nil }
func (notRoot) Listening(context.Context, string) ([]services.PortUse, error) { return nil, nil }
func (notRoot) Browse(context.Context, string) (services.Listing, error) {
	return services.Listing{}, errNotRoot
}
func (notRoot) Seen(context.Context, string, map[string]string) (map[string]services.Seen, error) {
	return nil, errNotRoot
}
func (notRoot) Installed(context.Context, string, []string) (map[string]string, error) {
	return nil, errNotRoot
}
func (notRoot) Keep(context.Context, string, []string, services.Creds) error { return errNotRoot }
func (notRoot) Preview(context.Context, string) ([]byte, bool, error)        { return nil, false, errNotRoot }
func (notRoot) ReadSource(context.Context, string) ([]byte, []byte, error) {
	return nil, nil, errNotRoot
}
func (notRoot) SourceManifest(context.Context, string, []string) ([]services.Input, []string, []string, error) {
	return nil, nil, nil, errNotRoot
}
func (notRoot) StageSource(context.Context, string, string) ([]byte, []byte, error) {
	return nil, nil, errNotRoot
}
func (notRoot) StageSourcePaths(context.Context, string, string, []string) ([]services.Input, []string, []string, error) {
	return nil, nil, nil, errNotRoot
}
func (notRoot) Adopt(context.Context, string, bool, services.Adoption) error { return errNotRoot }
func (notRoot) Settle(context.Context, string) error                         { return errNotRoot }
func (notRoot) Restore(context.Context, string) error                        { return errNotRoot }

// A core that is not root adopted nothing, so it has nothing to settle.
func (notRoot) Adopting(context.Context, string) (services.Adoption, bool, error) {
	return services.Adoption{}, false, nil
}
func (notRoot) Unsettled(context.Context) ([]string, error) { return nil, nil }
func (notRoot) LeftAside(context.Context) ([]string, error) { return nil, nil }
func (notRoot) Running(_ context.Context, _ string, units []string) (map[string]services.Running, error) {
	out := map[string]services.Running{}
	for _, u := range units {
		out[u] = services.Running{Active: "absent"}
	}
	return out, nil
}

// servicesModule is services.* with the error only this host can answer: a
// core that is not root.
type servicesModule struct{ *services.Module }

func (m servicesModule) Errors() []module.PublicError {
	return append(m.Module.Errors(),
		module.PublicError{Err: errNotRoot, Code: -32189, Name: "services.not_root", Message: "this core does not run as root, so it can run no stack"})
}

// controlModules are the modules whose verbs the control socket, the API and
// the browser sessions are served from. The core and the list of contracts
// (contractModules) both take them from here: a module that is served is one
// that the tests of the contracts read.
func controlModules(am *auth.Module, gm *gate.Module, fm *forward.Module, tm *coretunnel.Module, certs *certsModule, sys *sysModule, fw firewallModule,
	svcs servicesModule, mm *mail.Module, api *apiModule, sites *coresite.Module, drive *coredrive.Module, mem *memory.Module, backups *backup.Module) []module.Module {
	return []module.Module{am, gm, fm, tm, certs, sys, fw, svcs, mm, api, sites, drive, mem, backups}
}

// gateUnit is the gate's unit, as install.sh installs it.
const gateUnit = "autopanel-gate.service"

// Core runs the core until SIGINT or SIGTERM. As root it runs the gate's
// unit; as any other user (a development run) the gate is started by hand,
// with autopanel --gate.
func Core(cfg Config, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var gc GateControl
	if os.Getuid() == 0 {
		gc = unitGate{unit: gateUnit}
	} else {
		log.Warn("not root: the gate is not started; run autopanel --gate as this user")
	}
	return CoreContext(ctx, cfg, log, gc)
}

// linkAccess is who may open the link socket. With a gate user configured
// (the units: the core is root, the gate is not), that user alone, through a
// socket its group can open in a directory its group can enter. With none,
// this process's own user: the gate then runs as the same one.
func linkAccess(cfg Config) (acc hostcontrol.Access, gid int, err error) {
	if cfg.GateUser == "" {
		return hostcontrol.Access{Concurrent: 64}, -1, nil
	}
	u, err := user.Lookup(cfg.GateUser)
	if err != nil {
		return acc, -1, fmt.Errorf("the gate's user %q: %w", cfg.GateUser, err)
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return acc, -1, fmt.Errorf("the gate's user %q has no numeric ids", cfg.GateUser)
	}
	return hostcontrol.Access{Peers: []int{uid}, Mode: 0o660, Concurrent: 64}, gid, nil
}

// CoreContext is Core until ctx ends, running the gate through gc (nil: not at all).
func CoreContext(ctx context.Context, cfg Config, log *slog.Logger, gc GateControl) error {
	if cfg.Email == "" {
		return errors.New("AUTOPANEL_ACME_EMAIL is required: the ACME account's contact")
	}

	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return err
	}
	st, err := store.Open(ctx, storeConfig(cfg))
	if err != nil {
		return err
	}
	defer st.Close()
	// The holder is the host, not the process: a restart after a crash takes its
	// own lease back at once instead of waiting out LeaseTTL. A second AutoPanel
	// on this host is caught by its live socket before it touches the lease.
	if hostcontrol.InUse(cfg.Socket) {
		return fmt.Errorf("an AutoPanel is already running on %s", cfg.Socket)
	}
	holder := leaseHolder()
	if err := st.Lease(ctx, holder); err != nil {
		return err
	}
	started := false
	defer func() {
		if started { // only an instance that fully started gives the store back
			_ = st.Release(context.Background(), holder)
		}
	}()

	// The core keeps a table too: it decides which names may have a
	// certificate, and it is what the gate is sent.
	table := gate.NewTable[http.Handler]()
	rev := newRevision(time.Now().Unix())
	streams := newStreamTable(time.Now().Unix())
	reload := func(ctx context.Context) error {
		snap, err := coreRoutes(ctx, cfg, st)
		if err != nil {
			return err
		}
		table.Swap(snap)
		rev.bump()
		return nil
	}
	if err := reload(ctx); err != nil {
		return fmt.Errorf("loading routes: %w", err)
	}

	vault := &keyslot.Vault{}
	if err := unlockWithKeyfile(ctx, cfg, st, vault); err != nil {
		if errors.Is(err, store.ErrNotInitialized) {
			return err
		}
		log.Warn("the vault stays locked until root logs in", "err", err)
	}
	sw := &certSwitch{cfg: cfg, st: st, vault: vault, table: table, log: log, events: newCertEvents(st.Audit)}
	if err := sw.rebuild(ctx); err != nil {
		return err
	}

	counts := &counters{}
	gm := gate.NewModule(st.Routes(), st.Domains(), reload)
	svcs := services.NewModule(st.Services(), serviceHost(cfg))
	svcs.SetAudit(st)
	svcs.SetBroken(st.Backups().StuckRestore) // one whose restore is stuck stays stopped
	// What an import left when the core stopped in it is settled before any
	// stack is added or applied.
	if err := svcs.Settle(ctx); err != nil {
		log.Warn("services: settling what an import left", "err", err)
	}
	page := &mailPage{} // the mail page's process; what it follows is set below, before mail's module runs
	mailMod := mail.NewModule(st.Mail(), mailVault{st: st, vault: vault}, st.Domains(), svcs,
		hostmail.New(cfg.Stacks, cfg.Services, cfg.GateUser), stalwart.Product{}, func(on bool) { switchStreams(streams)(on); page.look(ctx) }, log) // the one mail server: the only place that names it
	svcs.SetGuard(mailMod) // the stack named mail is AutoPanel's, and so are its loopback ports
	gm.SetDomainUsers(mailMod)
	mailMod.SetDNS(mailDNS{st: st, vault: vault})
	mailMod.SetCerts(mailCerts{sw: sw})
	mailMod.SetProxyProbe(counts.unproxied) // what the gate's probe of mail's ports found
	mailMod.SetAudit(st)                    // a repair's steps, each before it acts
	// A stack's sealed references read the vault under stack/ alone: AutoPanel's
	// own values (mail/apikey, the Cloudflare token) are outside it.
	svcs.SetSealed(func(ctx context.Context, name string) ([]byte, error) {
		if !strings.HasPrefix(name, "stack/") {
			return nil, mail.ErrNoSecret
		}
		return mailVault{st: st, vault: vault}.Get(ctx, name)
	})
	svcs.SetRegistries(stackRegistries{st: st, vault: vault})
	// The HTTPS API: off until sys.api.set names its host. The gate serves it;
	// its calls come back over the link.
	// The API's hosts, the applications' and the sites' are AutoPanel's own:
	// no route may hold one, and no two of them the same name.
	siteHosts := func() []string {
		ss, err := st.Sites().Sites(context.Background())
		if err != nil {
			return nil
		}
		var out []string
		for _, s := range ss {
			out = append(out, s.Host)
			if s.ContentHost != "" {
				out = append(out, s.ContentHost)
			}
		}
		return out
	}
	isSite := func(h string) bool {
		for _, s := range siteHosts() {
			if s == h {
				return true
			}
		}
		return false
	}
	apiMod := &apiModule{st: st, aud: st, log: log, covered: gm.Covered, changed: rev.bump,
		taken: func(h string) bool { return table.Holds(h) || mailMod.IsHost(h) || isSite(h) }}
	if err := apiMod.load(ctx); err != nil {
		return err
	}
	gm.SetReserved(func() []string { return append(apiMod.hosts(), siteHosts()...) })
	// The mail host and the API's host have certificates, though no route names them.
	sw.also = func(h string) bool { return mailMod.IsHost(h) || apiMod.IsHost(h) }
	sw.extra = func() []string { return append([]string{mailMod.HostName()}, apiMod.hosts()...) }
	// The firewall: one lock for every change, and what a change left when
	// the core stopped in it settled before anything else changes it.
	mailOn := func(ctx context.Context) bool { _, ok, _ := st.Mail().State(ctx); return ok }
	fwm := corefw.New(firewallHost(), st, readListeners, firewallUses(cfg, mailOn, st.Services(), st.Forwards()), log)
	if err := fwm.Settle(ctx); err != nil {
		log.Warn("firewall: settling what an earlier change left", "err", err)
	}
	svcs.SetFirewall(fwm)    // a stack's apply opens the ports it chose; its removal closes them
	mailMod.SetFirewall(fwm) // mail's set-up opens its four ports; mail.remove closes them
	sys := &sysModule{cfg: cfg, sampler: sysinfo.NewSampler(), table: table, engine: st.Engine(), started: time.Now(), challenge: sw.Challenge, ca: sw.CA,
		st: st, log: log, counts: counts, listeners: readListeners, sshLogins: readSSHLogins, firewall: fwm.Read, gate: gc, serviceUsers: svcs.Users,
		moreChecks: ownerChecks(mailOn, st.Services(), st.Forwards(), st), certRows: sw.rows, mailFindings: mailMod.Findings}
	if sys.updates, err = newUpdates(ctx, st, log); err != nil {
		return err
	}
	sys.updates.mail = mailMod.Standing
	am, err := auth.New(st.Users(), st, st, vault, func(ctx context.Context) {
		if err := sw.rebuild(ctx); err != nil {
			log.Error("certificates after unlock", "err", err)
		}
	}, keyslot.DefaultParams)
	if err != nil {
		return err
	}
	// The control socket: this user's processes only, so root's under the unit.
	// A privileged verb's entry goes to the store's audit log before it runs.
	apiMod.auth = am
	svcs.SetLimits(am) // a token of one stack, and the stack a deploy names
	// The browser sessions: the applications' hosts make them, and the users'
	// module ends them when a user changes.
	apiMod.logins = am
	apiMod.sessions = auth.NewSessions(st.Sessions())
	apiMod.apps = []webApp{
		// Whatever the join's state is: the page says what is wrong with it.
		{"mail", func(ctx context.Context, u auth.User) (bool, error) {
			_, has, err := st.Mail().BoxOf(ctx, u.ID)
			return has, err
		}},
		{"drive", func(ctx context.Context, _ auth.User) (bool, error) { return driveSwitch{st}.On(ctx) }},
	}
	am.SetSessions(apiMod.sessions)
	// Port forwards: the gate carries them beside mail's ports.
	fm := forward.NewModule(st.Forwards(), forwardHost{fw: firewallHost()}, forwardReserved(cfg), nil)
	sendForwards := forwardStreams(fm, streams)
	fm.SetReload(sendForwards)
	fm.SetFirewall(fwm)
	if err := sendForwards(ctx); err != nil {
		return fmt.Errorf("loading the port forwards: %w", err)
	}
	// Tunnel agents: the gate is told when a key appears or goes.
	agentsRev := newRevision(time.Now().Unix())
	tm := coretunnel.NewModule(st.Tunnels(), func(context.Context) error { agentsRev.bump(); return nil }, counts.tunnelStatus)
	sys.deployChecks = deployChecks(st.Services())
	sys.tunnelChecks = tunnelChecks(st.Routes(), st.Forwards(), counts.tunnelStatus)
	sys.busyChecks = busyChecks(counts)
	// The site: public documents are built when a kit is named; held ones are
	// stored and not yet served.
	siteMod := coresite.NewModule(st.Sites(), sitePeople{am})
	builds, err := siteBuilds(cfg, st.Sites(), log)
	if err != nil {
		return err
	}
	if builds != nil {
		siteMod.SetBuilds(builds)
	}
	siteMod.SetThemeReader(readTheme)
	siteMod.SetHosts(func(ctx context.Context) error {
		if err := reload(ctx); err != nil {
			return err
		}
		keepSiteUnit(ctx, st.Sites().Sites, apiMod.appHosts, log)
		return nil
	}, func(h string) bool { return table.Holds(h) || mailMod.IsHost(h) || apiMod.IsHost(h) })
	apiMod.hosted = func(ctx context.Context) {
		keepSiteUnit(ctx, st.Sites().Sites, apiMod.appHosts, log)
		page.look(ctx)
	}
	// Held documents: the serving process asks on a socket of its own; a
	// member is known by the app host's session, found valid at each question.
	siteMod.SetReaders(siteReaders(apiMod))
	siteMod.SetWeak(func(pass string) bool { return auth.Weak("", pass) })
	if err := serveSiteAuth(ctx, siteMod, log); err != nil {
		return fmt.Errorf("the site's auth socket: %w", err)
	}
	keepSiteUnit(ctx, st.Sites().Sites, apiMod.appHosts, log)
	// The mail page: its process asks whose mailbox a request is for, on a
	// socket of its own.
	page.wanted = func(ctx context.Context) (bool, error) { return mailPageWanted(ctx, st.Mail().State, apiMod) }
	page.keeper = keepMailUnit(page.wanted, log)
	if err := serveMailCore(ctx, mailCore{api: apiMod, mail: mailMod, log: log}, log); err != nil {
		return fmt.Errorf("the mail page's socket: %w", err)
	}
	page.keeper.follow(ctx) // after its socket is there to be asked
	// The drive: its folders, shares and quotas, and the life of an upload.
	// It is off until an administrator turns it on.
	drives := coredrive.New(st.Drives(), coredrive.DefaultLimits(), driveSessionLive)
	driveMod := coredrive.NewModule(drives, drivePeople{am}, driveSwitch{st})
	buckets := coredrive.NewBuckets(driveVault{st: st, vault: vault}, st.Drives(), driveProbe{log}, driveSwitch{st})
	buckets.SetTaken(backupSettings{st: st, vault: vault}.holds)
	driveMod.SetBuckets(buckets)
	sys.driveChecks = driveChecks(drives, buckets, log)
	// Its process asks on a socket of its own.
	driveKeeper := keepDriveUnit(func(ctx context.Context) (bool, error) { return driveWanted(ctx, driveSwitch{st}, drives) }, log)
	if err := serveDriveCore(ctx, driveCore{drive: drives, sw: driveSwitch{st}, keep: buckets, api: apiMod, log: log, turned: driveKeeper.turned}, log); err != nil {
		return fmt.Errorf("the drive's socket: %w", err)
	}
	driveMod.SetTurned(driveKeeper.turned)
	driveMod.SetHalt(driveKeeper.halt)
	driveMod.SetDeviceHost(func() string { return apiMod.appHostOf(hostgate.HostDevices) })
	driveKeeper.follow(ctx) // after its socket is there to be asked
	memMod := memoryOf(st.Memory(), st.Services(), am)
	sys.memoryFindings = memMod.Findings
	backupMod := backupsOf(cfg, st, vault, svcs, seesStacks(am), log)
	sys.backupFindings = backupMod.Findings
	mods := controlModules(am, gm, fm, tm, &certsModule{sw: sw}, sys, firewallModule{fwm}, servicesModule{svcs}, mailMod, apiMod, siteMod, driveMod, memMod, backupMod)
	if err := apiMod.serve(mods...); err != nil {
		return err
	}
	ctl, err := hostcontrol.Listen(cfg.Socket, log, hostcontrol.Access{Audit: st, Authorizer: am}, mods...)
	if err != nil {
		return err
	}
	acc, gid, err := linkAccess(cfg)
	if err != nil {
		return err
	}
	if gid >= 0 { // the gate's group may enter the link's directory, and nothing more
		dir := filepath.Dir(cfg.LinkSocket)
		if err := os.Chown(dir, 0, gid); err != nil {
			return err
		}
		if err := os.Chmod(dir, 0o750); err != nil {
			return err
		}
	}
	lnk, err := hostcontrol.Listen(cfg.LinkSocket, log, acc, &linkModule{cfg: cfg, table: table, rev: rev, sw: sw, counts: counts, streams: streams, api: apiMod}, apiLink{apiMod}, tunnelLink{m: tm, rev: agentsRev})
	if err != nil {
		return err
	}
	if gid >= 0 {
		if err := os.Chown(cfg.LinkSocket, 0, gid); err != nil {
			return err
		}
	}
	started = true

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	run := func(name string, fn func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(ctx); err != nil && !errors.Is(err, context.Canceled) {
				errs <- fmt.Errorf("%s: %w", name, err)
				cancel()
			}
		}()
	}
	// The deploys are the core's, not a call's: they end with it, and what one
	// that stopped left under way is brought to an end now.
	svcs.SetLife(ctx)
	if err := svcs.SettleDeploys(ctx); err != nil { // before a verb is served
		log.Error("services: settling the deploys the last core left", "err", err)
	}
	run("deploys", func(ctx context.Context) error {
		<-ctx.Done()
		svcs.DeploysEnd() // before the store closes
		return nil
	})
	if os.Getuid() == 0 { // it stops stacks and starts units
		run("backups", backupMod.Serve)
	}
	run("control", ctl.Run)
	run("link", lnk.Run)
	run("lease", func(ctx context.Context) error { return renewLease(ctx, st, holder) })
	if builds != nil {
		run("site builds", func(ctx context.Context) error { builds.Run(ctx); return nil })
	}
	run("drive pass", func(ctx context.Context) error {
		return tidyDrives(ctx, tidied{drives, driveKeeper.turned}, driveTidyEvery, log)
	})
	run("updates", func(ctx context.Context) error { sys.updates.Run(ctx); return nil })
	if os.Getuid() == 0 { // every unit's cgroup and the whole journal: root's to read
		keeper := memory.NewKeeper(hostmemory.New(stackIDs(st.Services())), st.Memory(), log)
		memMod.Watched()
		run("memory", func(ctx context.Context) error { keeper.Run(ctx); return nil })
	}
	if os.Getuid() == 0 { // mail runs a stack and loads a kernel rule: root's work
		run("mail", mailMod.Run)
	}
	log.Info("autopanel core serving", "socket", cfg.Socket, "link", cfg.LinkSocket,
		"store", st.Engine(), "ca", sw.CA(), "challenge", sw.Challenge(), "routes", len(table.Routes()))
	if gc != nil {
		// The sockets answer: the gate may start. A gate already running (the
		// core restarted under it) is left as it is, and reconnects.
		run("gate start", func(ctx context.Context) error {
			if err := gc.Start(ctx); err != nil && ctx.Err() == nil {
				log.Error("the gate did not start; the panel still answers", "err", err)
			}
			return nil
		})
	}
	<-ctx.Done()
	wg.Wait()
	close(errs)
	return <-errs // nil on a clean stop
}

// renewLease keeps the store's lease live; losing it stops AutoPanel, since
// another may now hold the store.
func renewLease(ctx context.Context, st *store.Store, holder string) error {
	t := time.NewTicker(store.LeaseTTL / 4)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if err := st.Renew(ctx, holder); err != nil && ctx.Err() == nil {
				return err
			}
		}
	}
}
