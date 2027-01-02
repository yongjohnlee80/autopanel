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

	shelf  *shelf
	facts  Facts
	forgot []string
	fail   error
	plan   Plan
	care   Care
	here   string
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

// tools are a world's, with a shelf that its restores share.
func tools(w *world, s *settled) *Tools {
	if s.shelf == nil {
		s.shelf = &shelf{world: w, rows: map[string]Restore{}, disk: map[string]string{"live stack/db": "own", "live stack/files": "own", "live volumes/v": "own"}}
	}
	return &Tools{Runner: w.runner(), Restorer: s.shelf.restorer(), Keys: s, Copies: s}
}

func (s *settled) List(_ context.Context, stack string) ([]Kept, error) {
	return []Kept{{Stack: stack, Copy: Copy{Snapshot: "s"}}}, nil
}
func (s *settled) Facts(_ context.Context, stack, snapshot string) (Facts, error) {
	if snapshot != "s" {
		return Facts{}, ErrNoCopy
	}
	f := s.facts
	f.StackID = "id-" + stack
	f.Copy = Kept{Stack: stack, Copy: Copy{Snapshot: snapshot, Files: 4, Bytes: 100}}
	return f, nil
}
func (s *settled) Forget(_ context.Context, r Restore) error {
	s.forgot = append(s.forgot, r.ID)
	return nil
}

func unlocked() (func(), error) { return func() {}, nil }

