package store

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/yongjohnlee80/autopanel/core/services"
)

// TestADeploysWritesNameTheirStackAndTheirDeploy: each finds that row, or
// changes nothing.
func TestADeploysWritesNameTheirStackAndTheirDeploy(t *testing.T) {
	for engine, s := range engines(t) {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			sv := s.Services()
			do := func(what string, err, want error) {
				t.Helper()
				if !errors.Is(err, want) {
					t.Fatalf("%s = %v; want %v", what, err, want)
				}
			}
			get := func() services.Service {
				t.Helper()
				v, err := sv.Get(ctx, "shop")
				do("Get", err, nil)
				return v
			}
			before := services.Applied{Units: []services.UnitFile{{Path: "shop-web.container", Service: "web", Digest: "sha256:a"}}}
			after := services.Applied{Units: []services.UnitFile{{Path: "shop-web.container", Service: "web", Digest: "sha256:b"}},
				Last: &services.LastDeploy{ID: "d1", Outcome: services.DeployStayed}}

			do("Accept", sv.Accept(ctx, "shop", true, nil, services.Pending{Step: "user"}), nil)
			id := get().ID
			if len(id) != 32 {
				t.Fatalf("the stack's id is %q", id)
			}
			d := services.Deploy{ID: "d1", By: "ann", At: 5, Was: before.Units}
			do("a deploy while an apply did not finish", sv.AdmitDeploy(ctx, id, d), services.ErrNotThisDeploy)
			do("SetApplied", sv.SetApplied(ctx, "shop", before), nil)

			do("a plan before the admission", sv.PlanDeploy(ctx, id, d), services.ErrNotThisDeploy)
			do("a deploy of no stack", sv.AdmitDeploy(ctx, "", d), services.ErrNotThisDeploy)
			do("a deploy of another stack", sv.AdmitDeploy(ctx, "0123", d), services.ErrNotThisDeploy)
			do("AdmitDeploy", sv.AdmitDeploy(ctx, id, d), nil)
			do("a second deploy", sv.AdmitDeploy(ctx, id, services.Deploy{ID: "d2"}), services.ErrNotThisDeploy)

			d.Now, d.Moved = after.Units, []string{"web"}
			do("PlanDeploy", sv.PlanDeploy(ctx, id, d), nil)
			d.Why = "neither runs"
			do("FailDeploy", sv.FailDeploy(ctx, id, d), nil)
			if got := get(); !reflect.DeepEqual(got.Deploying, &d) || !reflect.DeepEqual(got.Applied, before) {
				t.Fatalf("the row = %+v; want the deploy %+v, and what was applied as it was", got, d)
			}
			left, err := sv.Deploying(ctx)
			if err != nil || len(left) != 1 || left[0].Deploying.ID != "d1" {
				t.Fatalf("Deploying = %+v, %v", left, err)
			}

			// An id that is the beginning of this one's, or holds a wildcard, is
			// another.
			for _, other := range []string{"d", "d2", "", "%", "__"} {
				do("the plan of "+other, sv.PlanDeploy(ctx, id, services.Deploy{ID: other}), services.ErrNotThisDeploy)
				do("the end of "+other, sv.EndDeploy(ctx, id, other, after), services.ErrNotThisDeploy)
			}
			do("EndDeploy", sv.EndDeploy(ctx, id, "d1", after), nil)
			if got := get(); got.Deploying != nil || !reflect.DeepEqual(got.Applied, after) || got.State != services.Deployed {
				t.Fatalf("the row after the end = %+v", got)
			}
			do("a second end", sv.EndDeploy(ctx, id, "d1", before), services.ErrNotThisDeploy)

			// Removed, and added under the same name: another stack.
			do("Remove", sv.Remove(ctx, "shop"), nil)
			do("Accept", sv.Accept(ctx, "shop", true, nil, services.Pending{}), nil)
			do("SetApplied", sv.SetApplied(ctx, "shop", before), nil)
			if get().ID == id {
				t.Fatal("the second stack has the first one's id")
			}
			do("a deploy of the stack that was removed", sv.AdmitDeploy(ctx, id, d), services.ErrNotThisDeploy)
		})
	}
}
