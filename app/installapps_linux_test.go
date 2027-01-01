package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestTheInstallerSwapsTheApplicationsFilesInOneStep runs install.sh's own
// place_apps and tidy_apps, stopped at each command in turn: the applications' directory is
// always a whole release's, the old one's or the new one's, and the next run
// puts the new one in and leaves nothing else beside it.
func TestTheInstallerSwapsTheApplicationsFilesInOneStep(t *testing.T) {
	script, err := os.ReadFile("../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	functions := shellFunction(t, string(script), "place_apps") + shellFunction(t, string(script), "tidy_apps")
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash to stop the script with")
	}
	// The commands are counted by a trap before each one; the script is killed
	// before number STOP, as a power cut would.
	program := "set -eu\nchown() { :; }\nn=0\nset -T\ntrap 'n=$((n+1)); [ \"$n\" != \"$STOP\" ] || kill -KILL $$' DEBUG\n" + functions + "place_apps\ntidy_apps\n"

	dir := t.TempDir()
	share, files := filepath.Join(dir, "share"), filepath.Join(dir, "files")
	apps := filepath.Join(share, "apps")
	release := func(name string) {
		t.Helper()
		if err := os.RemoveAll(files); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"app/index.html", "app/assets/a.js"} {
			p := filepath.Join(files, "apps", f)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(name), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	run := func(stop string) error {
		cmd := exec.Command(bash, "-c", program)
		cmd.Env = append(os.Environ(), "SHARE_DIR="+share, "APPS_DIR="+apps, "FILES="+files, "STOP="+stop)
		out, err := cmd.CombinedOutput()
		if err != nil && stop == "0" {
			t.Fatalf("place_apps: %v\n%s", err, out)
		}
		return err
	}
	// served is the release whose files are served, whole; "" for none.
	served := func() string {
		t.Helper()
		a, errA := os.ReadFile(filepath.Join(apps, "app/index.html"))
		b, errB := os.ReadFile(filepath.Join(apps, "app/assets/a.js"))
		if errA != nil || errB != nil || string(a) != string(b) {
			return ""
		}
		return string(a)
	}

	release("old")
	if run("0"); served() != "old" {
		t.Fatal("a first installation serves nothing")
	}
	for _, p := range []string{"", "app", "app/assets", "app/index.html"} {
		info, err := os.Stat(filepath.Join(apps, p))
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]os.FileMode{true: 0o755, false: 0o644}[info.IsDir()]; info.Mode().Perm() != want {
			t.Errorf("%q has mode %o, want %o", p, info.Mode().Perm(), want)
		}
	}
	stops, swapped := 0, false
	for i := 1; i < 100; i++ {
		release("old")
		run("0")
		release("new")
		if run(strconv.Itoa(i)) == nil {
			break // it had fewer commands than that
		}
		stops++
		switch got := served(); {
		case got == "new":
			swapped = true
		case got != "old" || swapped:
			t.Errorf("stopped before command %d, what is served is %q", i, got)
		}
		run("0")
		left, err := os.ReadDir(share)
		if err != nil {
			t.Fatal(err)
		}
		if served() != "new" || len(left) != 2 {
			t.Errorf("run again after a stop before command %d: %q is served, beside %d entries, want the link and its directory", i, served(), len(left))
		}
	}
	if stops < 8 || !swapped {
		t.Errorf("stopped at %d places, the new files served after one: %v", stops, swapped)
	}
}

// shellFunction is a function of the script, as it is written there.
func shellFunction(t *testing.T, script, name string) string {
	t.Helper()
	_, rest, found := strings.Cut(script, "\n"+name+"() {\n")
	body, _, ended := strings.Cut(rest, "\n}\n")
	if !found || !ended {
		t.Fatalf("the script has no %s", name)
	}
	return name + "() {\n" + body + "\n}\n"
}
