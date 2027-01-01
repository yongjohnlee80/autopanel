package services

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// machine is a Host that makes no user and starts no unit: definitions,
// staged copies, each stack's folder and its unit files are maps, and what
// was asked of systemd and Podman is a log.
type machine struct {
	mu     sync.Mutex
	podman [2]int
	defs   map[string]map[string]string // stack → file → text: the administrator's folders
	staged map[string]map[string]string
	folder map[string]map[string]string // stack → path → text; a data folder is "<dir>"
	units  map[string]map[string]string // stack → unit file → body
	users  map[string]bool
	// registry is what each image reference resolves to; held is what each
	// stack's user has pulled.
	registry  map[string]string
	held      map[string]map[string]bool
	offline   bool
	listen    []PortUse
	changed   bool
	src       map[string]map[string]string // the host's folders, for the browser and the import
	aside     map[string]map[string]string // stack → the definition an Adopt replaced, until Settle or Restore; nil for none
	begun     map[string]Adoption          // stack → the adoption begun and not ended
	leftAside []string                     // what an older import moved aside and never removed, by path
	fail      map[string]error             // a method's name → the error its next call answers
	die       string                       // the step the core stops at: see stop
	run       map[string]*runs             // the containers that run, by name (deploy_test.go)
	kept      map[string][]string          // the images kept under a name, by stack
	images    map[string]string            // how an image behaves, by digest
	starts    int                          // the starts so far
	turn      int                          // the looks a restarted unit waits for its turn, "failed" from its stop
	private   map[string]*Credential       // a registry → who it lets pull
	known     []*Credential                // the credential of each pull that was let through
	unseen    error                        // what Seen answers
	slow      func(context.Context) error  // runs in each Seen
	failLater map[string]int               // a method's name → the call from now that fails
	dieOn     map[string]int               // a step → the time it is reached that the core stops
	log       []string
}

// died is what a fake panics with to play the core stopping: nothing after
// the step runs, as nothing does in a process that ended there.
type died struct{ at string }

// stopped runs fn and answers the step the core stopped at in it, or "".
func stopped(fn func()) (at string) {
	defer func() {
		switch r := recover().(type) {
		case nil:
		case died:
			at = r.at
		default:
			panic(r)
		}
	}()
	fn()
	return ""
}

// stop plays the core stopping at a step, when die names it.
func (h *machine) stop(at string) {
	if h.dieOn[at] > 0 {
		if h.dieOn[at]--; h.dieOn[at] == 0 {
			h.die = at
		}
	}
	if h.die == at {
		h.die = ""
		panic(died{at})
	}
}

func newMachine() *machine {
	return &machine{podman: [2]int{4, 9}, defs: map[string]map[string]string{}, staged: map[string]map[string]string{},
		folder: map[string]map[string]string{}, units: map[string]map[string]string{}, users: map[string]bool{},
		registry: map[string]string{}, held: map[string]map[string]bool{}, fail: map[string]error{}, src: map[string]map[string]string{},
		aside: map[string]map[string]string{}, begun: map[string]Adoption{}}
}

// failing answers the error set for method, once.
func (h *machine) failing(method string) error {
	if h.failLater[method] > 0 {
		if h.failLater[method]--; h.failLater[method] == 0 {
			return errors.New(method + " failed")
		}
	}
	err := h.fail[method]
	delete(h.fail, method)
	return err
}

func (h *machine) said(format string, a ...any) { h.log = append(h.log, fmt.Sprintf(format, a...)) }

// calls are the log's lines that start with prefix, and clears the log.
func (h *machine) calls(prefix string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, l := range h.log {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	h.log = nil
	return out
}

func (h *machine) Podman(context.Context) (int, int, error) {
	if h.podman == [2]int{} {
		return 0, 0, ErrNoPodman
	}
	return h.podman[0], h.podman[1], nil
}

func (h *machine) Available(context.Context) ([]string, error) {
	var out []string
	for name, files := range h.defs {
		if _, ok := files["compose.yaml"]; ok {
			out = append(out, name)
		}
	}
	return out, nil
}

func (h *machine) Stage(_ context.Context, name string) ([]byte, []byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	def, ok := h.defs[name]
	if !ok || def["compose.yaml"] == "" {
		return nil, nil, ErrNoDefinition
	}
	h.staged[name] = map[string]string{"compose.yaml": def["compose.yaml"]}
	if env, ok := def[".env"]; ok {
		h.staged[name][".env"] = env
	}
	return []byte(def["compose.yaml"]), []byte(def[".env"]), nil
}

func (h *machine) StageDraft(_ context.Context, name string, compose []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.staged[name] = map[string]string{"compose.yaml": string(compose)}
	return nil
}

func (h *machine) StagePaths(_ context.Context, name string, paths []string) ([]Input, []string, []string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var missing []string
	for _, p := range paths {
		found := false
		for file, text := range h.defs[name] {
			if within(file, p) {
				h.staged[name][file], found = text, true
			}
		}
		if !found {
			missing = append(missing, p)
		}
	}
	var files []Input
	for file, text := range h.staged[name] {
		files = append(files, Input{Path: file, Mode: 0o400, Size: int64(len(text)), SHA256: hash([]byte(text))})
	}
	return files, missing, nil, nil
}

func (h *machine) Look(_ context.Context, name string, paths []string) (map[string]bool, []string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	present := map[string]bool{}
	for _, p := range paths {
		for file := range h.folder[name] {
			if within(file, p) {
				present[p] = true
			}
		}
	}
	return present, nil, nil
}

func (h *machine) Changed(context.Context, string, Manifest, time.Time) bool { return h.changed }

func (h *machine) EnsureUser(_ context.Context, name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.failing("EnsureUser"); err != nil {
		return err
	}
	h.users[name] = true
	return nil
}

func (h *machine) Commit(_ context.Context, name string, c Commit) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.failing("Commit"); err != nil {
		return err
	}
	if h.folder[name] == nil {
		h.folder[name] = map[string]string{}
	}
	f := h.folder[name]
	for _, p := range c.Stale {
		for file := range f {
			if within(file, p) {
				delete(f, file)
			}
		}
	}
	for _, p := range c.Managed {
		f[p] = h.staged[name][p]
	}
	for _, p := range c.Data {
		has := false
		for file := range f {
			has = has || within(file, p)
		}
		if !has {
			f[p] = "<dir>"
		}
	}
	for file := range f {
		if strings.HasPrefix(file, Generated+"/") {
			delete(f, file)
		}
	}
	for _, g := range c.Generated {
		f[strings.TrimPrefix(g.Path, "stack/")] = string(g.Body)
	}
	h.said("commit %s", name)
	return nil
}

func (h *machine) Install(_ context.Context, u Unit) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stop("Install:before")
	if err := h.failing("Install"); err != nil {
		return err
	}
	if !h.users[u.Name] {
		return errors.New("no user")
	}
	if h.units[u.Name] == nil {
		h.units[u.Name] = map[string]string{}
	}
	for _, f := range u.Files {
		h.units[u.Name][f.Path] = string(f.Body)
	}
	return nil
}

func (h *machine) DeleteUnits(_ context.Context, name string, paths []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range paths {
		delete(h.units[name], p)
	}
	h.said("delete %s %s", name, strings.Join(paths, " "))
	return nil
}

func (h *machine) HasImage(_ context.Context, name, ref string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[name][ref], nil
}

