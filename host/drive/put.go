package drive

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A FILE FROM A DEVICE — PUT on the devices' host. It is an upload like the
// page's from its first byte on (upload.go). It has no ticket: the core is
// asked to begin it at the path, and at the end to commit it there. Where a
// client did not say the size, room is asked for as the bytes come.
//
// Decision: docs/decisions/drive.md#a-file-sent-to-a-path

const (
	// putWait is how long an upload waits for one of its member's places. Some
	// clients send several at once, and take a refusal for the end.
	putWait = time.Minute
	// litterMost is the most of a client's litter that is read.
	litterMost = 16 << 20
)

type (
	// PutAsk begins an upload to a path. Size is -1 when the client did not say
	// it: the Size answered is then what is reserved so far.
	PutAsk struct {
		Device DeviceAsk  `json:"device"`
		Path   []string   `json:"path"`
		Size   int64      `json:"size"`
		If     Conditions `json:"if,omitzero"`
	}
	// GrowAsk asks for room for an upload that did not say its size, of which
	// Size bytes have come. Said again it changes nothing.
	GrowAsk struct {
		AttemptAsk
		Size int64 `json:"size"`
	}
	// PutEnd is what a commit says of an upload to a path, beside its key.
	PutEnd struct {
		Path []string   `json:"path"`
		If   Conditions `json:"if,omitzero"`
		Size int64      `json:"size"` // what came
	}
)

// putting is what a sender holds of an upload to a path.
type putting struct {
	path []string
	when Conditions
	open bool  // the client did not say the size
	room int64 // of an open one: what is reserved
}

// put takes a file from a device.
func (s *Server) put(w http.ResponseWriter, r *http.Request, who DeviceAsk, path []string) {
	bad := func(why string) { refuse(w, http.StatusBadRequest, "drive.bad_request", why) }
	if r.Header.Get("Content-Range") != "" {
		bad("a file is sent whole") // RFC 9110, 14.5: never taken for the whole of it
		return
	}
	size := r.ContentLength
	if said := r.Header.Get("X-Expected-Entity-Length"); size < 0 && said != "" { // a Mac's
		n, err := strconv.ParseInt(said, 10, 64)
		if err != nil || n < 0 {
			bad("that is no length")
			return
		}
		size = n
	}
	when, ok := conditions(r, path, nil)
	if !ok {
		bad("that is no condition")
		return
	}
	q := PutAsk{Device: who, Path: path, Size: max(size, -1), If: when}
	var c Claimed
	var sent time.Time
	for since := time.Now(); ; {
		var st Status
		var err error
		sent = time.Now()
		c, st, err = s.core.Put(r.Context(), q)
		if err == nil && st == Crowded && time.Since(since) < putWait {
			select {
			case <-time.After(s.times.Renew / 15):
				continue
			case <-r.Context().Done():
				return
			case <-s.base.Done():
			}
		}
		if err != nil || st != OK {
			refusedChange(w, st, err)
			return
		}
		break
	}
	s.receive(w, r, &sender{s: s, c: c, put: &putting{path: path, when: when, open: size < 0, room: c.Size}}, sent)
}

// grow asks for room for the bytes that came, until the core has answered or
// the lease is over.
func (u *sender) grow(size int64) error {
	if u.put == nil || !u.put.open || size <= u.put.room {
		return nil
	}
	for {
		room, st, err := u.s.core.Grow(u.ctx, GrowAsk{AttemptAsk: u.word(), Size: size})
		switch {
		case err != nil, st == Unavailable:
			if err := u.wait(); err != nil {
				return err
			}
		case st == Full:
			return errFull
		case st == TooLarge:
			return errTooLarge
		case st != OK || room < size:
			return errOver
		default:
			u.put.room = room
			return nil
		}
	}
}

// isLitter reports whether a name is one that a system or an office program
// gives a file it leaves beside a member's for itself. A folder can have such a
// name too, and is a folder like any other.
func isLitter(name string) bool {
	switch strings.ToLower(name) {
	case ".ds_store", "thumbs.db", "desktop.ini":
		return true
	}
	return strings.HasPrefix(name, "._") || strings.HasPrefix(name, "~$")
}

// isSystems reports whether a name is that of a folder a Mac makes on every
// volume for itself. Nothing in one is a member's.
func isSystems(name string) bool {
	switch strings.ToLower(name) {
	case ".spotlight-v100", ".trashes", ".fseventsd":
		return true
	}
	return false
}

// littered reports whether nothing is kept at a path: its last name is
// litter's, or it is in a system's folder.
func littered(path []string) bool {
	return len(path) > 0 && isLitter(path[len(path)-1]) || slices.ContainsFunc(path, isSystems)
}

// litter answers what is sent to such a path: a file is taken and thrown away,
// so that a client goes on with what it is about. In a system's folder nothing
// is ever there. A folder with a file's litter name is not made: it would be
// said to be there, and what is sent into it is a member's. false for any other
// request.
func (s *Server) litter(w http.ResponseWriter, r *http.Request, path []string) bool {
	if !littered(path) {
		return false
	}
	systems := slices.ContainsFunc(path, isSystems)
	switch {
	case r.Method == http.MethodPut:
		n, err := io.Copy(io.Discard, io.LimitReader(r.Body, litterMost+1))
		switch {
		case n > litterMost:
			refuse(w, http.StatusRequestEntityTooLarge, "drive.too_large", "that is more than a file of that name may be")
		case err == nil:
			w.WriteHeader(http.StatusCreated)
		}
	case r.Method == "MKCOL" && !systems:
		refuse(w, http.StatusForbidden, "drive.litter", "a folder can't be given that name here")
	case r.Method == "MKCOL":
		w.WriteHeader(http.StatusCreated)
	case !systems:
		return false // what the page made is there, and what was thrown away is not
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		refuse(w, http.StatusNotFound, "drive.not_found", "no such file")
	}
	return true
}

// clean is a page of a folder without its litter: the page may have put some
// there.
func clean(nodes []Spot) []Spot {
	out := nodes[:0:0]
	for _, n := range nodes {
		if !isSystems(n.Name) && (n.Folder || !isLitter(n.Name)) {
			out = append(out, n)
		}
	}
	return out
}

// Put and Grow ask the core.
func (k Client) Put(ctx context.Context, q PutAsk) (Claimed, Status, error) {
	a, err := k.ask(ctx, question{Put: &q})
	if err != nil || a.Status != OK {
		return Claimed{}, a.Status, err
	}
	return *a.Claim, OK, nil
}

func (k Client) Grow(ctx context.Context, q GrowAsk) (room int64, _ Status, _ error) {
	a, err := k.ask(ctx, question{Grow: &q})
	return a.Room, a.Status, err
}
