package app

import (
	"context"
	"github.com/yongjohnlee80/autopanel/core/backup"
	"github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/memory"
	"log/slog"
	"net/http"
	"time"

	"github.com/yongjohnlee80/autopanel/core/gate"
	"github.com/yongjohnlee80/autopanel/internal/module"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
	"github.com/yongjohnlee80/autopanel/store"
)

// Version is set at build time (-ldflags "-X …/app.Version=…").
var Version = "dev"

// SiteKit is the site kit's image by its digest (name@sha256:…), set at build
// time by a release (-ldflags "-X …/app.SiteKit=…"): the image that release
// published, which holds the same scripts as this binary. It is empty in any
// other build.
var SiteKit = ""

// siteKitImage is the image a site is built in: the one AUTOPANEL_SITE_KIT
// names, or else the release's own. "" when neither names one: this core
// builds no site.
func siteKitImage() string { return env("AUTOPANEL_SITE_KIT", SiteKit) }

// sysModule is the sys.* verbs: what the panel's status bar and its System
// menu show (monitor.go).
type sysModule struct {
	cfg       Config
	table     *gate.Table[http.Handler]
	engine    string
	started   time.Time
	challenge func() string
	ca        func() string // the ACME directory in use: the panel's choice, or the configuration's

	st     *store.Store
	log    *slog.Logger
	counts *counters
	// The host reads, as fields so a test gives its own.
	listeners func(ctx context.Context) ([]sysinfo.Listener, error)
	sshLogins func(ctx context.Context, limit int) ([]sysinfo.SSHLogin, error)
	// gate runs the gate process's unit; nil when this core does not (a
	// development run).
	gate GateControl
	// serviceUsers are the deployed services' host users, each with its
	// service's name; nil when this core deploys none.
	serviceUsers func(ctx context.Context) (map[string]string, error)
	// firewall reads the host's firewall through its manager; nil when this
	// core reads none (a development run).
	firewall func(ctx context.Context) (sysinfo.Firewall, error)
	// moreChecks are the host checks other modules know (a stack's state,
	// mail's ports, a certificate's expiry); nil when none are wired.
	moreChecks func(ctx context.Context, fw sysinfo.Firewall) []Check
	// tunnelChecks is the check of the tunnels that routes and forwards
	// depend on. It does not wait on the firewall being readable.
	tunnelChecks func(ctx context.Context) []Check
	// deployChecks are the checks of the stacks' deploys that did not stay.
	deployChecks func(ctx context.Context) []Check
	// driveChecks are the checks of the drive's bucket and its figures.
	driveChecks func(ctx context.Context) []Check
	// memoryFindings is what the memory history shows; nil when none is kept.
	memoryFindings func(ctx context.Context) ([]memory.Finding, error)
	backupFindings func(ctx context.Context) ([]backup.Finding, error)
	// busyChecks is the check of what the gate refused at its limits.
	busyChecks func(ctx context.Context) []Check
	// certRows are the certificates' states, for their host checks; nil
	// when none are wired.
	certRows func(ctx context.Context) []CertRow
	// mailFindings are mail's own host checks; nil in a test without mail.
	mailFindings func(ctx context.Context) []mail.Finding
	// updates knows the newest release; nil where no verb runs (the list of
	// contracts).
	updates *updates
	// sampler answers each metrics read with the host's rates since the read
	// before it, whoever made that one.
	sampler *sysinfo.Sampler
}

// Status is sys.status's answer.
type Status struct {
	Version   string `json:"version"`
	HTTPS     string `json:"https"`
	HTTP      string `json:"http"`
	Store     string `json:"store"`
	CA        string `json:"ca"`
	Challenge string `json:"challenge"`
	Routes    int    `json:"routes"`
	Uptime    string `json:"uptime"`
}

func (m *sysModule) Name() string { return "sys" }

func (m *sysModule) Errors() []module.PublicError {
	return []module.PublicError{
		{Err: errBadPref, Code: -32180, Name: "sys.bad_preference", Message: "a preference is a name of letters, digits and underscores"},
		{Err: sysinfo.ErrUnsupported, Code: -32181, Name: "sys.unsupported", Message: "this host has no source for it"},
		{Err: errNoGateControl, Code: -32182, Name: "sys.no_gate_control", Message: "this core does not run the gate's unit; start and stop the gate by hand"},
		{Err: errGateControl, Code: -32183, Name: "sys.gate_control_failed", Message: "the gate's unit did not do it; the core's log says why"},
		{Err: errUpdateOff, Code: -32293, Name: "sys.update_off", Message: "the check for a newer release is off; turn it on first"},
	}
}

func (m *sysModule) Verbs() []module.Verb {
	return append([]module.Verb{aliveVerb(false), module.Handle(module.Contract{Verb: "sys.status", Session: true, Public: true, Discloses: module.Plain, Since: 1,
		Result: "{version, https, http, store, ca, challenge, routes, uptime}",
		Doc:    "The running AutoPanel: its listeners, store, certificate issuer and route count."}, m.status)}, append(append(m.monitorVerbs(), m.checkVerbs()...), m.updateVerbs()...)...)
}

func (m *sysModule) status(context.Context, struct{}) (Status, error) {
	return Status{Version: Version, HTTPS: m.cfg.HTTPSAddr, HTTP: m.cfg.HTTPAddr, Store: m.engine, CA: m.ca(),
		Challenge: m.challenge(), Routes: len(m.table.Routes()), Uptime: time.Since(m.started).Round(time.Second).String()}, nil
}
