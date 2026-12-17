// receipt_reads_pg.go — the receipts list (GET /orders/receipts), read as the list shows it: a receipt's row and the two
// facts its stall needs, in one statement.

package adapters

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// ReceiptReader is the pgx/sqlc-backed [query.ReceiptListReader]. Tenant-scoped twice: the statement filters tenant_id
// and the transaction binds the tenant GUC so RLS holds.
type ReceiptReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReceiptReader wires the reader.
func NewReceiptReader(pool *pgxpool.Pool, tx *pg.Transactor) *ReceiptReader {
	return &ReceiptReader{tx: tx, q: db.New(pool)}
}

var _ query.ReceiptListReader = (*ReceiptReader)(nil)

// receiptsPageParams binds a receipts list read: the filters, the keyset cursor (the first page starts after every
// receipt: the newest-first sentinel) and the page size.
func receiptsPageParams(tenantID tenant.ID, f query.ReceiptFilter, cursor pagination.Cursor, limit int) (db.ListReceiptsPageParams, error) {
	tid, err := pgconv.ParseUUID("orders receipts: tenant id", tenantID.String())
	if err != nil {
		return db.ListReceiptsPageParams{}, err
	}
	curAt, curID, err := listCursor(cursor)
	if err != nil {
		return db.ListReceiptsPageParams{}, err
	}
	optional := func(what, id string) (pgtype.UUID, error) {
		if id == "" {
			return pgtype.UUID{}, nil
		}
		return pgconv.ParseUUID(what, id)
	}
	lead, err := optional("orders receipts: customer lead id", f.CustomerLeadID)
	if err != nil {
		return db.ListReceiptsPageParams{}, err
	}
	orderID, err := optional("orders receipts: order id", f.OrderID)
	if err != nil {
		return db.ListReceiptsPageParams{}, err
	}
	// never nil: a nil array binds as NULL and `= ANY(NULL)` would match nothing by accident
	leadIDs, err := pgconv.ParseUUIDs("orders receipts: scoped lead id", f.LeadIDs)
	if err != nil {
		return db.ListReceiptsPageParams{}, err
	}
	return db.ListReceiptsPageParams{
		TenantID: tid, CustomerLeadID: lead, OrderID: orderID, RestrictLeads: f.RestrictToLeads, LeadIds: leadIDs,
		CursorCreatedAt: pgconv.PgRequiredTimestamp(curAt), CursorID: pgconv.PgUUID(curID),
		//nolint:gosec // limit is a clamped page size + 1 (at most 201)
		RowLimit: int32(limit),
	}, nil
}

// ListReceiptsPage satisfies [query.ReceiptListReader]. The statement carries its filters as catch-all arms, so it plans
// custom ([pg.Transactor.JoinTxPgxTenantCustomPlans]).
func (r *ReceiptReader) ListReceiptsPage(ctx context.Context, tenantID tenant.ID, f query.ReceiptFilter, cursor pagination.Cursor, limit int) ([]query.ReceiptRow, error) {
	params, err := receiptsPageParams(tenantID, f, cursor, limit)
	if err != nil {
		return nil, err
	}
	out := []query.ReceiptRow{}
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListReceiptsPage(ctx, params)
		if qerr != nil {
			return fmt.Errorf("orders receipts: list: %w", qerr)
		}
		for _, x := range rows {
			out = append(out, query.ReceiptRow{
				ReceiptRowView: query.ReceiptRowView{
					ID: pgconv.UUIDFromPg(x.ID).String(), Number: documentnumber.Format(documentnumber.KindReceipt, x.NumberSeq),
					CustomerLeadID: pgconv.UUIDFromPg(x.CustomerLeadID).String(), AmountPaise: x.AmountPaise, OnAccountPaise: x.OnAccountPaise,
					RefundedPaise: x.RefundedPaise, Method: x.Method, Reference: x.Reference, ReceivedOn: pgconv.TimeFromPgDate(x.ReceivedOn),
					OrderID: optionalID(x.OrderID), OrderNumber: orderNumber(x.OrderNumberSeq), Earmark: x.Earmark, EarmarkReason: x.EarmarkReason, CancelledAt: pgconv.TimePtrFromPg(x.CancelledAt),
				},
				CreatedAt: pgconv.TimeFromPg(x.CreatedAt), PendingSince: pgconv.TimeFromPg(x.PendingSince), OrderInvoicedAt: pgconv.TimePtrFromPg(x.OrderInvoicedAt), OrderEffectPending: x.OrderEffectPending,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// orderNumber is an order's number as people know it (SO-0042), "" when the receipt has no order (0: none).
func orderNumber(seq int64) string {
	if seq == 0 {
		return ""
	}
	return documentnumber.Format(documentnumber.KindSalesOrder, seq)
}
