package app

import (
	"context"
	"errors"
	"fmt"
	"testing"

	corefw "github.com/yongjohnlee80/autopanel/core/firewall"
	hostfirewall "github.com/yongjohnlee80/autopanel/host/firewall"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

// TestAHalfOnFirewallIsSaidWhateverItsCause: "keep the session you have" is the
// word that counts, and the cause it wraps is a declared error as well.
func TestAHalfOnFirewallIsSaidWhateverItsCause(t *testing.T) {
	errs := firewallModule{}.Errors()
	for _, e := range errs {
		err := &corefw.Instructed{Err: fmt.Errorf("%w: %w", corefw.ErrHalfOn, e.Err)}
		if pe, ok := module.Public(err, errs); !ok || pe.Name != "firewall.half_on" {
			t.Errorf("half on because of %v is said as %q", e.Err, pe.Name)
		}
	}
}

// TestAnUndoneEnableSaysTheFirewallIsOff: when its cause is no declared error,
// as a time limit is; one that is declared is said in its place.
func TestAnUndoneEnableSaysTheFirewallIsOff(t *testing.T) {
	errs := firewallModule{}.Errors()
	for cause, want := range map[error]string{
		context.DeadlineExceeded: "firewall.undone",
		errors.New("no systemd"): "firewall.undone",
		corefw.ErrNotApplied:     "firewall.not_applied",
		hostfirewall.ErrTool:     "firewall.tool",
	} {
		if pe, ok := module.Public(fmt.Errorf("%w: %w", corefw.ErrUndone, cause), errs); !ok || pe.Name != want {
			t.Errorf("undone because of %v is said as %q; want %q", cause, pe.Name, want)
		}
	}
}
