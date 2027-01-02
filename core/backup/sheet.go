package backup

import "encoding/json"

// SheetVersion is the sheets' form. A restore refuses one it does not know.
const SheetVersion = 1

// The sheets' names, in a folder of their own in each copy.
const (
	StackSheetFile = "stack.json"
	HostSheetFile  = "host.json"
)

// StackSheet lies in a stack's copy: what putting it back needs, and its files
// do not say.
type StackSheet struct {
	Version int    `json:"version"`
	Run     string `json:"run"`
	Stack   string `json:"stack"`
	At      int64  `json:"at"`
	// Applied is the definition it ran by: the stacks' own record, with its
	// manifest, its units, which have each image by its digest, and its data.
	Applied json.RawMessage `json:"applied"`
	Home    string          `json:"home"` // its user's, on the host it was copied on
	// Folders are what was copied, by their paths from its user's home.
	Folders []string `json:"folders"`
	// LeftOut are the named volumes that were not there.
	LeftOut []string `json:"left_out,omitempty"`
	Owner   Owner    `json:"owner"`
}

// Owner is who a stack's files belong to on the host they were copied on. Each
// range may begin elsewhere on another host, and is moved by itself.
type Owner struct {
	UID    int   `json:"uid"`
	GID    int   `json:"gid"`
	SubUID Range `json:"subuid"`
	SubGID Range `json:"subgid"`
}

// Range is a range of subordinate ids.
type Range struct {
	First int `json:"first"`
	Count int `json:"count"`
}

// HostSheet lies in AutoPanel's own copy. With the copies it names it is a
// generation: what is put back together on another host.
type HostSheet struct {
	Version   int       `json:"version"`
	Run       string    `json:"run"`
	At        int64     `json:"at"`
	AutoPanel string    `json:"autopanel"` // its version
	Engine    string    `json:"engine"`    // the store's
	Script    string    `json:"script"`    // the store's newest
	Stacks    []InSheet `json:"stacks"`
}

// InSheet is a stack's place in a generation.
type InSheet struct {
	Stack    string `json:"stack"`
	Snapshot string `json:"snapshot,omitempty"` // "" when there is no copy of it at all
	At       int64  `json:"at,omitempty"`
	// Older is a copy of an earlier run: this one's failed, and Why says how.
	Older bool   `json:"older,omitempty"`
	Why   string `json:"why,omitempty"`
}

// Generation is the sheet's stacks by this run's parts. Where one failed, before
// has the newest copy there is.
func Generation(parts []Part, before map[string]Copy) (out []InSheet) {
	for _, p := range parts {
		switch {
		case p.Stack == Host || p.Outcome == Gone:
		case p.Outcome == Whole:
			out = append(out, InSheet{Stack: p.Stack, Snapshot: p.Snapshot, At: p.At})
		default:
			c := before[p.Stack]
			out = append(out, InSheet{Stack: p.Stack, Snapshot: c.Snapshot, At: c.At, Older: c.Snapshot != "", Why: p.Why})
		}
	}
	return out
}
