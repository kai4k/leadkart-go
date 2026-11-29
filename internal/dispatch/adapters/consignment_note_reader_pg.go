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
	leadIDs, err := leadIDsParam(f.Leads)
	if err != nil {
		return nil, fmt.Errorf("dispatch list: %w", err)
	}
	out := []query.ConsignmentNoteView{}
	err = r.tx.JoinTxPgxTenant(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		var rows []db.DispatchConsignmentNote
		var qerr error
		if f.Leads.Restricted {
			rows, qerr = q.ListConsignmentNotesPageOfLeads(ctx, db.ListConsignmentNotesPageOfLeadsParams{
				TenantID: pgconv.PgUUID(tid), LeadIds: leadIDs, Status: f.Status,
				CursorCreatedAt: pgconv.PgRequiredTimestamp(curAt), CursorID: pgconv.PgUUID(curID),
				RowLimit: int32(limit), //nolint:gosec // a clamped page size + 1 (at most 201)
			})
		} else {
			rows, qerr = q.ListConsignmentNotesPage(ctx, db.ListConsignmentNotesPageParams{
				TenantID: pgconv.PgUUID(tid), Status: f.Status,
				CursorCreatedAt: pgconv.PgRequiredTimestamp(curAt), CursorID: pgconv.PgUUID(curID),
				RowLimit: int32(limit), //nolint:gosec // a clamped page size + 1 (at most 201)
			})
		}
		if qerr != nil {
			return fmt.Errorf("dispatch list: query notes: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, query.NewConsignmentNoteView(rowToConsignmentNote(row)))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// leadIDsParam is the lead-id array a lead-scoped note statement binds (customer_lead_id = ANY($n)):
// never nil, since NULL would make "= ANY" match nothing by accident. For every lead-scoped note read
// of the C-3 list (the Home's own statements bind their ids the same way).
func leadIDsParam(f query.LeadFilter) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, 0, len(f.IDs))
	for _, s := range f.IDs {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("parse scoped lead id %q: %w", s, err)
		}
		out = append(out, pgconv.PgUUID(id))
	}
	return out, nil
}
