package backup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/internal/module"
)

// settled are the settings of a test.
type settled struct {
	place string
	able  error
	key   Recovery
	opens []string // the recovery keys, each its own id
	since int64
	fail  error
	plan  Plan
	care  Care
	here  string
}

func (s *settled) Place(context.Context) (string, error)           { return s.place, nil }
func (s *settled) Able(context.Context) error                      { return s.able }
func (s *settled) Recovery(context.Context) (Recovery, error)      { return s.key, nil }
func (s *settled) SetRecovery(_ context.Context, r Recovery) error { s.key = r; return nil }
func (s *settled) Plan(context.Context) (Plan, error)              { return s.plan, nil }
func (s *settled) SetPlan(_ context.Context, p Plan) error         { s.plan = p; return nil }
func (s *settled) Care(context.Context) (Care, error)              { return s.care, nil }
func (s *settled) SetCare(_ context.Context, c Care) error         { s.care = c; return nil }
func (s *settled) Here(context.Context) (string, error)            { return s.here, nil }
func (s *settled) Since(context.Context) (int64, error)            { return s.since, nil }
func (s *settled) AddRecovery(_ context.Context, secret []byte) (string, error) {
	if s.fail == nil {
		s.opens = append(s.opens, string(secret))
	}
	return string(secret), s.fail
}
func (s *settled) OnlyRecovery(_ context.Context, id string) error {
	if s.fail == nil {
		s.opens = []string{id}
	}
	return s.fail
}

func unlocked() (func(), error) { return func() {}, nil }

func served(t *testing.T) (*Module, *world, *settled, func()) {
	t.Helper()
	w, s := newWorld(t), &settled{place: "/mnt/b", plan: DefaultPlan()}
	m := NewModule(s, func(context.Context) (*Runner, Keys, error) { return w.runner(), s, nil }, unlocked, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = m.Serve(ctx) }()
	for m.alive() == nil {
		time.Sleep(time.Millisecond)
	}
	return m, w, s, func() { cancel(); <-done }
}

func (m *Module) alive() context.Context { m.mu.Lock(); defer m.mu.Unlock(); return m.life }

func call[R any](t *testing.T, m *Module, verb string, param any) (out R, err error) {
	t.Helper()
	for _, v := range m.Verbs() {
		if v.Contract.Verb != verb {
			continue
		}
		var ps []any
		if param != nil {
			ps = []any{param}
		}
		r, err := v.Call(context.Background(), ps)
		if err != nil {
			return out, err
		}
		return out, module.Decode(r, &out)
	}
	t.Fatalf("no verb %s", verb)
	return
}

// TestARunIsBegunAndTold: one at a time, by an administrator alone, and the
// end of the core waits for what it stopped.
func TestARunIsBegunAndTold(t *testing.T) {
	m, w, s, end := served(t)
	got, err := call[Begun](t, m, "backup.run", nil)
	if err != nil || got.ID == "" {
		t.Fatal(got, err)
	}
	m.going.Wait()
	if r := w.runs[got.ID]; r.Outcome != Whole {
		t.Errorf("%+v", w.runs)
	}
	if st, err := call[Status](t, m, "backup.status", nil); err != nil || st.Place != "/mnt/b" || st.Why != "" || st.Running != nil {
		t.Errorf("%+v, %v", st, err)
	}
	if _, err := call[Begun](t, m, "backup.run", map[string]any{"stack": "none"}); !errors.Is(err, ErrNoStack) {
		t.Errorf("a stack that is not there: %v", err)
	}
	// While one goes on, no other begins, and no key is changed.
	m.one.Lock()
	m.tell(&Run{ID: "x"})
	if _, err := call[Begun](t, m, "backup.run", nil); !errors.Is(err, ErrBusy) {
		t.Errorf("a second run: %v", err)
	}
	if _, err := call[Made](t, m, "backup.recovery.new", nil); !errors.Is(err, ErrBusy) {
		t.Errorf("a new key meanwhile: %v", err)
	}
	if st, _ := call[Status](t, m, "backup.status", nil); st.Running == nil || st.Running.ID != "x" {
		t.Errorf("%+v", st)
	}
	m.tell(nil)
	m.one.Unlock()
	for err, why := range map[error]string{ErrNoPlace: "no-place", ErrLocked: "locked"} {
		s.able = err
		if _, got := call[Begun](t, m, "backup.run", nil); !errors.Is(got, err) {
			t.Errorf("%v, want %v", got, err)
		}
		if st, serr := call[Status](t, m, "backup.status", nil); serr != nil || st.Why != why {
			t.Errorf("%+v, %v", st, serr)
		}
	}
	s.able = nil
	end()
	if _, err := call[Begun](t, m, "backup.run", nil); !errors.Is(err, ErrBusy) {
		t.Errorf("a run once the core ends: %v", err)
	}
	for _, v := range m.Verbs() {
		if c := v.Contract; c.Session || c.Public || c.AreaOf() != "backups" || c.Discloses != module.Sensitive {
			t.Errorf("%s is served beside an administrator's terminal", c.Verb)
		}
	}
	if len(m.Errors()) != 6 || m.Name() != "backup" {
		t.Error("its errors")
	}
}

