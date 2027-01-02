package backup

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

// Plan is when the nights are, and what stays of them.
type Plan struct {
	At   string `json:"at"`   // "03:30", by the host's clock; "" for no nights
	Stop int    `json:"stop"` // for how many minutes a stack may be down for its copy
	Rule Rule   `json:"keep"`
}

// DefaultPlan is the plan of a host whose administrator set none.
func DefaultPlan() Plan {
	return Plan{At: "03:30", Stop: 30, Rule: Rule{Daily: 7, Weekly: 4, Monthly: 6}}
}

// ErrBadPlan is a plan that cannot be one.
var ErrBadPlan = errors.New("backup: the plan")

type badPlan string

func (b badPlan) Error() string        { return ErrBadPlan.Error() + ": " + string(b) }
func (b badPlan) Unwrap() error        { return ErrBadPlan }
func (b badPlan) PublicDetail() string { return string(b) }

// Check refuses a plan that cannot be one.
func (p Plan) Check() error {
	if p.At != "" {
		if _, err := time.Parse("15:04", p.At); err != nil || len(p.At) != 5 {
			return badPlan(`at is an hour such as "03:30", or "" for none`)
		}
	}
	switch {
	case p.Stop < 1 || p.Stop > 12*60:
		return badPlan("stop is 1 to 720 minutes")
	case p.Rule.Daily < 1 || p.Rule.Weekly < 0 || p.Rule.Monthly < 0 || p.Rule.Daily > 365 || p.Rule.Weekly > 520 || p.Rule.Monthly > 120:
		return badPlan("keep is at least one day's copy, and at most 365 days, 520 weeks and 120 months")
	}
	return nil
}

// next is the plan's first night after t, by t's own clock; false for none.
func (p Plan) next(t time.Time) (time.Time, bool) {
	at, err := time.Parse("15:04", p.At)
	if err != nil {
		return time.Time{}, false
	}
	for d := range 3 { // an hour that a day of summer time has not is the day's after it
		if n := time.Date(t.Year(), t.Month(), t.Day()+d, at.Hour(), at.Minute(), 0, 0, t.Location()); n.After(t) {
			return n, true
		}
	}
	return time.Time{}, false
}

// Care is when the repository was last looked after.
type Care struct {
	Pruned  int64  `json:"pruned"`
	Checked int64  `json:"checked"`       // when a check last ended
	Well    int64  `json:"well"`          // when one last ended well
	Why     string `json:"why,omitempty"` // what the last one found
	Since   int64  `json:"since"`         // when there first was something to check
}

const (
	week  = 7*24*3600 - 6*3600 // with some hours less, or each would slip to the eighth night
	parts = 12                 // a part of the data is read back each week: all of it in a quarter
)

// late is how long after its time a night still begins: a host that slept
// through it waits for the next, and does not stop its services by day.
const late = 30 * time.Minute

// nights makes the runs of the plan until ctx ends.
func (m *Module) nights(ctx context.Context) {
	now, last := m.clock(), time.Time{}
	for {
		from := now
		select {
		case <-ctx.Done():
			return
		case <-time.After(m.look):
		}
		now = m.clock()
		p, err := m.set.Plan(ctx)
		if err != nil {
			m.log.Warn("backup: the plan was not read", "err", err)
			continue
		}
		at, any := p.next(from)
		// A clock that was set back comes by the same night twice.
		if !any || at.After(now) || now.Sub(at) > late || !at.After(last) {
			continue
		}
		last = at
		if err := m.set.Able(ctx); errors.Is(err, ErrNoPlace) {
			continue
		}
		if _, err := m.begin(ctx, ""); err != nil {
			m.log.Error("backup: tonight's run did not begin", "err", err)
		}
	}
}

// care lets old copies go after a run, and once a week gives their room back
// and looks whether what is there can be read.
func (m *Module) care(ctx context.Context, r *Runner) {
	c, err := m.set.Care(ctx)
	if err != nil {
		m.log.Error("backup: when the repository was looked after was not read", "err", err)
		return
	}
	p, err := m.set.Plan(ctx)
	if err == nil {
		err = r.Repository.LetGo(ctx, p.Rule)
	}
	if err != nil { // and the week's look is made all the same
		m.log.Error("backup: old copies were not let go", "err", err)
	}
	now := r.Now().Unix()
	if c.Since == 0 {
		c.Since, c.Pruned = now, now
	}
	if now-c.Pruned >= week {
		if err := r.Repository.Prune(ctx); err != nil {
			m.log.Error("backup: the room of old copies was not given back", "err", err)
		} else {
			c.Pruned = now
		}
	}
	// After a look that failed it looks again the next night: the place may have
	// been away for a minute.
	if (c.Why != "" || now-c.Checked >= week) && ctx.Err() == nil {
		err := r.Repository.Check(ctx, int(now/(7*24*3600)%parts)+1, parts)
		if ctx.Err() != nil {
			return // it was ended, and found nothing
		}
		c.Checked, c.Why = r.Now().Unix(), ""
		if err != nil {
			c.Why = err.Error()
			m.log.Error("backup: what is in the repository could not be read back", "err", err)
		} else {
			c.Well = c.Checked
		}
	}
	if err := m.set.SetCare(ctx, c); err != nil {
		m.log.Error("backup: when the repository was looked after was not kept", "err", err)
	}
}

// Finding is one thing about the backups that an administrator should see.
type Finding struct {
	ID     string
	Alert  bool
	Detail string // names and times: no sentence, and no error's words
}

