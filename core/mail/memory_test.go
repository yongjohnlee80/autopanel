package mail

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/mail/provider/memory"
	"github.com/yongjohnlee80/autopanel/core/services"
)

// lowWorld is a host whose mail server is this AutoPanel's version, with the
// memory an earlier one gave it.
func lowWorld(t *testing.T) *moveWorld {
	w := newMoveWorld(t)
	w.def, w.applied, w.runs, w.folders["stack"].openedBy = memory.Image, memory.Image, memory.Image, memory.Image
	return w
}

// has checks a world at rest: one server, in use, its mail whole and nothing
// beside it; given says whether it has more memory and every setting of it.
func (w *moveWorld) has(image string, given bool, why string) {
	w.t.Helper()
	d, file := w.folders["stack"], "mine"
	if given {
		file = "tuned mine"
	}
	if w.runs != image || w.applied != image || w.def != image || w.stopped || len(w.folders) != 1 || !slices.Equal(d.mail, []string{"kept"}) {
		w.t.Errorf("%s: %q runs, applied %q, defined %q, stopped %v, folders %v, mail %v", why, w.runs, w.applied, w.def, w.stopped, w.folders, d.mail)
	}
	if w.low == given || w.defLow == given || d.file != file || d.tuned != given {
		w.t.Errorf("%s: given %v is wanted; applied low %v, defined low %v, %+v", why, given, w.low, w.defLow, *d)
	}
	if len(w.wrong) > 0 {
		w.t.Errorf("%s: %s", why, strings.Join(w.wrong, "; "))
	}
}

func TestTheMailServerIsGivenMoreMemory(t *testing.T) {
	quickMoves(t)
	ctx := context.Background()
	for name, sick := range map[string]bool{"a server that runs": false, "one that is ended again and again": true} {
		w := lowWorld(t)
		w.sick = sick
		m := w.core(setUpStore())
		if f := m.updateFindings(ctx); len(f) != 1 || f[0].ID != "mail-memory" || f[0].Alert || f[0].Detail != "250 MiB → 512 MiB" {
			t.Errorf("%s: the host check before: %+v", name, f)
		}
		c, err := m.updateCheck(ctx, struct{}{})
		if err != nil || !c.Available || c.Kind != kindMemory || c.Runs != "v2" || c.Memory != 250<<20 || c.MemoryTo != 512<<20 || c.Small || c.Partly || len(c.Plan) != 3 {
			t.Fatalf("%s: before: %+v, %v", name, c, err)
		}
		if _, err := m.update(ctx, UpdateAsk{Accept: "another"}); !errors.Is(err, ErrChanged) {
			t.Errorf("%s: a review of something else: %v", name, err)
		}
		got, err := w.move(m)
		if err != nil || got.Outcome != endRoom || got.Step != "" || got.Available || got.Kept != "" {
			t.Errorf("%s: after: %+v, %v", name, got, err)
		}
		if !m.settleUpdate(ctx) || w.shuts != 1 {
			t.Errorf("%s: mail is not to be used, or was closed %d times", name, w.shuts)
		}
		m.setDoors(ctx)
		if !w.doors {
			t.Errorf("%s: mail's ports stay closed", name)
		}
		w.has(memory.Image, true, name)
		if f := m.updateFindings(ctx); len(f) != 0 {
			t.Errorf("%s: the host check after: %+v", name, f)
		}
		if st, err := m.status(ctx, struct{}{}); err != nil || st.Update == nil || st.Update.Kind != kindMemory || st.Update.File != nil {
			t.Errorf("%s: mail.status: %+v, %v", name, st.Update, err)
		}
	}
}

// TestAServerThatNeverAnswersIsPutBack: with its new limit it does not come
// up, and runs again with the one before and the file it had.
func TestAServerThatNeverAnswersIsPutBack(t *testing.T) {
	quickMoves(t)
	w := lowWorld(t)
	w.broken = "dumb"
	got, err := w.move(w.core(setUpStore()))
	if err != nil || got.Outcome != endBack || got.Why == "" || !got.Available {
		t.Errorf("%+v, %v", got, err)
	}
	w.has(memory.Image, false, "put back")
}

