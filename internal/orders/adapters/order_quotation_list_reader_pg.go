package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// listCursor maps a cursor to the keyset bounds of the list statements; an
// empty cursor maps to the sentinel MAX values so page 1 matches every row.
func listCursor(c pagination.Cursor) (time.Time, uuid.UUID, error) {
	if c.ID == "" {
		return pagination.FirstPageSortValue(), uuid.Max, nil
	}
	id, err := uuid.Parse(c.ID)
	if err != nil {
		return time.Time{}, uuid.UUID{}, fmt.Errorf("orders list: parse cursor id: %w", err)
	}
	return c.SortValue, id, nil
}

// listLead maps the optional customer filter to a nullable uuid.
func listLead(lead string) (pgtype.UUID, error) {
	if lead == "" {
		return pgtype.UUID{}, nil
	}
	id, err := uuid.Parse(lead)
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("orders list: parse customer lead id: %w", err)
	}
	return pgconv.PgUUID(id), nil
}

// salesKeyset maps a cursor to the keyset bounds of a sales list's statement under sort (the zero Sort = newest placed
// first): the first page binds the bounds before every row of its direction, never a NULL catch-all.
func salesKeyset(sort listquery.Sort, c pagination.Cursor) (at time.Time, num int64, id uuid.UUID, err error) {
	desc := sort.Dir != listquery.Asc
	if c.ID == "" {
		id = uuid.Max
		if !desc {
			id = uuid.Nil
		}
		return pagination.FirstPageTime(desc), pagination.FirstPageNum(desc), id, nil
	}
	if id, err = uuid.Parse(c.ID); err != nil {
		return at, num, id, fmt.Errorf("orders list: parse cursor id: %w", err)
	}
	if c.Num != nil {
		num = *c.Num
	}
	return c.SortValue, num, id, nil
}

// quotationPageParams binds the quotation list read: the params of the statement of the filter's sort, one of
// db.ListQuotationsPageParams (placed:desc), ListQuotationsByPlacedAscParams, ListQuotationsByAmountDescParams and
// ListQuotationsByAmountAscParams. Customer is not bound (see [listPageParams]).
func quotationPageParams(tenantID tenancy.ID, f query.QuotationListFilter, cursor pagination.Cursor, limit int) (any, error) {
	p, err := orderParams(tenantID, query.OrderListFilter{
		CustomerLeadID: f.CustomerLeadID, PlacedFrom: f.PlacedFrom, PlacedTo: f.PlacedTo,
		RestrictToLeads: f.RestrictToLeads, LeadIDs: f.LeadIDs,
	}, limit)
	if err != nil {
		return nil, err
	}
	at, num, id, err := salesKeyset(f.Sort, cursor)
	if err != nil {
		return nil, err
	}
	state, states := statusBinds(f.Statuses)
	if f.Sort.Key == query.SalesSortAmount {
		bound := db.ListQuotationsByAmountDescParams{
			TenantID: p.TenantID, State: state, States: states, CustomerLeadID: p.CustomerLeadID,
			RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, PlacedFrom: p.PlacedFrom, PlacedTo: p.PlacedTo,
			AmountMin: f.AmountMin, AmountMax: f.AmountMax, NumberSeq: f.NumberSeq, NeedsApproval: f.NeedsApproval,
			CursorAmount: num, CursorID: pgconv.PgUUID(id), RowLimit: p.RowLimit,
		}
		if f.Sort.Dir == listquery.Asc {
			return db.ListQuotationsByAmountAscParams(bound), nil
		}
		return bound, nil
	}
	bound := db.ListQuotationsPageParams{
		TenantID: p.TenantID, State: state, States: states, CustomerLeadID: p.CustomerLeadID,
		RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, PlacedFrom: p.PlacedFrom, PlacedTo: p.PlacedTo,
		AmountMin: f.AmountMin, AmountMax: f.AmountMax, NumberSeq: f.NumberSeq, NeedsApproval: f.NeedsApproval,
		CursorCreatedAt: pgconv.PgRequiredTimestamp(at), CursorID: pgconv.PgUUID(id), RowLimit: p.RowLimit,
	}
	if f.Sort.Dir == listquery.Asc {
		return db.ListQuotationsByPlacedAscParams(bound), nil
	}
	return bound, nil
}

