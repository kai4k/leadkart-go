package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/employeedocument"
)

// EmployeeDocumentRepository stores members' documents and their events.
type EmployeeDocumentRepository struct {
	tx *pg.Transactor
}

// NewEmployeeDocumentRepository wires the repository.
func NewEmployeeDocumentRepository(tx *pg.Transactor) *EmployeeDocumentRepository {
	if tx == nil {
		panic("adapters: NewEmployeeDocumentRepository transactor required")
	}
	return &EmployeeDocumentRepository{tx: tx}
}

var _ employeedocument.Repository = (*EmployeeDocumentRepository)(nil)

// runInTx joins the transaction on ctx, else runs fn in a fresh tenant-scoped one (TxScopeTenant).
func (r *EmployeeDocumentRepository) runInTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx, q *db.Queries, tenant pgtype.UUID) error) error {
	tenant, err := pgconv.ParseUUID("tenant_id", tenantID.String())
	if err != nil {
		return err
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx, db.New(tx), tenant)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, tx, db.New(tx), tenant)
	})
}

// Add stores the document and its event.
func (r *EmployeeDocumentRepository) Add(ctx context.Context, d *employeedocument.Document) error {
	s := d.State()
	var id, member, file pgtype.UUID
	for _, f := range []struct {
		name, raw string
		to        *pgtype.UUID
	}{{"id", string(s.ID), &id}, {"membership_id", s.Member.String(), &member}, {"file_id", s.FileID, &file}} {
		u, err := pgconv.ParseUUID(f.name, f.raw)
		if err != nil {
			return err
		}
		*f.to = u
	}
	by, operator, err := documentAuthor(s.UploadedBy)
	if err != nil {
		return err
	}
	return r.runInTx(ctx, s.TenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tenant pgtype.UUID) error {
		if err := q.LockEmployeeDocuments(ctx, member); err != nil {
			return fmt.Errorf("employee document repo: lock: %w", err)
		}
		n, err := q.CountActiveEmployeeDocuments(ctx, db.CountActiveEmployeeDocumentsParams{TenantID: tenant, MembershipID: member})
		if err != nil {
			return fmt.Errorf("employee document repo: count: %w", err)
		}
		if n >= employeedocument.MaxActive {
			return employeedocument.ErrTooMany
		}
		err = q.InsertEmployeeDocument(ctx, db.InsertEmployeeDocumentParams{
			TenantID: tenant, ID: id, MembershipID: member, Kind: string(s.Kind), Title: s.Title, FileID: file,
			ContentType: s.ContentType, SizeBytes: s.SizeBytes, UploadedByMembershipID: by,
			UploadedByOperatorPersonID: operator, UploadedAt: pgconv.PgRequiredTimestamp(s.UploadedAt),
		})
		if isUniqueViolationOf(err, "uq_identity_employee_documents_file") {
			return employeedocument.ErrFileAttached
		}
		if err != nil {
			return fmt.Errorf("employee document repo: insert: %w", err)
		}
		return writeDocumentEvents(ctx, tx, tenant, d)
	})
}

// GetByID reads one document.
func (r *EmployeeDocumentRepository) GetByID(ctx context.Context, tenantID tenancy.ID, docID employeedocument.ID) (*employeedocument.Document, error) {
	id, err := pgconv.ParseUUID("id", string(docID))
	if err != nil {
		return nil, err
	}
	var out *employeedocument.Document
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tenant pgtype.UUID) error {
		row, err := q.GetEmployeeDocument(ctx, db.GetEmployeeDocumentParams{TenantID: tenant, ID: id})
		out, err = oneDocument(row, err)
		return err
	})
	return out, err
}

