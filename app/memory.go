package app

import (
	"context"
	"time"

	"github.com/yongjohnlee80/autopanel/core/memory"
	"github.com/yongjohnlee80/autopanel/core/services"
	"github.com/yongjohnlee80/autopanel/internal/auth"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

// stackIDs are the stacks there are, each name with its id.
func stackIDs(st services.Store) func(context.Context) (map[string]string, error) {
	return func(ctx context.Context) (map[string]string, error) {
		all, err := st.All(ctx)
		if err != nil {
			return nil, err
		}
		out := make(map[string]string, len(all))
		for _, s := range all {
			out[s.Name] = s.ID
		}
		return out, nil
	}
}

// seesStacks reports whether the caller may list the stacks: who may is told
// what their services hold.
func seesStacks(am *auth.Module) func(context.Context) bool {
	return func(ctx context.Context) bool {
		_, err := am.Authorize(ctx, module.Principal(ctx), time.Time{}, module.Contract{Verb: "services.list", Discloses: module.Plain})
		return err == nil
	}
}

// memoryOf is the memory history of this core's store, and what keeps it.
func memoryOf(st memory.Store, all services.Store, am *auth.Module) *memory.Module {
	return memory.NewModule(st, stackIDs(all), seesStacks(am))
}
