package drive

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// changeCore keeps the changes it is asked for.
type changeCore struct {
	deviceCore
	asked []ChangeAsk
	done  Changed
	st    Status
	err   error
}

func (c *changeCore) Change(_ context.Context, q ChangeAsk) (Changed, Status, error) {
	c.asked = append(c.asked, q)
	return c.done, c.st, c.err
}

func (c *changeCore) do(method, path, body string, head ...string) *httptest.ResponseRecorder {
	s := NewServer(c, nil, DefaultTimes(), DefaultCounts(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := httptest.NewRequest(method, "http://files.example.com"+DevicePath+path, strings.NewReader(body))
	r.SetBasicAuth("ana", "good")
	for i := 0; i < len(head); i += 2 {
		r.Header.Add(head[i], head[i+1])
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestAChangeIsAskedAsItsHeadersSay(t *testing.T) {
	const x = "/My%20files/x"
	path := []string{"My files", "x"}
	b := []string{"b"}
	for name, c := range map[string]struct {
		method, body string
		head         []string
		code         int // when it is refused unasked
		want         ChangeAsk
	}{
		"a folder":                     {method: "MKCOL", want: ChangeAsk{Do: ChangeMake}},
		"a folder with a body":         {method: "MKCOL", body: "<x/>", code: 415},
		"to the trash":                 {method: "DELETE", want: ChangeAsk{Do: ChangeTrash}},
		"with its depth":               {method: "DELETE", head: []string{"Depth", "infinity"}, want: ChangeAsk{Do: ChangeTrash}},
		"what is there alone":          {method: "DELETE", head: []string{"Depth", "0"}, want: ChangeAsk{Do: ChangeTrash, Alone: true}},
		"by its age":                   {method: "DELETE", head: []string{"If-Unmodified-Since", "Fri, 15 Jan 2027 08:00:00 GMT"}, want: ChangeAsk{Do: ChangeTrash, If: Conditions{Must: []Marks{{Until: 1_800_000_000}}}}},
		"its mark goes before its age": {method: "DELETE", head: []string{"If-Unmodified-Since", "Fri, 15 Jan 2027 08:00:00 GMT", "If-Match", `"7"`}, want: ChangeAsk{Do: ChangeTrash, If: Conditions{Must: []Marks{{Match: []int64{7}}}}}},
		"an age that is none":          {method: "DELETE", head: []string{"If-Unmodified-Since", "yesterday"}, code: 400},
		"a mark with nothing in it":    {method: "DELETE", head: []string{"If-Match", ""}, code: 400},
		"none with nothing in it":      {method: "DELETE", head: []string{"If-None-Match", ""}, code: 400},
		"an If header of nothing":      {method: "DELETE", head: []string{"If", " "}, code: 400},
		"an age with nothing in it":    {method: "DELETE", head: []string{"If-Unmodified-Since", ""}, code: 400},
		"a part of a folder":           {method: "DELETE", head: []string{"Depth", "1"}, code: 400},
		"a move":                       {method: "MOVE", head: []string{"Destination", "https://files.example.com/b"}, want: ChangeAsk{Do: ChangeMove, To: b, Overwrite: true}},
		"the host's port, and case":    {method: "MOVE", head: []string{"Destination", "https://Files.Example.com:443/b/"}, want: ChangeAsk{Do: ChangeMove, To: b, Overwrite: true}},
		"to a path":                    {method: "MOVE", head: []string{"Destination", "/a%2Bb%20%3F", "Overwrite", "F"}, want: ChangeAsk{Do: ChangeMove, To: []string{"a+b ?"}}},
		"the gate's prefix is a name":  {method: "MOVE", head: []string{"Destination", DevicePath + "/b"}, want: ChangeAsk{Do: ChangeMove, To: []string{".autopanel-dav", "b"}, Overwrite: true}},
		"to another host":              {method: "MOVE", head: []string{"Destination", "https://example.com/b"}, code: 502},
		"to where it is":               {method: "MOVE", head: []string{"Destination", x}, code: 403},
		"to nowhere":                   {method: "MOVE", code: 400},
		"up and out":                   {method: "MOVE", head: []string{"Destination", "/a/../b"}, code: 400},
		"a slash in a name":            {method: "MOVE", head: []string{"Destination", "/a%2Fb"}, code: 400},
		"another scheme":               {method: "MOVE", head: []string{"Destination", "file://files.example.com/b"}, code: 400},
		"a query":                      {method: "MOVE", head: []string{"Destination", "/b?x"}, code: 400},
		"no such overwrite":            {method: "MOVE", head: []string{"Destination", "/b", "Overwrite", "no"}, code: 400},
		"a move of the folder alone":   {method: "MOVE", head: []string{"Destination", "/b", "Depth", "0"}, code: 400},
		"its mark":                     {method: "DELETE", head: []string{"If-Match", `"7", W/"8","x"`}, want: ChangeAsk{Do: ChangeTrash, If: Conditions{Must: []Marks{{Match: []int64{7, 8, -1}}}}}},
		"two headers":                  {method: "DELETE", head: []string{"If-Match", `"7"`, "If-Match", `"8"`}, want: ChangeAsk{Do: ChangeTrash, If: Conditions{Must: []Marks{{Match: []int64{7, 8}}}}}},
		"only if it is not there":      {method: "MKCOL", head: []string{"If-None-Match", "*"}, want: ChangeAsk{Do: ChangeMake, If: Conditions{Must: []Marks{{NoneAny: true}}}}},
		"marks that are none":          {method: "DELETE", head: []string{"If-Match", `7`}, code: 400},
		"marks with no comma":          {method: "DELETE", head: []string{"If-Match", `"7" "8"`}, code: 400},
		"an empty list of marks":       {method: "DELETE", head: []string{"If-Match", `,`}, code: 400},
		"too many marks":               {method: "DELETE", head: []string{"If-Match", strings.Repeat(`"7",`, marksOfEach+1)}, code: 400},
		"an If of its own path":        {method: "DELETE", head: []string{"If", `(["7"]) (Not ["8"])`}, want: ChangeAsk{Do: ChangeTrash, If: Conditions{Either: []Marks{{Match: []int64{7}}, {None: []int64{8}}}}}},
		"an If of two paths":           {method: "MOVE", head: []string{"Destination", "/b", "If", `<https://files.example.com/My%20files/x> (["7"]) </b> (["8"] ["8"]) </c> (["9"])`}, want: ChangeAsk{Do: ChangeMove, To: b, Overwrite: true, If: Conditions{Either: []Marks{{Match: []int64{7}}, {Of: OfTo, Match: []int64{8}}, {Of: OfOther, Path: []string{"c"}, Match: []int64{9}}}}}},
		"two marks at once":            {method: "DELETE", head: []string{"If", `(["7"] ["8"])`}, want: ChangeAsk{Do: ChangeTrash, If: Conditions{Either: []Marks{{Match: []int64{-1}}}}}},
		"a lock's token":               {method: "DELETE", head: []string{"If", `(<urn:uuid:1> ["7"])`}, want: ChangeAsk{Do: ChangeTrash, If: Conditions{Either: []Marks{{Match: []int64{-1}}}}}},
		"not a lock's token":           {method: "DELETE", head: []string{"If", `(Not <DAV:no-lock>)`}, want: ChangeAsk{Do: ChangeTrash, If: Conditions{Either: []Marks{{None: []int64{-1}}}}}},
		"an If of another host":        {method: "DELETE", head: []string{"If", `<https://example.com/x> (["7"]) (Not ["7"])`}, want: ChangeAsk{Do: ChangeTrash, If: Conditions{Either: []Marks{{Match: []int64{-1}}, {}}}}},
		"an If that ends early":        {method: "DELETE", head: []string{"If", `(["7"]`}, code: 400},
		"an If with nothing in it":     {method: "DELETE", head: []string{"If", `()`}, code: 400},
		"an If with a path and no if":  {method: "DELETE", head: []string{"If", `</b>`}, code: 400},
		"an If tagged after an if":     {method: "DELETE", head: []string{"If", `(["7"]) </b> (["8"])`}, code: 400},
		"an If that is something else": {method: "DELETE", head: []string{"If", `yes`}, code: 400},
		"too many ifs":                 {method: "DELETE", head: []string{"If", strings.Repeat(`(["7"])`, marksAsked+1)}, code: 400},
	} {
		core := &changeCore{st: OK}
		w := core.do(c.method, x, c.body, c.head...)
		if c.code != 0 {
			if w.Code != c.code || len(core.asked) != 0 {
				t.Errorf("%s: %d, asked %+v; want %d, unasked", name, w.Code, core.asked, c.code)
			}
			continue
		}
		if len(core.asked) != 1 {
			t.Errorf("%s: %d %s, asked %d times", name, w.Code, w.Body, len(core.asked))
			continue
		}
		got := core.asked[0]
		if got.Device.Method != c.method || got.Device.Secret != "good" {
			t.Errorf("%s: asked for %+v", name, got.Device)
		}
		got.Device, c.want.Path = DeviceAsk{}, path
		if !reflect.DeepEqual(got, c.want) || w.Code != http.StatusNoContent {
			t.Errorf("%s: %d\n got %+v\nwant %+v", name, w.Code, got, c.want)
		}
	}
}

func TestHowAChangeIsAnswered(t *testing.T) {
	for _, c := range []struct {
		method string
		core   changeCore
		code   int
	}{
		{"MKCOL", changeCore{st: OK, done: Changed{Made: true}}, 201},
		{"MOVE", changeCore{st: OK, done: Changed{Made: true}}, 201},
		{"MOVE", changeCore{st: OK}, 204},
		{"DELETE", changeCore{st: OK}, 204},
		{"MKCOL", changeCore{st: Taken}, 405},
		{"MOVE", changeCore{st: Taken}, 409},
		{"MOVE", changeCore{st: InTheWay}, 409},
		{"MKCOL", changeCore{st: NoParent}, 409},
		{"DELETE", changeCore{st: NotYours}, 403},
		{"DELETE", changeCore{st: NotFound}, 404},
		{"DELETE", changeCore{st: Unmet}, 412},
		{"MKCOL", changeCore{st: Full}, 507},
		{"MKCOL", changeCore{st: BadName}, 400},
		{"MOVE", changeCore{st: OtherDrive}, 502},
		{"DELETE", changeCore{st: SignIn}, 401},
		{"DELETE", changeCore{st: Unavailable}, 503},
		{"DELETE", changeCore{err: ErrCoreDown}, 503},
	} {
		w := c.core.do(c.method, "/x", "", "Destination", "/y")
		if w.Code != c.code || (w.Header().Get("WWW-Authenticate") != "") != (c.code == 401) || c.code == 405 && w.Header().Get("Allow") != deviceMethods {
			t.Errorf("%s, %q: %d %v, want %d", c.method, c.core.st, w.Code, w.Header(), c.code)
		}
	}
	if w := (&changeCore{}).do("COPY", "/x", "", "Destination", "/y"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("COPY: %d", w.Code)
	}
}
