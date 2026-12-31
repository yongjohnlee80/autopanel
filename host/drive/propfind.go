package drive

import (
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// A LISTING — PROPFIND, as RFC 4918 has it: what is at a path, and with a
// depth of 1 what is in it. The core is asked a page at a time, and each page
// is written as it comes, so a folder of thousands is never held here whole.

const (
	propfindBody   = 64 << 10 // what a request's XML may be
	propfindNested = 16       // and how deep
	propfindAnswer = 8 << 20  // what an answer may be
	propfindAsked  = 64       // the properties a request may name
	propfindName   = 256      // and how long a name, or its space, may be: each is said again for every resource
)

// The live properties there are. No property of a client's own is kept.
var liveProps = []string{"displayname", "resourcetype", "creationdate", "getlastmodified", "getcontentlength", "getcontenttype", "getetag",
	"quota-available-bytes", "quota-used-bytes"}

// asked is what a request asks of each resource: the properties it names, or
// all there are; names asks for their names alone.
type asked struct {
	names bool
	all   bool
	props []xml.Name
}

var errBadXML = errors.New("drive: that is no propfind")

// readAsked reads a request's body. None is a request for all of them.
func readAsked(body io.Reader) (asked, error) {
	limited := &io.LimitedReader{R: body, N: propfindBody + 1}
	d := xml.NewDecoder(limited)
	var out asked
	var path []xml.Name
	some := false
	for {
		t, err := d.Token()
		if limited.N <= 0 {
			return asked{}, errBadXML
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return asked{}, errBadXML
		}
		switch t := t.(type) {
		case xml.Directive:
			return asked{}, errBadXML // a DOCTYPE, and with it every entity of a client's own
		case xml.StartElement:
			some = true
			if len(path) >= propfindNested {
				return asked{}, errBadXML
			}
			for _, at := range t.Attr {
				if at.Name.Space == "xmlns" && at.Value == "" {
					return asked{}, errBadXML // a prefix is never bound to nothing, and the decoder lets it pass
				}
			}
			switch dav := t.Name.Space == "DAV:"; {
			case len(path) == 0:
				if !dav || t.Name.Local != "propfind" {
					return asked{}, errBadXML
				}
			case len(path) == 1 && dav && t.Name.Local == "allprop":
				out.all = true
			case len(path) == 1 && dav && t.Name.Local == "propname":
				out.names = true
			case len(path) == 2 && path[1] == (xml.Name{Space: "DAV:", Local: "prop"}):
				if out.props = append(out.props, t.Name); len(out.props) > propfindAsked || len(t.Name.Local) > propfindName || len(t.Name.Space) > propfindName {
					return asked{}, errBadXML
				}
			}
			path = append(path, t.Name)
		case xml.EndElement:
			path = path[:len(path)-1]
		case xml.CharData:
			if len(path) == 0 && strings.TrimSpace(string(t)) != "" {
				return asked{}, errBadXML
			}
		}
	}
	if !some || !out.names && len(out.props) == 0 {
		out.all = true
	}
	return out, nil
}

// propfind answers a listing.
func (s *Server) propfind(w http.ResponseWriter, r *http.Request, who DeviceAsk, path []string) {
	depth := r.Header.Get("Depth")
	if depth != "0" && depth != "1" { // none is infinity
		davError(w, http.StatusForbidden, "propfind-finite-depth")
		return
	}
	want, err := readAsked(r.Body)
	if err != nil {
		refuse(w, http.StatusBadRequest, "drive.bad_xml", "that is no list of properties")
		return
	}
	ask := LookAsk{Device: who, Path: path, List: depth == "1"}
	look, st, err := s.core.Look(r.Context(), ask)
	if err != nil || st != OK {
		refusedDevice(w, st, err)
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	rc := http.NewResponseController(w)
	sent := 0
	write := func(text string) bool {
		if sent += len(text); sent > propfindAnswer {
			return false
		}
		_ = rc.SetWriteDeadline(time.Now().Add(s.times.Stall))
		_, err := io.WriteString(w, text)
		return err == nil
	}
	// What was said is a 207: from here a failure cuts the answer short, so
	// that a client sees a list that broke and never one that looks whole.
	cut := func() {
		_ = rc.Flush()
		panic(http.ErrAbortHandler)
	}
	var b strings.Builder
	b.WriteString(xml.Header + `<D:multistatus xmlns:D="DAV:">`)
	response(&b, want, href(path, look.Folder), look.Spot, &look)
	for {
		if !page(&b, want, path, clean(look.Nodes), propfindAnswer-sent) {
			cut()
		}
		if look.Next == "" {
			break
		}
		if !write(b.String()) {
			cut()
		}
		b.Reset()
		after := look.Next
		ask.After = after
		if look, st, err = s.core.Look(r.Context(), ask); err != nil || st != OK || look.Next == after {
			cut()
		}
	}
	b.WriteString("</D:multistatus>\n")
	if !write(b.String()) {
		cut()
	}
}

// page writes the resources of a page, and stops with false once b holds more
// than room: it is looked at after each, so what is made past the bound is one
// resource's part at most.
func page(b *strings.Builder, want asked, path []string, nodes []Spot, room int) bool {
	for _, n := range nodes {
		response(b, want, href(append(path[:len(path):len(path)], n.Name), n.Folder), n, nil)
		if b.Len() > room {
			return false
		}
	}
	return true
}

// response writes one resource. whole is the one the request is of, which
// alone says the figures of its drive.
func response(b *strings.Builder, want asked, path string, n Spot, whole *Look) {
	b.WriteString("<D:response><D:href>")
	text(b, path)
	b.WriteString("</D:href>")
	if want.names {
		b.WriteString("<D:propstat><D:prop>")
		for _, name := range liveProps {
			if _, ok := value(name, n, whole); ok {
				b.WriteString("<D:" + name + "/>")
			}
		}
		b.WriteString("</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>")
		return
	}
	var there, missing strings.Builder
	if want.all {
		for _, name := range liveProps {
			// The quota's are said when they are asked for by name (RFC 4331).
			if v, ok := value(name, n, whole); ok && !strings.HasPrefix(name, "quota-") {
				there.WriteString("<D:" + name + ">" + v + "</D:" + name + ">")
			}
		}
	}
	for _, p := range want.props {
		if p.Space == "DAV:" {
			if v, ok := value(p.Local, n, whole); ok {
				there.WriteString("<D:" + p.Local + ">" + v + "</D:" + p.Local + ">")
				continue
			}
		}
		// Its name is the client's own: written as a name in its space, or not
		// at all.
		if plain(p.Local) {
			missing.WriteString("<" + p.Local + ` xmlns="`)
			text(&missing, p.Space)
			missing.WriteString(`"/>`)
		}
	}
	if there.Len() > 0 || missing.Len() == 0 {
		b.WriteString("<D:propstat><D:prop>" + there.String() + "</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>")
	}
	if missing.Len() > 0 {
		b.WriteString("<D:propstat><D:prop>" + missing.String() + "</D:prop><D:status>HTTP/1.1 404 Not Found</D:status></D:propstat>")
	}
	b.WriteString("</D:response>")
}

// value is a live property of a resource, as XML; ok is false when it has none.
func value(name string, n Spot, whole *Look) (v string, ok bool) {
	var b strings.Builder
	switch name {
	case "displayname":
		text(&b, n.Name)
		return b.String(), true
	case "resourcetype":
		if n.Folder {
			return "<D:collection/>", true
		}
		return "", true
	case "creationdate":
		return time.Unix(n.Made, 0).UTC().Format(time.RFC3339), n.Made != 0
	case "getlastmodified":
		return time.Unix(n.Changed, 0).UTC().Format(http.TimeFormat), n.Changed != 0
	case "getcontentlength":
		return strconv.FormatInt(n.Size, 10), !n.Folder
	case "getcontenttype":
		return "application/octet-stream", !n.Folder
	case "getetag":
		text(&b, markOf(n.Content))
		return b.String(), !n.Folder
	case "quota-available-bytes":
		if whole != nil && whole.Room && n.Folder {
			return strconv.FormatInt(whole.Free, 10), true
		}
	case "quota-used-bytes":
		if whole != nil && whole.Room && n.Folder {
			return strconv.FormatInt(whole.Used, 10), true
		}
	}
	return "", false
}

func text(b *strings.Builder, s string) { _ = xml.EscapeText(b, []byte(s)) }

// plain reports whether a name can be written as an element's without looking
// further: letters, digits, "-", "_" and ".", beginning with a letter.
func plain(name string) bool {
	for i, c := range name {
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
		if !letter && (i == 0 || !(c >= '0' && c <= '9' || c == '-' || c == '.')) {
			return false
		}
	}
	return name != ""
}

// davError answers with one of the RFC's named conditions.
func davError(w http.ResponseWriter, status int, condition string) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, xml.Header+`<D:error xmlns:D="DAV:"><D:`+condition+"/></D:error>\n")
}
