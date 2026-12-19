package adapters

import (
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// walkKey is a row's place in the orders a walk serves.
type walkKey interface {
	Cursor(sort listquery.Sort) pagination.Cursor
}

// walkSegment is one walk of an index: at most page matches within budget steps.
type walkSegment[K walkKey] func(budget, page int32) ([]pagination.WalkRow[K], error)

// runWalk reads an order of at most two segments (the rows with the sort's value, then those without) sharing
// one scan budget ([pagination.ScanBudget]): the matching keys in order, at most limit, and where to resume when
// the budget is spent first. A nil segment is one the read skips: the first when the cursor is already past it,
// the second when the order has none or the filters leave it empty.
func runWalk[K walkKey](sort listquery.Sort, limit int, valued, unvalued walkSegment[K]) ([]K, *pagination.Cursor, error) {
	budget := pagination.ScanBudget
	keys := []K{}
	for i, walk := range []walkSegment[K]{valued, unvalued} {
		if walk == nil {
			continue
		}
		if i == 1 && budget <= 0 {
			return keys, &pagination.Cursor{Key: sort.String(), Null: true, ID: uuid.Nil.String()}, nil
		}
		want := limit - len(keys)
		rows, err := walk(int32(budget), int32(want)) //nolint:gosec // G115: at most the budget and a clamped page size
		if err != nil {
			return nil, nil, err
		}
		got, stop := pagination.ResolveWalk(rows, want, budget)
		keys = append(keys, got...)
		if len(rows) > 0 {
			budget -= int(rows[0].Scanned)
		}
		if len(keys) >= limit {
			break
		}
		if stop != nil {
			next := (*stop).Cursor(sort)
			return keys, &next, nil
		}
	}
	return keys, nil, nil
}
