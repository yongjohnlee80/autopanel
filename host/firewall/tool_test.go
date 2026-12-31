package firewall

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"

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
