// receivable_scan_pg.go — the receivable scan job's repository (migration 20261130040003). The tenant
// list is the one cross-tenant read (platform scope); every other read and the stamp-plus-outbox write
// run under the tenant scope (TxScopeTenant semantics) of the tenant they are about, so RLS applies
// exactly as it does on the request path.

package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/jobs"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// ReceivableScanRepository is the pgx/sqlc-backed [jobs.ReceivableScanRepo].
type ReceivableScanRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

var _ jobs.ReceivableScanRepo = (*ReceivableScanRepository)(nil)

// NewReceivableScanRepository wires the repository.
func NewReceivableScanRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ReceivableScanRepository {
	return &ReceivableScanRepository{tx: tx, q: db.New(pool)}
}

// ListTenants satisfies [jobs.ReceivableScanRepo].
func (r *ReceivableScanRepository) ListTenants(ctx context.Context) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListTenantsWithOpenReceivables(ctx)
		if err != nil {
			return err
		}
		for _, id := range rows {
			out = append(out, pgconv.UUIDFromPg(id))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("receivable scan repo: list tenants: %w", err)
	}
	return out, nil
}

// ListCandidates satisfies [jobs.ReceivableScanRepo].
func (r *ReceivableScanRepository) ListCandidates(ctx context.Context, tenantID uuid.UUID, dueTo time.Time, after *jobs.AlertCursor, limit int) ([]jobs.AlertCandidate, error) {
	params := db.ListReceivablesToAlertParams{
		TenantID: pgconv.PgUUID(tenantID), DueTo: pgconv.PgDate(dueTo), RowLimit: int32(limit), //nolint:gosec // a page size, 500
	}
	if after != nil {
		cid, err := uuid.Parse(after.DocumentID)
		if err != nil {
			return nil, fmt.Errorf("receivable scan repo: parse cursor: %w", err)
		}
		params.HasCursor, params.CursorDueOn, params.CursorID = true, pgconv.PgDate(after.DueOn), pgconv.PgUUID(cid)
	}
	var out []jobs.AlertCandidate
	err := r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID.String()), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).ListReceivablesToAlert(ctx, params)
		if err != nil {
			return err
		}
		for _, row := range rows {
			c := jobs.AlertCandidate{
				CustomerLeadID: pgconv.UUIDFromPg(row.CustomerLeadID).String(), InvoiceNumber: row.InvoiceNumber,
				DueOn: pgconv.TimeFromPgDate(row.DueOn), OutstandingPaise: row.OutstandingPaise, InChequesPaise: row.InChequesPaise,
				AlertedOn: dateOut(row.AlertOn), OpeningKind: row.OpeningKind,
			}
			if row.OpeningKind != "" { // an opening's issued_at is its bill date at midnight UTC
				c.BillDate = pgconv.TimeFromPg(row.IssuedAt).UTC()
			}
			if docID := pgconv.UUIDFromPg(row.DocumentID).String(); row.DocumentKind == query.DocumentOpening {
				c.OpeningReceivableID = docID
			} else {
				c.InvoiceID, c.OrderID = docID, pgconv.UUIDFromPg(row.OrderID).String()
			}
			if row.AlertTier != nil {
				c.AlertedTier = receivable.Tier(*row.AlertTier)
			}
			out = append(out, c)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("receivable scan repo: candidates: %w", err)
	}
	return out, nil
}

// EmitAndStamp satisfies [jobs.ReceivableScanRepo]: the stamp (on the receivable's key, an invoice's or an
// opening receivable's) and the outbox row are ONE transaction, so an event is published exactly when its
// stamp is written.
func (r *ReceivableScanRepository) EmitAndStamp(ctx context.Context, tenantID uuid.UUID, documentKind, documentID string, tier receivable.Tier, today time.Time, event integrationevents.Event) error {
	did, err := uuid.Parse(documentID)
	if err != nil {
		return fmt.Errorf("receivable scan repo: parse document id: %w", err)
	}
	tierName := string(tier)
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID.String()), func(ctx context.Context, tx pgx.Tx) error {
		n, err := r.q.WithTx(tx).StampReceivableAlert(ctx, db.StampReceivableAlertParams{
			AlertTier: &tierName, AlertOn: pgconv.PgDate(today), TenantID: pgconv.PgUUID(tenantID), DocumentKind: documentKind, DocumentID: pgconv.PgUUID(did),
		})
		if err != nil {
			return fmt.Errorf("stamp: %w", err)
		}
		if n == 0 {
			return nil // the receivable is gone: nothing to alert about
		}
		return writeOutboxEvents(ctx, tx, tenantID, []integrationevents.Event{event})
	})
	if err != nil {
		return fmt.Errorf("receivable scan repo: emit: %w", err)
	}
	return nil
}

// StallCounters is the orders sagas' waits for the leadkart.saga.stalled gauge, one per [query.StallCause]. Each counts
// across every company (platform scope): the gauge has no company.
func (r *ReceivableScanRepository) StallCounters() map[string]messaging.StallCounter {
	reads := map[query.StallCause]func(*db.Queries, context.Context, pgtype.Timestamptz) (int64, error){
		query.StallTokenPending: func(q *db.Queries, ctx context.Context, at pgtype.Timestamptz) (int64, error) {
			return q.CountStalledTokenPending(ctx, at)
		},
		query.StallTokenHeld: func(q *db.Queries, ctx context.Context, at pgtype.Timestamptz) (int64, error) {
			return q.CountStalledTokenHeld(ctx, at)
		},
		query.StallReceiptCancel: func(q *db.Queries, ctx context.Context, at pgtype.Timestamptz) (int64, error) {
			return q.CountStalledReceiptCancels(ctx, at)
		},
		query.StallCancelSettlement: func(q *db.Queries, ctx context.Context, at pgtype.Timestamptz) (int64, error) {
			return q.CountStalledCancelSettlements(ctx, at)
		},
		query.StallStockRelease: func(q *db.Queries, ctx context.Context, at pgtype.Timestamptz) (int64, error) {
			return q.CountStalledStockReleases(ctx, at)
		},
		query.StallRestock: func(q *db.Queries, ctx context.Context, at pgtype.Timestamptz) (int64, error) {
			return q.CountStalledRestocks(ctx, at)
		},
		query.StallReversal: func(q *db.Queries, ctx context.Context, at pgtype.Timestamptz) (int64, error) {
			return q.CountStalledReversals(ctx, at)
		},
		query.StallStockReservation: func(q *db.Queries, ctx context.Context, at pgtype.Timestamptz) (int64, error) {
			return q.CountStalledStockReservations(ctx, at)
		},
	}
	out := make(map[string]messaging.StallCounter, len(reads))
	for cause, read := range reads {
		out["orders."+string(cause)] = func(ctx context.Context, cutoff time.Time) (n int64, err error) {
			err = r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
				n, err = read(r.q.WithTx(tx), ctx, pgconv.PgRequiredTimestamp(cutoff))
				return err
			})
			if err != nil {
				return 0, fmt.Errorf("orders stall count %s: %w", cause, err)
			}
			return n, nil
		}
	}
	return out
}