// TestSettingsThatWereNotTakenAreOfferedAgain: the new limit stays, the host
// check says what is missing, and the next step gives it.
func TestSettingsThatWereNotTakenAreOfferedAgain(t *testing.T) {
	quickMoves(t)
	ctx := context.Background()
	w := lowWorld(t)
	w.sick, w.refuses = true, true
	m := w.core(setUpStore())
	got, err := w.move(m)
	if err != nil || got.Outcome != endPartly || !got.Available || !got.Partly || got.Memory != 512<<20 {
		t.Fatalf("%+v, %v", got, err)
	}
	if w.low || w.stopped || w.runs == "" {
		t.Errorf("what it was given was taken from it: %+v", w)
	}
	if f := m.updateFindings(ctx); len(f) != 1 || f[0].ID != "mail-memory-partly" || !f[0].Alert || f[0].Detail == "" {
		t.Errorf("the host check: %+v", f)
	}
	w.refuses = false
	if got, err = w.move(m); err != nil || got.Outcome != endRoom || got.Available {
		t.Errorf("once more: %+v, %v", got, err)
	}
	w.has(memory.Image, true, "once more")
}

// TestACoreThatStopsWhileMemoryIsGivenGoesOn stops AutoPanel at each thing it
// does, before and after it took effect, with the host and without.
func TestACoreThatStopsWhileMemoryIsGivenGoesOn(t *testing.T) {
	quickMoves(t)
	ctx := context.Background()
	for _, broken := range []string{"", "dumb"} {
		ends := 0
		for at := 1; ends < 4; at++ {
			if at > 60 {
				t.Fatal("the step has no end")
			}
			ends = 0
			for _, how := range []struct{ late, boot bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
				name := fmt.Sprintf("server %q, at %d, %+v", broken, at, how)
				w, st := lowWorld(t), setUpStore()
				w.broken, w.dieAt, w.late = broken, at, how.late
				m := w.core(st)
				c, err := m.updateCheck(ctx, struct{}{})
				if err != nil {
					t.Fatal(err)
				}
				_, _ = m.update(ctx, UpdateAsk{Accept: c.Accept})
				m.movers.Wait()
				if !w.dead {
					ends++
				}
				w.dead, w.dieAt = false, 0
				if how.boot {
					w.boot()
				}
				m = w.core(st)
				for range 5 {
					if m.settleUpdate(ctx) {
						break
					}
				}
				u, err := m.lastUpdate(ctx)
				if err != nil || u.Step != stepEnded {
					t.Errorf("%s: it is not at its end: %+v, %v", name, u, err)
				}
				w.has(memory.Image, u.Outcome == endRoom, name)
				if u.Outcome == endRoom && broken != "" || u.Outcome == endPartly {
					t.Errorf("%s: it ended as %q", name, u.Outcome)
				}
			}
		}
	}
}

// TestAnOlderServerThatIsEndedAgainAndAgainIsGivenMemoryFirst: it cannot be
// asked what it holds, which a move to a newer version begins with.
func TestAnOlderServerThatIsEndedAgainAndAgainIsGivenMemoryFirst(t *testing.T) {
	quickMoves(t)
	w := newMoveWorld(t)
	w.sick = true
	m := w.core(setUpStore())
	got, err := w.move(m)
	if err != nil || got.Outcome != endRoom || !got.Available || got.Kind != "" || got.Runs != "v1" {
		t.Fatalf("given memory: %+v, %v", got, err)
	}
	w.has(memory.Old, true, "the older one, given memory")
	steadyTime = time.Hour // it runs, and not for long yet: the same is not offered once more
	if c, err := m.updateCheck(context.Background(), struct{}{}); err != nil || !c.Available || c.Kind != "" {
		t.Errorf("just after it: %+v, %v", c, err)
	}
	steadyTime = -time.Minute
	if got, err = w.move(m); err != nil || got.Outcome != endMoved || got.Available || got.Runs != "v2" {
		t.Errorf("then moved: %+v, %v", got, err)
	}
	w.mustBe(memory.Image, "then moved")
}

