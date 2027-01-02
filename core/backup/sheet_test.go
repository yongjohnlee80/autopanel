package backup

import (
	"reflect"
	"testing"
)

// TestAGenerationNamesEachStacksCopy: this run's, or the newest before it and
// that it is older, or none; and no stack that is gone.
func TestAGenerationNamesEachStacksCopy(t *testing.T) {
	got := Generation([]Part{
		{Stack: "a", Outcome: Whole, Copy: Copy{Snapshot: "a2", At: 20}},
		{Stack: "b", Outcome: Failed, Why: "no"},
		{Stack: "c", Outcome: Failed, Why: "never"},
		{Stack: "d", Outcome: Gone},
		{Stack: Host},
	}, map[string]Copy{"a": {Snapshot: "a1", At: 10}, "b": {Snapshot: "b1", At: 10}, "d": {Snapshot: "d1"}})
	want := []InSheet{{Stack: "a", Snapshot: "a2", At: 20}, {Stack: "b", Snapshot: "b1", At: 10, Older: true, Why: "no"}, {Stack: "c", Why: "never"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v\nwant %+v", got, want)
	}
}