// orderParams binds the filters of an order list read: the params of the newest-first statement with no sort, state or
// cursor bound. The quotation list takes its shared filters from it ([quotationPageParams]). Customer is not bound: the
// handler resolves the name to lead ids, which reach the statement as RestrictToLeads + LeadIDs.
func orderParams(tenantID tenancy.ID, f query.OrderListFilter, limit int) (db.ListOrdersPageParams, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return db.ListOrdersPageParams{}, fmt.Errorf("orders list: parse tenant id: %w", err)
	}
	lead, err := listLead(f.CustomerLeadID)
	if err != nil {
		return db.ListOrdersPageParams{}, err
	}
	// never nil: a nil array binds as NULL and `= ANY(NULL)` would match nothing by accident
	leadIDs, err := pgconv.ParseUUIDs("orders list: scoped lead id", f.LeadIDs)
	if err != nil {
		return db.ListOrdersPageParams{}, err
	}
	state, states := statusBinds(f.Statuses)
	return db.ListOrdersPageParams{
		TenantID:       pgconv.PgUUID(tid),
		State:          state,
		States:         states,
		CustomerLeadID: lead,
		RestrictLeads:  f.RestrictToLeads,
		LeadIds:        leadIDs,
		StockShort:     f.StockShort,
		PlacedFrom:     pgconv.PgTimestampPtr(f.PlacedFrom),
		PlacedTo:       pgconv.PgTimestampPtr(f.PlacedTo),
		AmountMin:      f.AmountMin,
		AmountMax:      f.AmountMax,
		Invoiced:       f.Invoiced,
		Dispatched:     f.Dispatched,
		NumberSeq:      f.NumberSeq,
		//nolint:gosec // limit is a clamped page size + 1 (at most 201)
		RowLimit: int32(limit),
	}, nil
}

// statusBinds binds the asked states: one binds `state`, so the (tenant, state, created) walk stays ordered; two or
// more bind the array.
func statusBinds(statuses []string) (state string, states []string) {
	if len(statuses) == 1 {
		return statuses[0], []string{}
	}
	if len(statuses) == 0 {
		return "", []string{}
	}
	return "", statuses
}

// listPageParams binds the order list read: the params of the statement of the filter's sort, one of
// db.ListOrdersPageParams (placed:desc), ListOrdersByPlacedAscParams, ListOrdersByAmountDescParams and
// ListOrdersByAmountAscParams.
func listPageParams(tenantID tenancy.ID, f query.OrderListFilter, cursor pagination.Cursor, limit int) (any, error) {
	p, err := orderParams(tenantID, f, limit)
	if err != nil {
		return nil, err
	}
	at, num, id, err := salesKeyset(f.Sort, cursor)
	if err != nil {
		return nil, err
	}
	p.CursorCreatedAt, p.CursorID = pgconv.PgRequiredTimestamp(at), pgconv.PgUUID(id)
	if f.Sort.Key != query.SalesSortAmount {
		if f.Sort.Dir == listquery.Asc {
			return db.ListOrdersByPlacedAscParams(p), nil
		}
		return p, nil
	}
	bound := db.ListOrdersByAmountDescParams{
		TenantID: p.TenantID, State: p.State, States: p.States, CustomerLeadID: p.CustomerLeadID,
		RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, StockShort: p.StockShort, PlacedFrom: p.PlacedFrom,
		PlacedTo: p.PlacedTo, AmountMin: p.AmountMin, AmountMax: p.AmountMax, Invoiced: p.Invoiced,
		Dispatched: p.Dispatched, NumberSeq: p.NumberSeq, CursorAmount: num, CursorID: p.CursorID, RowLimit: p.RowLimit,
	}
	if f.Sort.Dir == listquery.Asc {
		return db.ListOrdersByAmountAscParams(bound), nil
	}
	return bound, nil
}

// orderRows runs the order list statement the params belong to.
func orderRows(ctx context.Context, q *db.Queries, params any) ([]db.OrdersOrder, error) {
	switch p := params.(type) {
	case db.ListOrdersPageParams:
		return q.ListOrdersPage(ctx, p)
	case db.ListOrdersByPlacedAscParams:
		return q.ListOrdersByPlacedAsc(ctx, p)
	case db.ListOrdersByAmountDescParams:
		return q.ListOrdersByAmountDesc(ctx, p)
	case db.ListOrdersByAmountAscParams:
		return q.ListOrdersByAmountAsc(ctx, p)
	}
	return nil, fmt.Errorf("orders list: no order statement for %T", params)
}

