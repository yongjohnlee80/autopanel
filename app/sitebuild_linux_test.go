//go:build linux

package app

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/services"
	coresite "github.com/yongjohnlee80/autopanel/core/site"
	hostsite "github.com/yongjohnlee80/autopanel/host/site"
)

// TestThePipelineKeepsAHeldBuildsFiles: the core's pipeline hands a held
// build's expected files to the host's directories, for the readers' group,
// and sweeps what is no longer kept.
func TestThePipelineKeepsAHeldBuildsFiles(t *testing.T) {
	g, err := user.LookupGroupId(strconv.Itoa(os.Getgid()))
	if err != nil {
		t.Skip("this user's group has no name")
	}
	if got := groupOwner(g.Name); got.GID != os.Getgid() {
		t.Fatalf("groupOwner(%s) = %+v", g.Name, got)
	}
	if got := groupOwner("autopanel-no-such-group"); got != (Owner{}) {
		t.Fatalf("a group that is not there: %+v", got)
	}
	me := Owner{UID: os.Getuid(), GID: os.Getgid()}
	p := &sitePipeline{files: hostsite.Files{Dir: filepath.Join(t.TempDir(), "site"), Owner: me, Builder: me, Reader: groupOwner(g.Name)}}
	w, err := p.files.Fresh("blog.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Out, "index.html"), []byte("<h1>held</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	job := coresite.Job{Host: "blog.example.com", Ref: w}
	if _, err := p.TakeAway(job); err != nil {
		t.Fatal(err)
	}
	if err := p.PublishHeld(job, 7, 3, []string{"index.html"}, nil); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(p.files.HeldRoot(), coresite.HeldFile("blog.example.com", 7, 3, "index.html"))
	if data, err := os.ReadFile(kept); err != nil || string(data) != "<h1>held</h1>" {
		t.Fatalf("the held file: %q, %v", data, err)
	}
	if err := p.SweepHeld("blog.example.com", map[int64]int64{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(kept); err == nil {
		t.Fatal("a held file nothing keeps was left")
	}
}

// onceBrokenHost is a host whose Podman answers nothing the first time it is
// asked, as after a boot, and answers from then on.
type onceBrokenHost struct {
	asked, users int
}

func (h *onceBrokenHost) EnsureUser(context.Context, string) error { h.users++; return nil }
func (h *onceBrokenHost) HasImage(context.Context, string, string) (bool, error) {
	if h.asked++; h.asked == 1 {
		return false, errors.New("podman: cannot set up namespace")
	}
	return true, nil
}
func (h *onceBrokenHost) Pull(context.Context, string, string, *services.Credential) (string, error) {
	return "", nil
}
func (h *onceBrokenHost) Transient(context.Context, string, []string, ...string) ([]byte, error) {
	return nil, nil
}

// TestAFailedPreparationIsTriedAgain: the builder that could not be made
// ready for one build is made ready for the next. Kept, the first failure
// would be every later build's answer until the core restarted, long after
// its cause had gone.
func TestAFailedPreparationIsTriedAgain(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip("this user has no name")
	}
	h := &onceBrokenHost{}
	own := Owner{UID: os.Getuid(), GID: os.Getgid()}
	p := &sitePipeline{
		files:   hostsite.Files{Dir: filepath.Join(t.TempDir(), "site"), Owner: own},
		builder: hostsite.Builder{Host: h, Image: "registry.example.com/kit@sha256:" + strings.Repeat("0", 64)},
		lookup:  func(string) (*user.User, error) { return me, nil },
	}
	if _, err := p.Prepare("blog.example.com"); err == nil || !strings.Contains(err.Error(), "the builder: podman: cannot set up namespace") {
		t.Fatalf("the first build's answer: %v", err)
	}
	job, err := p.Prepare("blog.example.com")
	if err != nil {
		t.Fatalf("the next build was refused with the first one's failure: %v", err)
	}
	if job.Host != "blog.example.com" || p.files.Builder != own {
		t.Fatalf("the job %+v, the builder's ids %+v", job, p.files.Builder)
	}
	// Once ready, it is not made ready again.
	if _, err := p.Prepare("blog.example.com"); err != nil {
		t.Fatal(err)
	}
	if h.asked != 2 || h.users != 2 {
		t.Fatalf("the host was asked %d times for the image and %d for the user; twice each makes it ready", h.asked, h.users)
	}

	// A host with no such user is not ready, and says so each time.
	gone := &sitePipeline{
		files:   hostsite.Files{Dir: filepath.Join(t.TempDir(), "site"), Owner: own},
		builder: hostsite.Builder{Host: &onceBrokenHost{asked: 1}, Image: "registry.example.com/kit@sha256:" + strings.Repeat("0", 64)},
		lookup:  func(name string) (*user.User, error) { return nil, user.UnknownUserError(name) },
	}
	for range 2 {
		if _, err := gone.Prepare("blog.example.com"); err == nil || !strings.Contains(err.Error(), "ap-site") {
			t.Fatalf("a host without the builder's user: %v", err)
		}
	}
}

// themeRunner keeps what the builder was asked to run.
type themeRunner struct {
	hostsite.Runner
	argv []string
}

func (r *themeRunner) Transient(_ context.Context, _ string, _ []string, argv ...string) ([]byte, error) {
	r.argv = argv
	return nil, nil
}

// TestABuildHasTheThemeItWasGiven: a job that was given a theme runs with it
// mounted read-only where the kit looks for it, and the next job of the same
// site, a held document's say, with none.
func TestABuildHasTheThemeItWasGiven(t *testing.T) {
	me := Owner{UID: os.Getuid(), GID: os.Getgid()}
	r := &themeRunner{}
	p := &sitePipeline{prepared: true, files: hostsite.Files{Dir: filepath.Join(t.TempDir(), "site"), Owner: me, Builder: me},
		builder: hostsite.Builder{Host: r, Image: "example.com/kit@sha256:" + strings.Repeat("a", 64)}}
	for _, given := range []bool{true, false} {
		job, err := p.Prepare("blog.example.com")
		if err != nil {
			t.Fatal(err)
		}
		if given {
			if err := p.Theme(job, "layouts/Home.astro", []byte("home")); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := p.Run(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		mounts := 0
		for _, a := range r.argv {
			if strings.Contains(a, ":/site/src/theme:") {
				mounts++
				if !strings.HasPrefix(a, "--volume="+job.Ref.(hostsite.Work).Dir+"/theme:/site/src/theme:ro") {
					t.Errorf("mounted as %s", a)
				}
			}
		}
		if want := map[bool]int{true: 1, false: 0}[given]; mounts != want {
			t.Errorf("given a theme %v: %d mounts of one", given, mounts)
		}
	}
}

// TestTheIndexsJobHasNoTheme: the job that makes the search's file runs the kit's own program, and is
// given no theme though the site has one. What the core then places in the pages never takes the
// place of a file that is there.
func TestTheIndexsJobHasNoTheme(t *testing.T) {
	me := Owner{UID: os.Getuid(), GID: os.Getgid()}
	r := &themeRunner{}
	p := &sitePipeline{prepared: true, files: hostsite.Files{Dir: filepath.Join(t.TempDir(), "site"), Owner: me, Builder: me},
		builder: hostsite.Builder{Host: r, Image: "example.com/kit@sha256:" + strings.Repeat("a", 64)}}
	job, err := p.Prepare("blog.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Theme(job, "layouts/Home.astro", []byte("home")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Index(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if said := strings.Join(r.argv, " "); !strings.Contains(said, "--site-index") || strings.Contains(said, "--site-build") || strings.Contains(said, "/site/src/theme") {
		t.Errorf("the index's job is %s", said)
	}
	if err := p.Place(job, coresite.SearchIndexPath, []byte("the core's")); err != nil {
		t.Fatal(err)
	}
	if err := p.Place(job, coresite.SearchIndexPath, []byte("another")); err == nil {
		t.Error("a file that was there is written over")
	}
	if got, err := os.ReadFile(filepath.Join(job.Ref.(hostsite.Work).Out, coresite.SearchIndexPath)); err != nil || string(got) != "the core's" {
		t.Errorf("the pages hold %q, %v", got, err)
	}
}
