package drive

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// lookCore answers looks from a function, for a device that is always known.
type lookCore struct {
	deviceCore
	look  func(q LookAsk) (Look, Status, error)
	get   func(q GetAsk) (Source, Status, error)
	looks []LookAsk
}

func (c *lookCore) Look(_ context.Context, q LookAsk) (Look, Status, error) {
	c.looks = append(c.looks, q)
	return c.look(q)
}

func (c *lookCore) Get(_ context.Context, q GetAsk) (Source, Status, error) { return c.get(q) }

func (c *lookCore) ask(t *testing.T, method, path, depth, body string) (w *httptest.ResponseRecorder, cut bool) {
	t.Helper()
	s := NewServer(c, nil, DefaultTimes(), DefaultCounts(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := httptest.NewRequest(method, "http://files.example.com"+DevicePath+path, strings.NewReader(body))
	r.SetBasicAuth("ana", "good")
	if depth != "" {
		r.Header.Set("Depth", depth)
	}
	w = httptest.NewRecorder()
	defer func() {
		if e := recover(); e != nil {
			if e != http.ErrAbortHandler {
				panic(e)
			}
			cut = true
		}
	}()
	s.ServeHTTP(w, r)
	return w, false
}

type multistatus struct {
	XMLName   xml.Name `xml:"DAV: multistatus"`
	Responses []struct {
		Href  string `xml:"DAV: href"`
		Stats []struct {
			Status string `xml:"DAV: status"`
			Prop   struct {
				Any []struct {
					XMLName xml.Name
					Inner   string `xml:",innerxml"`
				} `xml:",any"`
			} `xml:"DAV: prop"`
		} `xml:"DAV: propstat"`
	} `xml:"DAV: response"`
}

func parse(t *testing.T, body string) (m multistatus) {
	t.Helper()
	if err := xml.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("not XML: %v\n%s", err, body)
	}
	return m
}

func TestAListing(t *testing.T) {
	const odd = `a & b <c> "d" 100%?#.txt`
	c := &lookCore{look: func(q LookAsk) (Look, Status, error) {
		l := Look{Spot: Spot{Name: "Docs", Folder: true, Made: 1_800_000_000, Changed: 1_800_000_000}, Room: true, Used: 5, Free: 7}
		if q.List {
			l.Nodes = []Spot{{Name: odd, Content: 9, Size: 12, Changed: 1_800_000_000}, {Name: "Tax", Folder: true}}
		}
		return l, OK, nil
	}}
	w, _ := c.ask(t, "PROPFIND", "/My%20files/Docs", "1", "")
	if w.Code != http.StatusMultiStatus || w.Header().Get("Content-Type") != "application/xml; charset=utf-8" || w.Header().Get("DAV") != "1" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if q := c.looks[0]; !slices.Equal(q.Path, []string{"My files", "Docs"}) || !q.List || q.Device.User != "ana" || q.Device.Secret != "good" {
		t.Errorf("asked %+v", q)
	}
	m := parse(t, w.Body.String())
	var hrefs []string
	for _, r := range m.Responses {
		hrefs = append(hrefs, r.Href)
	}
	if !slices.Equal(hrefs, []string{"/My%20files/Docs/", "/My%20files/Docs/a%20&%20b%20%3Cc%3E%20%22d%22%20100%25%3F%23.txt", "/My%20files/Docs/Tax/"}) {
		t.Errorf("%q", hrefs)
	}
	if names, ok := devicePath(DevicePath + hrefs[1]); !ok || names[2] != odd {
		t.Errorf("the name comes back as %q", names)
	}
	props := map[string]string{}
	for _, p := range m.Responses[1].Stats[0].Prop.Any {
		props[p.XMLName.Local] = p.Inner
	}
	if props["getcontentlength"] != "12" || props["getetag"] != "&#34;9&#34;" || props["getlastmodified"] != "Fri, 15 Jan 2027 08:00:00 GMT" || props["resourcetype"] != "" {
		t.Errorf("a file: %v", props)
	}
	if _, there := props["quota-used-bytes"]; there {
		t.Error("the quota unasked")
	}

	// Properties by name: those there are, those there are not, and one of a
	// client's own.
	w, _ = c.ask(t, "PROPFIND", "/", "0", `<?xml version="1.0"?><propfind xmlns="DAV:" xmlns:x="urn:x&amp;y"><prop><getetag/><quota-available-bytes/><x:mine/></prop></propfind>`)
	m = parse(t, w.Body.String())
	if len(m.Responses) != 1 || len(m.Responses[0].Stats) != 2 || c.looks[1].List || c.looks[1].Path != nil {
		t.Fatalf("%s", w.Body.String())
	}
	if ok := m.Responses[0].Stats[0]; ok.Status != "HTTP/1.1 200 OK" || len(ok.Prop.Any) != 1 || ok.Prop.Any[0].Inner != "7" {
		t.Errorf("%+v", ok)
	}
	if no := m.Responses[0].Stats[1]; no.Status != "HTTP/1.1 404 Not Found" || len(no.Prop.Any) != 2 || no.Prop.Any[1].XMLName != (xml.Name{Space: "urn:x&y", Local: "mine"}) {
		t.Errorf("%+v", no)
	}
	w, _ = c.ask(t, "PROPFIND", "/", "0", `<propfind xmlns="DAV:"><propname/></propfind>`)
	if m := parse(t, w.Body.String()); len(m.Responses[0].Stats[0].Prop.Any) != 6 {
		t.Errorf("names alone: %s", w.Body.String())
	}
}

func TestWhatIsNoListing(t *testing.T) {
	c := &lookCore{look: func(LookAsk) (Look, Status, error) { return Look{}, NotFound, nil }}
	for what, r := range map[string]struct {
		path, depth, body string
		code              int
	}{
		"no depth":          {"/", "", "", http.StatusForbidden},
		"all the way down":  {"/", "infinity", "", http.StatusForbidden},
		"no XML":            {"/", "0", "hello", http.StatusBadRequest},
		"half of it":        {"/", "0", `<propfind xmlns="DAV:"><prop>`, http.StatusBadRequest},
		"another element":   {"/", "0", `<lockinfo xmlns="DAV:"/>`, http.StatusBadRequest},
		"an entity":         {"/", "0", `<!DOCTYPE p [<!ENTITY e SYSTEM "file:///etc/passwd">]><propfind xmlns="DAV:"><prop>&e;</prop></propfind>`, http.StatusBadRequest},
		"a prefix of none":  {"/", "0", `<D:propfind xmlns:D="DAV:"><D:prop><x:a xmlns:x=""/></D:prop></D:propfind>`, http.StatusBadRequest},
		"a deep one":        {"/", "0", `<propfind xmlns="DAV:">` + strings.Repeat("<a>", 20) + strings.Repeat("</a>", 20) + `</propfind>`, http.StatusBadRequest},
		"a large one":       {"/", "0", `<propfind xmlns="DAV:"><!--` + strings.Repeat("x", propfindBody) + `--></propfind>`, http.StatusBadRequest},
		"many properties":   {"/", "0", `<propfind xmlns="DAV:"><prop>` + strings.Repeat("<a/>", 65) + `</prop></propfind>`, http.StatusBadRequest},
		"a long space":      {"/", "0", `<propfind xmlns="DAV:"><prop><a xmlns="` + strings.Repeat("u", 257) + `"/></prop></propfind>`, http.StatusBadRequest},
		"a long property":   {"/", "0", `<propfind xmlns="DAV:"><prop><` + strings.Repeat("a", 257) + `/></prop></propfind>`, http.StatusBadRequest},
		"up and out":        {"/My%20files/../x", "0", "", http.StatusNotFound},
		"up, encoded":       {"/My%20files/%2e%2e/x", "0", "", http.StatusNotFound},
		"a slash in a name": {"/My%20files/a%2Fb", "0", "", http.StatusNotFound},
		"an empty name":     {"/My%20files//b", "0", "", http.StatusNotFound},
		"too many names":    {strings.Repeat("/a", deviceNames+1), "0", "", http.StatusNotFound},
		"a very long name":  {"/" + strings.Repeat("a", 256), "0", "", http.StatusNotFound},
	} {
		c.looks = nil
		w, cut := c.ask(t, "PROPFIND", r.path, r.depth, r.body)
		if w.Code != r.code || cut || len(c.looks) != 0 {
			t.Errorf("%s: %d, asked %d times", what, w.Code, len(c.looks))
		}
		if strings.Contains(what, "depth") && !strings.Contains(w.Body.String(), "propfind-finite-depth") {
			t.Errorf("%s: %s", what, w.Body.String())
		}
	}
	if w, _ := c.ask(t, "PROPFIND", "/x", "0", ""); w.Code != http.StatusNotFound || len(c.looks) != 1 {
		t.Errorf("what is not there: %d", w.Code)
	}
	for _, method := range []string{"COPY", "LOCK", "PROPPATCH", "POST"} {
		if w, _ := c.ask(t, method, "/x", "", ""); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != deviceMethods {
			t.Errorf("%s: %d", method, w.Code)
		}
	}
}

// A folder of many pages is one answer; one that breaks half way is cut, and
// so is one past the bound or one that never ends.
func TestAListingOfManyPages(t *testing.T) {
	pages := func(n int, broken Status) *lookCore {
		return &lookCore{look: func(q LookAsk) (Look, Status, error) {
			at, _ := strconv.Atoi(q.After)
			if at == 2 && broken != OK {
				return Look{}, broken, nil
			}
			l := Look{Spot: Spot{Folder: true}}
			for i := range 100 {
				l.Nodes = append(l.Nodes, Spot{Name: strings.Repeat("n", 150) + strconv.Itoa(at*100+i)})
			}
			if at+1 < n {
				l.Next = strconv.Itoa(at + 1)
			}
			return l, OK, nil
		}}
	}
	w, cut := pages(5, OK).ask(t, "PROPFIND", "/", "1", "")
	if m := parse(t, w.Body.String()); cut || len(m.Responses) != 501 {
		t.Errorf("five pages: %d responses, cut %v", len(m.Responses), cut)
	}
	for what, c := range map[string]*lookCore{"the core stops": pages(5, Unavailable), "the share ends": pages(5, NotFound), "no end to it": pages(1<<30, OK),
		"a page that repeats": {look: func(LookAsk) (Look, Status, error) { return Look{Spot: Spot{Folder: true}, Next: "x"}, OK, nil }}} {
		w, cut := c.ask(t, "PROPFIND", "/", "1", "")
		if !cut || strings.Contains(w.Body.String(), "</D:multistatus>") || w.Body.Len() > propfindAnswer {
			t.Errorf("%s: cut %v, %d bytes", what, cut, w.Body.Len())
		}
	}
}

// What an answer holds is cut to a line, whatever the names are.
func TestAPageFitsALine(t *testing.T) {
	for what, name := range map[string]string{"plain": strings.Repeat("n", 255), "quotes": strings.Repeat(`"`, 255), "and": strings.Repeat("&", 255), "separators": strings.Repeat("\u2028", 85)} {
		var all []Spot
		for range 200 {
			all = append(all, Spot{Name: name, Content: 1 << 60, Size: 1 << 60, Made: 1 << 40, Changed: 1 << 40})
		}
		some := Fits(all)
		line, err := oneLine(answer{Status: OK, Look: &Look{Spot: Spot{Name: name}, Nodes: some, Next: name, Used: 1 << 60, Free: 1 << 60}})
		if err != nil || len(some) == 0 || len(some) == 200 || len(line) > AskMessage {
			t.Errorf("%s: %d of them, %d bytes, %v", what, len(some), len(line), err)
		}
	}
	path := slices.Repeat([]string{strings.Repeat("&", 255)}, deviceNames)
	if _, err := oneLine(question{Look: &LookAsk{Path: path, After: strings.Repeat("<", 255)}}); err != nil {
		t.Errorf("the longest path: %v", err)
	}
}

// The most a request can have said again for each resource still ends at the
// bound, and what is made past it is one resource's part at most.
func TestAnAnswerIsBoundedAsItIsMade(t *testing.T) {
	var props strings.Builder
	for i := range propfindAsked {
		props.WriteString("<x:p" + strconv.Itoa(i) + strings.Repeat("a", 200) + "/>")
	}
	body := `<propfind xmlns="DAV:" xmlns:x="` + strings.Repeat("&quot;", propfindName) + `"><prop>` + props.String() + "</prop></propfind>"
	want, err := readAsked(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var one, all strings.Builder
	response(&one, want, "/n", Spot{Name: "n"}, nil)
	nodes := slices.Repeat([]Spot{{Name: "n"}}, 200)
	if room := 10 * one.Len(); page(&all, want, nil, nodes, room) || all.Len() > room+one.Len() {
		t.Errorf("a page with room for %d bytes was made of %d, one resource's being %d", room, all.Len(), one.Len())
	}
	if all.Reset(); !page(&all, want, nil, nodes[:5], 10*one.Len()) || all.Len() != 5*one.Len() {
		t.Errorf("a page that fits: %d bytes", all.Len())
	}
	c := &lookCore{look: func(q LookAsk) (Look, Status, error) {
		return Look{Spot: Spot{Folder: true}, Nodes: nodes, Next: q.After + "x"}, OK, nil
	}}
	if w, cut := c.ask(t, "PROPFIND", "/", "1", body); !cut || w.Body.Len() > propfindAnswer || w.Code != http.StatusMultiStatus {
		t.Errorf("%d, cut %v, %d bytes", w.Code, cut, w.Body.Len())
	}
}

// TestWhatTheCoreRefusesADevice: every way a listing and a file are refused
// before a byte of an answer.
func TestWhatTheCoreRefusesADevice(t *testing.T) {
	for what, r := range map[string]struct {
		st   Status
		err  error
		code int
	}{
		"revoked meanwhile": {SignIn, nil, http.StatusUnauthorized},
		"not there":         {NotFound, nil, http.StatusNotFound},
		"the drive off":     {Unavailable, nil, http.StatusServiceUnavailable},
		"no core":           {"", ErrCoreDown, http.StatusServiceUnavailable},
	} {
		c := &lookCore{look: func(LookAsk) (Look, Status, error) { return Look{}, r.st, r.err }}
		c.get = func(GetAsk) (Source, Status, error) { return Source{}, r.st, r.err }
		for _, method := range []string{"PROPFIND", "GET", "HEAD"} {
			w, cut := c.ask(t, method, "/x", "0", "")
			if w.Code != r.code || cut || (w.Header().Get("WWW-Authenticate") != "") != (r.st == SignIn) {
				t.Errorf("%s, %s: %d, %v", what, method, w.Code, w.Header())
			}
		}
	}
}

// TestALineThatIsTooLongIsNotSaid: neither a question nor an answer, and the
// one who waits for it is told that the core does not answer.
func TestALineThatIsTooLongIsNotSaid(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "core.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	long := strings.Repeat("x", AskMessage)
	go func() { _ = ServeCore(l, wordy{long: long}) }()
	k := NewClient(sock)
	if _, _, err := k.Look(context.Background(), LookAsk{After: long}); !errors.Is(err, ErrCoreDown) {
		t.Errorf("a long question: %v", err)
	}
	if _, _, err := k.Look(context.Background(), LookAsk{}); !errors.Is(err, ErrCoreDown) {
		t.Errorf("a long answer: %v", err)
	}
	if s, st, err := k.Get(context.Background(), GetAsk{File: 4}); err != nil || st != OK || s.File != 4 {
		t.Errorf("one that fits: %+v, %q, %v", s, st, err)
	}
	if _, st, err := k.Get(context.Background(), GetAsk{}); err != nil || st != NotFound {
		t.Errorf("a refusal: %q, %v", st, err)
	}
}

// wordy is a core whose looks are too long to say.
type wordy struct {
	Core
	long string
}

func (c wordy) Look(context.Context, LookAsk) (Look, Status) { return Look{Next: c.long}, OK }
func (c wordy) Get(_ context.Context, q GetAsk) (Source, Status) {
	if q.File == 0 {
		return Source{}, NotFound
	}
	return Source{File: q.File}, OK
}
