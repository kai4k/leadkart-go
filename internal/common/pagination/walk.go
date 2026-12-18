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
func BuildWalkPage[T any](items []T, pageSize int, resume *Cursor, b Binding, cursorFn func(T) Cursor) (Page[T], error) { // arch-test:bare-any-generic — pure container builder.
	if pageSize <= 0 {
		pageSize = DefaultPageSize
	}
	if len(items) <= pageSize && resume != nil {
		next, err := Encode(*resume, b)
		if err != nil {
			return Page[T]{}, err
		}
		return Page[T]{Items: items, HasMore: true, NextCursor: next}, nil
	}
	return BuildPage(items, pageSize, b, cursorFn)
}

// WalkOutcome is one resolved walk of a read that merges several ([ResolveWalk]): its matching keys and where it stopped before the end of its index.
type WalkOutcome[K any] struct { // arch-test:bare-any-generic — pure container; K is a list's own key type.
	Keys []K
	Stop *K
}

// MergeWalks merges the walks of one sort, compare ordering two keys as the sort does: the keys in order, cut at the earliest key a walk stopped
// at before the end of its index (past it that walk has not looked, so a key there may be missing others; the next page reads them again) and at
// limit. The horizon is that earliest stop, nil when every walk reached its end; a caller whose merged page came out short resumes after it.
func MergeWalks[K any](outcomes []WalkOutcome[K], compare func(a, b K) int, limit int) (keys []K, horizon *K) { // arch-test:bare-any-generic — pure helper; K is a list's own key type.
	for _, o := range outcomes {
		keys = append(keys, o.Keys...)
		if o.Stop != nil && (horizon == nil || compare(*o.Stop, *horizon) < 0) {
			horizon = o.Stop
		}
	}
	slices.SortFunc(keys, compare)
	if horizon != nil {
		keys = slices.DeleteFunc(keys, func(k K) bool { return compare(*horizon, k) < 0 })
	}
	return keys[:min(len(keys), limit)], horizon
}

// WalkPath is how a read that splits into several walks (one per member, customer, lead, city or stage) runs them, mirroring the receipts' scope
// (orders/adapters/receipt_scope_pg.go): see [PathOfWalks].
type WalkPath int

// The paths of [PathOfWalks].
const (
	WalkOne      WalkPath = iota // at most one walk: it has the whole budget
	WalkExact                    // several walks that judge no residual, in one batch: each stops at its page, so the page is exact
	WalkBudgeted                 // several walks that judge a residual, in one batch: an equal share of the budget each
	WalkCompany                  // the company's walk, the arms its residuals
)

const (
	// WalkMaxArms is the most walks one read makes at all: more is the company's walk with every filter a residual.
	WalkMaxArms = 200
	// WalkMergeEntries is the most index entries a batch of walks with NO residual may read: WalkMaxArms x 51 (a page of 50 and its look-ahead row).
	WalkMergeEntries = WalkMaxArms * 51
)

// PathOfWalks picks how arms walks are run when limit rows (a page and its look-ahead row) are asked for, and anyResidual says that some walk judges a
// filter its index does not serve: at most one walk; more than [WalkMaxArms] is the company's walk; none with a residual and arms x limit within
// [WalkMergeEntries] is one batch of exact walks; with a residual and at most budget / (limit + 1) arms, one batch of equal shares of the budget
// ([WalkBudget]), so the request never reads more than the budget and one look-ahead step per walk; else the company's walk. The budget is the request's
// whole [ScanBudget], or what is left of it when an earlier segment of the same read spent some.
func PathOfWalks(arms int, anyResidual bool, limit, budget int) WalkPath {
	switch {
	case arms <= 1:
		return WalkOne
	case arms > WalkMaxArms:
		return WalkCompany
	case !anyResidual && arms*limit <= WalkMergeEntries:
		return WalkExact
	case arms <= budget/(limit+1):
		return WalkBudgeted
	}
	return WalkCompany
}

// WalkBudget is the scan budget each walk of a read gets out of budget: all of it alone or in an exact batch, an equal share of it (less the look-ahead
// step) in a budgeted one, so that arms x (share + 1) stays within budget.
func WalkBudget(path WalkPath, arms, budget int) int {
	if path == WalkBudgeted {
		return budget/arms - 1
	}
	return budget
}