func served(t *testing.T) (*Module, *world, *settled, func()) {
	t.Helper()
	w, s := newWorld(t), &settled{place: "/mnt/b", plan: DefaultPlan()}
	m := NewModule(s, func(context.Context) (*Tools, error) { return tools(w, s), nil }, unlocked, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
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
	if len(m.Errors()) != 11 || m.Name() != "backup" {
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

// TestAStackIsPutBackAsReviewed: by the review's hash and by no other; what it
// replaced is there until somebody removes it.
func TestAStackIsPutBackAsReviewed(t *testing.T) {
	m, w, s, end := served(t)
	defer end()
	data := []string{"stack/db", "stack/files", "stack/new", "volumes/v"}
	s.facts = Facts{Then: data, Now: data, Disk: 1 << 40, Memory: 1 << 40, Needs: 1 << 28}
	ask := map[string]any{"stack": "blog", "snapshot": "s"}
	if got, err := call[[]Kept](t, m, "backup.list", map[string]any{"stack": "blog"}); err != nil || len(got) != 1 {
		t.Errorf("%+v, %v", got, err)
	}
	r, err := call[RestoreReview](t, m, "backup.restore.check", ask)
	if err != nil || len(r.Refused) != 0 || !slices.Equal(r.Replaces, data) || len(r.SHA256) != 64 {
		t.Fatalf("%+v, %v", r, err)
	}
	s.facts.Disk-- // what is free changes, and is the same review
	for what, c := range map[string]struct {
		ask  map[string]any
		want error
	}{"another review": {map[string]any{"stack": "blog", "snapshot": "s", "accept": strings.Repeat("0", 64)}, ErrChanged},
		"another stack's": {map[string]any{"stack": "shop", "snapshot": "s", "accept": r.SHA256}, ErrChanged},
		"no such copy":    {map[string]any{"stack": "blog", "snapshot": "x", "accept": r.SHA256}, ErrNoCopy}} {
		if _, err := call[Begun](t, m, "backup.restore.apply", c.ask); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", what, err, c.want)
		}
	}
	ask["accept"] = r.SHA256
	id, err := call[Begun](t, m, "backup.restore.apply", ask)
	if err != nil || id.ID == "" {
		t.Fatal(id, err)
	}
	m.going.Wait()
	w.asBefore(t, "put back")
	st, err := call[Status](t, m, "backup.status", nil)
	if err != nil || len(st.Restores) != 1 || st.Restores[0].Outcome != Done || !st.Restores[0].Kept || st.Restoring != nil || s.shelf.on() != "copy" {
		t.Fatalf("%+v, %v, on %s", st, err, s.shelf.on())
	}
	for _, other := range []map[string]any{{"stack": "shop", "restore": id.ID}, {"stack": "blog", "restore": "x"}} {
		if _, err := call[struct{}](t, m, "backup.kept.remove", other); !errors.Is(err, ErrNothingKept) {
			t.Errorf("%v: %v", other, err)
		}
	}
	kept := map[string]any{"stack": "blog", "restore": id.ID}
	if _, err := call[struct{}](t, m, "backup.kept.remove", kept); err != nil || !slices.Equal(s.forgot, []string{id.ID}) {
		t.Errorf("%v, %q", err, s.forgot)
	}
	if _, err := call[struct{}](t, m, "backup.kept.remove", kept); !errors.Is(err, ErrNothingKept) {
		t.Errorf("a second time: %v", err)
	}
	// What a stuck one kept may be the only whole data there is.
	stuck := s.shelf.rows[id.ID]
	stuck.Kept, stuck.Outcome = true, Stuck
	s.shelf.rows[id.ID] = stuck
	if _, err := call[struct{}](t, m, "backup.kept.remove", kept); !errors.Is(err, ErrNothingKept) {
		t.Errorf("of one that is stuck: %v", err)
	}
	// It is that of nobody, until somebody says that its data is right.
	s.shelf.parked["blog"] = true
	for _, other := range []map[string]any{{"stack": "shop", "restore": id.ID}, {"stack": "blog", "restore": "x"}} {
		if _, err := call[struct{}](t, m, "backup.restore.leave", other); !errors.Is(err, ErrNotStuck) {
			t.Errorf("%v is left: %v", other, err)
		}
	}
	if _, err := call[struct{}](t, m, "backup.restore.leave", kept); err != nil || s.shelf.rows[id.ID].Outcome != Left || s.shelf.parked["blog"] {
		t.Errorf("left: %v, %+v, parked %v", err, s.shelf.rows[id.ID], s.shelf.parked["blog"])
	}
	if _, err := call[struct{}](t, m, "backup.restore.leave", kept); !errors.Is(err, ErrNotStuck) {
		t.Errorf("twice: %v", err)
	}
	if _, err := call[struct{}](t, m, "backup.kept.remove", kept); err != nil {
		t.Errorf("what it kept can go now: %v", err)
	}
	// A review that refuses is no restore, though its hash is right.
	s.facts.Disk = 0
	r, err = call[RestoreReview](t, m, "backup.restore.check", ask)
	if err != nil || !slices.Equal(r.Refused, []string{"no-disk"}) {
		t.Fatalf("%+v, %v", r, err)
	}
	if _, err := call[Begun](t, m, "backup.restore.apply", map[string]any{"stack": "blog", "snapshot": "s", "accept": r.SHA256}); !errors.Is(err, ErrRefused) {
		t.Errorf("a refused one: %v", err)
	}
}

// TestWhatAReviewRefuses: another definition's data, and a host without room.
func TestWhatAReviewRefuses(t *testing.T) {
	good := Facts{Copy: Kept{Stack: "blog", Copy: Copy{Snapshot: "s", Bytes: 100}}, Then: []string{"a", "b"}, Now: []string{"a", "b"}, Disk: 1 << 30, Memory: 2, Needs: 2}
	if r := Review(good); len(r.Refused) != 0 {
		t.Errorf("%q", r.Refused)
	}
	for want, spoil := range map[string]func(*Facts){"only-now c": func(f *Facts) { f.Now = []string{"a", "b", "c"} }, "only-then b": func(f *Facts) { f.Now = []string{"a"} }, "not-in-copy a": func(f *Facts) { f.LeftOut = []string{"a"} },
		"elsewhere b": func(f *Facts) { f.Elsewhere = []string{"b"} }, "no-data": func(f *Facts) { f.Now, f.Then = nil, nil }, "no-disk": func(f *Facts) { f.Disk = 100 }, "no-memory": func(f *Facts) { f.Memory = 1 }} {
		f := good
		spoil(&f)
		if r := Review(f); !slices.Equal(r.Refused, []string{want}) || want != "no-disk" && want != "no-memory" && want != "not-in-copy a" && want != "elsewhere b" && r.SHA256 == Review(good).SHA256 {
			t.Errorf("%q, want %q", r.Refused, want)
		}
	}
	f := good
	f.Images = []Image{{Service: "web", Copy: "x@1", Now: "x@2"}}
	if Review(f).SHA256 == Review(good).SHA256 {
		t.Error("another image is the same review")
	}
	f = good
	f.Definition = "other"
	if Review(f).SHA256 == Review(good).SHA256 {
		t.Error("another definition is the same review")
	}
}

// TestAPlaceThatIsAwayIsNotLookedAfter: what would be tried there takes long.
func TestAPlaceThatIsAwayIsNotLookedAfter(t *testing.T) {
	for away, cared := range map[bool]bool{true: false, false: true} {
		m, w, _, end := served(t)
		w.fail["Live blog"] = errors.New("no")
		if away {
			w.fail["Answers"] = errors.New("no route")
		}
		if _, err := call[Begun](t, m, "backup.run", nil); err != nil {
			t.Fatal(err)
		}
		m.going.Wait()
		if got := slices.Contains(w.calls, "LetGo"); got != cared {
			t.Errorf("away %v: looked after %v; %q", away, got, w.calls)
		}
		end()
	}
}
