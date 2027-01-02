package mail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	"github.com/yongjohnlee80/autopanel/core/mail/provider/memory"
	"github.com/yongjohnlee80/autopanel/core/services"
)

// moveWorld is a host in which a mail server is moved: its folders, what runs
// on which, and the gate's doors. It outlives a core: a test stops one at any
// of the steps and starts another on the same world. What must never be is
// said in wrong, at the moment it is.
type moveWorld struct {
	mu sync.Mutex
	t  *testing.T

	folders map[string]*data // "stack", "stack.next", "stack.before"
	def     string           // the image of the definition as it is written
	applied string           // the image of the units
	defLow  bool             // the definition is the one with less memory
	low     bool             // and so are the units
	stopped bool             // the stack does not start at a boot
	runs    string           // the image that serves the stack, "" for none
	trial   string           // the image that runs as the trial
	pulled  bool
	doors   bool
	deploys bool // a deploy of the stack is under way
	shuts   int  // how often the doors were closed
	room    int64
	asked   int // how often the trial was looked at

	n, dieAt int  // the steps taken, and the one the core dies at (0: none)
	late     bool // it dies after the step took effect
	dead     bool

	broken  string // what the new image does: "ends", "quits", "never starts", "silent", "forgets"
	failing map[string]int
	loose   string // what was done to the host and may be on no disk yet
	lost    string // the step whose record is written and whose answer is lost
	unread  int    // how often the store cannot be read after that
	onTrial func() // called while the trial runs
	onRead  func() // called when the record was read, before it is answered
	sick    bool   // the server is ended again and again until it has all it is given, and answers now and then
	refuses bool   // it takes no settings
	calls   int    // what a sick server was asked
	pin     string // the image a later AutoPanel pins, "" for this one's
	wrong   []string
}

// data is a folder's: which image opened it last, and the mail in it.
type data struct {
	openedBy string
	mail     []string
	file     string // the settings it starts with
	tuned    bool   // and those its API took
}

func newMoveWorld(t *testing.T) *moveWorld {
	return &moveWorld{t: t, folders: map[string]*data{"stack": {openedBy: memory.Old, mail: []string{"kept"}, file: "mine"}},
		defLow: true, low: true, def: memory.Old, applied: memory.Old, runs: memory.Old, doors: true, room: 1 << 40, failing: map[string]int{}}
}

var errDead = errors.New("the core is not there any more")

// step is one thing done to the host: counted, and where a core may die.
func (w *moveWorld) step(name string, do func() error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dead {
		return errDead
	}
	w.n++
	if w.n == w.dieAt {
		w.dead = true
		if w.late {
			_ = do()
			w.look(name)
		}
		return errDead
	}
	if w.failing[name] > 0 {
		w.failing[name]--
		return errors.New(name + " failed")
	}
	err := do()
	w.look(name)
	return err
}

// look says what may be at no moment.
func (w *moveWorld) look(after string) {
	say := func(f string, a ...any) {
		w.wrong = append(w.wrong, fmt.Sprintf("after %s: ", after)+fmt.Sprintf(f, a...))
	}
	if w.runs != "" && w.trial != "" {
		say("the server and the trial run at once")
	}
	if w.doors && (w.trial != "" || w.runs == "" && w.folders["stack.next"] != nil) {
		say("the doors are open in the middle of a move")
	}
	live := w.folders["stack"]
	if w.runs == memory.Old && live != nil && live.openedBy == memory.Image {
		say("the old server was started on data the new one had opened")
	}
}

func (w *moveWorld) open(folder, image string) {
	if d := w.folders[folder]; d != nil {
		if image == memory.Old && d.openedBy == memory.Image {
			w.wrong = append(w.wrong, "the old server opened data the new one had")
		}
		d.openedBy = image
	}
}

// boot starts the host again: what is enabled runs, a trial does not.
func (w *moveWorld) boot() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.trial, w.runs, w.doors = "", "", false
	if !w.stopped {
		w.runs = w.applied
		w.open("stack", w.applied)
	}
}

type moveStacks struct {
	*fakeStacks
	w *moveWorld
}

