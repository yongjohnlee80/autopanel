// Package budget is what each of AutoPanel's processes may hold in memory:
// one table, which the units in deploy/ and the transient units the code
// starts are held to by a test. A limit cannot be raised without its row, nor
// a row without its limit.
//
// Decision: docs/decisions/limits.md#every-process-has-a-budget
package budget

import "strconv"

const mib = 1 << 20

// Process is what one process may hold, in bytes.
type Process struct {
	// Unit is the unit's file in deploy/, or "" for a transient unit, which
	// takes its limits from Props.
	Unit    string
	Ceiling int64 // MemoryMax: where the kernel ends it
	High    int64 // MemoryHigh: where the kernel reclaims and slows it; 0 for none
	Heap    int64 // GOMEMLIMIT: what Go's runtime keeps to; 0 for a program that is not Go
	Outside int64 // what it may hold outside Go's heap: sockets' buffers, the commands it runs, the runtime itself
	// Seen is the most it was measured to hold, or its ledger's sum, and How
	// says which. 0 is not measured yet.
	Seen int64
	How  string
}

// The table. The gate's figures are its ledger's (host/gate/bounds.go), whose
// own test holds them to its sums.
var (
	Core  = Process{Unit: "autopanel-core.service", Ceiling: 128 * mib, Heap: 50 * mib, Outside: 60 * mib, Seen: 60 * mib, How: "measured: with the commands it runs to deploy a service"}
	Gate  = Process{Unit: "autopanel-gate.service", Ceiling: 464 * mib, High: 420 * mib, Heap: 180 * mib, Outside: 230 * mib, How: "arithmetic: host/gate's ledger"}
	Site  = Process{Unit: "autopanel-site.service", Ceiling: 24 * mib, High: 20 * mib, Heap: 12 * mib, Outside: 8 * mib, How: "not measured under a load yet"}
	Drive = Process{Unit: "autopanel-drive.service", Ceiling: 192 * mib, Heap: 160 * mib, Outside: 24 * mib, Seen: 161 * mib, How: "measured: every transfer's place taken"}
	Mail  = Process{Unit: "autopanel-mail.service", Ceiling: 64 * mib, Heap: 40 * mib, Outside: 16 * mib, Seen: 45 * mib, How: "measured: messages of 1 MiB of HTML opened twelve at a time, drafts saved, and eight files going up to a mail server that stalls, or down to browsers that are slow"}
	Agent = Process{Unit: "autopanel-agent.service", Ceiling: 64 * mib, Heap: 48 * mib, Outside: 12 * mib, How: "not measured under a load yet"}

	// DriveCheck tries a bucket's settings with the drive's own program.
	DriveCheck = Process{Ceiling: 128 * mib, Heap: 96 * mib, Outside: 16 * mib, How: "not measured yet; it sends and reads one small object"}
	// Build is a site's build: its container is held to less.
	Build = Process{Ceiling: 768 * mib, Seen: 512 * mib, How: "the container's own limit"}
	// Pull is an image pulled for a stack. Most of what it can use is the page
	// cache, which the kernel takes back: without a ceiling an image of
	// 1.2 GB held 1.1 GiB.
	Pull = Process{Ceiling: 256 * mib, Seen: 96 * mib, How: "measured: an image of 1.2 GB is pulled within 96 MiB in the same time, and not within 64"}
	// Namespace makes a stack user's Podman namespace.
	Namespace = Process{Ceiling: 64 * mib, Seen: 10 * mib, How: "measured"}
	// Firewall is one change by the host's firewall manager.
	Firewall = Process{Ceiling: 128 * mib, Seen: 10 * mib, How: "measured with the manager's dry runs"}
	// Backup is restic, for a copy, a check or a prune.
	Backup = Process{Ceiling: 256 * mib, Heap: 150 * mib, Outside: 50 * mib, How: "measured to stay within it: a stack of 500,000 files, and 200 copies of 114,000"}
)

// restoreFiles is how many files a put back may have for each 256 MiB.
const restoreFiles = 500_000

// Restore is restic putting back a copy of so many files: it holds what it does
// not know yet of each. It is slowed first, and ended at twice that: a ceiling
// alone ends it before Go's runtime has given memory back, and a lower bound to
// be slowed at makes it stand still.
func Restore(files int64) Process {
	high := (max(files, 1) + restoreFiles - 1) / restoreFiles * 256 * mib
	return Process{Ceiling: 2 * high, High: high, Heap: high / 256 * 150, Outside: high / 256 * 100,
		How: "measured with 500,000 files: it goes to where it is slowed and 15 MiB over it, and ends well; for more files, arithmetic"}
}

// Units are the processes with a unit of their own in deploy/.
func Units() []Process { return []Process{Core, Gate, Site, Drive, Mail, Agent} }

// Transients are the ones the code starts, by the name a test calls them.
func Transients() map[string]Process {
	return map[string]Process{"the bucket's try": DriveCheck, "a site's build": Build, "a pull": Pull, "the namespace": Namespace, "a firewall change": Firewall, "a backup": Backup, "a put back": Restore(restoreFiles)}
}

// Props are the properties a transient unit is started with (systemd-run -p).
// None may swap: a process past its ceiling is ended, and says so.
func (p Process) Props() []string {
	out := []string{"MemoryMax=" + size(p.Ceiling, "M")}
	if p.High != 0 {
		out = append(out, "MemoryHigh="+size(p.High, "M"))
	}
	out = append(out, "MemorySwapMax=0")
	if p.Heap != 0 {
		out = append(out, "Environment="+p.GoLimit())
	}
	return out
}

// GoLimit is the variable that tells Go's runtime its part.
func (p Process) GoLimit() string { return "GOMEMLIMIT=" + size(p.Heap, "MiB") }

func size(n int64, unit string) string { return strconv.FormatInt(n/mib, 10) + unit }
