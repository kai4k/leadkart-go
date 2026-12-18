package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// EmailChangeRequestRepository is the pgx/sqlc-backed [emailchange.Repository] (ADR 0078).
// A tenant is read and written under pg.TxScopeTenant bound from the EXPLICIT tenant id;
// the zero tenant (LeadKart staff, every company) under pg.TxScopePlatform. Inside a unit
// of work every method joins it, whatever its scope.
type EmailChangeRequestRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewEmailChangeRequestRepository wires the repository.
func NewEmailChangeRequestRepository(pool *pgxpool.Pool, tx *pg.Transactor) *EmailChangeRequestRepository {
	return &EmailChangeRequestRepository{tx: tx, q: db.New(pool)}
}

// runInTx joins the ambient transaction, else opens one in the tenant's scope (the
// platform's for the zero tenant).
func (r *EmailChangeRequestRepository) runInTx(ctx context.Context, tenantID tenant.ID, fn func(ctx context.Context, q *db.Queries, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, r.q.WithTx(tx), tx)
	}
	inTx := func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, r.q.WithTx(tx), tx) }
	if tenantID.IsZero() {
		return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, inTx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenantID.String(), inTx)
}

// Add satisfies [emailchange.Repository].
func (r *EmailChangeRequestRepository) Add(ctx context.Context, req *emailchange.Request) error {
	return r.runInTx(ctx, req.TenantID(), func(ctx context.Context, q *db.Queries, tx pgx.Tx) error {
		ids, err := pgconv.ParseUUIDs("email change request", []string{
			req.ID().String(), req.TenantID().String(), req.RequesterMembershipID().String(), req.PersonID().String(),
		})
		if err != nil {
			return err
		}
		err = q.InsertEmailChangeRequest(ctx, db.InsertEmailChangeRequestParams{
			ID: ids[0], TenantID: ids[1], CreatedByMembershipID: ids[2], PersonID: ids[3],
			CurrentEmail: req.CurrentEmail().String(), NewEmail: req.NewEmail().String(), Reason: req.Reason(),
			Approver: string(req.Approver()), CreatedAt: pgconv.PgRequiredTimestamp(req.CreatedAt()),
		})
		if isUniqueViolationOf(err, "uq_email_change_requests_pending") {
			return emailchange.ErrPendingExists
		}
		if err != nil {
			return fmt.Errorf("email change request repo: insert: %w", err)
		}
		return drainEmailChangeEvents(ctx, tx, req)
	})
}

// UpdateByID satisfies [emailchange.Repository].
func (r *EmailChangeRequestRepository) UpdateByID(ctx context.Context, tenantID tenant.ID, id emailchange.ID, fn func(*emailchange.Request) (bool, error)) error {
	return r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, tx pgx.Tx) error {
		rid, err := pgconv.ParseUUID("email change request id", id.String())
		if err != nil {
			return err
		}
		req, err := oneEmailChangeRequest(q.GetEmailChangeRequestByIDForUpdate(ctx, rid))
		if err != nil {
			return err
		}
		if !tenantID.IsZero() && req.TenantID() != tenantID {
			return emailchange.ErrNotFound
		}
		write, err := fn(req)
		if err != nil || !write {
			return err
		}
		if err := persistEmailChangeDecision(ctx, q, rid, req); err != nil {
			return err
		}
		return drainEmailChangeEvents(ctx, tx, req)
	})
}

// GetByID satisfies [emailchange.Repository].
func (r *EmailChangeRequestRepository) GetByID(ctx context.Context, tenantID tenant.ID, id emailchange.ID) (*emailchange.Request, error) {
	var out *emailchange.Request
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, _ pgx.Tx) error {
		rid, err := pgconv.ParseUUID("email change request id", id.String())
		if err != nil {
			return emailchange.ErrNotFound // a malformed id names no request
		}
		got, err := oneEmailChangeRequest(q.GetEmailChangeRequestByID(ctx, rid))
		if err != nil {
			return err
		}
		if !tenantID.IsZero() && got.TenantID() != tenantID {
			return emailchange.ErrNotFound
		}
		out = got
		return nil
	})
	return out, err
}

