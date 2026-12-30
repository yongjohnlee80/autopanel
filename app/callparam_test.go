package app

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

// TestACallsParamIsRefusedBeforeTheCall: a terminal is not waited on, a stdin
// that can't be read is said, and the command ends with 2, asking for no login.
func TestACallsParamIsRefusedBeforeTheCall(t *testing.T) {
	tty, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip("no terminal to be had here: ", err)
	}
	defer tty.Close()
	if _, err := callParam([]string{"-"}, tty); err == nil || !strings.Contains(err.Error(), "give it a file") {
		t.Errorf("a terminal: %v", err)
	}
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if _, err := callParam([]string{"-"}, dir); err == nil || !strings.Contains(err.Error(), "reading the param") {
		t.Errorf("what can't be read: %v", err)
	}
	var out, errs bytes.Buffer
	if code := Main([]string{"--call", "drive.get", "{"}, &out, &errs); code != 2 || !strings.Contains(errs.String(), "not JSON") || out.Len() != 0 {
		t.Errorf("exit %d, %q, %q", code, out.String(), errs.String())
	}
}
