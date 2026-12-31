package app

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

// errorModules are the modules whose declared errors cross a wire: the ones
// --contracts lists, and the two the core wraps with an error of the host's
// own (a core that is not root; an enrolment the tunnels' link refuses).
func errorModules() []module.Module {
	return append(contractModules(), servicesModule{services.NewModule(nil, nil)}, tunnelLink{})
}

// TestNoErrorCodeNamesTwoErrors: a declared error crosses the wire with a
// code, a name and a message, and a caller may tell errors by the code alone.
// So a code names one error, across every module: two modules that each took
// the next free number of their own gave one number two meanings.
//
// The same name under the same code in two tables is one error declared
// twice, and is allowed. shared are the codes that name two errors today;
// each is a clash that was found, not a rule: the list only shrinks.
func TestNoErrorCodeNamesTwoErrors(t *testing.T) {
	shared := map[int64][]string{
		-32180: {"services.not_in_stack", "sys.bad_preference"},
		-32181: {"services.not_text", "sys.unsupported"},
		-32182: {"services.no_source", "sys.no_gate_control"},
		-32183: {"services.incomplete", "sys.gate_control_failed"},
		-32190: {"link.unknown_host", "services.no_definition"},
	}
	names := map[int64]map[string]bool{}
	codes := map[string]map[int64]bool{}
	for _, m := range errorModules() {
		for _, e := range m.Errors() {
			if e.Code == 0 || e.Name == "" {
				t.Errorf("module %s declares an error with no code or no name: %+v", m.Name(), e)
				continue
			}
			if names[e.Code] == nil {
				names[e.Code] = map[string]bool{}
			}
			names[e.Code][e.Name] = true
			if codes[e.Name] == nil {
				codes[e.Name] = map[int64]bool{}
			}
			codes[e.Name][e.Code] = true
		}
	}
	if len(names) < 100 {
		t.Fatalf("only %d codes were read: the modules' tables were not reached", len(names))
	}
	var said []string
	for code, set := range names {
		got := make([]string, 0, len(set))
		for n := range set {
			got = append(got, n)
		}
		sort.Strings(got)
		switch want, known := shared[code]; {
		case len(got) == 1 && !known:
		case known && slices.Equal(got, want):
		case known:
			said = append(said, fmt.Sprintf("code %d is listed as shared by %v and is declared for %v: mend the list (it only shrinks)", code, want, got))
		default:
			said = append(said, fmt.Sprintf("code %d names %d errors: %s", code, len(got), strings.Join(got, ", ")))
		}
	}
	for code, want := range shared {
		if names[code] == nil {
			said = append(said, fmt.Sprintf("code %d is listed as shared by %v and no module declares it: take it off the list", code, want))
		}
	}
	for name, set := range codes {
		if len(set) > 1 {
			got := make([]string, 0, len(set))
			for c := range set {
				got = append(got, fmt.Sprint(c))
			}
			sort.Strings(got)
			said = append(said, fmt.Sprintf("the error %s has %d codes: %s", name, len(got), strings.Join(got, ", ")))
		}
	}
	sort.Strings(said)
	for _, s := range said {
		t.Error(s)
	}
}