func TestTheStepIsRefusedBeforeMailStops(t *testing.T) {
	quickMoves(t)
	ctx := context.Background()
	for name, tc := range map[string]struct {
		spoil func(w *moveWorld, m *Module)
		want  error
	}{
		"stopped by a person": {func(w *moveWorld, _ *Module) { w.runs, w.stopped = "", true }, ErrNotReady},
		"a locked vault":      {func(_ *moveWorld, m *Module) { m.vault.(*fakeVault).locked = true }, ErrLocked},
	} {
		w := lowWorld(t)
		m := w.core(setUpStore())
		c, err := m.updateCheck(ctx, struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		tc.spoil(w, m)
		if _, err := m.update(ctx, UpdateAsk{Accept: c.Accept}); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		if u, _ := m.lastUpdate(ctx); u.Step != "" || w.shuts != 0 || w.n != 0 {
			t.Errorf("%s: something was begun: %+v, %d steps", name, u, w.n)
		}
	}
	w := lowWorld(t)
	w.deploys = true
	got, err := w.move(w.core(setUpStore()))
	if err != nil || got.Outcome != endBack || !strings.Contains(got.Why, "being deployed") || w.shuts != 0 {
		t.Errorf("in a deploy: %+v, %v; closed %d times", got, err, w.shuts)
	}
	w.has(memory.Image, false, "in a deploy")
}

// TestASettingThatWasChangedInTheServerIsOfferedAgain: it has the limit, and
// what the question says is that its settings differ.
func TestASettingThatWasChangedInTheServerIsOfferedAgain(t *testing.T) {
	quickMoves(t)
	w := lowWorld(t)
	m := w.core(setUpStore())
	if _, err := w.move(m); err != nil {
		t.Fatal(err)
	}
	w.folders["stack"].tuned = false
	c, err := m.updateCheck(context.Background(), struct{}{})
	if err != nil || !c.Available || c.Kind != kindMemory || !c.Partly || c.Memory != c.MemoryTo {
		t.Errorf("%+v, %v", c, err)
	}
	if got, err := w.move(m); err != nil || got.Outcome != endRoom || got.Available {
		t.Errorf("once more: %+v, %v", got, err)
	}
	w.has(memory.Image, true, "once more")
}

// TestAFileOfSettingsThatIsAnothersIsLeft: the limit and the API's settings
// are given, and the file stays.
func TestAFileOfSettingsThatIsAnothersIsLeft(t *testing.T) {
	quickMoves(t)
	w := lowWorld(t)
	w.folders["stack"].file = "another store"
	got, err := w.move(w.core(setUpStore()))
	if d := w.folders["stack"]; err != nil || got.Outcome != endRoom || d.file != "another store" || !d.tuned || w.low {
		t.Errorf("%+v, %v; %+v", got, err, d)
	}
}

// TestASmallHostIsTold: the set-up's review says it, as the step's check
// does; neither refuses.
func TestASmallHostIsTold(t *testing.T) {
	quickMoves(t)
	ctx := context.Background()
	w := lowWorld(t)
	m := w.core(setUpStore())
	m.host.(moveHost).memory = 1 << 30
	if c, err := m.updateCheck(ctx, struct{}{}); err != nil || !c.Small || c.HostMemory != 1<<30 || !c.Available {
		t.Errorf("the step's check: %+v, %v", c, err)
	}
	m, _, _, _, h, _ := newTestModule(t)
	says := func() bool {
		return slices.ContainsFunc(m.Review(ctx, Stack, m.compose()), func(f services.Finding) bool { return f.ID == "mail-small-host" && f.Severity == services.Warning })
	}
	m.setupOpen.Store(true)
	if says() {
		t.Error("a host of 4 GiB is small")
	}
	if h.memory = SmallHost - 1; !says() {
		t.Error("the set-up's review does not say that the host is small")
	}
	if m.setupOpen.Store(false); says() {
		t.Error("it is said outside a set-up")
	}
}

// TestNewMailStartsWithItsSettings: the file is changed before a restart of
// the set-up, and the API's settings are given in it.
func TestNewMailStartsWithItsSettings(t *testing.T) {
	quickMoves(t)
	m, _, _, _, h, _ := newTestModule(t)
	h.start = map[string]string{"stack/etc/start": "mine"}
	if err := (&bootEnv{m: m}).Restart(context.Background()); err != nil || h.start["stack/etc/start"] != "tuned mine" {
		t.Errorf("%v, %q", err, h.start)
	}
	h.start["stack/etc/start"], h.startErr = "mine", errors.New("a full disk")
	if err := (&bootEnv{m: m}).Restart(context.Background()); !errors.Is(err, h.startErr) {
		t.Errorf("it was started again without them: %v", err)
	}
}

// awayStore fails where it is told to.
type awayStore struct {
	Store
	state, updating error
}

func (a awayStore) State(ctx context.Context) (State, bool, error) {
	if a.state != nil {
		return State{}, false, a.state
	}
	return a.Store.State(ctx)
}

func (a awayStore) Updating(ctx context.Context) (string, error) {
	if a.updating != nil {
		return "", a.updating
	}
	return a.Store.Updating(ctx)
}

// TestStanding: how the server stands beside this AutoPanel is told without
// asking it, and a definition that cannot be read is not one that is the same.
func TestStanding(t *testing.T) {
	ctx := context.Background()
	if s, err := newMoveWorld(t).core(&fakeStore{}).Standing(ctx); s != nil || err != nil {
		t.Errorf("no mail is set up: %+v, %v", s, err)
	}
	for name, tc := range map[string]struct {
		def  string
		low  bool
		last Update
		want Standing
	}{
		"older":                      {memory.Old, true, Update{}, Standing{Runs: "v1", Pinned: "v2", Offer: "version"}},
		"the same, with less memory": {memory.Image, true, Update{}, Standing{Runs: "v2", Pinned: "v2", Offer: "memory"}},
		"a setting is missing":       {memory.Image, false, Update{Outcome: endPartly}, Standing{Runs: "v2", Pinned: "v2", Offer: "memory"}},
		"the same":                   {memory.Image, false, Update{Outcome: endRoom}, Standing{Runs: "v2", Pinned: "v2"}},
		"a move runs":                {memory.Old, true, Update{Step: stepWait}, Standing{Runs: "v1", Pinned: "v2", Step: stepWait}},
		"a definition of somebody":   {"example.test/other:1", false, Update{}, Standing{Pinned: "v2"}},
	} {
		w := newMoveWorld(t)
		w.def, w.defLow = tc.def, tc.low
		m := w.core(setUpStore())
		if tc.last.Step != "" || tc.last.Outcome != "" {
			u := tc.last
			if err := m.putUpdate(ctx, &u, tc.last.Step, tc.last.Outcome, nil); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := m.Standing(ctx); err != nil || got == nil || *got != tc.want {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, tc.want)
		}
	}
	m, st, _, _, h, _ := newTestModule(t)
	st.state = setUpStore().state
	h.definitionErr = errors.New("no such file")
	if got, err := m.Standing(ctx); !errors.Is(err, h.definitionErr) || got == nil || *got != (Standing{Pinned: m.product.Version()}) {
		t.Errorf("a definition that cannot be read: %+v, %v", got, err)
	}
	away := errors.New("the store is away")
	m = newMoveWorld(t).core(setUpStore())
	m.store = awayStore{Store: m.store, updating: away}
	if got, err := m.Standing(ctx); !errors.Is(err, away) || got == nil || *got != (Standing{Pinned: "v2"}) {
		t.Errorf("a record of moves that cannot be read: %+v, %v", got, err)
	}
	m.store = awayStore{Store: m.store, state: away}
	if got, err := m.Standing(ctx); !errors.Is(err, away) || got == nil || *got != (Standing{Unread: true}) {
		t.Errorf("whether mail is set up cannot be read: %+v, %v", got, err)
	}
}