func (s moveStacks) CheckDraft(_ context.Context, _ string, compose []byte) (services.Review, error) {
	return services.Review{SHA256: "sha of " + imageOf(compose) + lowOf(isLow(compose)), Findings: []services.Finding{}}, nil
}
func (s moveStacks) Check(context.Context, string) (services.Review, error) {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	return services.Review{SHA256: "sha of " + s.w.def + lowOf(s.w.defLow), Findings: []services.Finding{}}, nil
}
func (s moveStacks) Apply(_ context.Context, _, accept string) error {
	return s.w.step("Apply", func() error {
		if accept != "sha of "+s.w.def+lowOf(s.w.defLow) {
			return services.ErrChanged
		}
		s.w.applied, s.w.low = s.w.def, s.w.defLow
		return nil
	})
}
func (s moveStacks) Stop(context.Context, string) error {
	return s.w.step("Stop", func() error { s.w.runs, s.w.stopped = "", true; return nil })
}
func (s moveStacks) Start(context.Context, string) error {
	return s.w.step("Start", func() error {
		if s.w.trial != "" {
			return errors.New("the ports are taken")
		}
		if s.w.folders["stack"] == nil {
			return errors.New("there is no folder to mount")
		}
		s.w.runs, s.w.stopped = s.w.applied, false
		s.w.open("stack", s.w.applied)
		return nil
	})
}
func (s moveStacks) Up(context.Context, string) (string, int64, error) {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	if s.w.runs == "" || s.w.ill() {
		return "applied", 0, nil
	}
	return "applied", time.Now().Unix() + 1, nil
}
func (s moveStacks) Reserve(_ context.Context, _ string, hold func() error) error {
	s.w.mu.Lock()
	deploys := s.w.deploys
	s.w.mu.Unlock()
	if deploys {
		return services.ErrDeploying
	}
	return hold()
}
func (s moveStacks) PullImage(_ context.Context, _, ref string) error {
	return s.w.step("PullImage", func() error { s.w.pulled = ref == memory.Image; return nil })
}
func (s moveStacks) TrialStart(_ context.Context, _ string, compose []byte, dir string) error {
	return s.w.step("TrialStart", func() error {
		if s.w.runs != "" || !s.w.pulled || s.w.folders[dir] == nil {
			return fmt.Errorf("a trial with %q running, pulled %v, its data %v", s.w.runs, s.w.pulled, s.w.folders[dir])
		}
		for _, p := range Ports {
			if strings.Contains(string(compose), fmt.Sprint(p.Loopback)) {
				return fmt.Errorf("the trial is reached at mail's port %d", p.Loopback)
			}
		}
		s.w.trial = imageOf(compose)
		s.w.open(dir, s.w.trial)
		s.w.loose = "what the trial wrote"
		return nil
	})
}
func (s moveStacks) TrialRuns(context.Context, string, []byte, string) (up, failed bool, err error) {
	if s.w.onTrial != nil {
		s.w.onTrial()
	}
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	s.w.asked++
	switch {
	case s.w.trial == "" || s.w.broken == "never starts" || s.w.asked < 3: // systemd has it still to start
		return false, false, nil
	case s.w.broken == "ends":
		return false, true, nil
	case s.w.broken == "quits":
		return s.w.asked < 5, false, nil
	}
	return true, false, nil
}
func (s moveStacks) TrialStop(context.Context, string, []byte, string) error {
	return s.w.step("TrialStop", func() error { s.w.trial = ""; return nil })
}

func isLow(compose []byte) bool { return strings.Contains(string(compose), "mem_limit: 250m") }

func lowOf(low bool) string {
	if low {
		return ", low"
	}
	return ""
}

// ill reports whether the server that runs is being ended again and again: it
// is, if it ever is, until it has everything it is given.
func (w *moveWorld) ill() bool {
	d := w.folders["stack"]
	return w.sick && (w.low || d.file != "tuned mine" || !d.tuned)
}

func (s moveStacks) Stopped(context.Context, string) (bool, error) {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	return s.w.stopped, nil
}
func (s moveStacks) Restart(context.Context, string) error {
	return s.w.step("Restart", func() error { return nil })
}

func imageOf(compose []byte) string {
	for _, image := range []string{memory.Old, memory.Image} {
		if strings.Contains(string(compose), image) {
			return image
		}
	}
	return ""
}

type moveHost struct {
	*fakeHost
	w *moveWorld
	m func() *Module
}

