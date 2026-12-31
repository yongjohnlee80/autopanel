package firewall

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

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