// UpdateByID applies updateFn under a lock of the row; only the archive fields change.
func (r *EmployeeDocumentRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, docID employeedocument.ID, updateFn func(*employeedocument.Document) (bool, error)) error {
	id, err := pgconv.ParseUUID("id", string(docID))
	if err != nil {
		return err
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tenant pgtype.UUID) error {
		row, err := q.GetEmployeeDocumentForUpdate(ctx, db.GetEmployeeDocumentForUpdateParams{TenantID: tenant, ID: id})
		d, err := oneDocument(row, err)
		if err != nil {
			return err
		}
		save, err := updateFn(d)
		if err != nil || !save {
			return err
		}
		s := d.State()
		by, operator, err := documentAuthor(s.ArchivedBy)
		if err != nil {
			return err
		}
		if err := q.ArchiveEmployeeDocument(ctx, db.ArchiveEmployeeDocumentParams{
			TenantID: tenant, ID: id, ArchivedByMembershipID: by, ArchivedByOperatorPersonID: operator,
			ArchivedAt: pgconv.PgRequiredTimestamp(s.ArchivedAt), ArchiveReason: &s.ArchiveReason,
		}); err != nil {
			return fmt.Errorf("employee document repo: archive: %w", err)
		}
		return writeDocumentEvents(ctx, tx, tenant, d)
	})
}

// ListByMember answers the active or archived documents, newest first.
func (r *EmployeeDocumentRepository) ListByMember(ctx context.Context, tenantID tenancy.ID, member memberid.ID, archived bool, beforeAt time.Time, afterID employeedocument.ID, limit int) ([]*employeedocument.Document, error) {
	memberUUID, err := pgconv.ParseUUID("membership_id", member.String())
	if err != nil {
		return nil, err
	}
	params := db.ListEmployeeDocumentsParams{MembershipID: memberUUID, Archived: archived, RowLimit: int32(limit)} //nolint:gosec // G115: a page size, at most 201.
	if !beforeAt.IsZero() {
		params.BeforeAt = pgconv.PgRequiredTimestamp(beforeAt)
		if params.AfterID, err = pgconv.ParseUUID("document_id", string(afterID)); err != nil {
			return nil, err
		}
	}
	var out []*employeedocument.Document
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tenant pgtype.UUID) error {
		params.TenantID = tenant
		rows, err := q.ListEmployeeDocuments(ctx, params)
		if err != nil {
			return fmt.Errorf("employee document repo: list: %w", err)
		}
		for _, row := range rows {
			out = append(out, documentFromRow(row))
		}
		return nil
	})
	return out, err
}

func writeDocumentEvents(ctx context.Context, tx pgx.Tx, tenant pgtype.UUID, d *employeedocument.Document) error {
	events, err := mapDomainEvents(d.PullEvents())
	if err != nil {
		return err
	}
	return writeOutboxEvents(ctx, tx, pgconv.UUIDFromPg(tenant), events)
}

func documentAuthor(a employeedocument.Author) (member, operator pgtype.UUID, err error) {
	if a.MembershipID != "" {
		member, err = pgconv.ParseUUID("membership_id", a.MembershipID.String())
		return member, operator, err
	}
	operator, err = pgconv.ParseUUID("operator_person_id", a.OperatorPersonID)
	return member, operator, err
}

func oneDocument(row db.IdentityEmployeeDocument, err error) (*employeedocument.Document, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, employeedocument.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("employee document repo: get: %w", err)
	}
	return documentFromRow(row), nil
}

func documentFromRow(row db.IdentityEmployeeDocument) *employeedocument.Document {
	author := func(member, operator pgtype.UUID) employeedocument.Author {
		var a employeedocument.Author
		if member.Valid {
			a.MembershipID = memberid.ID(pgconv.UUIDFromPg(member).String())
		}
		if operator.Valid {
			a.OperatorPersonID = pgconv.UUIDFromPg(operator).String()
		}
		return a
	}
	s := employeedocument.State{
		ID:       employeedocument.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Member:   memberid.ID(pgconv.UUIDFromPg(row.MembershipID).String()),
		Kind:     employeedocument.Kind(row.Kind), Title: row.Title, FileID: pgconv.UUIDFromPg(row.FileID).String(),
		ContentType: row.ContentType, SizeBytes: row.SizeBytes,
		UploadedBy: author(row.UploadedByMembershipID, row.UploadedByOperatorPersonID), UploadedAt: pgconv.TimeFromPg(row.UploadedAt),
		ArchivedBy: author(row.ArchivedByMembershipID, row.ArchivedByOperatorPersonID), ArchivedAt: pgconv.TimeFromPg(row.ArchivedAt),
	}
	if row.ArchiveReason != nil {
		s.ArchiveReason = *row.ArchiveReason
	}
	return employeedocument.UnmarshalFromDB(s)
}
