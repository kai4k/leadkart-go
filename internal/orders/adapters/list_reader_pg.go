package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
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

// quotationPageParams binds the quotation list read: the order list's binding without the order-only fields.
func quotationPageParams(tenantID tenant.ID, f query.QuotationListFilter, cursor pagination.Cursor, limit int) (db.ListQuotationsPageParams, error) {
	p, err := listPageParams(tenantID, query.OrderListFilter{
		State: f.State, CustomerLeadID: f.CustomerLeadID, Customer: f.Customer, PlacedFrom: f.PlacedFrom, PlacedTo: f.PlacedTo,
		RestrictToLeads: f.RestrictToLeads, LeadIDs: f.LeadIDs,
	}, cursor, limit)
	if err != nil {
		return db.ListQuotationsPageParams{}, err
	}
	return db.ListQuotationsPageParams{
		TenantID: p.TenantID, State: p.State, CustomerLeadID: p.CustomerLeadID, RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds,
		PlacedFrom: p.PlacedFrom, PlacedTo: p.PlacedTo, CursorCreatedAt: p.CursorCreatedAt, CursorID: p.CursorID, RowLimit: p.RowLimit,
	}, nil
}

// listPageParams binds a list read: every filter field, the keyset cursor and the page size. The quotation
// list binds through it too ([quotationPageParams]). Customer is not bound: the handler resolves the name to
// lead ids, which reach the statement as RestrictToLeads + LeadIDs.
func listPageParams(tenantID tenant.ID, f query.OrderListFilter, cursor pagination.Cursor, limit int) (db.ListOrdersPageParams, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return db.ListOrdersPageParams{}, fmt.Errorf("orders list: parse tenant id: %w", err)
	}
	curAt, curID, err := listCursor(cursor)
	if err != nil {
		return db.ListOrdersPageParams{}, err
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
	return db.ListOrdersPageParams{
		TenantID:        pgconv.PgUUID(tid),
		State:           f.State,
		CustomerLeadID:  lead,
		RestrictLeads:   f.RestrictToLeads,
		LeadIds:         leadIDs,
		StockShort:      f.StockShort,
		PlacedFrom:      pgconv.PgTimestampPtr(f.PlacedFrom),
		PlacedTo:        pgconv.PgTimestampPtr(f.PlacedTo),
		CursorCreatedAt: pgconv.PgRequiredTimestamp(curAt),
		CursorID:        pgconv.PgUUID(curID),
		//nolint:gosec // limit is a clamped page size + 1 (at most 201)
		RowLimit: int32(limit),
	}, nil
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
func (r *OrderReader) ListOrders(ctx context.Context, tenantID tenant.ID, f query.OrderListFilter, cursor pagination.Cursor, limit int) ([]query.OrderView, error) {
	params, err := listPageParams(tenantID, f, cursor, limit)
	if err != nil {
		return nil, err
	}
	out := []query.OrderView{}
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListOrdersPage(ctx, params)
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
func (r *QuotationReader) ListQuotations(ctx context.Context, tenantID tenant.ID, f query.QuotationListFilter, cursor pagination.Cursor, limit int) ([]query.QuotationView, error) {
	params, err := quotationPageParams(tenantID, f, cursor, limit)
	if err != nil {
		return nil, err
	}
	out := []query.QuotationView{}
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListQuotationsPage(ctx, params)
		if qerr != nil {
			return fmt.Errorf("orders list: query quotations: %w", qerr)
		}
		for _, row := range rows {
			// only the current revision left the database (see the statement); the view shows no other
			agg, herr := quotationRowToAggregate(db.OrdersQuotation(row))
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