// Findings are what the host checks say of the backups. Whoever may not list
// the stacks is not told their names, and nobody is told an error's words here:
// backup.status, an administrator's, has them.
func (m *Module) Findings(ctx context.Context) (out []Finding, err error) {
	add := func(id string, alert bool, detail string) { out = append(out, Finding{id, alert, detail}) }
	t, err := m.open(ctx)
	if err != nil {
		return nil, err
	}
	r := t.Runner
	// Whatever is set now: a service that a run stopped is the first thing to say.
	_, open, err := r.Store.Open(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	now, goes := m.now, m.back
	m.mu.Unlock()
	sees := m.sees == nil || m.sees(ctx)
	names := func(list []string) string {
		if !sees {
			return "–"
		}
		return strings.Join(list, ", ")
	}
	// A stack's services that were up before, are still wanted, and are not up.
	var down []string
	look := func(stack string, was []string) error {
		want, there, err := r.Stacks.Wanted(ctx, stack)
		if err != nil || !there {
			return err
		}
		if was = both(was, want); len(was) == 0 {
			return nil
		}
		seen, err := r.Stacks.Seen(ctx, stack, was)
		if err != nil {
			return err
		}
		if was = slices.DeleteFunc(was, func(s string) bool { return seen[s] == "active" }); len(was) > 0 {
			down = append(down, stack+" ("+strings.Join(was, " ")+")")
		}
		return nil
	}
	restores, err := t.Restorer.Store.Restores(ctx, 50)
	if err != nil {
		return nil, err
	}
	var stuck []string
	byStack := map[string][]Restore{} // the newest first
	for _, b := range restores {
		if goes == nil || goes.ID != b.ID {
			byStack[b.Stack] = append(byStack[b.Stack], b)
		}
	}
	for _, stack := range slices.Sorted(maps.Keys(byStack)) {
		id, _, err := r.Stacks.Identity(ctx, stack)
		if err != nil {
			return nil, err
		}
		of := slices.DeleteFunc(byStack[stack], func(b Restore) bool { return id == "" || b.StackID != id })
		if _, is := StuckIn(of); is {
			stuck = append(stuck, stack)
		} else if len(of) > 0 && of[0].Down != "" {
			if err := look(stack, of[0].Was); err != nil {
				return nil, err
			}
		}
	}
	for _, p := range open {
		if len(p.Ran) == 0 || p.Started || now != nil && p.Run == now.ID || slices.Contains(stuck, p.Stack) {
			continue
		}
		if err := look(p.Stack, p.Was); err != nil {
			return nil, err
		}
	}
	if len(down) > 0 {
		add("backup-down", true, names(down))
	}
	if len(stuck) > 0 {
		add("backup-restore", true, names(stuck))
	}
	able := m.set.Able(ctx)
	if errors.Is(able, ErrNoPlace) {
		add("backup-off", false, "")
		return out, nil
	}
	if able != nil && !errors.Is(able, ErrLocked) {
		return nil, able
	}
	runs, err := r.Store.Last(ctx, 50, true)
	if err != nil {
		return nil, err
	}
	care, err := m.set.Care(ctx)
	if err != nil {
		return nil, err
	}
	key, err := m.set.Recovery(ctx)
	if err != nil {
		return nil, err
	}
	when := func(t int64) string { return time.Unix(t, 0).UTC().Format("2006-01-02 15:04") + " UTC" }
	at := m.clock().Unix()
	whole, last := int64(0), (*Told)(nil)
	for i := range runs {
		if runs[i].Ended == 0 {
			continue
		}
		if last == nil {
			last = &runs[i]
		}
		if runs[i].Outcome == Whole {
			whole = runs[i].Ended
			break
		}
	}
	if l := lacks(runs); len(l) > 0 {
		add("backup-lacks", true, names(l))
	}
	if last != nil && last.Outcome != Whole {
		var which []string
		for _, p := range last.Parts {
			if p.Outcome == Whole || p.Outcome == Gone {
				continue
			}
			if p.Stack == Host {
				p.Stack = "AutoPanel"
			}
			which = append(which, p.Stack)
		}
		d := when(last.Ended)
		if sees && len(which) > 0 {
			d += ": " + names(which)
		}
		add("backup-failed", true, d)
	}
	set, err := m.set.Since(ctx)
	if err != nil {
		return nil, err
	}
	if since := max(whole, set); at-since > 48*3600 {
		d := "–"
		if whole > 0 {
			d = when(whole)
		}
		add("backup-late", true, d)
	}
	if key.Confirmed == 0 {
		add("backup-recovery", true, "")
	}
	if care.Why != "" || care.Since > 0 && at-max(care.Well, care.Since) > 15*24*3600 {
		d := "–"
		if care.Well > 0 {
			d = when(care.Well)
		}
		add("backup-unread", true, d)
	}
	if here, err := m.set.Here(ctx); err != nil {
		return nil, err
	} else if here != "" {
		add("backup-here", false, names([]string{here}))
	}
	return out, nil
}

// lacks are the volumes that the last copy of a stack is without, and that an
// earlier one had: the disk they are on may be away, and night after night a
// copy without them takes the place of one that has them.
func lacks(runs []Told) (out []string) {
	last, had := map[string][]string{}, map[string]bool{}
	for _, r := range runs { // the newest first
		for _, p := range r.Parts {
			if p.Outcome != Whole {
				continue
			}
			without, seen := last[p.Stack]
			if !seen {
				last[p.Stack] = strings.Fields(p.Without)
				continue
			}
			for _, v := range without {
				if !had[v] && !slices.Contains(strings.Fields(p.Without), v) {
					had[v], out = true, append(out, v)
				}
			}
		}
	}
	return out
}
