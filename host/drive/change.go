package drive

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// CHANGES BY PATH — MKCOL, DELETE and MOVE, as RFC 4918 has them. The process
// reads a request's headers and nothing of the drive: the path, the
// conditions and the change are one question, which the core answers in one
// transaction.
//
// Decision: docs/decisions/drive.md#changes-by-path

// What a change is.
const (
	ChangeMake  = "make"  // a folder
	ChangeTrash = "trash" // what is there
	ChangeMove  = "move"  // to another path
)

const (
	marksAsked  = 32 // the conditions a request may have
	marksOfEach = 64 // and the marks each may name
)

type (
	// ChangeAsk is a change to what is at a path.
	ChangeAsk struct {
		Device    DeviceAsk  `json:"device"`
		Do        string     `json:"do"`
		Path      []string   `json:"path"`
		To        []string   `json:"to,omitempty"`        // of a move
		Overwrite bool       `json:"overwrite,omitempty"` // of a move
		Alone     bool       `json:"alone,omitempty"`     // to the trash: not with what is in it
		If        Conditions `json:"if,omitzero"`
	}
	// Conditions are what must hold: all of Must, and one of Either when
	// there are any.
	Conditions struct {
		Must   []Marks `json:"must,omitempty"`
		Either []Marks `json:"either,omitempty"`
	}
	// Marks is what is asked of the content at a path.
	Marks struct {
		Of      string   `json:"of,omitempty"`   // one of the words below
		Path    []string `json:"path,omitempty"` // of OfOther
		Match   []int64  `json:"match,omitempty"`
		Any     bool     `json:"any,omitempty"`
		None    []int64  `json:"none,omitempty"`
		NoneAny bool     `json:"none_any,omitempty"`
		Until   int64    `json:"until,omitempty"` // it is there, and was last changed no later
	}
	// Changed is a change that was made. Made is whether nothing was there
	// before.
	Changed struct {
		Made bool `json:"made,omitempty"`
	}
)

// Whose content a condition is about: the path's, unless it says otherwise.
// The two that a request names already are not said again in its line.
const (
	OfTo    = "to"    // the path moved to
	OfOther = "other" // Marks.Path
)

// noMark is a mark no content has.
const noMark = -1

