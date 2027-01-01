package stalwart

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	"github.com/yongjohnlee80/autopanel/core/services"
)

// TestTheDefinitionsMemory: the limit now, and the one a host runs that was
// set up before, which has to stay the same to the letter to be known again.
func TestTheDefinitionsMemory(t *testing.T) {
	p := Product{}
	now, earlier := p.Memory()
	st := provider.Stack{Name: "mail", Ports: mailPorts, Manage: 18480}
	a := string(p.Compose(st))
	st.Earlier = true
	b := string(p.Compose(st))
	if strings.Replace(a, "mem_limit: 512m", "mem_limit: 250m", 1) != b || a == b {
		t.Errorf("the two differ in more than their limit, or not at all:\n%s\n%s", a, b)
	}
	for def, want := range map[string]int64{a: now, b: earlier} {
		if got, _ := services.Parse([]byte(def), nil); len(got.Services) != 1 || got.Services[0].MemLimit != want {
			t.Errorf("the definition's limit is %+v; want %d", got.Services, want)
		}
	}
}

func TestTheStoresSizesAreSetAndNothingElse(t *testing.T) {
	p := Product{}
	got, known := p.TuneStart([]byte(`{"@type":"RocksDb","path":"/var/lib/stalwart/","blobSize":4096,"bufferSize":134217728,"poolWorkers":null,"cacheSize":null,"more":[1.50]}`))
	var was map[string]json.RawMessage
	if err := json.Unmarshal(got, &was); !known || err != nil {
		t.Fatalf("%s, %v, %v", got, known, err)
	}
	for k, want := range map[string]string{"@type": `"RocksDb"`, "path": `"/var/lib/stalwart/"`, "blobSize": "4096", "bufferSize": "16777216", "poolWorkers": "null", "cacheSize": "33554432", "more": "[1.50]"} {
		if string(was[k]) != want {
			t.Errorf("%s is %s; want %s", k, was[k], want)
		}
	}
	if again, known := p.TuneStart(got); !known || string(again) != string(got) {
		t.Errorf("once more it is %s", again)
	}
	for _, other := range []string{`{"@type":"PostgreSql","host":"db"}`, `{"path":"/x"}`, `[]`, `null`, `bufferSize = 1`, ``} {
		if got, known := p.TuneStart([]byte(other)); known {
			t.Errorf("%q was taken for AutoPanel's: %s", other, got)
		}
	}
}

func TestTuneAndWhetherItIs(t *testing.T) {
	has := map[string]map[string]any{"Search": {"maxConcurrentIndexTasks": 5, "indexBatchSize": 100}, "SystemSettings": {"maxBufferedMemory": nil}}
	refuse := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ MethodCalls [][]json.RawMessage }
		_ = json.NewDecoder(r.Body).Decode(&req)
		var method string
		var args struct {
			Update map[string]map[string]any
			IDs    []string
		}
		_ = json.Unmarshal(req.MethodCalls[0][0], &method)
		_ = json.Unmarshal(req.MethodCalls[0][1], &args)
		object, what, _ := strings.Cut(strings.TrimPrefix(method, "x:"), "/")
		var out any
		switch {
		case object == refuse:
			w.WriteHeader(http.StatusInternalServerError)
			return
		case what == "get" && len(args.IDs) == 1 && args.IDs[0] == "singleton":
			out = map[string]any{"list": []any{has[object]}}
		case what == "set":
			for k, v := range args.Update["singleton"] {
				has[object][k] = v
			}
			out = map[string]any{"updated": map[string]any{"singleton": nil}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": []any{[]any{method, out, "c"}}})
	}))
	defer srv.Close()
	ctx := context.Background()
	s := Product{}.Client(srv.URL, func(context.Context) (string, error) { return "the-key", nil })
	if ok, err := s.Tuned(ctx); ok || err != nil {
		t.Errorf("before: %v, %v", ok, err)
	}
	refuse = "SystemSettings" // it is ended between the two
	if err := s.Tune(ctx); err == nil {
		t.Error("half of the settings were taken for all")
	}
	if _, err := s.Tuned(ctx); err == nil {
		t.Error("a server that cannot be asked was answered for")
	}
	refuse = ""
	if ok, err := s.Tuned(ctx); ok || err != nil {
		t.Errorf("with half of them: %v, %v", ok, err)
	}
	if err := s.Tune(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Tuned(ctx); !ok || err != nil {
		t.Errorf("after: %v, %v", ok, err)
	}
	if has["SystemSettings"]["maxBufferedMemory"] != float64(64<<20) || has["Search"]["indexBatchSize"] != float64(10) {
		t.Errorf("it was given %v", has)
	}
}
