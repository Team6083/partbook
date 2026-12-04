package catalog_test

import (
	"context"
	"sync"
	"testing"

	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/optional"
)

// Two concurrent moves, A under B and B under A, must never both succeed
// (that would create a cycle). LockReferenced makes them write-conflict.
func TestConcurrentMovesCannotCreateCycle(t *testing.T) {
	_, svc := setup(t)
	ctx := context.Background()
	for i := range 20 {
		a, err := svc.CreateCategory(ctx, actor, catalog.CategoryCreate{Name: "a" + string(rune('A'+i))})
		if err != nil {
			t.Fatal(err)
		}
		b, err := svc.CreateCategory(ctx, actor, catalog.CategoryCreate{Name: "b" + string(rune('A'+i))})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		move := func(slot int, child, parent *catalog.Category) {
			defer wg.Done()
			v := child.Version
			_, errs[slot] = svc.UpdateCategory(ctx, actor, child.ID.Hex(), v,
				catalog.CategoryPatch{Version: &v, ParentID: optional.Of(parent.ID.Hex())})
		}
		wg.Add(2)
		go move(0, a, b)
		go move(1, b, a)
		wg.Wait()
		if errs[0] == nil && errs[1] == nil {
			t.Fatalf("iteration %d: both moves succeeded, categories now form a cycle", i)
		}
	}
}
