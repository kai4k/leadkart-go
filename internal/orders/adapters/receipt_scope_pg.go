// receipt_scope_pg.go — how the receipts list reads a rep's (or a team's) scope: its leads are mostly prospects who never paid, so they are reduced to
// the customers that have receipts, and k, how many, picks the read (ADR 0089 section 6; LIST SCAN BUDGET, review I2-b):
//
//   - no filter beyond the scope, k x p <= [ScopeMergeEntries]: ONE statement ([readScopeMerged]), a LATERAL of each customer's own index under a LIMIT p
//     (p is the rows asked for: a page and its look-ahead row), cut by its own ORDER BY ... LIMIT p. At most k x p index entries in one round trip, and the
//     page is exact: no horizon, no resume.
//   - a filter or a typed text, k <= [ScopeBatchMaxCustomers]: each customer's walk (the budgeted walk of its index) in ONE pgx batch ([readScopeBatch]),
//     every walk an equal share of the scan budget (at least a page and its look-ahead row, so the share is never starved), merged by [pagination.MergeWalks].
//   - anything else (a scope past [ScopeMaxCustomers], a wide filtered one, a read too large for one statement): the company's walk with the scope and the
//     filter as residuals. A big customer among many makes an equal share starve the others' walks (every walk stops early and the merge keeps only what lies
//     before the earliest stop), so a filtered scope is walked per customer only while the share stays whole pages.
package adapters

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

const (
	// ScopeMaxCustomers is the most paying customers a scope may have to be read customer by customer at all: past it the scope is a residual of the company's
	// walk. The reduction stops at one more than this.
	ScopeMaxCustomers = 200
	// ScopeLeadProbes is the most leads of a scope the reduction examines (one index probe each): a scope with more is too large to decide cheaply and is the
	// company's walk with the scope as a residual, without a reduction.
	ScopeLeadProbes = 2000
	// ScopeMergeEntries is the most index entries the one-statement merge may read: k customers x p rows asked for (200 x 51, a page of 50 and its look-ahead
	// row). A larger page, or a larger scope, is the company's walk. Measured on the gate's tables (see the LF-SB report).
	ScopeMergeEntries = ScopeMaxCustomers * 51
	// ScopeBatchMaxCustomers is the most customers a FILTERED scope is walked per customer for: the scan budget split equally gives each walk at least a page
	// and its look-ahead row of entries (1,000 / 52 = 19).
	ScopeBatchMaxCustomers = pagination.ScanBudget / 52
)

// scopePath is how a scope is read.
type scopePath int

const (
	scopeCompany scopePath = iota // the company's walk, the scope a residual
	scopeMerged                   // one statement: a LATERAL of each customer's index, merged
	scopeBatch                    // a batch of customer walks, merged in Go
)

// scopePathOf picks the read of a scope of k paying customers when p rows are asked for, with a filter (or a typed text) or without.
func scopePathOf(k, p int, filtered bool) scopePath {
	switch {
	case k > ScopeMaxCustomers:
		return scopeCompany
	case !filtered && k*p <= ScopeMergeEntries:
		return scopeMerged
	case filtered && k <= ScopeBatchMaxCustomers:
		return scopeBatch
	}
	return scopeCompany
}

// scopeFiltered says whether the read asks anything beyond the scope: a status, a method, a date range or a typed text.
func scopeFiltered(a receiptsListArgs) bool {
	return len(a.statuses) > 0 || len(a.methods) > 0 || a.from.Valid || a.to.Valid || a.searching
}

// scopeCustomers reduces a rep's scope to the customers that have receipts, when the read is one the scope can be walked for: the company's list of a
// scoped caller. scoped is false for every other read (a customer's, an order's, the rare statuses', the company's of someone who sees all). It stops at
// one more than [ScopeMaxCustomers] (a count past it only says "the company's walk"); one index probe a lead of the scope, counted once a request.
func scopeCustomers(ctx context.Context, q *db.Queries, walk receiptWalk, a receiptsListArgs) (customers []pgtype.UUID, scoped bool, err error) {
	if walk != walkCompany || !a.restrict {
		return nil, false, nil
	}
	if len(a.leads) > ScopeLeadProbes {
		return nil, false, nil // too many leads to examine: the company's walk, the scope its residual (any 201 payers among them would say the same)
	}
	customers, err = q.ListReceiptCustomersOfScope(ctx, db.ListReceiptCustomersOfScopeParams{TenantID: a.tenant, LeadIds: a.leads, MaxCustomers: ScopeMaxCustomers + 1, ScanBudget: ScopeLeadProbes})
	if err != nil {
		return nil, true, fmt.Errorf("the scope's customers: %w", err)
	}
	return customers, true, nil
}

