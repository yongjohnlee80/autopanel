package budget

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// limits are a unit file's lines about memory, but for the comments.
func limits(t *testing.T, file string) (out []string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../../deploy", file))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "Memory") && !strings.HasPrefix(l, "MemoryDenyWriteExecute=") || strings.HasPrefix(l, "Environment=GOMEMLIMIT=") {
			out = append(out, l)
		}
	}
	slices.Sort(out)
	return out
}

// TestEveryUnitIsItsRows: each unit's limits are its row's, all of them and no
// other; and no unit is without a row.
func TestEveryUnitIsItsRows(t *testing.T) {
	rows := map[string]Process{}
	for _, p := range Units() {
		rows[p.Unit] = p
		want := p.Props()
		slices.Sort(want)
		if got := limits(t, p.Unit); !slices.Equal(got, want) {
			t.Errorf("%s has %q; its row says %q", p.Unit, got, want)
		}
	}
	files, err := filepath.Glob("../../deploy/*.service")
	if err != nil || len(files) == 0 {
		t.Fatalf("the units: %v, %v", files, err)
	}
	for _, f := range files {
		if _, ok := rows[filepath.Base(f)]; !ok {
			t.Errorf("%s has no budget", filepath.Base(f))
		}
	}
}

// TestEveryBudgetAddsUp: what Go's runtime keeps to and what is held beside it
// fit where the kernel begins to act; what was measured fits with an eighth to
// spare; and a process that is slowed is slowed well before it is ended.
func TestEveryBudgetAddsUp(t *testing.T) {
	all := Transients()
	for _, p := range Units() {
		all[p.Unit] = p
	}
	for name, p := range all {
		acts := p.Ceiling
		if p.High != 0 {
			acts = p.High
			if p.Ceiling < p.High+p.High/10 {
				t.Errorf("%s is slowed at %d MiB and ended at %d", name, p.High/mib, p.Ceiling/mib)
			}
		}
		if p.Ceiling <= 0 || p.How == "" {
			t.Errorf("%s has no ceiling, or does not say where its figure is from", name)
		}
		if p.Heap+p.Outside > acts {
			t.Errorf("%s: a heap of %d MiB and %d beside it pass %d", name, p.Heap/mib, p.Outside/mib, acts/mib)
		}
		if p.Seen+p.Seen/8 > acts {
			t.Errorf("%s was seen to hold %d MiB, and the kernel acts at %d", name, p.Seen/mib, acts/mib)
		}
	}
}

// TestATransientUnitsProperties: as systemd-run takes them.
func TestATransientUnitsProperties(t *testing.T) {
	if got, want := Pull.Props(), []string{"MemoryMax=256M", "MemorySwapMax=0"}; !slices.Equal(got, want) {
		t.Errorf("a pull: %q; want %q", got, want)
	}
	if got, want := DriveCheck.Props(), []string{"MemoryMax=128M", "MemorySwapMax=0", "Environment=GOMEMLIMIT=96MiB"}; !slices.Equal(got, want) {
		t.Errorf("a Go program: %q; want %q", got, want)
	}
}