func (h *machine) Pull(_ context.Context, name, ref string, c *Credential) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.failing("Pull"); err != nil {
		return "", err
	}
	if want := h.private[registryOf(ref)]; want != nil && (c == nil || *c != *want) {
		return "", errors.New("Error: authentication required")
	}
	h.known = append(h.known, c)
	d, ok := h.registry[ref]
	if h.offline || !ok {
		return "", errors.New("the registry did not answer")
	}
	if h.held[name] == nil {
		h.held[name] = map[string]bool{}
	}
	repo, _ := ImageRef(ref)
	// As Podman: an image whose tag moves is not found by its digest any more,
	// unless it has another name in that repository.
	for held := range h.held[name] {
		if held != repo+"@"+d && strings.HasPrefix(held, repo+"@") && !slices.Contains(h.kept[name], held) {
			delete(h.held[name], held)
		}
	}
	h.held[name][repo+"@"+d] = true
	h.said("pull %s %s", name, ref)
	return d, nil
}

func (h *machine) act(verb, name string, units []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.failing(verb); err != nil {
		return err
	}
	units = append([]string{}, units...)
	sort.Strings(units)
	h.said("%s %s %s", verb, name, strings.Join(units, " "))
	return nil
}

func (h *machine) Start(_ context.Context, n string, u []string) error { return h.act("start", n, u) }
func (h *machine) Stop(_ context.Context, n string, u []string) error  { return h.act("stop", n, u) }

func (h *machine) Uninstall(_ context.Context, name string, purge bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.units, name)
	delete(h.users, name)
	if purge {
		delete(h.folder, name)
	}
	return nil
}

func (h *machine) Health(_ context.Context, name string) (map[string]string, error) {
	return map[string]string{name + "-web": "healthy"}, nil
}

func (h *machine) Logs(_ context.Context, name, container string, limit int) ([]string, error) {
	return []string{fmt.Sprintf("%s %q %d", name, container, limit)}, nil
}

func (h *machine) Listening(context.Context, string) ([]PortUse, error) { return h.listen, nil }

// The browser and the import read h.src: a folder of the host by its path,
// each holding its files.
func (h *machine) Browse(_ context.Context, dir string) (Listing, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	files, ok := h.src[dir]
	if !ok {
		return Listing{}, ErrBadPath
	}
	l := Listing{Path: dir, Entries: []Entry{}}
	for f := range files {
		l.Entries = append(l.Entries, Entry{Name: f, Kind: "file"})
		l.Stack = l.Stack || f == "compose.yaml"
	}
	return l, nil
}

func (h *machine) Preview(_ context.Context, file string) ([]byte, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	dir, name := path.Split(file)
	text, ok := h.src[strings.TrimSuffix(dir, "/")][name]
	if !ok {
		return nil, false, ErrBadPath
	}
	return []byte(text), false, nil
}

func (h *machine) ReadSource(_ context.Context, from string) ([]byte, []byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	files, ok := h.src[from]
	if !ok || files["compose.yaml"] == "" {
		return nil, nil, ErrNoDefinition
	}
	return []byte(files["compose.yaml"]), []byte(files[".env"]), nil
}

func (h *machine) sourceFiles(from string, paths []string) ([]Input, []string, map[string]string) {
	files := h.src[from]
	picked := map[string]string{}
	var missing []string
	for _, p := range append([]string{"compose.yaml", ".env"}, paths...) {
		found := false
		for f, text := range files {
			if within(f, p) {
				picked[f], found = text, true
			}
		}
		if !found && p != ".env" {
			missing = append(missing, p)
		}
	}
	var in []Input
	for f, text := range picked {
		in = append(in, Input{Path: f, Mode: 0o400, Size: int64(len(text)), SHA256: hash([]byte(text))})
	}
	return in, missing, picked
}

func (h *machine) SourceManifest(_ context.Context, from string, paths []string) ([]Input, []string, []string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	in, missing, _ := h.sourceFiles(from, paths)
	return in, missing, nil, nil
}

func (h *machine) StageSource(_ context.Context, name, from string) ([]byte, []byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	files, ok := h.src[from]
	if !ok || files["compose.yaml"] == "" {
		return nil, nil, ErrNoDefinition
	}
	h.staged[name] = map[string]string{"compose.yaml": files["compose.yaml"]}
	if env, ok := files[".env"]; ok {
		h.staged[name][".env"] = env
	}
	return []byte(files["compose.yaml"]), []byte(files[".env"]), nil
}

func (h *machine) StageSourcePaths(_ context.Context, name, from string, paths []string) ([]Input, []string, []string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var missing []string
	for _, p := range paths {
		found := false
		for file, text := range h.src[from] {
			if within(file, p) {
				h.staged[name][file], found = text, true
			}
		}
		if !found {
			missing = append(missing, p)
		}
	}
	var files []Input
	for file, text := range h.staged[name] {
		files = append(files, Input{Path: file, Mode: 0o400, Size: int64(len(text)), SHA256: hash([]byte(text))})
	}
	return files, missing, nil, nil
}

// Adopt writes the staged copy as the definition in the host's steps: the
// adoption written down, the definition it replaces moved aside (h.aside holds
// it, and nil for a name that had none), the new one in. It can fail, or the
// core can stop, after each.
func (h *machine) Adopt(_ context.Context, name string, replace bool, a Adoption) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, open := h.begun[name]; open {
		return errors.New("an import of the stack is not settled yet")
	}
	old, has := h.defs[name]
	if has && !replace {
		return ErrDuplicate
	}
	h.begun[name] = a
	h.stop("Adopt:recorded")
	if err := h.failing("Adopt"); err != nil {
		return err
	}
	h.aside[name] = old // nil when there was none
	delete(h.defs, name)
	h.stop("Adopt:aside")
	h.defs[name] = maps.Clone(h.staged[name])
	h.said("adopt %s", name)
	return nil
}

func (h *machine) Adopting(_ context.Context, name string) (Adoption, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.failing("Adopting"); err != nil {
		return Adoption{}, false, err
	}
	a, ok := h.begun[name]
	return a, ok, nil
}

func (h *machine) Unsettled(context.Context) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := slices.Collect(maps.Keys(h.begun))
	sort.Strings(out)
	return out, nil
}

func (h *machine) LeftAside(context.Context) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.leftAside), nil
}

func (h *machine) Settle(_ context.Context, name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, open := h.begun[name]; !open {
		return nil
	}
	if err := h.failing("Settle"); err != nil {
		return err
	}
	// As the host: going forward never leaves a stack that had a definition
	// without one.
	if _, in := h.defs[name]; !in && h.aside[name] != nil {
		h.defs[name] = h.aside[name]
	}
	delete(h.aside, name)
	delete(h.begun, name)
	h.said("settle %s", name)
	return nil
}

func (h *machine) Restore(_ context.Context, name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, open := h.begun[name]; !open {
		return nil
	}
	if err := h.failing("Restore"); err != nil {
		return err
	}
	if old, kept := h.aside[name]; kept && old == nil {
		delete(h.defs, name)
	} else if kept {
		h.defs[name] = old
	}
	delete(h.aside, name)
	delete(h.begun, name)
	h.said("restore %s", name)
	return nil
}

// rows is a Store in memory.
type rows struct {
	mu      sync.Mutex
	all     map[string]Service
	sources map[string]Source
	fail    map[string]error // a method's name → the error its next call answers
	die     string           // "Accept:before", "Accept:after" or "SetApplied": the core stops there
	ids     int
	down    map[string]int     // a method's name → how many of its next calls fail
	replace map[string]*Deploy // a method's name → the deploy found in the row at its call
}

// failing answers the error set for method, once. The caller holds mu.
func (r *rows) failing(method string) error {
	err := r.fail[method]
	delete(r.fail, method)
	return err
}