func (h moveHost) Definition(context.Context) ([]byte, error) {
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	return h.m().composeOf(form{h.w.def, h.w.defLow}, ""), nil
}
func (h moveHost) WriteDefinition(_ context.Context, b []byte) error {
	return h.w.step("WriteDefinition", func() error { h.w.def, h.w.defLow, h.w.loose = imageOf(b), isLow(b), "the definition"; return nil })
}
func (h moveHost) StartFile(_ context.Context, dir, _ string) ([]byte, error) {
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	return []byte(h.w.folders[dir].file), nil
}
func (h moveHost) PutStartFile(_ context.Context, dir, _ string, content []byte) error {
	return h.w.step("PutStartFile", func() error {
		if dir == "stack" && h.w.runs != "" {
			h.w.wrong = append(h.w.wrong, "the settings of a server that runs were changed")
		}
		h.w.folders[dir].file, h.w.loose = string(content), "the settings"
		return nil
	})
}
func (h moveHost) Settled(context.Context) error {
	return h.w.step("Settled", func() error { h.w.loose = ""; return nil })
}
func (h moveHost) DataSize(context.Context) (int64, int64, error) { return 1 << 30, h.w.room, nil }
func (h moveHost) CopyData(context.Context) error {
	return h.w.step("CopyData", func() error {
		if h.w.runs != "" {
			h.w.wrong = append(h.w.wrong, "data in use was copied")
		}
		c := *h.w.folders["stack"]
		c.mail = slices.Clone(c.mail)
		h.w.folders["stack.next"] = &c
		delete(h.w.folders, "stack.before")
		return nil
	})
}
func (h moveHost) DropCopy(context.Context) error {
	return h.w.step("DropCopy", func() error { delete(h.w.folders, "stack.next"); return nil })
}
func (h moveHost) SwapData(context.Context) error {
	return h.w.step("SwapData", func() error {
		if h.w.runs != "" || h.w.trial != "" {
			h.w.wrong = append(h.w.wrong, "folders in use were swapped")
		}
		f := h.w.folders
		if f["stack.next"] == nil {
			if f["stack.before"] == nil {
				return errors.New("no copy")
			}
			return nil
		}
		f["stack.before"], f["stack"] = f["stack"], f["stack.next"]
		delete(f, "stack.next")
		h.w.loose = "the swap"
		return nil
	})
}

// moveStore is the store: it outlives a core too.
type moveStore struct {
	*fakeStore
	w *moveWorld
}

func (s moveStore) SetUpdating(ctx context.Context, record string) error {
	err := s.w.step("SetUpdating", func() error {
		if done := strings.Contains(record, `"step":""`) || strings.Contains(record, `"step":"setting"`) || strings.Contains(record, `"step":"moving"`) && !strings.Contains(record, `"why"`); done && s.w.loose != "" {
			s.w.wrong = append(s.w.wrong, s.w.loose+" may be on no disk, and the store says it is done")
		}
		return s.fakeStore.SetUpdating(ctx, record)
	})
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	if s.w.lost != "" && strings.Contains(record, `"step":"`+s.w.lost+`"`) {
		s.w.lost = ""
		return errors.New("the connection was lost before the answer")
	}
	return err
}

func (s moveStore) Updating(ctx context.Context) (string, error) {
	record, err := s.fakeStore.Updating(ctx)
	s.w.mu.Lock()
	hook := s.w.onRead
	if s.w.lost == "" && s.w.unread > 0 {
		s.w.unread--
		err = errors.New("the store does not answer")
	}
	s.w.mu.Unlock()
	if hook != nil {
		hook()
	}
	return record, err
}

// moveServer answers for the server at the port it is asked at.
type moveServer struct {
	provider.Server
	w     *moveWorld
	trial bool // asked at the trial's port
}

func (s moveServer) up() error {
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	if s.w.dead {
		return errDead
	}
	if s.trial && s.w.trial == "" || !s.trial && s.w.runs == "" || s.trial && (s.w.broken == "silent" || s.w.broken == "quits") {
		return errors.New("connection refused")
	}
	if !s.trial && s.w.broken == "dumb" && !s.w.low {
		return errors.New("connection refused")
	}
	if s.w.calls++; !s.trial && s.w.ill() && s.w.calls%5 != 0 {
		return errors.New("connection reset")
	}
	return nil
}
func (s moveServer) folder() *data {
	if s.trial {
		return s.w.folders["stack.next"]
	}
	return s.w.folders["stack"]
}
func (s moveServer) Tune(context.Context) error {
	if err := s.up(); err != nil {
		return err
	}
	return s.w.step("Tune", func() error {
		if s.w.refuses {
			return errors.New("connection reset")
		}
		s.folder().tuned = true
		return nil
	})
}
func (s moveServer) Tuned(context.Context) (bool, error) {
	if err := s.up(); err != nil {
		return false, err
	}
	s.w.mu.Lock()
	defer s.w.mu.Unlock()
	return s.folder().tuned, nil
}
func (s moveServer) Domains(ctx context.Context) ([]provider.Domain, error) {
	if err := s.up(); err != nil {
		return nil, err
	}
	return []provider.Domain{{ID: "d", Name: "example.net"}}, nil
}
func (s moveServer) DKIMKeys(context.Context) ([]provider.DKIMKey, error) {
	return []provider.DKIMKey{{ID: "k", DomainID: "d", Selector: "ap1"}}, s.up()
}
func (s moveServer) Accounts(context.Context) ([]provider.Account, error) {
	as := []provider.Account{{ID: "a", Address: "ana@example.net", Aliases: []provider.Alias{{Local: "anna", DomainID: "d"}}}, {ID: "b", Address: "ben@example.net"}}
	if s.trial && s.w.broken == "forgets" {
		as = as[1:]
	}
	return as, s.up()
}

type moveProduct struct {
	*memory.Product
	w *moveWorld
}

