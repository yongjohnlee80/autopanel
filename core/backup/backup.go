// Package backup copies each stack's data, and AutoPanel's own state, to one
// restic repository off the host: once a night, a stack at a time.
//
// Decision: docs/decisions/backups.md
package backup

import (
	"context"
	"errors"
)

// The ends of a run and of its parts. "" is one that has not ended.
const (
	Whole       = "whole"       // everything was copied
	Partial     = "partial"     // a part was not
	Failed      = "failed"      // nothing of it can be put back
	Interrupted = "interrupted" // the core stopped in the middle
	Gone        = "gone"        // a stack that was removed meanwhile: no failure
)

// Host is the part that is AutoPanel itself. No stack has that name: a '.' is
// in none.
const Host = ".host"

// Run is one night's work, or what somebody asked for.
type Run struct {
	ID string `json:"id"`
	// Stack is the one stack it was asked for, "" for everything. A run of one
	// makes no generation.
	Stack   string `json:"stack,omitempty"`
	Began   int64  `json:"began"`
	Ended   int64  `json:"ended"`
	Outcome string `json:"outcome"`
	Why     string `json:"why,omitempty"`
}

// Part is one stack's, or Host's, in a run.
type Part struct {
	Run   string `json:"run"`
	Stack string `json:"stack"`
	// Ran are the services that were up, or were to be: written before they are
	// stopped, and what is started again whatever becomes of the part. Nil while
	// none was stopped. Was are those of them that were up at that moment: they
	// alone are waited for. One that does its work and ends, or that was broken
	// before, is never up, and is no failure of a backup.
	Ran     []string `json:"ran,omitempty"`
	Was     []string `json:"was,omitempty"`
	Started bool     `json:"started"`        // Ran was started, and Was is up again
	Left    string   `json:"left,omitempty"` // why it is not
	// Outcome is the copy's alone. A service that did not come up again does not
	// make a whole copy a failed one.
	Outcome string `json:"outcome"`
	Why     string `json:"why,omitempty"`
	Copy
	Down int64 `json:"down"` // for how long it was stopped, in seconds
}

// Copy is one snapshot in the repository.
type Copy struct {
	Snapshot string `json:"snapshot,omitempty"`
	At       int64  `json:"at"`
	Bytes    int64  `json:"bytes"`
	Files    int64  `json:"files"`
	// Without are the named volumes that were not there to be copied, with a
	// space between: no service has used them yet, or their disk is away.
	Without string `json:"without,omitempty"`
}

// Rule is how many kept copies stay: the last of each of so many days, weeks
// and months that have one. So the last copies of a stack that was removed stay.
type Rule struct {
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
}

// Store keeps the runs. A row is written before what it tells of is done.
type Store interface {
	AddRun(ctx context.Context, r Run) error
	EndRun(ctx context.Context, r Run) error
	PutPart(ctx context.Context, p Part) error
	// Open are the runs without an end, and the parts without an outcome or whose
	// services were stopped and not seen up again: of each stack the last such
	// alone, for a later stop names what is to be up. The newest run's come first.
	Open(ctx context.Context) ([]Run, []Part, error)
	// Last are the newest runs, the newest first, each with its parts by stack;
	// at most n of them; with nights, only those of everything.
	Last(ctx context.Context, n int, nights bool) ([]Told, error)
}

// ErrNoStack is a stack that is not there, or was never applied.
var ErrNoStack = errors.New("backup: there is no such stack, or it was never applied")

// Told is a run with its parts.
type Told struct {
	Run
	Parts []Part `json:"parts"`
}

// Stacks is what a run asks of the stacks. Each call but Names is under the
// stack's own lock.
type Stacks interface {
	// Names are the stacks that were applied, in the order of a run.
	Names(ctx context.Context) ([]string, error)
	// Hold keeps an apply, a deploy and a person's stop or start from the
	// stack until release. It waits for one that runs, no longer than ctx.
	Hold(ctx context.Context, name string) (release func(), err error)
	// Wanted are the stack's services less those a person stopped; false for a
	// stack that is there no more.
	Wanted(ctx context.Context, name string) (services []string, there bool, err error)
	// Stop stops them, those that need another first. It is not remembered as a
	// person's stop is: a boot brings them up.
	Stop(ctx context.Context, name string, services []string) error
	// Identity is the stack's id, which no other ever has, of the same name or
	// another, and a hash of the definition applied now; "" for a stack that is
	// not there.
	Identity(ctx context.Context, name string) (id, definition string, err error)
	// Park keeps a boot of the host from starting the stack, until Unpark.
	Park(ctx context.Context, name string) error
	Unpark(ctx context.Context, name string) error
	// Seen is each one's state: "active" when it is up, "inactive" when it ended
	// by itself or never began, and another for one that fails or is on its way.
	Seen(ctx context.Context, name string, services []string) (map[string]string, error)
	// Start has them started, and does not wait.
	Start(ctx context.Context, name string, services []string) error
	// Await answers once they are up.
	Await(ctx context.Context, name string, services []string) error
}

// Repository is the restic repository, and what is copied into it.
type Repository interface {
	// End ends a copy that still runs, of a core that is gone.
	End(ctx context.Context) error
	// Ready is End, and clears a lock this host left and the live copies of
	// earlier runs.
	Ready(ctx context.Context) error
	// Answers is nil when the place can be reached and has the repository.
	Answers(ctx context.Context) error
	// Live copies a stack while it runs, so that the kept copy has less to
	// send. It is never listed and never put back.
	Live(ctx context.Context, name, run string) error
	// Keep copies a stopped stack.
	Keep(ctx context.Context, name string, run Run) (Copy, error)
	// Snapshot takes the copy of AutoPanel's store, which KeepHost sends.
	Snapshot(ctx context.Context) error
	// KeepHost copies AutoPanel's own state, and the list of what belongs to
	// this run.
	KeepHost(ctx context.Context, run string, parts []Part) (Copy, error)
	// LetGo removes the kept copies that the rule does not keep. Those of a run
	// of everything are counted by themselves, apart from those of one stack.
	LetGo(ctx context.Context, rule Rule) error
	// Prune gives back the room that removed copies alone used.
	Prune(ctx context.Context) error
	// Check reads the repository's lists and a part of its data, part of parts,
	// and opens the newest copy of AutoPanel's store.
	Check(ctx context.Context, part, parts int) error
	// DropLive removes the stack's live copy.
	DropLive(ctx context.Context, name string) error
}
