package memory

import (
	"context"
	"log/slog"
	"slices"
	"time"
)

// Kill is systemd's word that a process of a unit was killed for memory. It
// says neither how many were nor that the unit ended.
type Kill struct {
	Component  string `json:"component"`
	Invocation string `json:"-"`
	At         int64  `json:"at"`
	Entry      string `json:"-"` // the journal's own cursor of the entry
}

// Ended is one invocation's end. A container's for memory has the result
// "exit-code", for podman is its main process: the cause is then not known.
type Ended struct {
	Component  string `json:"component"`
	Invocation string `json:"-"`
	Began      int64  `json:"began,omitempty"` // 0 when no round read it
	End        int64  `json:"end"`
	Result     string `json:"result"`
}

// ForMemory is the result of a unit that ended for memory.
const ForMemory = "oom-kill"

// Gap is a time for which the journal could not tell.
type Gap struct {
	Since int64 `json:"since"`
	Until int64 `json:"until"`
}

// Found is what one read of the journal brought, and where the next begins.
type Found struct {
	Kills  []Kill
	Ends   []Ended
	Gap    *Gap // the cursor given was gone from the journal
	Cursor string
}

// Host reads the units and the journal.
type Host interface {
	// Units are the components that run now, each as it was read at its At.
	Units(ctx context.Context) ([]Seen, error)
	// Journal is what was written after cursor; "" begins at the oldest.
	Journal(ctx context.Context, cursor string) (Found, error)
}

// History is what is kept, of one component or of all.
type History struct {
	Hours []Reading
	Late  []Late
	Kills []Kill
	Ends  []Ended
	Gaps  []Gap
}

// Store keeps it. Each write is one transaction.
type Store interface {
	// Bases are where the units' next round counts from, and when the round
	// before was; 0 when there was none.
	Bases(ctx context.Context) (bases []Base, last int64, err error)
	// Round keeps one round: a row that is there already keeps the greater of
	// each figure, adds the counts, and stays Sampled once it is.
	Round(ctx context.Context, at int64, rows []Reading, late []Late, bases []Base) error
	// Cursor is where the journal was read to, and when; 0 when it never was.
	Cursor(ctx context.Context) (cursor string, at int64, err error)
	// Journal keeps what was found by a read at that time, each entry once and
	// no more than Most of a component an hour, with the audit log's entry of a
	// kill: the first of a component in an hour.
	Journal(ctx context.Context, at int64, f Found) error
	// History is what was kept since then, oldest first; "" is every component.
	History(ctx context.Context, component string, since int64) (History, error)
	// Prune forgets what is older.
	Prune(ctx context.Context, before int64) error
}

// Most is how many kills, and how many ends, are kept of a component an hour. A
// service that is ended at each start makes some hundreds, and a stack's own
// systemd may say what it likes of its own services.
const Most = 200

// every is how often a round is. It divides the hour, and the first of an hour
// is at its start: it closes the hour before.
const every = 5 * time.Minute

// Keeper makes the rounds.
type Keeper struct {
	host Host
	st   Store
	log  *slog.Logger
	now  func() time.Time

	// unkept are the rows of rounds the store refused, without their counts:
	// those are still between the store's base and the next reading.
	unkept []Reading
	pruned int64 // the day that was last pruned
	// began are when the invocations began that a round read, until the journal
	// has told their ends.
	began map[string]int64
}

// NewKeeper is a Keeper of st, reading h.
func NewKeeper(h Host, st Store, log *slog.Logger) *Keeper {
	return &Keeper{host: h, st: st, log: log, now: time.Now, began: map[string]int64{}}
}

// Run makes a round now and then at each five minutes of the clock, until ctx
// ends. A round that fails is logged, and the next one is made.
func (k *Keeper) Run(ctx context.Context) {
	for {
		// The round first: the first of an hour has ten seconds.
		if err := k.round(ctx); err != nil && ctx.Err() == nil {
			k.log.Warn("memory: a round was not kept", "err", err)
		}
		if err := k.journal(ctx); err != nil && ctx.Err() == nil {
			k.log.Warn("memory: the journal was not read", "err", err)
		}
		now := k.now()
		select {
		case <-ctx.Done():
			return
		case <-time.After(now.Truncate(every).Add(every).Sub(now)):
		}
	}
}

func (k *Keeper) round(ctx context.Context) error {
	now := k.now().Unix()
	if today := now - now%day; today != k.pruned {
		if err := k.st.Prune(ctx, now-Kept); err != nil {
			return err
		}
		k.pruned = today
	}
	units, err := k.host.Units(ctx)
	if err != nil {
		return err
	}
	kept, last, err := k.st.Bases(ctx)
	if err != nil {
		k.hold(units)
		return err
	}
	of := map[string]*Base{}
	for i := range kept {
		of[kept[i].Component] = &kept[i]
	}
	rows, late, bases := k.unkept, []Late(nil), make([]Base, 0, len(units))
	for _, u := range units {
		r, l := fold(of[u.Component], last, u)
		rows = append(rows, r...)
		if l != nil {
			late = append(late, *l)
		}
		bases = append(bases, u.Base)
	}
	running := map[string]bool{}
	for _, u := range units {
		running[u.Component], k.began[u.Invocation] = true, u.Began
	}
	for _, b := range kept { // what the core before this one read
		k.began[b.Invocation] = b.Began
	}
	for _, b := range kept { // read in the round before, and gone since
		if !running[b.Component] && last > 0 && b.At >= last {
			rows = append(rows, unseen(b))
		}
	}
	rows = oneEach(rows)
	if err := k.st.Round(ctx, now, rows, late, bases); err != nil {
		for i := range rows {
			rows[i].Killed, rows[i].Held = 0, 0
		}
		k.unkept = rows
		return err
	}
	k.unkept = nil
	return nil
}

// hold keeps what was read when not even the bases were: the charge of the
// moment, for the hour it was read in.
func (k *Keeper) hold(units []Seen) {
	for _, u := range units {
		k.unkept = append(k.unkept, Reading{Component: u.Component, Hour: hourOf(u.At), Peak: u.Current, Sampled: true, Working: u.Working, Swap: u.Swap})
	}
	k.unkept = oneEach(k.unkept)
}

// oneEach is rows with one for each component and hour.
func oneEach(rows []Reading) []Reading {
	type key struct {
		c string
		h int64
	}
	at, out := map[key]int{}, make([]Reading, 0, len(rows))
	for _, r := range rows {
		k := key{r.Component, r.Hour}
		if i, ok := at[k]; ok {
			out[i] = merge(out[i], r)
			continue
		}
		at[k] = len(out)
		out = append(out, r)
	}
	return slices.Clip(out)
}

func (k *Keeper) journal(ctx context.Context) error {
	cursor, _, err := k.st.Cursor(ctx)
	if err != nil {
		return err
	}
	f, err := k.host.Journal(ctx, cursor)
	if err != nil {
		return err
	}
	for i, e := range f.Ends {
		f.Ends[i].Began = k.began[e.Invocation]
	}
	// Also when nothing was found: that it was read is kept.
	if err := k.st.Journal(ctx, k.now().Unix(), f); err != nil {
		return err
	}
	for _, e := range f.Ends {
		delete(k.began, e.Invocation)
	}
	if len(k.began) > 1000 { // ends that nobody told of
		clear(k.began)
	}
	return nil
}
