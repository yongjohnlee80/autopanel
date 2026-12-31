package firewall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corefw "github.com/yongjohnlee80/autopanel/core/firewall"
	"github.com/yongjohnlee80/autopanel/internal/hostcmd"
	"github.com/yongjohnlee80/autopanel/internal/sysinfo"
)

// TestAToolsOwnWordsAreSaid: a change ufw refused says what ufw said, and no
// more; an error that is not the tool's own exit is none of its words.
func TestAToolsOwnWordsAreSaid(t *testing.T) {
	exit := exec.Command("/bin/sh", "-c", "exit 1").Run()
	fw := sysinfo.Firewall{Manager: "ufw"}
	for _, c := range []struct {
		err  error
		want string // "": not the tool's
	}{
		{fmt.Errorf("/usr/bin/systemd-run: %w: %s", exit, "ERROR: problem running\nufw-init"), "ERROR: problem running ufw-init"},
		{fmt.Errorf("/usr/bin/systemd-run: %w", exit), "it said nothing"},
		{fmt.Errorf("/usr/bin/systemd-run: %w: %s", exit, strings.Repeat("x", 300)), strings.Repeat("x", 200)},
		{context.DeadlineExceeded, ""},
	} {
		h := &Host{Run: func(context.Context, hostcmd.Tool, ...string) ([]byte, error) { return nil, c.err }}
		err := h.Enable(context.Background(), fw, true)
		var said interface{ PublicDetail() string }
		if errors.Is(err, ErrTool) != (c.want != "") {
			t.Errorf("%v: ErrTool = %v", c.err, errors.Is(err, ErrTool))
		}
		if !errors.Is(err, c.err) {
			t.Errorf("the cause is lost: %v", err)
		}
		if c.want != "" && (!errors.As(err, &said) || said.PublicDetail() != c.want) {
			t.Errorf("%v says %q; want %q", c.err, said.PublicDetail(), c.want)
		}
	}
}

// TestAToolAtItsTimeLimitSaidNothing: killed by its context, as hostcmd.Run
// kills one, it is no refusal of the change.
func TestAToolAtItsTimeLimitSaidNothing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	killed := exec.CommandContext(ctx, "/bin/sleep", "5").Run()
	if _, ok := hostcmd.ExitCode(killed); !ok {
		t.Fatalf("a killed tool's error is %v: this shows nothing", killed)
	}
	h := &Host{Run: func(context.Context, hostcmd.Tool, ...string) ([]byte, error) {
		return nil, fmt.Errorf("/usr/bin/systemd-run: %w", killed)
	}}
	if err := h.Enable(context.Background(), sysinfo.Firewall{Manager: "ufw"}, true); err == nil || errors.Is(err, ErrTool) {
		t.Errorf("an enable at its time limit = %v; want no word of the tool's", err)
	}
}

// TestOneThatIsSetToOnAndNotRunning is read as such, and a change it does not
// take says so.
func TestOneThatIsSetToOnAndNotRunning(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc/ufw"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := &Host{Root: root}
	for conf, want := range map[string]bool{"# ENABLED=yes\nENABLED=no\n": false, "LOGLEVEL=low\nENABLED=yes\n": true, "ENABLED=\"YES\"\n": true, "": false} {
		if err := os.WriteFile(filepath.Join(root, "etc/ufw/ufw.conf"), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := h.ufwSetOn(); got != want {
			t.Errorf("%q is read as set to on: %v", conf, got)
		}
	}
	exit := exec.Command("/bin/sh", "-c", "exit 1").Run()
	h.Run = func(context.Context, hostcmd.Tool, ...string) ([]byte, error) {
		return nil, fmt.Errorf("/usr/bin/systemd-run: %w: ERROR: problem running", exit)
	}
	if err := h.Enable(context.Background(), sysinfo.Firewall{Manager: "ufw", SetOn: true}, false); !errors.Is(err, corefw.ErrSetOn) || errors.Is(err, ErrTool) {
		t.Errorf("a change it does not take = %v", err)
	}
}