// GetPendingForPerson satisfies [emailchange.Repository].
func (r *EmailChangeRequestRepository) GetPendingForPerson(ctx context.Context, tenantID tenant.ID, personID person.ID) (*emailchange.Request, error) {
	var out *emailchange.Request
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, _ pgx.Tx) error {
		pid, err := pgconv.ParseUUID("person id", personID.String())
		if err != nil {
			return err
		}
		got, err := oneEmailChangeRequest(q.GetPendingEmailChangeRequestForPerson(ctx, pid))
		if err != nil {
			return err
		}
		if !tenantID.IsZero() && got.TenantID() != tenantID {
			return emailchange.ErrNotFound
		}
		out = got
		return nil
	})
	return out, err
}

// ListPending satisfies [emailchange.Repository].
func (r *EmailChangeRequestRepository) ListPending(ctx context.Context, tenantID tenant.ID, approver emailchange.Approver, pageSize int, cursor pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
	afterAt, afterID := afterCursor(cursor)
	limit := int32(pageSize + 1) //nolint:gosec // bounded by pagination.ClampPageSize (≤200)
	var rows []db.IdentityEmailChangeRequest
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, _ pgx.Tx) error {
		var err error
		if tenantID.IsZero() {
			var only *string // every approver's
			if approver != "" {
				only = new(string(approver))
			}
			rows, err = q.ListPendingEmailChangeRequestsAllPage(ctx, db.ListPendingEmailChangeRequestsAllPageParams{
				Approver: only, AfterAt: afterAt, AfterID: afterID, RowLimit: limit,
			})
		} else {
			var tid pgtype.UUID
			if tid, err = pgconv.ParseUUID("tenant id", tenantID.String()); err != nil {
				return err
			}
			rows, err = q.ListPendingEmailChangeRequestsInTenantPage(ctx, db.ListPendingEmailChangeRequestsInTenantPageParams{
				Approver: string(approver), TenantID: tid, AfterAt: afterAt, AfterID: afterID, RowLimit: limit,
			})
		}
		if err != nil {
			return fmt.Errorf("email change request repo: list pending: %w", err)
		}
		return nil
	})
	if err != nil {
		return pagination.Page[*emailchange.Request]{}, err
	}
	return emailChangePage(rows, pageSize, emailChangeBind(tenantID))
}

// ListByRequester satisfies [emailchange.Repository].
func (r *EmailChangeRequestRepository) ListByRequester(ctx context.Context, tenantID tenant.ID, requester membership.ID, pageSize int, cursor pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
	beforeAt, beforeID := cursorOrPermReqSentinel(cursor)
	var rows []db.IdentityEmailChangeRequest
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, q *db.Queries, _ pgx.Tx) error {
		ids, err := pgconv.ParseUUIDs("email change request list", []string{tenantID.String(), requester.String()})
		if err != nil {
			return err
		}
		rows, err = q.ListEmailChangeRequestsByRequesterPage(ctx, db.ListEmailChangeRequestsByRequesterPageParams{
			TenantID: ids[0], Requester: ids[1], BeforeAt: pgconv.PgRequiredTimestamp(beforeAt), BeforeID: pgconv.PgUUID(beforeID),
			RowLimit: int32(pageSize + 1), //nolint:gosec // bounded by pagination.ClampPageSize (≤200)
		})
		if err != nil {
			return fmt.Errorf("email change request repo: list by requester: %w", err)
		}
		return nil
	})
	if err != nil {
		return pagination.Page[*emailchange.Request]{}, err
	}
	return emailChangePage(rows, pageSize, pagination.BindTenant(pagination.ListIdentityMyEmailChangeRequests, tenantID))
}

// afterCursor is the keyset start of an oldest-first page: the cursor, or before every row.
func afterCursor(c pagination.Cursor) (pgtype.Timestamptz, pgtype.UUID) {
	id, err := uuid.Parse(c.ID)
	if c.ID == "" || err != nil {
		return pgconv.PgRequiredTimestamp(time.Unix(0, 0).UTC()), pgconv.PgUUID(uuid.Nil)
	}
	return pgconv.PgRequiredTimestamp(c.SortValue), pgconv.PgUUID(id)
}

func emailChangePage(rows []db.IdentityEmailChangeRequest, pageSize int, bind pagination.Binding) (pagination.Page[*emailchange.Request], error) {
	items := make([]*emailchange.Request, 0, len(rows))
	for _, row := range rows {
		req, err := rowToEmailChangeRequest(row)
		if err != nil {
			return pagination.Page[*emailchange.Request]{}, err
		}
		items = append(items, req)
	}
	return pagination.BuildPage(items, pageSize, bind, func(r *emailchange.Request) pagination.Cursor {
		return pagination.Cursor{SortValue: r.CreatedAt(), ID: r.ID().String()}
	})
}

