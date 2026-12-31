package app

import (
	"context"
	"reflect"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/services"
)

type stackRows struct {
	services.Store
	all []services.Service
}

func (s stackRows) All(context.Context) ([]services.Service, error) { return s.all, nil }

func TestTheChecksOfDeploys(t *testing.T) {
	last := func(back bool) services.Applied {
		return services.Applied{Last: &services.LastDeploy{TakenBack: back}}
	}
	check := func(all ...services.Service) []Check {
		return deployChecks(stackRows{all: all})(context.Background())
	}
	if got := check(services.Service{Name: "new"}, services.Service{Name: "good", Applied: last(false)},
		services.Service{Name: "going", Applied: last(false), Deploying: &services.Deploy{ID: "d"}}); got != nil {
		t.Errorf("stacks with nothing to say: %+v", got)
	}
	got := check(services.Service{Name: "shop", Applied: last(true)}, services.Service{Name: "blog", Applied: last(true)},
		services.Service{Name: "stuck", Applied: last(true), Deploying: &services.Deploy{ID: "d", Why: "neither runs"}},
		services.Service{Name: "leaving", State: services.Removing, Applied: last(true)})
	want := []Check{{ID: "stack-deploy-not-put-back", Severity: alert, Detail: "stuck"}, {ID: "stack-deploy-failed", Severity: alert, Detail: "blog, shop"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("checks = %+v; want %+v", got, want)
	}
}