// TestTheRecoveryKeyIsToldOnceAndConfirmed by its last group, and by no other.
func TestTheRecoveryKeyIsToldOnceAndConfirmed(t *testing.T) {
	m, _, s, end := served(t)
	defer end()
	if _, err := call[struct{}](t, m, "backup.recovery.confirm", map[string]any{"last": "abcd"}); !errors.Is(err, ErrNotTheKey) {
		t.Errorf("before there is one: %v", err)
	}
	first, err := call[Made](t, m, "backup.recovery.new", nil)
	if err != nil || !slices.Equal(s.opens, []string{first.Key}) || s.key.Confirmed != 0 || s.key.Made == 0 || strings.Contains(s.key.Last, first.Key[len(first.Key)-4:]+"-") {
		t.Fatalf("%v, %+v", err, s.key)
	}
	for _, last := range []string{"", " ", first.Key[:4] + "x"} {
		if _, err := call[struct{}](t, m, "backup.recovery.confirm", map[string]any{"last": last}); !errors.Is(err, ErrNotTheKey) {
			t.Errorf("%q: %v", last, err)
		}
	}
	if _, err := call[struct{}](t, m, "backup.recovery.confirm", map[string]any{"last": strings.ToUpper(first.Key[len(first.Key)-4:])}); err != nil || s.key.Confirmed == 0 {
		t.Errorf("%v, %+v", err, s.key)
	}
	// Another: the first opens the copies until somebody has shown the second.
	second, err := call[Made](t, m, "backup.recovery.new", nil)
	if err != nil || !slices.Equal(s.opens, []string{first.Key, second.Key}) || s.key.Confirmed != 0 {
		t.Fatalf("%v, %q, %+v", err, s.opens, s.key)
	}
	s.fail = errors.New("no")
	if _, err := call[struct{}](t, m, "backup.recovery.confirm", map[string]any{"last": second.Key[len(second.Key)-4:]}); err == nil || s.key.Confirmed != 0 {
		t.Errorf("confirmed while the first still opens them: %v, %+v", err, s.key)
	}
	kept := s.key
	if got, err := call[Made](t, m, "backup.recovery.new", nil); err == nil || got.Key != "" || s.key != kept {
		t.Errorf("one that does not open it is told: %v, %+v", err, s.key)
	}
	s.fail = nil
	if _, err := call[struct{}](t, m, "backup.recovery.confirm", map[string]any{"last": second.Key[len(second.Key)-4:]}); err != nil || !slices.Equal(s.opens, []string{second.Key}) || s.key.Confirmed == 0 {
		t.Errorf("%v, %q", err, s.opens)
	}
	// While backups are set up at a terminal, nothing of it is done here.
	m.lock = func() (func(), error) { return nil, ErrBusy }
	if _, err := call[Made](t, m, "backup.recovery.new", nil); !errors.Is(err, ErrBusy) {
		t.Errorf("a new key meanwhile: %v", err)
	}
	if _, err := call[Begun](t, m, "backup.run", nil); !errors.Is(err, ErrBusy) {
		t.Errorf("a run meanwhile: %v", err)
	}
	m.lock = unlocked
	if _, err := call[Begun](t, m, "backup.run", nil); err != nil {
		t.Errorf("a run after it: %v", err)
	}
}
