package external

import (
	"cmp"
	"context"
	"slices"

	"github.com/team6083/partbook/internal/store"
)

// Check validates state on its own, with the rules of a Preview and an Apply
// that need no stored data, and returns the records that have errors. It uses
// no database.
//
// A state without errors here can still be refused by the server, which alone
// checks it against the data that exists: names, MPNs and SKUs taken outside
// the source; keys that belong to the removed records of the source (reused
// for another type, or for a manufacturer or supplier part of another part);
// objects to adopt that are missing, changed, inactive or a source's;
// changes and removals that other data blocks (blocked_by_dependency);
// maxRemovals; and the limits on records and body size. source must be a
// valid source name.
func Check(source string, state State) []Item {
	r := newRun(nil, store.Actor{}, source)
	// Neither fails when the context cannot be done.
	ctx := context.Background()
	_ = r.build(ctx, state)
	_ = r.checkState(ctx)
	items := r.report(1, true).Items
	slices.SortStableFunc(items, func(a, b Item) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(kindRank[a.Kind], kindRank[b.Kind]), cmp.Compare(a.Key, b.Key))
	})
	return slices.DeleteFunc(items, func(it Item) bool { return len(it.Errors) == 0 })
}