func (r *rows) All(context.Context) ([]Service, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []Service{}
	for _, s := range r.all {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (r *rows) Get(_ context.Context, name string) (Service, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.all[name]
	if !ok {
		return Service{}, ErrNotFound
	}
	return s, nil
}

// Accept writes the row, the source and the plan, or none of them. Its
// answer can be lost after it wrote ("Accept:lost"), and the core can stop
// before or after it.
func (r *rows) Accept(_ context.Context, name string, isNew bool, src *Source, p Pending) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.die == "Accept:before" {
		r.die = ""
		panic(died{"Accept:before"})
	}
	if err := r.failing("Accept"); err != nil {
		return err
	}
	s, has := r.all[name]
	switch {
	case isNew && has:
		return ErrDuplicate
	case !isNew && !has:
		return ErrNotFound
	case isNew:
		r.ids++
		s = Service{Name: name, ID: fmt.Sprintf("stack-%d", r.ids), State: Deploying}
	}
	if src != nil {
		if r.sources == nil {
			r.sources = map[string]Source{}
		}
		r.sources[name] = *src
	}
	s.Pending = &p
	r.all[name] = s
	if r.die == "Accept:after" {
		r.die = ""
		panic(died{"Accept:after"})
	}
	return r.failing("Accept:lost")
}

func (r *rows) set(name string, fn func(*Service)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.all[name]
	if !ok {
		return ErrNotFound
	}
	fn(&s)
	r.all[name] = s
	return nil
}

func (r *rows) SetState(_ context.Context, name string, st State) error {
	return r.set(name, func(s *Service) { s.State = st })
}

func (r *rows) SetPending(_ context.Context, name string, p Pending) error {
	r.mu.Lock()
	err := r.failing("SetPending")
	r.mu.Unlock()
	if err != nil {
		return err
	}
	return r.set(name, func(s *Service) { s.Pending = &p })
}

func (r *rows) SetApplied(_ context.Context, name string, a Applied) error {
	r.mu.Lock()
	dies := r.die == "SetApplied"
	err := r.failing("SetApplied")
	r.mu.Unlock()
	if dies {
		r.die = ""
		panic(died{"SetApplied"})
	}
	if err != nil {
		return err
	}
	return r.set(name, func(s *Service) { s.Applied, s.Pending, s.State, s.AppliedAt = a, nil, Deployed, time.Now() })
}

func (r *rows) SetStopped(_ context.Context, name string, stopped []string) error {
	return r.set(name, func(s *Service) { s.Stopped = stopped })
}

func (r *rows) Source(_ context.Context, name string) (Source, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sources[name]
	return s, ok, nil
}

// SetSource writes a source's record by itself, as only a test does.
func (r *rows) SetSource(_ context.Context, name string, s Source) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sources == nil {
		r.sources = map[string]Source{}
	}
	r.sources[name] = s
	return nil
}

func (r *rows) Remove(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.all[name]; !ok {
		return ErrNotFound
	}
	delete(r.all, name)
	return nil
}

const (
	digestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// site is a stack of two services: web reads a configuration file and a
// variable from .env, and needs db, whose data is in a folder.
const site = `services:
  db:
    image: example.com/db:1
    volumes: ["./data:/var/lib/db"]
  web:
    image: example.com/web:1
    depends_on: [db]
    environment: {TOKEN: "${TOKEN}"}
    volumes: ["./web.conf:/etc/web.conf:ro"]
    ports: ["127.0.0.1:8080:8080"]
`

type fixture struct {
	t *testing.T
	m *Module
	h *machine
	s *rows
}

func setup(t *testing.T) fixture {
	t.Helper()
	h, s := newMachine(), &rows{all: map[string]Service{}}
	h.registry["example.com/db:1"], h.registry["example.com/web:1"] = digestA, digestA
	h.defs["shop"] = map[string]string{"compose.yaml": site, ".env": "TOKEN=t0ken\n", "web.conf": "listen 8080\n"}
	m := NewModule(s, h)
	m.pace = pace{look: time.Millisecond, steady: 10 * time.Millisecond, wait: 150 * time.Millisecond, pull: time.Second, end: time.Second, retry: time.Millisecond}
	t.Cleanup(m.DeploysEnd)
	return fixture{t: t, m: m, h: h, s: s}
}

// accept is the hash a review of name answers now.
func (f fixture) accept(name string) string {
	f.t.Helper()
	r, err := f.m.check(context.Background(), CheckAsk{Name: name})
	if err != nil {
		f.t.Fatalf("check %s: %v", name, err)
	}
	return r.SHA256
}

func (f fixture) add(name string) View {
	f.t.Helper()
	v, err := f.m.add(context.Background(), Accept{Name: name, Accept: f.accept(name)})
	if err != nil {
		f.t.Fatalf("add %s: %v", name, err)
	}
	f.h.calls("")
	return v
}

func (f fixture) apply(name string) (View, error) {
	f.t.Helper()
	return f.m.applyVerb(context.Background(), Accept{Name: name, Accept: f.accept(name)})
}

func (f fixture) unitNames(name string) []string {
	out := []string{}
	for p := range f.h.units[name] {
		out = append(out, strings.TrimPrefix(p, unitDir))
	}
	sort.Strings(out)
	return out
}

func TestAStackIsReviewedThenAdded(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	av, err := f.m.available(ctx, struct{}{})
	if err != nil || len(av) != 1 || av[0].Name != "shop" {
		t.Fatalf("available = %+v, %v", av, err)
	}
	r, err := f.m.check(ctx, CheckAsk{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Files) != 3 || len(r.Containers) != 2 || refused(r.Findings) || r.Containers[1].Mounts[0] != "web.conf → /etc/web.conf (read-only)" || r.Containers[0].Mounts[0] != "data → /var/lib/db (data)" {
		t.Fatalf("the review = %+v", r)
	}
	if len(f.h.users) != 0 || len(f.s.all) != 0 {
		t.Fatal("a review made a user or a row")
	}

	// An apply names what was reviewed. Anything else is refused, with nothing done.
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: "not-the-hash"}); !errors.Is(err, ErrChanged) {
		t.Fatalf("add with another hash = %v; want ErrChanged", err)
	}
	// An edit of .env alone, after the review, changes what an apply must be given.
	f.h.defs["shop"][".env"] = "TOKEN=another\n"
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: r.SHA256}); !errors.Is(err, ErrChanged) {
		t.Fatalf("add after .env changed = %v; want ErrChanged", err)
	}
	f.h.defs["shop"]["web.conf"] = "listen 8081\n"
	if got := f.accept("shop"); got == r.SHA256 {
		t.Fatal("a changed configuration file left the review's hash as it was")
	}
	if len(f.h.users) != 0 || len(f.s.all) != 0 {
		t.Fatal("a refused add made a user or a row")
	}

	v := f.add("shop")
	if v.State != string(Deployed) || v.User != "ap-shop" || len(v.Containers) != 2 || v.Containers[1].Service != "web" || v.Containers[1].Health != "healthy" || v.Containers[1].Active != "active" {
		t.Fatalf("the view = %+v", v)
	}
	if got, want := f.unitNames("shop"), []string{"shop-db.container", "shop-web.container", "shop.network"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the units = %v; want %v", got, want)
	}
	web := f.h.units["shop"][unitDir+"shop-web.container"]
	if !strings.Contains(web, "Image=example.com/web@"+digestA+"\n") || strings.Contains(web, "another") {
		t.Errorf("web's unit runs its image by another name than its digest, or holds the secret:\n%s", web)
	}
	folder := f.h.folder["shop"]
	if folder["web.conf"] != "listen 8081\n" || folder[".autopanel/web.env"] != "TOKEN=another\n" || folder["data"] != "<dir>" || folder["compose.yaml"] == "" {
		t.Errorf("the stack's folder = %q", folder)
	}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: f.accept("shop")}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("a second add = %v; want ErrDuplicate", err)
	}
	if got, err := f.m.available(ctx, struct{}{}); err != nil || len(got) != 0 {
		t.Errorf("available after the add = %+v, %v; want none", got, err)
	}
	users, err := f.m.Users(ctx)
	if err != nil || users["ap-shop"] != "shop" {
		t.Errorf("Users = %v, %v", users, err)
	}
}

