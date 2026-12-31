package app

import (
	"fmt"
	"testing"

	corefw "github.com/yongjohnlee80/autopanel/core/firewall"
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
