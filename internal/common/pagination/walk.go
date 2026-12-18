package pagination

import (
	"cmp"
	"slices"
)

// ScanBudget is the LIST SCAN BUDGET: the most index entries one list request walks, whatever its filters keep (PROGRAM.md, LIST SCAN BUDGET).
// A list read is a walk of its best ordered index with the filters the index does not serve as residuals; it stops at this many entries (one
// more is read to see that the index goes on) and answers the short, even empty, page it has, with has_more and a cursor on the last key it
// scanned. A thousand LIMIT 1 seeks is the read that is always cheap and rarely short; the contact list measured it (contactScanBudget).
const ScanBudget = 1000

// WalkRow is one row a walk answered: the key it stands at in the sort, whether it matched the residual filters, whether it is the row the
// walk stopped at, the steps the whole walk took and its own step number (the statement has no Sort: the reader orders by N).
type WalkRow[K any] struct { // arch-test:bare-any-generic — pure container; K is a list's own key type.
	Key     K
	Matched bool
	IsLast  bool
	Scanned int64
	N       int32
}

// ResolveWalk reads one budgeted walk: the keys of the matching rows in the walk's order and, when the walk did not reach the end of its
// index, the key to resume after (nil when it did). A walk that filled its page (limit matches, the look-ahead row among them) ended at its
// last match; one that read past its budget (the look-ahead step, which is never returned) ended at the last row it scanned within it, the one
// flagged is_last. limit is the page size plus its look-ahead row.
func ResolveWalk[K any](rows []WalkRow[K], limit, budget int) (keys []K, stop *K) { // arch-test:bare-any-generic — pure helper; K is a list's own key type.
	rows = slices.SortedFunc(slices.Values(rows), func(a, b WalkRow[K]) int { return cmp.Compare(a.N, b.N) })
	for _, row := range rows {
		if row.Matched {
			keys = append(keys, row.Key)
		}
	}
	switch {
	case len(keys) >= limit:
		end := keys[len(keys)-1]
		return keys, &end
	case len(rows) > 0 && rows[len(rows)-1].IsLast && rows[len(rows)-1].Scanned > int64(budget):
		end := rows[len(rows)-1].Key
		return keys, &end
	}
	return keys, nil
}

// BuildWalkPage is [BuildPage] for a list that reads by a budgeted walk: a read that stopped at its budget before the page filled answers the
// short page it has with has_more and the cursor of the last key it scanned (resume); a page that filled is the usual one.
func BuildWalkPage[T any](items []T, pageSize int, resume *Cursor, cursorFn func(T) Cursor) (Page[T], error) { // arch-test:bare-any-generic — pure container builder.
	if pageSize <= 0 {
		pageSize = DefaultPageSize
	}
	if len(items) <= pageSize && resume != nil {
		next, err := Encode(*resume)
		if err != nil {
			return Page[T]{}, err
		}
		return Page[T]{Items: items, HasMore: true, NextCursor: next}, nil
	}
	return BuildPage(items, pageSize, cursorFn)
}
