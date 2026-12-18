package adapters

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// LeadNoteRepository is the pgx/sqlc-backed [leadnote.Repository]: tenant-scoped, append-only. It
// holds no statement that changes or deletes a note, and the application role holds no such privilege.
type LeadNoteRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewLeadNoteRepository wires the repository.
func NewLeadNoteRepository(pool *pgxpool.Pool, tx *pg.Transactor) *LeadNoteRepository {
	return &LeadNoteRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [leadnote.Repository]. It joins a surrounding unit of work when ctx carries one.
func (r *LeadNoteRepository) Add(ctx context.Context, n *leadnote.LeadNote) (bool, error) {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, n)
	}
	var added bool
	err := r.tx.WithinTxPgxTenant(ctx, n.TenantID().String(), func(ctx context.Context, tx pgx.Tx) (err error) {
		added, err = r.addOnTx(ctx, tx, n)
		return err
	})
	return added, err
}

func (r *LeadNoteRepository) addOnTx(ctx context.Context, tx pgx.Tx, n *leadnote.LeadNote) (bool, error) {
	ids := make([]uuid.UUID, 0, 4)
	for _, s := range []string{n.ID().String(), n.TenantID().String(), n.LeadID().String(), n.CreatedByMembershipID()} {
		u, err := uuid.Parse(s)
		if err != nil {
			return false, fmt.Errorf("crm lead note repo: parse id %q: %w", s, err)
		}
		ids = append(ids, u)
	}
	arg := db.InsertLeadNoteParams{
		ID: pgconv.PgUUID(ids[0]), TenantID: pgconv.PgUUID(ids[1]), LeadID: pgconv.PgUUID(ids[2]),
		Body: n.Body(), CreatedByMembershipID: pgconv.PgUUID(ids[3]), ByName: n.ByName(),
		CreatedAt: pgconv.PgRequiredTimestamp(n.CreatedAt()),
	}
	if n.ImportID() != "" {
		imp, err := uuid.Parse(n.ImportID())
		if err != nil {
			return false, fmt.Errorf("crm lead note repo: parse import id %q: %w", n.ImportID(), err)
		}
		key := n.SourceKey()
		arg.ImportID, arg.SourceKey = pgconv.PgUUID(imp), &key
	}
	rows, err := r.q.WithTx(tx).InsertLeadNote(ctx, arg)
	if err != nil {
		return false, fmt.Errorf("crm lead note repo: insert: %w", err)
	}
	if rows == 0 { // the workbook row is already a note: no second note, no second event
		_ = n.PullEvents()
		return false, nil
	}
	evs := n.PullEvents()
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return false, fmt.Errorf("crm lead note repo: map events: %w", err)
	}
	return true, writeOutboxEvents(ctx, tx, ids[1], mapped)
}

// ListPageByLead satisfies [leadnote.Repository]: one keyset page, newest first.
func (r *LeadNoteRepository) ListPageByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*leadnote.LeadNote], error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return pagination.Page[*leadnote.LeadNote]{}, fmt.Errorf("crm lead note repo: %w", err)
	}
	lid, err := pgconv.ParseUUID("lead id", leadID.String())
	if err != nil {
		return pagination.Page[*leadnote.LeadNote]{}, fmt.Errorf("crm lead note repo: %w", err)
	}
	return pg.KeysetPage(ctx, r.tx, tenancy.ID(tenantID), pageSize, pagination.ListCrmLeadNotes,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.CrmLeadNote, error) {
			return r.q.WithTx(tx).ListLeadNotesPageByLead(ctx, db.ListLeadNotesPageByLeadParams{
				TenantID: tid, LeadID: lid,
				CursorCreatedAt: pgconv.PgTimestamp(cursor.SortValue), CursorID: uuidParamOpt(cursor.ID), PageSize: limit,
			})
		},
		rowToLeadNote,
		func(n *leadnote.LeadNote) pagination.Cursor {
			return pagination.Cursor{SortValue: n.CreatedAt(), ID: n.ID().String()}
		})
}

func rowToLeadNote(row db.CrmLeadNote) *leadnote.LeadNote {
	var importID, sourceKey string
	if row.ImportID.Valid {
		importID = pgconv.UUIDFromPg(row.ImportID).String()
	}
	if row.SourceKey != nil {
		sourceKey = *row.SourceKey
	}
	return leadnote.UnmarshalFromDB(leadnote.Snapshot{
		ID:                    leadnote.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:              tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		LeadID:                crmlead.ID(pgconv.UUIDFromPg(row.LeadID).String()),
		Body:                  row.Body,
		CreatedByMembershipID: pgconv.UUIDFromPg(row.CreatedByMembershipID).String(),
		ByName:                row.ByName,
		ImportID:              importID,
		SourceKey:             sourceKey,
		CreatedAt:             pgconv.TimeFromPg(row.CreatedAt),
	})
}

var _ leadnote.Repository = (*LeadNoteRepository)(nil)