func oneEmailChangeRequest(row db.IdentityEmailChangeRequest, err error) (*emailchange.Request, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, emailchange.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("email change request repo: get: %w", err)
	}
	return rowToEmailChangeRequest(row)
}

func persistEmailChangeDecision(ctx context.Context, q *db.Queries, id pgtype.UUID, req *emailchange.Request) error {
	by := req.DecidedBy()
	byMember, err := optionalUUID("decider membership", by.Membership.String())
	if err != nil {
		return err
	}
	byOperator, err := optionalUUID("decider person", by.Person.String())
	if err != nil {
		return err
	}
	err = q.UpdateEmailChangeRequestDecision(ctx, db.UpdateEmailChangeRequestDecisionParams{
		ID: id, State: string(req.State()), Approver: string(req.Approver()), DecidedByMembershipID: byMember, DecidedByOperatorID: byOperator,
		DecidedAt: pgconv.PgTimestamp(req.DecidedAt()), DecisionReason: pgconv.ZeroToNil(req.DecisionReason()),
		CancelCause: pgconv.ZeroToNil(string(req.CancelCause())), UpdatedAt: pgconv.PgRequiredTimestamp(req.UpdatedAt()),
	})
	if err != nil {
		return fmt.Errorf("email change request repo: update decision: %w", err)
	}
	return nil
}

// optionalUUID is NULL for the empty id.
func optionalUUID(what, s string) (pgtype.UUID, error) {
	if s == "" {
		return pgtype.UUID{}, nil
	}
	return pgconv.ParseUUID(what, s)
}

func drainEmailChangeEvents(ctx context.Context, tx pgx.Tx, req *emailchange.Request) error {
	evs := req.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	tid, err := uuid.Parse(req.TenantID().String())
	if err != nil {
		return fmt.Errorf("email change request repo: parse tenant id %q: %w", req.TenantID(), err)
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return fmt.Errorf("email change request repo: map events: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}

func rowToEmailChangeRequest(row db.IdentityEmailChangeRequest) (*emailchange.Request, error) {
	current, err := email.New(row.CurrentEmail)
	if err != nil {
		return nil, fmt.Errorf("email change request repo: stored current email: %w", err)
	}
	next, err := email.New(row.NewEmail)
	if err != nil {
		return nil, fmt.Errorf("email change request repo: stored new email: %w", err)
	}
	var by emailchange.Decider
	if u := pgconv.UUIDFromPg(row.DecidedByMembershipID); u != uuid.Nil {
		by.Membership = membership.ID(u.String())
	}
	if u := pgconv.UUIDFromPg(row.DecidedByOperatorID); u != uuid.Nil {
		by.Person = person.ID(u.String())
	}
	var reason, cause string
	if row.DecisionReason != nil {
		reason = *row.DecisionReason
	}
	if row.CancelCause != nil {
		cause = *row.CancelCause
	}
	return emailchange.UnmarshalFromDB(emailchange.Snapshot{
		ID:             emailchange.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:       tenant.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Requester:      membership.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()),
		PersonID:       person.ID(pgconv.UUIDFromPg(row.PersonID).String()),
		CurrentEmail:   current,
		NewEmail:       next,
		Reason:         row.Reason,
		Approver:       emailchange.Approver(row.Approver),
		State:          emailchange.State(row.State),
		DecidedBy:      by,
		DecidedAt:      pgconv.TimeFromPg(row.DecidedAt),
		DecisionReason: reason,
		CancelCause:    emailchange.CancelCause(cause),
		CreatedAt:      pgconv.TimeFromPg(row.CreatedAt),
		UpdatedAt:      pgconv.TimeFromPg(row.UpdatedAt),
	}), nil
}

// isUniqueViolationOf reports a 23505 on the named constraint.
func isUniqueViolationOf(err error, constraint string) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == pg.SQLStateUniqueViolation && pgErr.ConstraintName == constraint
}

var _ emailchange.Repository = (*EmailChangeRequestRepository)(nil)

// emailChangeBind binds the pending list's cursor: staff read every company's (no tenant), a company's approver reads their own.
func emailChangeBind(tenantID tenant.ID) pagination.Binding {
	if tenantID.IsZero() {
		return pagination.BindPlatform(pagination.ListIdentityStaffEmailChangeRequests)
	}
	return pagination.BindTenant(pagination.ListIdentityEmailChangeRequests, tenantID)
}
