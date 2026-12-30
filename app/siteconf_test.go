package app

import (
	"context"
	"errors"
	"testing"

	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

// TestTheServingProcessIsWantedForASiteOrAnApplication: a host with an
// application and no site still serves the application's pages; with neither,
// nothing runs. Sites that can't be read are an error only while nothing
// else answers the question.
func TestTheServingProcessIsWantedForASiteOrAnApplication(t *testing.T) {
	broken := errors.New("the store is gone")
	for _, c := range []struct {
		name  string
		sites int
		apps  []string
		err   error
		want  bool
	}{
		{"neither", 0, nil, nil, false}, {"a site", 1, nil, nil, true}, {"an application", 0, []string{"web.example.com"}, nil, true},
		{"both", 2, []string{"web.example.com"}, nil, true}, {"sites unknown", 0, nil, broken, false},
		{"sites unknown, an application", 0, []string{"web.example.com"}, broken, true},
	} {
		got, err := siteWanted(context.Background(), func(context.Context) ([]coresite.Site, error) { return make([]coresite.Site, c.sites), c.err },
			func() []string { return c.apps })
		if got != c.want || (err != nil) != (c.err != nil && len(c.apps) == 0) {
			t.Errorf("%s: wanted %v, %v", c.name, got, err)
		}
	}
}