// change serves the three.
func (s *Server) change(w http.ResponseWriter, r *http.Request, who DeviceAsk, path []string) {
	bad := func(why string) { refuse(w, http.StatusBadRequest, "drive.bad_request", why) }
	q := ChangeAsk{Device: who, Path: path}
	depth := r.Header.Get("Depth")
	switch r.Method {
	case "MKCOL":
		q.Do = ChangeMake
		if n, _ := r.Body.Read(make([]byte, 1)); n > 0 {
			refuse(w, http.StatusUnsupportedMediaType, "drive.body", "a folder is made with no body")
			return
		}
	case http.MethodDelete:
		q.Do = ChangeTrash
	case "MOVE":
		q.Do = ChangeMove
		switch o := r.Header.Get("Overwrite"); o {
		case "", "T", "t":
			q.Overwrite = true
		case "F", "f":
		default:
			bad("Overwrite is T or F")
			return
		}
		to, here, ok := destination(r)
		switch {
		case !ok:
			bad("a move needs a Destination, a path of this host")
			return
		case !here:
			refuse(w, http.StatusBadGateway, "drive.elsewhere", "nothing moves to another host")
			return
		case slices.Equal(to, path):
			refuse(w, http.StatusForbidden, "drive.same", "that is where it is")
			return
		case littered(to):
			refuse(w, http.StatusForbidden, "drive.litter", "nothing of that name is kept")
			return
		}
		q.To = to
	}
	// Each is about the whole of what is there, which is what none means too. For a
	// file 0 says the same, and a folder is not trashed by it.
	q.Alone = q.Do == ChangeTrash && depth == "0"
	if q.Do != ChangeMake && depth != "" && !strings.EqualFold(depth, "infinity") && !q.Alone {
		bad("Depth is infinity here")
		return
	}
	var ok bool
	if q.If, ok = conditions(r, path, q.To); !ok {
		bad("that is no condition")
		return
	}
	done, st, err := s.core.Change(r.Context(), q)
	if err != nil || st != OK {
		if err == nil && st == NotFound && q.Do == ChangeTrash && isLitter(path[len(path)-1]) {
			w.WriteHeader(http.StatusNoContent) // it was said to be saved, and thrown away
			return
		}
		if st == Taken && q.Do != ChangeMake {
			st = InTheWay
		}
		refusedChange(w, st, err)
		return
	}
	if done.Made {
		w.WriteHeader(http.StatusCreated)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// refusedChange says why a change was not made.
func refusedChange(w http.ResponseWriter, st Status, err error) {
	if err == nil {
		switch st {
		case NotYours:
			refuse(w, http.StatusForbidden, "drive.not_yours", "that is not yours to change, or this device may only read")
			return
		case Taken:
			refuse(w, http.StatusMethodNotAllowed, "drive.taken", "something of that name is there")
			return
		case InTheWay:
			refuse(w, http.StatusConflict, "drive.in_the_way", "a folder of that name is there, or that is a folder inside itself")
			return
		case NoParent:
			refuse(w, http.StatusConflict, "drive.no_parent", "there is no folder to put it in")
			return
		case Unmet:
			refuse(w, http.StatusPreconditionFailed, "drive.changed", "it is not as the request asked it to be")
			return
		case Full:
			refuse(w, http.StatusInsufficientStorage, "drive.full", "there is no room for it")
			return
		case TooLarge:
			refuse(w, http.StatusRequestEntityTooLarge, "drive.too_large", "that is more than a file may be")
			return
		case Crowded:
			busy(w)
			return
		case BadName:
			refuse(w, http.StatusBadRequest, "drive.bad_name", "that can't be a name here")
			return
		case OtherDrive:
			refuse(w, http.StatusBadGateway, "drive.other_drive", "a folder or a file stays in its owner's drive")
			return
		}
	}
	refusedDevice(w, st, err)
}

// destination is the path a MOVE names. ok is false for none, or for what is no
// path; here is whether it is of the host the request was sent to.
func destination(r *http.Request) (path []string, here, ok bool) {
	d := r.Header.Get("Destination")
	if d == "" {
		return nil, false, false
	}
	return pathOf(d, r.Host)
}

// pathOf is the names of a URL, or of an absolute path, as a header names one.
func pathOf(raw, host string) (path []string, here, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/") ||
		(u.Scheme == "") != (u.Host == "") || u.Scheme != "" && u.Scheme != "https" && u.Scheme != "http" {
		return nil, false, false
	}
	if u.Host != "" && plainHost(u.Host) != plainHost(host) {
		return nil, false, true
	}
	path, ok = pathNames(u.EscapedPath())
	return path, true, ok
}

// plainHost is a host without the port that goes without saying.
func plainHost(h string) string {
	h = strings.ToLower(h)
	return strings.TrimSuffix(strings.TrimSuffix(h, ":443"), ":80")
}

// conditions reads If-Match, If-None-Match, If-Unmodified-Since and If. ok is
// false for one that is there with nothing in it, for what can't be
// read, and for more than a request may ask: a condition that is not
// understood is never one that holds.
func conditions(r *http.Request, path, to []string) (c Conditions, ok bool) {
	var own Marks
	match, since := r.Header.Values("If-Match"), r.Header.Values("If-Unmodified-Since")
	if len(match) > 0 {
		if own.Match, own.Any, ok = marks(strings.Join(match, ",")); !ok {
			return c, false
		}
	} else if len(since) > 0 { // with a mark the date is not asked (RFC 9110, 13.1.4)
		at, err := http.ParseTime(since[0])
		if err != nil || len(since) > 1 || at.Unix() <= 0 {
			return c, false
		}
		own.Until = at.Unix()
	}
	if none := r.Header.Values("If-None-Match"); len(none) > 0 {
		if own.None, own.NoneAny, ok = marks(strings.Join(none, ",")); !ok {
			return c, false
		}
	}
	if len(match)+len(since)+len(r.Header.Values("If-None-Match")) > 0 {
		c.Must = append(c.Must, own)
	}
	if h := r.Header.Values("If"); len(h) > 0 {
		if c.Either, ok = lists(strings.Join(h, " "), r.Host, path, to); !ok {
			return c, false
		}
	}
	return c, len(c.Must)+len(c.Either) <= marksAsked
}

// marks reads a list of entity tags, or "*".
func marks(h string) (of []int64, any, ok bool) {
	if strings.TrimSpace(h) == "*" {
		return nil, true, true
	}
	for {
		h = strings.TrimLeft(h, " \t,")
		if h == "" {
			return of, false, len(of) > 0
		}
		m, rest, ok := tag(h)
		if !ok || len(of) == marksOfEach {
			return nil, false, false
		}
		if h = strings.TrimLeft(rest, " \t"); h != "" && h[0] != ',' {
			return nil, false, false
		}
		of = append(of, m)
	}
}

// tag reads one entity tag from the front of s. One that is none of ours is a
// mark no content has.
func tag(s string) (mark int64, rest string, ok bool) {
	s = strings.TrimPrefix(s, "W/") // as a proxy that packs an answer makes of ours
	if !strings.HasPrefix(s, `"`) {
		return 0, "", false
	}
	in, rest, ok := strings.Cut(s[1:], `"`)
	if !ok {
		return 0, "", false
	}
	mark, err := strconv.ParseInt(in, 10, 64)
	if err != nil || mark <= 0 || markOf(mark) != `"`+in+`"` {
		mark = noMark
	}
	return mark, rest, true
}

var errLists = errors.New("drive: that is no If header")

// lists reads an If header (RFC 4918, 10.4): lists of conditions, each about
// the path of the tag before it, or the request's own. One list that holds
// is enough. No lock is ever held here, so a list with a lock's token holds
// only when it says Not.
func lists(h, host string, path, to []string) ([]Marks, bool) {
	var out []Marks
	var about Marks
	tagged, listed := false, true
	for h = strings.TrimSpace(h); h != ""; h = strings.TrimSpace(h) {
		switch h[0] {
		case '<':
			raw, rest, ok := strings.Cut(h[1:], ">")
			if !ok || !listed || len(out) > 0 && !tagged {
				return nil, false // a tag with no list, or one after a list with no tag
			}
			names, here, ok := pathOf(raw, host)
			switch {
			case !ok:
				return nil, false
			case !here:
				about = Marks{Of: OfOther} // of another host: nothing is there
			case slices.Equal(names, path):
				about = Marks{}
			case to != nil && slices.Equal(names, to):
				about = Marks{Of: OfTo}
			default:
				about = Marks{Of: OfOther, Path: names}
			}
			if !here {
				about.Match = []int64{noMark}
			}
			tagged, listed, h = true, false, rest
		case '(':
			m, rest, err := list(h[1:])
			if err != nil || len(out) == marksAsked {
				return nil, false
			}
			if m.Of, m.Path = about.Of, about.Path; about.Match != nil {
				// Nothing is there, so what must be there is not, and what must
				// not be is not: only a list with nothing asked for holds.
				if len(m.Match) == 0 {
					m = Marks{}
				} else {
					m = Marks{Match: []int64{noMark}}
				}
			}
			out, listed, h = append(out, m), true, rest
		default:
			return nil, false
		}
	}
	return out, listed && len(out) > 0
}

// list reads one list, after its "(", to its ")": every condition in it holds,
// or the list does not.
func list(h string) (m Marks, rest string, err error) {
	for some := false; ; some = true {
		h = strings.TrimLeft(h, " \t")
		if strings.HasPrefix(h, ")") {
			if !some {
				return m, "", errLists
			}
			return m, h[1:], nil
		}
		not := false
		if len(h) > 3 && strings.EqualFold(h[:3], "not") && strings.ContainsRune(" \t<[", rune(h[3])) {
			not, h = true, strings.TrimLeft(h[3:], " \t")
		}
		mark := int64(noMark) // a state's token: never one of a lock that is held
		switch {
		case strings.HasPrefix(h, "<"):
			_, after, ok := strings.Cut(h[1:], ">")
			if !ok {
				return m, "", errLists
			}
			h = after
		case strings.HasPrefix(h, "["):
			t, after, ok := tag(strings.TrimLeft(h[1:], " \t"))
			after = strings.TrimLeft(after, " \t")
			if !ok || !strings.HasPrefix(after, "]") {
				return m, "", errLists
			}
			mark, h = t, after[1:]
		default:
			return m, "", errLists
		}
		switch {
		case not && len(m.None) == marksOfEach:
			return m, "", errLists
		case not:
			m.None = append(m.None, mark)
		case len(m.Match) == 0:
			m.Match = []int64{mark}
		case m.Match[0] != mark:
			m.Match[0] = noMark // it can't be two contents at once
		}
	}
}

// Change asks for a change at a path.
func (k Client) Change(ctx context.Context, q ChangeAsk) (Changed, Status, error) {
	a, err := k.ask(ctx, question{Change: &q})
	if err != nil || a.Status != OK {
		return Changed{}, a.Status, err
	}
	return *a.Change, OK, nil
}
