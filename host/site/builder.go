//go:build linux

package site

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/yongjohnlee80/autopanel/core/services"
	hostservices "github.com/yongjohnlee80/autopanel/host/services"
	"github.com/yongjohnlee80/autopanel/internal/budget"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
)

// BuilderStack is the name the builder's user is made under: ap-site. No
// stack may take it (services.BuiltIn).
const BuilderStack = "site"

// The bounds of one build (docs/decisions/site.md, "The builder").
const (
	buildMemory   = "512m"
	buildPids     = "256"
	buildSeconds  = 120
	buildFileSize = "10485760" // 10 MiB: no file larger
	buildScratch  = "size=64m"
	// The unit around the container is held above the container's own limit,
	// so that Podman's own processes are bounded too (internal/budget).
)

// Runner runs a transient unit as a stack's user: services.Host.Transient.
type Runner interface {
	EnsureUser(ctx context.Context, name string) error
	HasImage(ctx context.Context, name, ref string) (bool, error)
	Pull(ctx context.Context, name, ref string, c *services.Credential) (string, error)
	Transient(ctx context.Context, name string, props []string, argv ...string) ([]byte, error)
}

var _ Runner = (*hostservices.Host)(nil)

// Builder runs a site's build: the kit's image, by digest, under ap-site's
// own systemd, in a container with no network.
type Builder struct {
	Host    Runner
	Image   string   // name@sha256:<64 hex>
	Command []string // the build's command; nil: the image's own
}

var imageRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]*@sha256:[0-9a-f]{64}$`)

// ErrImage is an image that is not named by its digest.
var ErrImage = errors.New("site: the builder's image is named by its digest: name@sha256:…")

// Prepare makes the builder's user and pulls the image when it is missing.
func (b Builder) Prepare(ctx context.Context) error {
	if !imageRE.MatchString(b.Image) {
		return ErrImage
	}
	if err := b.Host.EnsureUser(ctx, BuilderStack); err != nil {
		return err
	}
	has, err := b.Host.HasImage(ctx, BuilderStack, b.Image)
	if err != nil || has {
		return err
	}
	got, err := b.Host.Pull(ctx, BuilderStack, b.Image, nil)
	if err != nil {
		return err
	}
	if want := b.Image[strings.LastIndex(b.Image, "@")+1:]; got != want {
		return fmt.Errorf("site: the builder's image resolved to %s, not %s", got, want)
	}
	return nil
}

// Build runs the build of w and waits for it. theme is the directory of the
// owner's theme, or "" for none. A build that failed says why in its error, in
// the words of an owner's file and line where there are such (why); what it
// printed is answered where it does not, cut to its last lines, for the site's
// status.
func (b Builder) Build(ctx context.Context, w Work, theme string) (string, error) {
	return b.run(ctx, w, theme, "--site-build")
}

// Index runs the job that writes a site's words for a search: the same container,
// the kit's other program, and never a theme.
func (b Builder) Index(ctx context.Context, w Work) (string, error) {
	return b.run(ctx, w, "", "--site-index")
}

func (b Builder) run(ctx context.Context, w Work, theme, program string) (string, error) {
	if !imageRE.MatchString(b.Image) {
		return "", ErrImage
	}
	ctx, cancel := context.WithTimeout(ctx, buildSeconds*time.Second+30*time.Second)
	defer cancel()
	began := time.Now()
	out, err := b.Host.Transient(ctx, BuilderStack, budget.Build.Props(),
		podmanRun(w, theme, b.Image, program, b.Command)...)
	if reason := why(err, time.Since(began)); reason != "" {
		return "", errors.New(reason)
	}
	return tail(string(out), 40), err
}

// timedOut is podman run's exit code for a container that it ended at --timeout;
// its own failures are 125 to 127.
const timedOut = 255

// whyMost is how much of Astro's words a build's error repeats.
const whyMost = 1500

// why is the reason a build failed, in place of the builder's own error, and ""
// where that says it best: a failure of Podman's or of the unit's, and any that
// is not known here. It is the last error Astro names: what is wrong and where
// in the theme, without the kit's own stack under it. autopanel --site-build
// says of an Astro that the kernel ended only that it was killed, and Podman
// ends a build at its time without a word, by its exit code alone.
func why(err error, took time.Duration) string {
	var f *hostcmd.Failure
	if !errors.As(err, &f) {
		return ""
	}
	if strings.Contains(f.Said, "--site-build: astro: signal: killed") {
		return "it needed more than " + strings.TrimSuffix(buildMemory, "m") + " MB of memory, and was ended"
	}
	if said := astroSaid(f.Said); said != "" {
		return said
	}
	if code, ok := hostcmd.ExitCode(err); ok && code == timedOut && took >= buildSeconds*time.Second && !strings.Contains(f.Said, "autopanel --site-build: ") {
		return fmt.Sprintf("it took longer than %d seconds, and was ended", buildSeconds)
	}
	return ""
}

// astroSaid is the last error that Astro names in said, "" when it names none.
func astroSaid(said string) string {
	var lines []string
	in := false // in an error's own lines, and not in a stack or a tool's advice below them
	for _, line := range strings.Split(said, "\n") {
		at := strings.TrimSpace(line)
		if _, first, ok := strings.Cut(line, "[ERROR] "); ok {
			lines, in = nil, true
			if first = strings.TrimPrefix(first, "[build] "); !strings.Contains(first, "Build failed in") { // the heading of what follows
				lines = append(lines, first)
			}
			continue
		}
		if at == "Stack trace:" || strings.HasPrefix(at, "at ") || strings.Contains(at, "Help: ") || strings.HasPrefix(at, "autopanel --site-build:") {
			in = false
		}
		if in && at != "" && at != "│" {
			lines = append(lines, strings.TrimRight(line, " "))
		}
	}
	return shown(lines)
}

// shown is an error's lines with the owner's files by their names in the theme.
func shown(lines []string) string {
	s := strings.NewReplacer("/site/src/theme/", "", "src/theme/", "").Replace(strings.Join(lines, "\n"))
	if len(s) > whyMost {
		s = strings.ToValidUTF8(s[:whyMost], "") + " …"
	}
	return s
}

// podmanRun is the container a build runs in: no network, a read-only root,
// no capability, no new privilege, bounded memory, processes, time, file size
// and scratch; the input and the theme read-only, the output the one place it
// writes. It never pulls: the image was prepared by digest.
func podmanRun(w Work, theme, image, program string, command []string) []string {
	mount := func(src, dst, mode string) string {
		return "--volume=" + src + ":" + dst + ":" + mode + ",nosuid,nodev,noexec"
	}
	args := []string{"/usr/bin/podman", "run", "--rm", "--pull=never",
		"--network=none", "--read-only", "--cap-drop=all", "--security-opt=no-new-privileges",
		"--memory=" + buildMemory, "--memory-swap=" + buildMemory, "--pids-limit=" + buildPids,
		fmt.Sprintf("--timeout=%d", buildSeconds), "--ulimit=fsize=" + buildFileSize + ":" + buildFileSize,
		"--user=0:0", // ap-site itself, in its own namespace: the one owner of the output
		"--env=ASTRO_TELEMETRY_DISABLED=1",
		"--tmpfs=/tmp:rw,noexec,nosuid,nodev," + buildScratch,
		// Astro writes its generated types beside the project, whatever it
		// builds: a small scratch of its own, the project itself read-only.
		"--tmpfs=/site/.astro:rw,noexec,nosuid,nodev,size=8m",
		// The input is not under src/: Astro would read src/content as its
		// own content collections.
		mount(w.Content, "/input", "ro"),
		mount(w.Out, "/site/dist", "rw"),
	}
	if theme != "" {
		args = append(args, mount(theme, "/site/src/theme", "ro"))
	}
	if program != "--site-build" { // which is the image's own
		args = append(args, "--entrypoint=[\"/usr/local/bin/autopanel\",\""+program+"\"]")
	}
	return append(append(args, image), command...)
}

// tail is the last n lines of s.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func init() {
	if !services.BuiltIn(BuilderStack) {
		panic("site: the builder's user is not reserved from stacks")
	}
}