// readScopeMerged is the scope's page in one statement: the keys, already in the sort's order and cut to the rows asked for.
func readScopeMerged(ctx context.Context, q *db.Queries, sort listquery.Sort, a receiptsListArgs, customers []pgtype.UUID) ([]query.ReceiptRow, error) {
	key := func(id pgtype.UUID, on pgtype.Date, amount int64) query.ReceiptRow {
		return query.ReceiptRow{ReceiptRowView: query.ReceiptRowView{ID: pgconv.UUIDFromPg(id).String(), ReceivedOn: pgconv.TimeFromPgDate(on), AmountPaise: amount}}
	}
	var keys []query.ReceiptRow
	switch sort.String() {
	case "date:desc":
		rows, err := q.ListReceiptKeysOfScopeByDateDesc(ctx, db.ListReceiptKeysOfScopeByDateDescParams{LeadIds: customers, TenantID: a.tenant, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		for _, x := range rows {
			keys = append(keys, key(x.ID, x.ReceivedOn, x.AmountPaise))
		}
		return keys, err
	case "date:asc":
		rows, err := q.ListReceiptKeysOfScopeByDateAsc(ctx, db.ListReceiptKeysOfScopeByDateAscParams{LeadIds: customers, TenantID: a.tenant, CursorDate: a.cursorDate, CursorID: a.cursorID, RowLimit: a.limit})
		for _, x := range rows {
			keys = append(keys, key(x.ID, x.ReceivedOn, x.AmountPaise))
		}
		return keys, err
	case "amount:desc":
		rows, err := q.ListReceiptKeysOfScopeByAmountDesc(ctx, db.ListReceiptKeysOfScopeByAmountDescParams{LeadIds: customers, TenantID: a.tenant, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		for _, x := range rows {
			keys = append(keys, key(x.ID, x.ReceivedOn, x.AmountPaise))
		}
		return keys, err
	case "amount:asc":
		rows, err := q.ListReceiptKeysOfScopeByAmountAsc(ctx, db.ListReceiptKeysOfScopeByAmountAscParams{LeadIds: customers, TenantID: a.tenant, CursorNum: a.cursorNum, CursorID: a.cursorID, RowLimit: a.limit})
		for _, x := range rows {
			keys = append(keys, key(x.ID, x.ReceivedOn, x.AmountPaise))
		}
		return keys, err
	}
	return nil, fmt.Errorf("orders receipts: no scope statement for the sort %q", sort)
}

// readScopeBatch walks each customer of a filtered scope on the customer's own index, all in one pgx batch (one round trip), each with an equal share of
// the scan budget, and merges the walks ([pagination.MergeWalks]): the page is complete up to the earliest key a walk stopped at. The customers are in the
// scope by construction, so no walk carries the scope as a residual.
func readScopeBatch(ctx context.Context, q *db.Queries, sort listquery.Sort, a receiptsListArgs, customers []pgtype.UUID, limit int) (keys []query.ReceiptRow, stop *query.ReceiptRow, err error) {
	one := a
	one.restrict = false
	budget := pagination.ScanBudget / len(customers)
	res := hasResidual(one, walkCustomer, sort)
	rowsOf, err := walkBatch(ctx, q, sort, one, customers, int32(budget), res) //nolint:gosec // G115: at most 1,000
	if err != nil {
		return nil, nil, err
	}
	outcomes := make([]pagination.WalkOutcome[query.ReceiptRow], 0, len(customers))
	for _, rows := range rowsOf {
		found, end := pagination.ResolveWalk(walkKeys(rows), limit, budget)
		outcomes = append(outcomes, pagination.WalkOutcome[query.ReceiptRow]{Keys: found, Stop: end})
	}
	keys, stop = pagination.MergeWalks(outcomes, receiptKeyOrder(sort), limit)
	return keys, stop, nil
}

// walkBatch sends the sort's walk of every customer in one batch and answers each customer's rows.
func walkBatch(ctx context.Context, q *db.Queries, sort listquery.Sort, one receiptsListArgs, customers []pgtype.UUID, budget int32, res bool) ([][]db.WalkReceiptsByDateDescRow, error) {
	out := make([][]db.WalkReceiptsByDateDescRow, len(customers))
	var firstErr error
	keep := func(i int, rows []db.WalkReceiptsByDateDescRow, err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
		out[i] = rows
	}
	each := func(set func(i int, one receiptsListArgs)) {
		for i, c := range customers {
			one.customer = c
			set(i, one)
		}
	}
	switch sort.String() {
	case "date:desc":
		args := make([]db.WalkReceiptsByDateDescBatchParams, len(customers))
		each(func(i int, o receiptsListArgs) {
			args[i] = db.WalkReceiptsByDateDescBatchParams(dateDescParams(walkCustomer, o, budget, res))
		})
		b := q.WalkReceiptsByDateDescBatch(ctx, args)
		defer func() { _ = b.Close() }() // the callback has reported every statement's error
		b.Query(func(i int, rows []db.WalkReceiptsByDateDescBatchRow, err error) {
			keep(i, convertWalkRows(rows, func(x db.WalkReceiptsByDateDescBatchRow) db.WalkReceiptsByDateDescRow {
				return db.WalkReceiptsByDateDescRow(x)
			}), err)
		})
	case "date:asc":
		args := make([]db.WalkReceiptsByDateAscBatchParams, len(customers))
		each(func(i int, o receiptsListArgs) {
			args[i] = db.WalkReceiptsByDateAscBatchParams(dateAscParams(walkCustomer, o, budget, res))
		})
		b := q.WalkReceiptsByDateAscBatch(ctx, args)
		defer func() { _ = b.Close() }() // the callback has reported every statement's error
		b.Query(func(i int, rows []db.WalkReceiptsByDateAscBatchRow, err error) {
			keep(i, convertWalkRows(rows, func(x db.WalkReceiptsByDateAscBatchRow) db.WalkReceiptsByDateDescRow {
				return db.WalkReceiptsByDateDescRow(x)
			}), err)
		})
	case "amount:desc":
		args := make([]db.WalkReceiptsByAmountDescBatchParams, len(customers))
		each(func(i int, o receiptsListArgs) {
			args[i] = db.WalkReceiptsByAmountDescBatchParams(amountDescParams(walkCustomer, o, budget, res))
		})
		b := q.WalkReceiptsByAmountDescBatch(ctx, args)
		defer func() { _ = b.Close() }() // the callback has reported every statement's error
		b.Query(func(i int, rows []db.WalkReceiptsByAmountDescBatchRow, err error) {
			keep(i, convertWalkRows(rows, func(x db.WalkReceiptsByAmountDescBatchRow) db.WalkReceiptsByDateDescRow {
				return db.WalkReceiptsByDateDescRow(x)
			}), err)
		})
	case "amount:asc":
		args := make([]db.WalkReceiptsByAmountAscBatchParams, len(customers))
		each(func(i int, o receiptsListArgs) {
			args[i] = db.WalkReceiptsByAmountAscBatchParams(amountAscParams(walkCustomer, o, budget, res))
		})
		b := q.WalkReceiptsByAmountAscBatch(ctx, args)
		defer func() { _ = b.Close() }() // the callback has reported every statement's error
		b.Query(func(i int, rows []db.WalkReceiptsByAmountAscBatchRow, err error) {
			keep(i, convertWalkRows(rows, func(x db.WalkReceiptsByAmountAscBatchRow) db.WalkReceiptsByDateDescRow {
				return db.WalkReceiptsByDateDescRow(x)
			}), err)
		})
	default:
		return nil, fmt.Errorf("orders receipts: no statement for the sort %q", sort)
	}
	return out, firstErr
}

// receiptKeyOrder orders two walk keys as the sort does: its value, then the id the same way (descending reverses both).
func receiptKeyOrder(sort listquery.Sort) func(a, b query.ReceiptRow) int {
	return func(a, b query.ReceiptRow) int {
		c := a.ReceivedOn.Compare(b.ReceivedOn)
		if sort.Key == "amount" {
			c = cmp.Compare(a.AmountPaise, b.AmountPaise)
		}
		if c == 0 {
			c = strings.Compare(a.ID, b.ID)
		}
		if sort.Desc() {
			return -c
		}
		return c
	}
}