func TestAStackThatIsRefusedChangesNothing(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.h.defs["shop"]["compose.yaml"] = "services:\n  web: {image: example.com/web:1, privileged: true}\n"
	r, err := f.m.check(ctx, CheckAsk{Name: "shop"})
	if err != nil || !refused(r.Findings) {
		t.Fatalf("the review = %+v, %v; want a refusal", r, err)
	}
	_, err = f.m.add(ctx, Accept{Name: "shop", Accept: r.SHA256})
	var d interface{ PublicDetail() string }
	if !errors.Is(err, ErrRefused) || !errors.As(err, &d) || !strings.Contains(d.PublicDetail(), "privileged") {
		t.Fatalf("add = %v; want ErrRefused naming the key", err)
	}
	if len(f.h.users) != 0 || len(f.s.all) != 0 || len(f.h.units) != 0 {
		t.Fatal("a refused stack made a user, a row or a unit")
	}

	for what, c := range map[string]struct {
		name string
		want error
	}{"a bad name": {"../shop", ErrBadName}, "no folder": {"nothing", ErrNoDefinition}} {
		if _, err := f.m.check(ctx, CheckAsk{Name: c.name}); !errors.Is(err, c.want) {
			t.Errorf("check of %s = %v; want %v", what, err, c.want)
		}
	}
	f.h.podman = [2]int{4, 4}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: r.SHA256}); !errors.Is(err, ErrOldPodman) {
		t.Errorf("add on Podman 4.4 = %v; want ErrOldPodman", err)
	}
	f.h.podman = [2]int{}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: r.SHA256}); !errors.Is(err, ErrNoPodman) {
		t.Errorf("add with no Podman = %v; want ErrNoPodman", err)
	}
}

