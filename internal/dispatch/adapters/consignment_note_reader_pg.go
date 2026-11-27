package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters/db"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ConsignmentNoteReader is the pgx/sqlc-backed [query.NoteReader]: the keyset list of C-3. Tenant-scoped
// twice, like every read: the statement filters tenant_id and the transaction binds the tenant GUC.
type ConsignmentNoteReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewConsignmentNoteReader wires the reader.
func NewConsignmentNoteReader(pool *pgxpool.Pool, tx *pg.Transactor) *ConsignmentNoteReader {
	return &ConsignmentNoteReader{tx: tx, q: db.New(pool)}
}

var _ query.NoteReader = (*ConsignmentNoteReader)(nil)

// ListNotes satisfies [query.NoteReader].
func (r *ConsignmentNoteReader) ListNotes(ctx context.Context, tenantID tenant.ID, f query.NoteListFilter, cursor pagination.Cursor, limit int) ([]query.ConsignmentNoteView, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("dispatch list: parse tenant id: %w", err)
	}
	curAt, curID := pagination.FirstPageSortValue(), uuid.Max
	if cursor.ID != "" {
		if curID, err = uuid.Parse(cursor.ID); err != nil {
			return nil, fmt.Errorf("dispatch list: parse cursor id: %w", err)
		}
		curAt = cursor.SortValue
	}
	orderIDs := make([]pgtype.UUID, 0, len(f.OrderIDs)) // never nil: NULL would make "= ANY" match nothing by accident
	for _, s := range f.OrderIDs {
		id, perr := uuid.Parse(s)
		if perr != nil {
			return nil, fmt.Errorf("dispatch list: parse scoped order id %q: %w", s, perr)
		}
		orderIDs = append(orderIDs, pgconv.PgUUID(id))
	}
	out := []query.ConsignmentNoteView{}
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListConsignmentNotesPage(ctx, db.ListConsignmentNotesPageParams{
			TenantID:        pgconv.PgUUID(tid),
			Status:          f.Status,
			RestrictOrders:  f.RestrictToOrders,
			OrderIds:        orderIDs,
			CursorCreatedAt: pgconv.PgRequiredTimestamp(curAt),
			CursorID:        pgconv.PgUUID(curID),
			RowLimit:        int32(limit), //nolint:gosec // a clamped page size + 1 (at most 201)
		})
		if qerr != nil {
			return fmt.Errorf("dispatch list: query notes: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, query.NewConsignmentNoteView(rowToConsignmentNote(db.DispatchConsignmentNote(row))))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
