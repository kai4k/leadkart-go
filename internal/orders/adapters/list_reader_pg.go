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

// unfilteredList reports whether a list read is the list as it opens (no filter, the whole company),
// which has a statement of its own: the catch-all filters' generic plan would sort the company's rows
// (see ListOrdersPageUnfiltered).
func unfilteredList(state string, lead pgtype.UUID, restrict bool, from, to *time.Time) bool {
	return state == "" && !lead.Valid && !restrict && from == nil && to == nil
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

// ListOrders satisfies [query.OrderReader].
func (r *OrderReader) ListOrders(ctx context.Context, tenantID tenant.ID, f query.OrderListFilter, cursor pagination.Cursor, limit int) ([]query.OrderView, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("orders list: parse tenant id: %w", err)
	}
	curAt, curID, err := listCursor(cursor)
	if err != nil {
		return nil, err
	}
	lead, err := listLead(f.CustomerLeadID)
	if err != nil {
		return nil, err
	}
	// never nil: a nil array binds as NULL and `= ANY(NULL)` would match nothing by accident
	leadIDs, err := pgconv.ParseUUIDs("orders list: scoped lead id", f.LeadIDs)
	if err != nil {
		return nil, err
	}
	out := []query.OrderView{}
	//nolint:gosec // limit is a clamped page size + 1 (at most 201)
	rowLimit := int32(limit)
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		var rows []db.OrdersOrder
		var qerr error
		if unfilteredList(f.State, lead, f.RestrictToLeads, f.PlacedFrom, f.PlacedTo) {
			rows, qerr = r.q.WithTx(tx).ListOrdersPageUnfiltered(ctx, db.ListOrdersPageUnfilteredParams{
				TenantID: pgconv.PgUUID(tid), CursorCreatedAt: pgconv.PgRequiredTimestamp(curAt), CursorID: pgconv.PgUUID(curID), RowLimit: rowLimit,
			})
		} else {
			rows, qerr = r.q.WithTx(tx).ListOrdersPage(ctx, db.ListOrdersPageParams{
				TenantID:        pgconv.PgUUID(tid),
				State:           f.State,
				CustomerLeadID:  lead,
				RestrictLeads:   f.RestrictToLeads,
				LeadIds:         leadIDs,
				PlacedFrom:      pgconv.PgTimestampPtr(f.PlacedFrom),
				PlacedTo:        pgconv.PgTimestampPtr(f.PlacedTo),
				CursorCreatedAt: pgconv.PgRequiredTimestamp(curAt),
				CursorID:        pgconv.PgUUID(curID),
				RowLimit:        rowLimit,
			})
		}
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

// ListQuotations satisfies [query.QuotationReader].
func (r *QuotationReader) ListQuotations(ctx context.Context, tenantID tenant.ID, f query.QuotationListFilter, cursor pagination.Cursor, limit int) ([]query.QuotationView, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("orders list: parse tenant id: %w", err)
	}
	curAt, curID, err := listCursor(cursor)
	if err != nil {
		return nil, err
	}
	lead, err := listLead(f.CustomerLeadID)
	if err != nil {
		return nil, err
	}
	leadIDs, err := pgconv.ParseUUIDs("orders list: scoped lead id", f.LeadIDs)
	if err != nil {
		return nil, err
	}
	out := []query.QuotationView{}
	//nolint:gosec // limit is a clamped page size + 1 (at most 201)
	rowLimit := int32(limit)
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		var rows []db.ListQuotationsPageRow
		var qerr error
		if unfilteredList(f.State, lead, f.RestrictToLeads, f.PlacedFrom, f.PlacedTo) {
			var opening []db.ListQuotationsPageUnfilteredRow
			opening, qerr = r.q.WithTx(tx).ListQuotationsPageUnfiltered(ctx, db.ListQuotationsPageUnfilteredParams{
				TenantID: pgconv.PgUUID(tid), CursorCreatedAt: pgconv.PgRequiredTimestamp(curAt), CursorID: pgconv.PgUUID(curID), RowLimit: rowLimit,
			})
			for _, row := range opening {
				rows = append(rows, db.ListQuotationsPageRow(row))
			}
		} else {
			rows, qerr = r.q.WithTx(tx).ListQuotationsPage(ctx, db.ListQuotationsPageParams{
				TenantID:        pgconv.PgUUID(tid),
				State:           f.State,
				CustomerLeadID:  lead,
				RestrictLeads:   f.RestrictToLeads,
				LeadIds:         leadIDs,
				PlacedFrom:      pgconv.PgTimestampPtr(f.PlacedFrom),
				PlacedTo:        pgconv.PgTimestampPtr(f.PlacedTo),
				CursorCreatedAt: pgconv.PgRequiredTimestamp(curAt),
				CursorID:        pgconv.PgUUID(curID),
				RowLimit:        rowLimit,
			})
		}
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