// TestAnApplyRestartsWhatItsChangeTouches: a changed configuration file
// leaves the unit's text as it was, and the container must still restart.
func TestAnApplyRestartsWhatItsChangeTouches(t *testing.T) {
	f := setup(t)
	f.add("shop")

	// Nothing changed: nothing restarts, and no image is asked for again.
	f.h.offline = true
	if _, err := f.apply("shop"); err != nil {
		t.Fatalf("an apply of the same definition, with no registry: %v", err)
	}
	if got := f.h.calls("restart"); len(got) != 0 {
		t.Errorf("an apply that changed nothing restarted %v", got)
	}
	f.h.offline = false

	f.h.defs["shop"]["web.conf"] = "listen 9090\n"
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	if got := f.h.calls("restart"); !reflect.DeepEqual(got, []string{"restart shop shop-web.service"}) {
		t.Errorf("after a change to web's file, restarted = %v; want web alone", got)
	}
	if f.h.folder["shop"]["web.conf"] != "listen 9090\n" {
		t.Error("the changed file was not committed")
	}

	// A key of .env that web uses: its generated file changes, and so it restarts.
	f.h.defs["shop"][".env"] = "TOKEN=rotated\n"
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	if got := f.h.calls("restart"); !reflect.DeepEqual(got, []string{"restart shop shop-web.service"}) {
		t.Errorf("after a change to .env, restarted = %v; want web alone", got)
	}

	// An apply does not move a tag: the registry now answers another digest,
	// and the unit still runs the one that was pulled.
	f.h.registry["example.com/web:1"] = digestB
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	if got := f.h.calls("pull"); len(got) != 0 {
		t.Errorf("an apply pulled %v", got)
	}
	// services.pull does.
	v, err := f.m.pull(context.Background(), Ref{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Outcome != DeployRunning {
		t.Fatalf("a pull answered %+v; want a deploy that runs", v)
	}
	f.m.DeploysEnd()
	after, err := f.m.list(context.Background(), struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	web := after[0].Containers[1]
	if web.Digest != digestB || !strings.Contains(f.h.units["shop"][unitDir+"shop-web.container"], "@"+digestB+"\n") {
		t.Errorf("after a pull, web = %+v, its deploy %+v", web, after[0].Deploy)
	}
	if got := f.h.calls("restart"); !reflect.DeepEqual(got, []string{"restart shop shop-web.service"}) {
		t.Errorf("after a pull, restarted = %v; want the one whose image changed", got)
	}
}

// TestAFolderMountedReadOnlyIsManaged: its files are the definition's, an
// apply after the first takes it for what it is, and it goes when the
// definition no longer mounts it.
func TestAFolderMountedReadOnlyIsManaged(t *testing.T) {
	f := setup(t)
	f.h.defs["shop"]["compose.yaml"] = strings.Replace(site, `"./web.conf:/etc/web.conf:ro"`, `"./web.conf:/etc/web.conf:ro", "./pages:/pages:ro"`, 1)
	f.h.defs["shop"]["pages/index.html"], f.h.defs["shop"]["pages/img/logo.svg"] = "one", "<svg/>"
	f.add("shop")
	if _, err := f.apply("shop"); err != nil {
		t.Fatalf("a second apply of a stack with a read-only folder: %v", err)
	}
	f.h.defs["shop"]["pages/index.html"] = "two"
	delete(f.h.defs["shop"], "pages/img/logo.svg")
	f.h.calls("")
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	folder := f.h.folder["shop"]
	if _, has := folder["pages/img/logo.svg"]; has || folder["pages/index.html"] != "two" {
		t.Errorf("the folder after a file changed and another left the definition = %q", folder)
	}
	if got := f.h.calls("restart"); !reflect.DeepEqual(got, []string{"restart shop shop-web.service"}) {
		t.Errorf("restarted = %v; want web, which mounts the folder", got)
	}
	f.h.defs["shop"]["compose.yaml"] = site
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	for file := range f.h.folder["shop"] {
		if strings.HasPrefix(file, "pages") {
			t.Errorf("%s is left of a folder the definition no longer mounts", file)
		}
	}
}

// TestAnApplyNeverWritesData: the folder a container writes to is made once.
func TestAnApplyNeverWritesData(t *testing.T) {
	f := setup(t)
	f.add("shop")
	f.h.folder["shop"]["data/db.sqlite"] = "the family's history"
	delete(f.h.folder["shop"], "data")

	f.h.defs["shop"]["web.conf"] = "listen 9090\n"
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	if f.h.folder["shop"]["data/db.sqlite"] != "the family's history" {
		t.Fatal("an apply touched the stack's data")
	}

	// The same folder, now mounted read-only, would make it a managed file
	// that an apply replaces. Refused: data stays data.
	for what, compose := range map[string]string{
		"the data mount turned read-only": strings.Replace(site, `"./data:/var/lib/db"`, `"./data:/var/lib/db:ro"`, 1),
		"a folder inside it mounted read-only": strings.Replace(site, `volumes: ["./web.conf:/etc/web.conf:ro"]`,
			`volumes: ["./web.conf:/etc/web.conf:ro", "./data/conf:/c:ro"]`, 1),
	} {
		f.h.defs["shop"]["compose.yaml"] = compose
		f.h.defs["shop"]["data/db.sqlite"] = "a seed"
		f.h.defs["shop"]["data/conf/x"] = "x"
		r, err := f.m.check(context.Background(), CheckAsk{Name: "shop"})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, fd := range r.Findings {
			found = found || (fd.ID == "data-overlap" && fd.Severity == Refused)
		}
		if !found {
			t.Errorf("%s was not refused: %v", what, refusals(r.Findings))
		}
		if _, err := f.m.applyVerb(context.Background(), Accept{Name: "shop", Accept: r.SHA256}); !errors.Is(err, ErrRefused) {
			t.Errorf("%s was applied: %v", what, err)
		}
	}
	if f.h.folder["shop"]["data/db.sqlite"] != "the family's history" {
		t.Fatal("a refused apply touched the stack's data")
	}
}

// TestAnApplyRemovesWhatTheFileNoLongerHas, a failed apply's leftovers
// included: its unit is on disk though nothing applied names it.
func TestAnApplyRemovesWhatTheFileNoLongerHas(t *testing.T) {
	f := setup(t)
	f.add("shop")
	withCache := strings.Replace(site, "services:\n", "services:\n  cache:\n    image: example.com/web:1\n", 1)

	// An apply that adds a service fails after its units are written.
	f.h.defs["shop"]["compose.yaml"] = withCache
	f.h.fail["start"] = errors.New("systemd did not answer")
	_, err := f.apply("shop")
	var d interface{ PublicDetail() string }
	if !errors.Is(err, ErrIncomplete) || !errors.As(err, &d) || d.PublicDetail() != "start: systemd did not answer" {
		t.Fatalf("a failed apply = %v; want ErrIncomplete, naming its step and why", err)
	}
	if _, has := f.h.units["shop"][unitDir+"shop-cache.container"]; !has {
		t.Fatal("the test's premise: the failed apply wrote the new unit")
	}
	list, _ := f.m.list(context.Background(), struct{}{})
	if list[0].State != Incomplete || list[0].Step != "start" {
		t.Fatalf("after a failed apply the stack is %q at %q; want incomplete, at start", list[0].State, list[0].Step)
	}

	// The administrator takes the service out again. A second apply fails
	// too, earlier: the record must still hold what the first one left.
	f.h.defs["shop"]["compose.yaml"] = site
	for _, attempt := range []string{"second", "third"} {
		f.h.fail["EnsureUser"] = errors.New("the host did not answer")
		if _, err := f.apply("shop"); err == nil {
			t.Fatalf("the %s apply did not fail", attempt)
		}
		if _, has := f.h.units["shop"][unitDir+"shop-cache.container"]; !has {
			t.Fatal("the test's premise: these applies fail before anything is removed")
		}
	}

	// And one that fails later, at the moment it stops what is to go: what it
	// records then must still name the unit it has not deleted yet.
	f.h.fail["stop"] = errors.New("systemd did not answer")
	if _, err := f.apply("shop"); err == nil {
		t.Fatal("the fourth apply did not fail")
	}
	if _, has := f.h.units["shop"][unitDir+"shop-cache.container"]; !has {
		t.Fatal("the test's premise: the unit is still there after the stop failed")
	}

	f.h.calls("")
	v, err := f.apply("shop")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := f.unitNames("shop"), []string{"shop-db.container", "shop-web.container", "shop.network"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the units = %v; want %v: a unit a failed apply wrote would start at the next boot", got, want)
	}
	if v.State != string(Deployed) || len(v.Containers) != 2 {
		t.Errorf("the view = %+v", v)
	}

	// A service the file drops: stopped, and its unit deleted.
	f.h.defs["shop"]["compose.yaml"] = strings.Split(site, "  web:")[0]
	r, _ := f.m.check(context.Background(), CheckAsk{Name: "shop"})
	if !reflect.DeepEqual(r.Removes, []string{"web"}) {
		t.Errorf("the review's removes = %v; want web", r.Removes)
	}
	f.h.calls("")
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	if got := f.h.calls("stop"); !reflect.DeepEqual(got, []string{"stop shop shop-web.service"}) {
		t.Errorf("stopped = %v; want web", got)
	}
	if got, want := f.unitNames("shop"), []string{"shop-db.container", "shop.network"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the units = %v; want %v", got, want)
	}
	if _, has := f.h.folder["shop"]["web.conf"]; has {
		t.Error("a managed file the definition no longer has was left in the stack's folder")
	}
	if _, has := f.h.folder["shop"][".autopanel/web.env"]; has {
		t.Error("a generated file of a service that is gone was left")
	}
}

// TestARetryRestartsWhatChanged: after a failure the folder already holds the
// new files, so "changed" is measured against what was applied.
func TestARetryRestartsWhatChanged(t *testing.T) {
	f := setup(t)
	f.add("shop")
	f.h.defs["shop"]["web.conf"] = "listen 9090\n"
	f.h.fail["Install"] = errors.New("no space")
	if _, err := f.apply("shop"); err == nil {
		t.Fatal("the apply did not fail")
	}
	if f.h.folder["shop"]["web.conf"] != "listen 9090\n" {
		t.Fatal("the test's premise: the failed apply committed the new file")
	}
	f.h.calls("")
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	if got := f.h.calls("restart"); !reflect.DeepEqual(got, []string{"restart shop shop-web.service"}) {
		t.Errorf("the retry restarted %v; want web, whose file changed since the last apply that finished", got)
	}
}

// TestPrepareStartsNothing, and the add after it needs no registry.
func TestPrepareStartsNothing(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	v, err := f.m.prepare(ctx, Accept{Name: "shop", Accept: f.accept("shop")})
	if err != nil {
		t.Fatal(err)
	}
	if v.State != Prepared || len(v.Containers) != 0 {
		t.Fatalf("the view = %+v; want prepared, with no container", v)
	}
	if len(f.h.units["shop"]) != 0 || len(f.h.calls("start")) != 0 {
		t.Fatal("prepare wrote a unit or started one")
	}
	if !f.h.users["shop"] || f.h.folder["shop"]["web.conf"] == "" || !f.h.held["shop"]["example.com/web@"+digestA] {
		t.Fatal("prepare left no user, no files or no image")
	}
	// The data is put in by hand, between the two.
	f.h.folder["shop"]["data/db.sqlite"] = "restored"
	delete(f.h.folder["shop"], "data")

	// The files prepare itself put there are not taken for data, and no image
	// is pulled again: the network may be cut by now.
	f.h.offline = true
	f.h.registry["example.com/web:1"] = digestB
	v, err = f.m.add(ctx, Accept{Name: "shop", Accept: f.accept("shop")})
	if err != nil {
		t.Fatalf("add after prepare: %v", err)
	}
	if v.State != string(Deployed) || len(v.Containers) != 2 || v.Containers[1].Digest != digestA {
		t.Fatalf("the view = %+v; want it deployed, on the digests prepare pulled", v)
	}
	if got := f.h.calls("start"); !reflect.DeepEqual(got, []string{"start shop shop-db.service shop-web.service"}) {
		t.Errorf("started = %v", got)
	}
	if f.h.folder["shop"]["data/db.sqlite"] != "restored" {
		t.Error("the add touched the data put in after prepare")
	}
}

// TestAStopIsRememberedAndCoversWhatDependsOnIt: a dependant that starts
// would start what it needs.
func TestAStopIsRememberedAndCoversWhatDependsOnIt(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.add("shop")
	db, web := unitDir+"shop-db.container", unitDir+"shop-web.container"

	v, err := f.m.stop(ctx, Ref{Name: "shop", Service: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Containers[0].Stopped || !v.Containers[1].Stopped {
		t.Fatalf("after stopping db: %+v; want db and web, which needs it, both stopped", v.Containers)
	}
	if got := f.h.calls("stop"); !reflect.DeepEqual(got, []string{"stop shop shop-db.service shop-web.service"}) {
		t.Errorf("stopped = %v", got)
	}
	for _, u := range []string{db, web} {
		if strings.Contains(f.h.units["shop"][u], "[Install]") {
			t.Errorf("%s keeps its [Install] section: a boot would start it", u)
		}
	}

	if _, err := f.m.start(ctx, Ref{Name: "shop", Service: "web"}); !errors.Is(err, ErrStoppedNeed) {
		t.Fatalf("starting web while db is stopped = %v; want ErrStoppedNeed", err)
	}
	if _, err := f.m.restart(ctx, Ref{Name: "shop"}); err != nil || len(f.h.calls("restart")) != 0 {
		t.Errorf("a restart of the stack started what was stopped (%v)", err)
	}

	// An apply keeps them stopped, and so a service it adds that needs one.
	f.h.defs["shop"]["compose.yaml"] = site + "  worker:\n    image: example.com/web:1\n    depends_on: [web]\n"
	f.h.defs["shop"]["web.conf"] = "listen 9090\n"
	f.h.calls("")
	v, err = f.apply("shop")
	if err != nil {
		t.Fatal(err)
	}
	if got := append(f.h.calls("start"), f.h.calls("restart")...); len(got) != 0 {
		t.Errorf("the apply started or restarted %v; every service is stopped, or needs one that is", got)
	}
	for _, c := range v.Containers {
		if !c.Stopped {
			t.Errorf("%s is not recorded as stopped", c.Service)
		}
	}
	if strings.Contains(f.h.units["shop"][unitDir+"shop-worker.container"], "[Install]") {
		t.Error("the added service keeps its [Install] section: at boot it would start, and db with it")
	}

	if _, err := f.m.start(ctx, Ref{Name: "shop", Service: "db"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.h.units["shop"][db], "[Install]") || strings.Contains(f.h.units["shop"][web], "[Install]") {
		t.Error("after starting db: db has its [Install] section back, and web, still stopped, has not")
	}
	f.h.calls("")
	v, err = f.m.start(ctx, Ref{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.h.calls("start"); !reflect.DeepEqual(got, []string{"start shop shop-db.service shop-web.service shop-worker.service"}) {
		t.Errorf("starting the stack started %v", got)
	}
	for _, c := range v.Containers {
		if c.Stopped {
			t.Errorf("%s is still recorded as stopped", c.Service)
		}
	}
}

func TestStacksDoNotShareAPort(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.add("shop")
	f.h.defs["blog"] = map[string]string{"compose.yaml": "services:\n  web: {image: example.com/web:1, ports: [\"127.0.0.1:8080:80\"]}\n"}
	r, err := f.m.check(ctx, CheckAsk{Name: "blog"})
	if err != nil {
		t.Fatal(err)
	}
	if got := refusals(r.Findings); len(got) != 1 || !strings.HasPrefix(got[0], "port-taken web 8080/tcp is stack shop's") {
		t.Errorf("a second stack on the first one's port: %q", got)
	}
	f.h.listen = []PortUse{{Proto: "tcp", From: 9000, To: 9000}}
	f.h.defs["blog"]["compose.yaml"] = "services:\n  web: {image: example.com/web:1, ports: [\"9000:80\"]}\n"
	r, _ = f.m.check(ctx, CheckAsk{Name: "blog"})
	if got := refusals(r.Findings); len(got) != 1 || !strings.HasPrefix(got[0], "port-in-use web 9000/tcp") {
		t.Errorf("a port another program listens on: %q", got)
	}
}

func TestRemoveLogsAndTheVerbsOfAStackThatIsNotThere(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	for what, err := range map[string]error{
		"start":  func() error { _, err := f.m.start(ctx, Ref{Name: "shop"}); return err }(),
		"pull":   func() error { _, err := f.m.pull(ctx, Ref{Name: "shop"}); return err }(),
		"apply":  func() error { _, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: "x"}); return err }(),
		"remove": func() error { _, err := f.m.remove(ctx, Remove{Name: "shop"}); return err }(),
		"logs":   func() error { _, err := f.m.logs(ctx, LogsAsk{Name: "shop"}); return err }(),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s of a stack that is not registered = %v; want ErrNotFound", what, err)
		}
	}
	f.add("shop")
	if _, err := f.m.stop(ctx, Ref{Name: "shop", Service: "nothing"}); !errors.Is(err, ErrNoService) {
		t.Errorf("stop of a service the stack has not = %v; want ErrNoService", err)
	}
	l, err := f.m.logs(ctx, LogsAsk{Name: "shop", Service: "web", Limit: 9999})
	if err != nil || !reflect.DeepEqual(l.Lines, []string{`shop "shop-web" 500`}) {
		t.Errorf("logs = %v, %v; want web's container, 500 lines at most", l.Lines, err)
	}
	if _, err := f.m.remove(ctx, Remove{Name: "shop", Purge: true}); err != nil {
		t.Fatal(err)
	}
	if len(f.s.all) != 0 || f.h.users["shop"] || f.h.folder["shop"] != nil {
		t.Error("a purge left a row, a user or the folder")
	}
	if got, _ := f.m.available(ctx, struct{}{}); len(got) != 1 {
		t.Errorf("after the removal the definition is offered again: %v", got)
	}

	// A row an older AutoPanel made from a template: shown, and only removed.
	f.s.all["turn"] = Service{Name: "turn", State: Deployed, Legacy: true}
	list, _ := f.m.list(ctx, struct{}{})
	if len(list) != 1 || list[0].State != LegacyRow {
		t.Fatalf("the list = %+v", list)
	}
	if _, err := f.m.start(ctx, Ref{Name: "turn"}); !errors.Is(err, ErrLegacy) {
		t.Errorf("start of a templated service = %v; want ErrLegacy", err)
	}
	if _, err := f.m.remove(ctx, Remove{Name: "turn"}); err != nil {
		t.Errorf("remove of a templated service: %v", err)
	}
}

func TestEveryDeclaredErrorHasItsOwnCode(t *testing.T) {
	seen := map[int64]string{}
	for _, e := range NewModule(nil, nil).Errors() {
		if other, dup := seen[e.Code]; dup {
			t.Errorf("%s and %s share the code %d", e.Name, other, e.Code)
		}
		seen[e.Code] = e.Name
		if e.Err == nil || e.Message == "" || !strings.HasPrefix(e.Name, "services.") {
			t.Errorf("%+v is not a whole public error", e)
		}
	}
}

// TestAStackIsImportedFromAnywhere: a folder of the host is reviewed where it
// is, and copied into the stacks' directory with its source recorded when the
// review is accepted; the source changing is seen, and it is reviewed again
// from where it is and written over the definition only when that review is
// accepted, without changing what runs before then.
func TestAStackIsImportedFromAnywhere(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	delete(f.h.defs, "shop")
	const folder = "/home/admin/services/shop"
	f.h.src[folder] = map[string]string{"compose.yaml": site, ".env": "TOKEN=t0ken\n", "web.conf": "listen 8080\n", "notes.txt": "not part of it"}

	l, err := f.m.browse(ctx, Browse{Path: folder})
	if err != nil || !l.Stack {
		t.Fatalf("browse = %+v, %v; want a stack's folder", l, err)
	}
	p, err := f.m.preview(ctx, Browse{Path: folder + "/.env"})
	if err != nil || strings.Contains(p.Text, "t0ken") || p.Masked != 1 {
		t.Fatalf("the preview of .env = %+v, %v; want its value masked", p, err)
	}

	imp, err := f.m.importVerb(ctx, Import{From: folder})
	if err != nil || imp.Name != "shop" || len(imp.Files) != 3 {
		t.Fatalf("import = %+v, %v; want compose.yaml, .env and web.conf, named for the folder", imp, err)
	}
	if _, err := f.m.importVerb(ctx, Import{From: folder, Name: "Bad Name"}); !errors.Is(err, ErrBadName) {
		t.Errorf("an import under a bad name = %v", err)
	}
	r, err := f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{From: folder}})
	if err != nil || r.SHA256 != imp.SHA256 || len(r.Containers) != 2 {
		t.Fatalf("the review of the folder = %+v, %v; want the import's hash %s", r, err, imp.SHA256)
	}
	v, err := f.m.add(ctx, Accept{Name: "shop", Accept: r.SHA256, Origin: Origin{From: folder}})
	if err != nil {
		t.Fatal(err)
	}
	f.h.calls("")
	if def := f.h.defs["shop"]; len(def) != 3 || def["web.conf"] != "listen 8080\n" {
		t.Fatalf("the definition written = %v; want compose.yaml, .env and web.conf, and no file the compose file does not name", def)
	}
	if got := f.accept("shop"); got != imp.SHA256 {
		t.Errorf("the review of the definition as written is %s, not the import's %s", got, imp.SHA256)
	}
	if v.Source == nil || v.Source.Path != folder || v.Source.State != "same" {
		t.Fatalf("the stack's source = %+v; want its folder, the same as imported", v.Source)
	}
	if _, err := f.m.importVerb(ctx, Import{From: folder}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("an import under a registered stack's name = %v; want ErrDuplicate", err)
	}

	f.h.src[folder]["web.conf"] = "listen 9090\n"
	list, _ := f.m.list(ctx, struct{}{})
	if list[0].Source.State != "changed" {
		t.Fatalf("after the source changed, its state = %q", list[0].Source.State)
	}
	again, err := f.m.reimport(ctx, Ref{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if f.h.defs["shop"]["web.conf"] != "listen 8080\n" || len(f.h.calls("restart")) != 0 {
		t.Fatal("asking for the source again wrote the definition, or changed what runs")
	}
	r, err = f.m.check(ctx, CheckAsk{Name: "shop", Origin: Origin{Source: true}})
	if err != nil || r.SHA256 != again.SHA256 || r.SHA256 == imp.SHA256 {
		t.Fatalf("the review of the source = %s, %v; want the hash asking again answered, %s", r.SHA256, err, again.SHA256)
	}
	if f.h.defs["shop"]["web.conf"] != "listen 8080\n" {
		t.Fatal("a review of the source wrote the definition")
	}
	if _, err := f.m.applyVerb(ctx, Accept{Name: "shop", Accept: r.SHA256, Origin: Origin{Source: true}}); err != nil {
		t.Fatal(err)
	}
	if f.h.defs["shop"]["web.conf"] != "listen 9090\n" {
		t.Fatal("the accepted review of the source did not write the definition")
	}
	if got := f.h.calls("restart"); !reflect.DeepEqual(got, []string{"restart shop shop-web.service"}) {
		t.Errorf("the apply of the source restarted %v", got)
	}
	list, _ = f.m.list(ctx, struct{}{})
	if list[0].Source.State != "same" {
		t.Errorf("after its source was applied, the source's state = %q", list[0].Source.State)
	}
	delete(f.h.src, folder)
	list, _ = f.m.list(ctx, struct{}{})
	if list[0].Source.State != "missing" || list[0].Containers[0].Active != "active" {
		t.Errorf("with its source gone, the stack = %+v; want it running, the source missing", list[0])
	}
	if _, err := f.m.reimport(ctx, Ref{Name: "nothing"}); !errors.Is(err, ErrNoSource) {
		t.Errorf("a reimport of a stack never imported = %v", err)
	}
}

func TestAPreviewMasksSecrets(t *testing.T) {
	for _, c := range []struct {
		name, in, want string
		n              int
	}{
		{".env", "A=1\nexport B = two\n# a comment\nEMPTY=\n", "A=••••••\nexport B = ••••••\n# a comment\nEMPTY=\n", 2},
		{"web.env", "TOKEN=x\n", "TOKEN=••••••\n", 1},
		{"turnserver.conf", "static-auth-secret=abc\nlistening-port=3478\n", "static-auth-secret=••••••\nlistening-port=3478\n", 1},
		{"homeserver.yaml", "server_name: x\nmacaroon_secret_key: \"k\"\n  client_secret: s\n#  client_secret: \"old\"\n", "server_name: x\nmacaroon_secret_key: ••••••\n  client_secret: ••••••\n# client_secret: ••••••\n", 3},
		{"compose.yaml", "    environment: {TOKEN: \"${TOKEN}\"}\n    image: x\n", "    environment: {TOKEN: \"${TOKEN}\"}\n    image: x\n", 0},
		{"app.json", "{\n  \"api_key\": \"abc\",\n  \"name\": \"x\"\n}\n", "{\n  \"api_key\": ••••••\n  \"name\": \"x\"\n}\n", 1},
	} {
		got, n := Mask(c.name, c.in)
		if got != c.want || n != c.n {
			t.Errorf("Mask(%s) =\n%q, %d\nwant\n%q, %d", c.name, got, n, c.want, c.n)
		}
	}
}

// TestAnApplyAfterOneThatFailedMovesNoTag: a pull that failed leaves a plan
// with no digests. The next apply still runs what was applied: a service
// nobody touched keeps its image, though its tag has moved.
func TestAnApplyAfterOneThatFailedMovesNoTag(t *testing.T) {
	f := setup(t)
	f.add("shop")
	f.h.registry["example.com/web:1"], f.h.registry["example.com/db:1"] = digestB, digestB
	f.h.defs["shop"]["compose.yaml"] = site + "  new:\n    image: example.com/new:1\n"
	for range 2 { // and one that failed after one that failed
		if _, err := f.apply("shop"); err == nil {
			t.Fatal("an apply of an image that is not there succeeded")
		}
	}
	f.h.registry["example.com/new:1"] = digestA
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	svc, err := f.s.Get(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", "db"} {
		if u, _ := svc.Applied.unit(name); u.Digest != digestA || !strings.Contains(f.h.units["shop"][unitDir+"shop-"+name+".container"], "@"+digestA+"\n") {
			t.Errorf("%s moved to %.14s with nobody asking", name, u.Digest)
		}
	}
	for _, c := range f.h.calls("pull") {
		if strings.Contains(c, "web:1") || strings.Contains(c, "db:1") {
			t.Errorf("pulled again: %s", c)
		}
	}
	f.keepsWhatItRuns()
}

// TestAnImageThatChangedIsPulledAfterAFailedApply: the definition names another
// image than the one applied, and the plan that failed had none of it yet.
func TestAnImageThatChangedIsPulledAfterAFailedApply(t *testing.T) {
	f := setup(t)
	f.add("shop")
	f.h.defs["shop"]["compose.yaml"] = strings.Replace(site, "example.com/web:1", "example.com/web:2", 1)
	if _, err := f.apply("shop"); err == nil {
		t.Fatal("an apply of an image that is not there succeeded")
	}
	f.h.registry["example.com/web:2"] = digestB
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	svc, _ := f.s.Get(context.Background(), "shop")
	if u, _ := svc.Applied.unit("web"); u.Digest != digestB || u.Image != "example.com/web:2" {
		t.Errorf("web runs %s at %.14s; want the image the definition names", u.Image, u.Digest)
	}
}

// TestGoingBackAfterAFailedApply: another image was tried and the apply did not
// finish. With the definition as it was, the service runs the image it ran: its
// tag has moved, and nobody asked for that. When the other image was started,
// it is restarted onto its own.
func TestGoingBackAfterAFailedApply(t *testing.T) {
	const digestC = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	for what, c := range map[string]struct {
		set      func(f fixture)
		restarts []string
	}{
		"its pull failed": {func(fixture) {}, []string{}},
		"it was pulled, not started": {func(f fixture) {
			f.h.registry["example.com/web:2"] = digestC
			f.h.fail["restart"] = errors.New("no systemd")
		}, []string{"restart shop shop-web.service"}},
	} {
		t.Run(what, func(t *testing.T) {
			f := setup(t)
			f.add("shop")
			f.h.registry["example.com/web:1"] = digestB
			f.h.defs["shop"]["compose.yaml"] = strings.Replace(site, "example.com/web:1", "example.com/web:2", 1)
			c.set(f)
			if _, err := f.apply("shop"); err == nil {
				t.Fatal("the apply did not fail")
			}
			f.h.calls("")
			f.h.defs["shop"]["compose.yaml"] = site
			if _, err := f.apply("shop"); err != nil {
				t.Fatal(err)
			}
			svc, _ := f.s.Get(context.Background(), "shop")
			if u, _ := svc.Applied.unit("web"); u.Digest != digestA || !strings.Contains(f.h.units["shop"][unitDir+"shop-web.container"], "web@"+digestA+"\n") {
				t.Errorf("web went back to %s at %.14s; want the image it ran", u.Image, u.Digest)
			}
			got := []string{}
			for _, l := range f.h.log {
				if strings.HasPrefix(l, "restart") {
					got = append(got, l)
				}
			}
			if !reflect.DeepEqual(got, c.restarts) {
				t.Errorf("restarted %v; want %v", got, c.restarts)
			}
		})
	}
}

// TestGoingBackAfterAStartThatALaterPlanReplaced: another image was started by
// an apply that did not finish, and the one after it ended at a pull, so its plan
// says nothing of what runs. Going back restarts the service onto its own image,
// however many such plans came between, and then no more.
func TestGoingBackAfterAStartThatALaterPlanReplaced(t *testing.T) {
	for what, end := range map[string]func(f fixture){
		"its record failed": func(f fixture) { f.s.fail = map[string]error{"SetApplied": errors.New("the store does not answer")} },
		"the core stopped":  func(f fixture) { f.s.die = "SetApplied" },
	} {
		t.Run(what, func(t *testing.T) {
			f := setup(t)
			f.add("shop")
			f.h.registry["example.com/web:2"] = digestB
			f.h.defs["shop"]["compose.yaml"] = strings.Replace(site, "example.com/web:1", "example.com/web:2", 1)
			end(f)
			var err error
			if at := stopped(func() { _, err = f.apply("shop") }); at == "" && err == nil {
				t.Fatal("the apply came to its end")
			}
			f.h.defs["shop"]["compose.yaml"] = strings.Replace(site, "example.com/web:1", "example.com/web:3", 1)
			for range 2 {
				if _, err := f.apply("shop"); err == nil {
					t.Fatal("an apply of an image that is not there succeeded")
				}
			}
			f.h.calls("")
			f.h.defs["shop"]["compose.yaml"] = site
			if _, err := f.apply("shop"); err != nil {
				t.Fatal(err)
			}
			if got := f.h.calls("restart"); !reflect.DeepEqual(got, []string{"restart shop shop-web.service"}) {
				t.Errorf("restarted %v; want the one service that may run another image", got)
			}
			f.h.calls("")
			if _, err := f.apply("shop"); err != nil {
				t.Fatal(err)
			}
			if got := f.h.calls("restart"); len(got) != 0 {
				t.Errorf("and once more, with nothing changed: %v", got)
			}
		})
	}
}

// TestWhatWasNeverStartedIsNotRestarted: a stack that was prepared, and whose
// first add failed late, is started by the next one and no more; and a service a
// person stopped stays stopped, whatever was tried meanwhile.
func TestWhatWasNeverStartedIsNotRestarted(t *testing.T) {
	ctx, late := context.Background(), errors.New("the store does not answer")
	f := setup(t)
	if _, err := f.m.prepare(ctx, Accept{Name: "shop", Accept: f.accept("shop")}); err != nil {
		t.Fatal(err)
	}
	f.s.fail = map[string]error{"SetApplied": late}
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: f.accept("shop")}); err == nil {
		t.Fatal("the add did not fail")
	}
	f.h.calls("")
	if _, err := f.m.add(ctx, Accept{Name: "shop", Accept: f.accept("shop")}); err != nil {
		t.Fatal(err)
	}
	if got := f.h.calls("restart"); len(got) != 0 {
		t.Errorf("a prepared stack, added again: %v", got)
	}
	if svc, err := f.s.Get(ctx, "shop"); err != nil || svc.State != Deployed {
		t.Fatalf("%+v, %v", svc.State, err)
	}

	f = setup(t)
	f.add("shop")
	if _, err := f.m.stop(ctx, Ref{Name: "shop", Service: "web"}); err != nil {
		t.Fatal(err)
	}
	f.h.registry["example.com/web:2"] = digestB
	f.h.defs["shop"]["compose.yaml"] = strings.Replace(site, "example.com/web:1", "example.com/web:2", 1)
	f.s.fail = map[string]error{"SetApplied": late}
	for range 2 { // late, then at a pull
		if _, err := f.apply("shop"); err == nil {
			t.Fatal("the apply did not fail")
		}
		f.h.defs["shop"]["compose.yaml"] = strings.Replace(site, "example.com/web:1", "example.com/web:3", 1)
	}
	f.h.calls("")
	f.h.defs["shop"]["compose.yaml"] = site
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.h.calls("") {
		if (strings.HasPrefix(c, "start") || strings.HasPrefix(c, "restart")) && strings.Contains(c, "shop-web") {
			t.Errorf("a service that was stopped: %s", c)
		}
	}
}

// TestANewServicesFailedStartIsNotKept: a service that was never applied can run
// from an apply that did not finish; the next one restarts it onto its own.
func TestANewServicesFailedStartIsNotKept(t *testing.T) {
	f := setup(t)
	f.add("shop")
	f.h.registry["example.com/new:1"], f.h.registry["example.com/new:2"] = digestA, digestB
	f.h.defs["shop"]["compose.yaml"] = site + "  new:\n    image: example.com/new:1\n"
	f.s.fail = map[string]error{"SetApplied": errors.New("the store does not answer")}
	if _, err := f.apply("shop"); err == nil {
		t.Fatal("the apply did not fail")
	}
	f.h.calls("")
	f.h.defs["shop"]["compose.yaml"] = site + "  new:\n    image: example.com/new:2\n"
	if _, err := f.apply("shop"); err != nil {
		t.Fatal(err)
	}
	if got := f.h.calls("restart"); !reflect.DeepEqual(got, []string{"restart shop shop-new.service"}) {
		t.Errorf("restarted %v; want the new service alone", got)
	}
}
