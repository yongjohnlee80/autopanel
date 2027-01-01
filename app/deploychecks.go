package app

import (
	"context"
	"sort"
	"strings"

	"github.com/yongjohnlee80/autopanel/core/services"
)

// deployChecks are the host checks of the stacks' deploys: stack-deploy-failed
// names each stack whose last deploy was taken back, until one of it stays;
// stack-deploy-not-put-back each whose way back failed too, until it is put
// back or a person ends it.
func deployChecks(stacks services.Store) func(context.Context) []Check {
	return func(ctx context.Context) []Check {
		all, _ := stacks.All(ctx)
		var back, stuck []string
		for _, s := range all {
			switch {
			case s.State == services.Removing:
			case s.Deploying != nil && s.Deploying.Why != "":
				stuck = append(stuck, s.Name)
			case s.Applied.Last != nil && s.Applied.Last.TakenBack:
				back = append(back, s.Name)
			}
		}
		var out []Check
		for _, c := range []struct {
			id    string
			names []string
		}{{"stack-deploy-not-put-back", stuck}, {"stack-deploy-failed", back}} {
			if len(c.names) > 0 {
				sort.Strings(c.names)
				out = append(out, Check{ID: c.id, Severity: alert, Detail: strings.Join(c.names, ", ")})
			}
		}
		return out
	}
}