func (p moveProduct) Client(base string, key func(context.Context) (string, error)) provider.Server {
	return moveServer{p.Product.Client(base, key), p.w, base != ManageURL()}
}

func (p moveProduct) Image() string {
	if p.w.pin != "" {
		return p.w.pin
	}
	return p.Product.Image()
}
func (p moveProduct) Moves() map[string]string {
	out := p.Product.Moves()
	if p.w.pin != "" {
		out[memory.Image] = "v2"
	}
	return out
}
func (p moveProduct) Compose(st provider.Stack) []byte {
	if st.Image == "" {
		st.Image = p.Image()
	}
	return p.Product.Compose(st)
}

// core starts a core on the world, as the host's next start of it.
func (w *moveWorld) core(st *fakeStore) *Module {
	var m *Module
	on := func(b bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !w.dead {
			w.doors = b
			if !b {
				w.shuts++
			}
			w.look("the doors")
		}
	}
	v := &fakeVault{m: map[string][]byte{sealedKey: []byte("the-key")}}
	m = NewModule(moveStore{st, w}, v, fakeRegistry{"example.net"}, moveStacks{&fakeStacks{}, w}, moveHost{&fakeHost{}, w, func() *Module { return m }},
		moveProduct{&memory.Product{Server: memory.New(), Key: "the-key"}, w}, on, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return m
}

// quickMoves shortens what a move waits between two looks. How long a trial is waited for is left long:
// a move that goes well takes none of it, and on a busy machine the test may stand still for longer than
// any short time. A test of a trial that never comes shortens that one itself.
func quickMoves(t *testing.T) {
	r, l, tr, tb, le := restartTimeout, listenersOpen, trialTime, trialBegin, lookEvery
	an, tu, st := answerTime, tuneTime, steadyTime
	answerTime, tuneTime, steadyTime = 100*time.Millisecond, 100*time.Millisecond, -time.Minute
	restartTimeout, listenersOpen, trialTime, trialBegin, lookEvery = 200*time.Millisecond, 0, time.Minute, time.Minute, 2*time.Millisecond
	t.Cleanup(func() {
		restartTimeout, listenersOpen, trialTime, trialBegin, lookEvery = r, l, tr, tb, le
		answerTime, tuneTime, steadyTime = an, tu, st
	})
}

func setUpStore() *fakeStore {
	return &fakeStore{state: &State{Host: "mail.example.net", CreatedAt: 1, Bootstrapped: 1}}
}

// moved runs a whole move, and answers how it ended.
func (w *moveWorld) move(m *Module) (UpdateState, error) {
	w.t.Helper()
	ctx := context.Background()
	c, err := m.updateCheck(ctx, struct{}{})
	if err != nil {
		return c, err
	}
	if _, err := m.update(ctx, UpdateAsk{Accept: c.Accept}); err != nil {
		return c, err
	}
	m.movers.Wait()
	return m.updateCheck(ctx, struct{}{})
}

// mustBe checks a world at rest: one server, on data of its own, whole.
func (w *moveWorld) mustBe(image, why string) {
	w.t.Helper()
	live := w.folders["stack"]
	switch {
	case w.runs != image || w.def != image || w.applied != image || w.stopped || w.trial != "":
		w.t.Errorf("%s: %q runs, defined %q, applied %q, stopped %v, trial %q; want %q", why, w.runs, w.def, w.applied, w.stopped, w.trial, image)
	case live == nil || live.openedBy != image || !slices.Equal(live.mail, []string{"kept"}):
		w.t.Errorf("%s: its data is %+v", why, live)
	case image == memory.Image && (w.defLow || w.low || live.file != "tuned mine" || !live.tuned):
		w.t.Errorf("%s: it has less memory (defined %v, applied %v), or not its settings: %+v", why, w.defLow, w.low, live)
	case image == memory.Old && (!w.defLow || !w.low || live.file != "mine"):
		w.t.Errorf("%s: the old server is not as it was: defined low %v, applied low %v, %+v", why, w.defLow, w.low, live)
	case w.folders["stack.next"] != nil:
		w.t.Errorf("%s: the copy is left", why)
	case image == memory.Image && (w.folders["stack.before"] == nil || w.folders["stack.before"].openedBy != memory.Old):
		w.t.Errorf("%s: the data before is not kept as it was: %+v", why, w.folders["stack.before"])
	}
	if len(w.wrong) > 0 {
		w.t.Errorf("%s: %s", why, strings.Join(w.wrong, "; "))
	}
}

func TestTheMailServerIsMovedOnceItsTrialHasEverything(t *testing.T) {
	quickMoves(t)
	ctx := context.Background()
	w := newMoveWorld(t)
	m := w.core(setUpStore())
	c, err := m.updateCheck(ctx, struct{}{})
	if err != nil || !c.Available || !c.Enough || c.Runs != "v1" || c.Pinned != "v2" || c.Accept == "" || len(c.Plan) < 4 || c.Size != 1<<30 {
		t.Fatalf("before: %+v, %v", c, err)
	}
	if f := m.updateFindings(ctx); len(f) != 1 || f[0].ID != "mail-update" || f[0].Detail != "v1 → v2" || !f[0].Alert {
		t.Errorf("the host check before: %+v", f)
	}
	if _, err := m.update(ctx, UpdateAsk{Accept: "another"}); !errors.Is(err, ErrChanged) {
		t.Errorf("a review of something else: %v", err)
	}
	got, err := w.move(m)
	if err != nil || got.Outcome != endMoved || got.Step != "" || got.Available || got.Runs != "v2" || got.Kept != KeptDir {
		t.Errorf("after: %+v, %v", got, err)
	}
	if !m.settleUpdate(ctx) {
		t.Error("mail is not to be used after the move")
	}
	w.mustBe(memory.Image, "moved")
	if f := m.updateFindings(ctx); len(f) != 0 {
		t.Errorf("the host check after: %+v", f)
	}
	if _, err := m.update(ctx, UpdateAsk{Accept: c.Accept}); !errors.Is(err, ErrNoMove) {
		t.Errorf("once more: %v", err)
	}
}

// TestAMoveDoesNotCloseMailForADeploy: a deploy has the stack, and a move that
// closed the ports first would leave mail closed until the deploy has ended.
func TestAMoveDoesNotCloseMailForADeploy(t *testing.T) {
	quickMoves(t)
	w := newMoveWorld(t)
	w.deploys = true
	m := w.core(setUpStore())
	got, err := w.move(m)
	if err != nil || got.Outcome != endBack || got.Step != "" || !strings.Contains(got.Why, "being deployed") || !got.Available {
		t.Errorf("during a deploy: %+v, %v", got, err)
	}
	if w.shuts != 0 || !w.doors || m.updating.Load() {
		t.Errorf("mail's ports were closed %d times, and are open: %v; held: %v", w.shuts, w.doors, m.updating.Load())
	}
	w.mustBe(memory.Old, "during a deploy")
	w.deploys = false
	if got, err := w.move(m); err != nil || got.Outcome != endMoved {
		t.Errorf("after the deploy: %+v, %v", got, err)
	}
	w.mustBe(memory.Image, "after the deploy")
}

func TestATrialThatFailsLeavesTheOldServerAsItWas(t *testing.T) {
	quickMoves(t)
	for broken, want := range map[string]string{"ends": "ended by itself", "quits": "ended by itself", "never starts": "was not started", "silent": "did not answer", "forgets": "lacks the account ana@example.net, the alias anna@example.net of ana@example.net"} {
		trialTime, trialBegin = time.Minute, time.Minute
		switch broken {
		case "silent":
			trialTime = 60 * time.Millisecond
		case "never starts":
			trialBegin = 30 * time.Millisecond
		}
		w := newMoveWorld(t)
		w.broken = broken
		m := w.core(setUpStore())
		got, err := w.move(m)
		if err != nil || got.Outcome != endBack || !strings.Contains(got.Why, want) || !got.Available {
			t.Errorf("%s: %+v, %v", broken, got, err)
		}
		if !m.settleUpdate(context.Background()) {
			t.Errorf("%s: mail is not to be used after the way back", broken)
		}
		w.mustBe(memory.Old, broken)
	}
}

func TestAMoveIsRefusedBeforeAnythingIsStopped(t *testing.T) {
	quickMoves(t)
	ctx := context.Background()
	for name, spoil := range map[string]struct {
		do   func(w *moveWorld, m *Module, st *fakeStore)
		want error
	}{
		"no room":                 {func(w *moveWorld, _ *Module, _ *fakeStore) { w.room = 1 << 30 }, ErrNoRoom},
		"another's definition":    {func(w *moveWorld, _ *Module, _ *fakeStore) { w.def = "registry.invalid/other@sha256:1" }, ErrNoMove},
		"mail is not set up":      {func(_ *moveWorld, _ *Module, st *fakeStore) { st.state = nil }, ErrNotSetUp},
		"its set-up is not ended": {func(_ *moveWorld, _ *Module, st *fakeStore) { st.state.Bootstrapped = 0 }, ErrNotReady},
		"the store can forget":    {func(_ *moveWorld, _ *Module, st *fakeStore) { st.notLasting = errors.New("fsync is off") }, ErrNotLasting},
		"another change runs":     {func(_ *moveWorld, m *Module, _ *fakeStore) { m.pendMu.Lock() }, ErrUpdating},
	} {
		w, st := newMoveWorld(t), setUpStore()
		m := w.core(st)
		c, _ := m.updateCheck(ctx, struct{}{})
		spoil.do(w, m, st)
		if _, err := m.update(ctx, UpdateAsk{Accept: c.Accept}); !errors.Is(err, spoil.want) {
			t.Errorf("%s: %v; want %v", name, err, spoil.want)
		}
		if w.n != 0 {
			t.Errorf("%s: %d steps were taken", name, w.n)
		}
	}
}

// TestNothingOfMailsIsChangedInAMove: an account added to the old server while
// its copy is tried would be lost.
func TestNothingOfMailsIsChangedInAMove(t *testing.T) {
	w := newMoveWorld(t)
	m := w.core(setUpStore())
	m.updating.Store(true)
	if _, err := m.ready(context.Background()); !errors.Is(err, ErrUpdating) {
		t.Errorf("a change in a move: %v", err)
	}
}

// TestACoreThatStopsInAMoveTakesItUp: at each step there is, before it took
// effect and after, with the host started again or not. The move ends as one
// server on data of its own; the old one never opens what the new one did; and
// from the decision on it only goes forward.
func TestACoreThatStopsInAMoveTakesItUp(t *testing.T) {
	quickMoves(t)
	whole := newMoveWorld(t)
	if _, err := whole.move(whole.core(setUpStore())); err != nil || whole.n < 14 {
		t.Fatalf("a move takes %d steps, %v", whole.n, err)
	}
	for _, broken := range []string{"", "ends"} {
		ends := map[string]int{}
		for at := 1; at <= whole.n+4; at++ {
			for _, late := range []bool{false, true} {
				for _, boot := range []bool{false, true} {
					name := fmt.Sprintf("%q, stopped at step %d, done %v, the host started again %v", broken, at, late, boot)
					w, st := newMoveWorld(t), setUpStore()
					w.broken, w.dieAt, w.late = broken, at, late
					_, _ = w.move(w.core(st))
					decided := strings.Contains(st.updating, `"step":"moving"`) || strings.Contains(st.updating, endMoved)
					w.dieAt, w.dead = 0, false
					if boot {
						w.boot()
					}
					m := w.core(st)
					ok := false
					for range 5 {
						if ok = m.settleUpdate(context.Background()); ok {
							break
						}
					}
					if !ok {
						t.Errorf("%s: it does not come to an end: %s", name, st.updating)
						continue
					}
					want := memory.Old
					if decided {
						want = memory.Image
					}
					w.doors = true
					w.look("its end")
					w.mustBe(want, name)
					ends[want]++
				}
			}
		}
		if ends[memory.Old] == 0 || (broken == "") != (ends[memory.Image] > 0) {
			t.Errorf("%q: it ended %v", broken, ends)
		}
	}
}

// TestAStepThatFailsIsTriedAgain: after the decision a failure does not go
// back; before it, one in the way back is tried until the old server runs.
func TestAStepThatFailsIsTriedAgain(t *testing.T) {
	quickMoves(t)
	for _, c := range []struct {
		broken, fails, want string
	}{{"", "SwapData", memory.Image}, {"", "Apply", memory.Image}, {"", "Start", memory.Image}, {"ends", "DropCopy", memory.Old}, {"ends", "Start", memory.Old}} {
		w, st := newMoveWorld(t), setUpStore()
		w.broken, w.failing[c.fails] = c.broken, 2
		m := w.core(st)
		got, err := w.move(m)
		if err != nil || got.Step == "" {
			t.Errorf("%s fails: %+v, %v; want the move not at its end", c.fails, got, err)
		}
		if f := m.updateFindings(context.Background()); len(f) != 1 || f[0].ID != "mail-update-stuck" {
			t.Errorf("%s fails: the host check says %+v", c.fails, f)
		}
		if w.doors {
			t.Errorf("%s fails: the doors are open", c.fails)
		}
		for range 4 {
			if m.settleUpdate(context.Background()) {
				break
			}
		}
		w.mustBe(c.want, c.fails+" failed twice")
	}
}

// TestAMoveAndAPassDoNotMeet: a pass writes to the mail server, and can take
// minutes. A move waits for one that runs before it stops anything; and when
// the move ends the doors open, before the next pass and not after it.
func TestAMoveAndAPassDoNotMeet(t *testing.T) {
	quickMoves(t)
	w := newMoveWorld(t)
	m := w.core(setUpStore())
	in, out := make(chan struct{}), make(chan struct{})
	m.host.(moveHost).onIP = func() { in <- struct{}{}; <-out }
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { _ = m.Run(ctx); close(ended) }()
	defer func() { cancel(); <-ended }()
	wait := func(what string, c <-chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not come", what)
		}
	}
	wait("the first pass", in)

	c, err := m.updateCheck(ctx, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.update(ctx, UpdateAsk{Accept: c.Accept}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	w.mu.Lock()
	if w.runs != memory.Old || !w.doors || w.stopped {
		t.Error("the server was stopped under a pass")
	}
	w.mu.Unlock()
	out <- struct{}{}
	wait("the pass after the move", in) // and it is held there
	w.mu.Lock()
	if !w.doors || w.runs != memory.Image {
		t.Errorf("the move has ended: the doors are open %v, %q runs", w.doors, w.runs)
	}
	w.mu.Unlock()
	m.host.(moveHost).fakeHost.onIP = nil
	close(out)
}

// TestADecisionWhoseAnswerIsLostStands: the store took the decision and the
// connection ended before it said so. The move goes forward, at once or when
// the store can be read again; mail stays shut until then.
func TestADecisionWhoseAnswerIsLostStands(t *testing.T) {
	quickMoves(t)
	for _, unread := range []int{0, 1} {
		w, st := newMoveWorld(t), setUpStore()
		w.lost, w.unread = stepMove, unread
		m := w.core(st)
		if _, err := w.move(m); err != nil {
			t.Fatal(err)
		}
		if unread > 0 {
			if w.runs != "" || w.doors || w.folders["stack.next"] == nil || !strings.Contains(st.updating, `"step":"moving"`) {
				t.Errorf("not known yet: %q runs, doors %v, folders %v, %s", w.runs, w.doors, w.folders, st.updating)
			}
			if !m.settleUpdate(context.Background()) {
				t.Errorf("the store answers again: %s", st.updating)
			}
		}
		w.mustBe(memory.Image, fmt.Sprintf("the answer lost, the store unread %d times", unread))
	}
}

// TestAMoveEndsWithWhatWasAccepted: another AutoPanel takes up a move that was
// decided. It ends it with the version that was accepted and tried, not with
// its own; and not at all when it would write another definition.
func TestAMoveEndsWithWhatWasAccepted(t *testing.T) {
	quickMoves(t)
	for _, other := range []bool{false, true} {
		w, st := newMoveWorld(t), setUpStore()
		w.failing["SwapData"] = 1
		if got, err := w.move(w.core(st)); err != nil || got.Step != stepMove {
			t.Fatalf("%+v, %v", got, err)
		}
		w.pin = "registry.invalid/mail@sha256:0000000000000000000000000000000000000000000000000000000000000002"
		if other {
			st.updating = strings.Replace(st.updating, `"def":"`, `"def":"0`, 1)
		}
		n := w.n
		m := w.core(st)
		if done := m.settleUpdate(context.Background()); done == other {
			t.Errorf("another definition %v: ended %v: %s", other, done, st.updating)
		}
		if !other {
			w.mustBe(memory.Image, "ended by a later AutoPanel")
			continue
		}
		if w.n != n+1 || w.folders["stack.next"] == nil || w.def != memory.Old { // why, in the store
			t.Errorf("%d steps were taken with another definition; folders %v, defined %q", w.n-n, w.folders, w.def)
		}
		if f := m.updateFindings(context.Background()); len(f) != 1 || !strings.Contains(f[0].Detail, "another than the one") {
			t.Errorf("the host check says %+v", f)
		}
	}
}

// TestTheDoorsFollowTheStoreAndNothingOlder: the loop read that no move holds
// mail, and a move begins before it acts on that. The ports end closed.
func TestTheDoorsFollowTheStoreAndNothingOlder(t *testing.T) {
	ctx := context.Background()
	w := newMoveWorld(t)
	m := w.core(setUpStore())
	read, on, shut := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w.onRead = func() { read <- struct{}{}; <-on }
	set := make(chan struct{})
	go func() { m.setDoors(ctx); close(set) }()
	<-read
	go func() {
		if err := m.shut(ctx, &Update{Was: memory.Old, To: memory.Image}, stepCopy); err != nil {
			t.Error(err)
		}
		close(shut)
	}()
	select {
	case <-shut:
	case <-time.After(30 * time.Millisecond):
	}
	close(on)
	<-set
	<-shut
	if w.doors {
		t.Error("the loop opened the ports that a move had closed")
	}
	// A core that has only started, and cannot read whether one runs: closed.
	w.onRead, w.doors, w.unread = nil, false, 2
	next := w.core(&fakeStore{state: setUpStore().state})
	if next.settleUpdate(ctx) {
		t.Error("mail is to be used though nobody can tell")
	}
	if next.setDoors(ctx); w.doors {
		t.Error("the ports were opened though nobody can tell")
	}
	if next.setDoors(ctx); !w.doors {
		t.Error("the ports stay closed once the store answers that no move runs")
	}
}

// TestNobodyElseStartsTheServerInAMove: through the services module's own
// verbs, as a person's call reaches them, in each step; and a store that
// cannot be read holds the stack too. The move's own calls are let through.
func TestNobodyElseStartsTheServerInAMove(t *testing.T) {
	m, svcs, st, _, _, mach := wired(t)
	ctx := context.Background()
	out, err := m.setup(ctx, SetupAsk{Host: "mail.example.net", Domain: "example.net"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.apply(ctx, Accept{Accept: out.SHA256}); err != nil {
		t.Fatal(err)
	}
	call := func(verb string) error {
		param := map[string]any{"name": Stack}
		if slices.Contains([]string{"services.apply", "services.prepare", "services.add"}, verb) {
			param["accept"] = "x"
		}
		for _, v := range svcs.Verbs() {
			if v.Verb == verb {
				_, err := v.Call(ctx, []any{param})
				return err
			}
		}
		t.Fatalf("no verb %s", verb)
		return nil
	}
	verbs := []string{"services.start", "services.stop", "services.restart", "services.pull", "services.deploy", "services.deploy.resolve", "services.apply", "services.prepare", "services.add"}
	for _, step := range []string{stepCopy, stepTry, stepMove, stepBack} {
		st.updating = `{"step":"` + step + `"}`
		starts := mach.starts
		for _, verb := range verbs {
			if err := call(verb); !errors.Is(err, services.ErrHeld) {
				t.Errorf("%s while the move is %s: %v", verb, step, err)
			}
		}
		if mach.starts != starts {
			t.Errorf("the server was started while the move is %s", step)
		}
		if err := svcs.Stop(ctx, Stack); err != nil {
			t.Errorf("the move's own stop: %v", err)
		}
		if err := svcs.Start(ctx, Stack); err != nil {
			t.Errorf("the move's own start: %v", err)
		}
	}
	st.updating = "{"
	if err := call("services.start"); err == nil {
		t.Error("it was started though nobody can tell whether a move runs")
	}
	for _, step := range []string{stepPull, stepEnded} {
		st.updating = `{"step":"` + step + `"}`
		if err := call("services.start"); err != nil {
			t.Errorf("a start while the move is %q: %v", step, err)
		}
	}
}

// TestAChangeAdmittedBeforeAMoveNeverReachesItsTrial: a call that was given
// the server before it was stopped goes on while the copy is tried. It fails,
// and is not done to a copy that may be thrown away.
func TestAChangeAdmittedBeforeAMoveNeverReachesItsTrial(t *testing.T) {
	quickMoves(t)
	ctx := context.Background()
	w := newMoveWorld(t)
	m := w.core(setUpStore())
	admitted, err := m.ready(ctx)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	w.onTrial = func() {
		asked++
		if _, err := admitted.Domains(ctx); err == nil {
			t.Error("the trial answered a call meant for the server before")
		}
	}
	if got, err := w.move(m); err != nil || got.Outcome != endMoved || asked == 0 {
		t.Fatalf("%+v, %v, asked %d times", got, err, asked)
	}
	if _, err := admitted.Domains(ctx); err != nil {
		t.Errorf("after the move: %v", err)
	}
}

// TestMailIsNotRemovedInAMove: also while a step that failed waits to be tried
// again, when the move has given its locks back. Ended, it is no hindrance.
func TestMailIsNotRemovedInAMove(t *testing.T) {
	m, svcs, st, _, _, _ := wired(t)
	ctx := context.Background()
	out, err := m.setup(ctx, SetupAsk{Host: "mail.example.net", Domain: "example.net"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.apply(ctx, Accept{Accept: out.SHA256}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{stepCopy, stepTry, stepMove, stepBack} {
		st.updating = `{"step":"` + step + `","why":"no room"}`
		if _, err := m.remove(ctx, RemoveAsk{LeaveRecords: true}); !errors.Is(err, ErrUpdating) {
			t.Errorf("removed while the move is %s: %v", step, err)
		}
	}
	if _, _, err := svcs.Up(ctx, Stack); err != nil || st.state == nil {
		t.Errorf("the stack is gone: %v, %+v", err, st.state)
	}
	st.updating = `{"step":"","outcome":"updated"}`
	if _, err := m.remove(ctx, RemoveAsk{LeaveRecords: true}); errors.Is(err, ErrUpdating) {
		t.Errorf("after the move: %v", err)
	}
}

// TestAMoveIsNotDecidedInAStoreThatCanForget: fsync was turned off while the
// copy was tried. The old server runs again.
func TestAMoveIsNotDecidedInAStoreThatCanForget(t *testing.T) {
	quickMoves(t)
	w, st := newMoveWorld(t), setUpStore()
	w.onTrial = func() { st.mu.Lock(); st.notLasting = errors.New("fsync is off"); st.mu.Unlock() }
	got, err := w.move(w.core(st))
	if err != nil || got.Outcome != endBack || !strings.Contains(got.Why, "fsync is off") {
		t.Errorf("%+v, %v", got, err)
	}
	w.mustBe(memory.Old, "the store can forget")
}
