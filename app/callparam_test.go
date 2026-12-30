package app

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestACallsParam: from the command line, or with "-" from stdin, which is not
// read otherwise. What is no JSON is refused, nothing at all from stdin too.
func TestACallsParam(t *testing.T) {
	one := map[string]any{"a": "b"}
	for name, c := range map[string]struct {
		rest  []string
		stdin string
		want  any
		fails bool
	}{
		"none":                         {stdin: `{"not": "read"}`},
		"on the line":                  {rest: []string{`{"a":"b"}`}, stdin: `{"not": "read"}`, want: one},
		"on stdin":                     {rest: []string{"-"}, stdin: "{\"a\":\n\"b\"}\n", want: one},
		"no JSON on the line":          {rest: []string{"a"}, fails: true},
		"no JSON on stdin":             {rest: []string{"-"}, stdin: "a", fails: true},
		"nothing on stdin":             {rest: []string{"-"}, fails: true},
		"something after it, on stdin": {rest: []string{"-"}, stdin: `{"a":"b"} {}`, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "in")
			if err := os.WriteFile(path, []byte(c.stdin), 0o600); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			got, err := callParam(c.rest, f)
			if (err != nil) != c.fails || !reflect.DeepEqual(got, c.want) {
				t.Errorf("%v, %v; want %v", got, err, c.want)
			}
		})
	}
}