// OrderReader is the pgx/sqlc-backed [query.OrderReader]. Tenant-scoped twice:
// the statement filters tenant_id and the tx binds the tenant GUC so RLS holds.
type OrderReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewOrderReader wires the reader.
func NewOrderReader(pool *pgxpool.Pool, tx *pg.Transactor) *OrderReader {
	return &OrderReader{tx: tx, q: db.New(pool)}
}

var _ query.OrderReader = (*OrderReader)(nil)

// ListOrders satisfies [query.OrderReader]. The statement carries its filters as catch-all arms, so
// it plans custom ([pg.Transactor.JoinTxPgxTenantCustomPlans]).
func (r *OrderReader) ListOrders(ctx context.Context, tenantID tenancy.ID, f query.OrderListFilter, cursor pagination.Cursor, limit int) ([]query.OrderView, error) {
	params, err := listPageParams(tenantID, f, cursor, limit)
	if err != nil {
		return nil, err
	}
	out := []query.OrderView{}
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := orderRows(ctx, r.q.WithTx(tx), params)
		if qerr != nil {
			return fmt.Errorf("orders list: query orders: %w", qerr)
		}
		for _, row := range rows {
			agg, herr := orderRowToAggregate(row)
			if herr != nil {
				return herr
			}
			out = append(out, query.OrderViewOf(agg))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// QuotationReader is the pgx/sqlc-backed [query.QuotationReader].
type QuotationReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewQuotationReader wires the reader.
func NewQuotationReader(pool *pgxpool.Pool, tx *pg.Transactor) *QuotationReader {
	return &QuotationReader{tx: tx, q: db.New(pool)}
}

var _ query.QuotationReader = (*QuotationReader)(nil)

// ListQuotations satisfies [query.QuotationReader]; it plans custom as [OrderReader.ListOrders] does.
func (r *QuotationReader) ListQuotations(ctx context.Context, tenantID tenancy.ID, f query.QuotationListFilter, cursor pagination.Cursor, limit int) ([]query.QuotationView, error) {
	params, err := quotationPageParams(tenantID, f, cursor, limit)
	if err != nil {
		return nil, err
	}
	out := []query.QuotationView{}
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := quotationRows(ctx, r.q.WithTx(tx), params)
		if qerr != nil {
			return fmt.Errorf("orders list: query quotations: %w", qerr)
		}
		for _, row := range rows {
			// only the current revision left the database (see the statement); the view shows no other
			agg, herr := quotationRowToAggregate(row)
			if herr != nil {
				return herr
			}
			v, verr := query.QuotationViewOf(agg)
			if verr != nil {
				return verr
			}
			out = append(out, v)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// quotationRows runs the statement params belong to (see [quotationPageParams]).
func quotationRows(ctx context.Context, q *db.Queries, params any) ([]db.OrdersQuotation, error) {
	switch p := params.(type) {
	case db.ListQuotationsPageParams:
		return quotationModels(q.ListQuotationsPage(ctx, p))
	case db.ListQuotationsByPlacedAscParams:
		return quotationModels(q.ListQuotationsByPlacedAsc(ctx, p))
	case db.ListQuotationsByAmountDescParams:
		return quotationModels(q.ListQuotationsByAmountDesc(ctx, p))
	case db.ListQuotationsByAmountAscParams:
		return quotationModels(q.ListQuotationsByAmountAsc(ctx, p))
	}
	return nil, fmt.Errorf("orders list: no quotation statement for %T", params)
}

// quotationModels turns a list statement's rows, which select every column of the table, into the table's model.
func quotationModels[R db.ListQuotationsPageRow | db.ListQuotationsByPlacedAscRow | db.ListQuotationsByAmountDescRow | db.ListQuotationsByAmountAscRow](rows []R, err error) ([]db.OrdersQuotation, error) {
	if err != nil {
		return nil, err
	}
	out := make([]db.OrdersQuotation, len(rows))
	for i, row := range rows {
		out[i] = db.OrdersQuotation(row)
	}
	return out, nil
}
