package adapters

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
)

// ApprovalRepository is the pgx/sqlc-backed [approval.Repository]. Reads and writes join the
// transaction on ctx when there is one (pg.TxFromContext / JoinTxPgxTenant), else open their own
// tenant transaction.
type ApprovalRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewApprovalRepository wires the repository.
func NewApprovalRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ApprovalRepository {
	return &ApprovalRepository{tx: tx, q: db.New(pool)}
}

var _ approval.Repository = (*ApprovalRepository)(nil)

func (r *ApprovalRepository) run(ctx context.Context, tid tenancy.ID, fn func(ctx context.Context, q *db.Queries, tx pgx.Tx) error) error {
	return r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, r.q.WithTx(tx), tx)
	})
}

// Add inserts a request; the pending partial uniques map to [approval.ErrAlreadyPending]. It joins
// the transaction on ctx when there is one.
func (r *ApprovalRepository) Add(ctx context.Context, a *approval.Request) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, a)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(a.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, a)
	})
}

func (r *ApprovalRepository) addOnTx(ctx context.Context, tx pgx.Tx, a *approval.Request) error {
	params, err := insertApprovalParams(a)
	if err != nil {
		return err
	}
	if err := r.q.WithTx(tx).InsertApprovalRequest(ctx, params); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" &&
			(pgErr.ConstraintName == "uq_orders_approval_requests_pending_quotation" || pgErr.ConstraintName == "uq_orders_approval_requests_pending_invoice") {
			return approval.ErrAlreadyPending
		}
		return fmt.Errorf("orders repo: insert approval request: %w", err)
	}
	return drainApprovalEvents(ctx, tx, a)
}

// GetByID returns the request or [approval.ErrNotFound].
func (r *ApprovalRepository) GetByID(ctx context.Context, tid tenancy.ID, id approval.ID) (*approval.Request, error) {
	tp, ip, err := tenantAndID(tid, id.String())
	if err != nil {
		return nil, err
	}
	var out *approval.Request
	err = r.run(ctx, tid, func(ctx context.Context, q *db.Queries, _ pgx.Tx) error {
		row, gerr := q.GetApprovalRequest(ctx, db.GetApprovalRequestParams{TenantID: tp, ID: ip})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return approval.ErrNotFound
		}
		if gerr != nil {
			return fmt.Errorf("orders repo: get approval request: %w", gerr)
		}
		out = approvalFromRow(row)
		return nil
	})
	return out, err
}

// UpdateByID locks the row, runs mutator and persists the decision columns and the events. It
// joins the transaction on ctx when there is one.
func (r *ApprovalRepository) UpdateByID(ctx context.Context, tid tenancy.ID, id approval.ID, mutator func(*approval.Request) (bool, error)) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, tid, id, mutator)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, tid, id, mutator)
	})
}

func (r *ApprovalRepository) updateOnTx(ctx context.Context, tx pgx.Tx, tid tenancy.ID, id approval.ID, mutator func(*approval.Request) (bool, error)) error {
	tp, ip, err := tenantAndID(tid, id.String())
	if err != nil {
		return err
	}
	q := r.q.WithTx(tx)
	row, gerr := q.GetApprovalRequestForUpdate(ctx, db.GetApprovalRequestForUpdateParams{TenantID: tp, ID: ip})
	if errors.Is(gerr, pgx.ErrNoRows) {
		return approval.ErrNotFound
	}
	if gerr != nil {
		return fmt.Errorf("orders repo: lock approval request: %w", gerr)
	}
	agg := approvalFromRow(row)
	persist, merr := mutator(agg)
	if merr != nil {
		return merr
	}
	if !persist {
		_ = agg.PullEvents()
		return nil
	}
	if err := q.UpdateApprovalRequest(ctx, db.UpdateApprovalRequestParams{
		State:                 string(agg.State()),
		DecidedByMembershipID: pgUUIDFromMembershipPtr(agg.DecidedBy()),
		DecidedAt:             pgconv.PgTimestampPtr(agg.DecidedAt()),
		DecisionReason:        agg.DecisionReason(),
		WriteOffID:            pgUUIDFromStringOrNull(agg.WriteOffID()),
		TenantID:              tp, ID: ip,
	}); err != nil {
		return fmt.Errorf("orders repo: update approval request: %w", err)
	}
	return drainApprovalEvents(ctx, tx, agg)
}

// ListOpenByQuotation satisfies [approval.Repository].
func (r *ApprovalRepository) ListOpenByQuotation(ctx context.Context, tid tenancy.ID, quotationID string) ([]approval.ID, error) {
	tp, qp, err := tenantAndID(tid, quotationID)
	if err != nil {
		return nil, err
	}
	var out []approval.ID
	err = r.run(ctx, tid, func(ctx context.Context, q *db.Queries, _ pgx.Tx) error {
		ids, qerr := q.OpenApprovalRequestsForQuotation(ctx, db.OpenApprovalRequestsForQuotationParams{TenantID: tp, QuotationID: qp})
		if qerr != nil {
			return fmt.Errorf("orders repo: open approval requests: %w", qerr)
		}
		for _, id := range ids {
			out = append(out, approval.ID(stringFromPgUUID(id)))
		}
		return nil
	})
	return out, err
}

// ExistsApprovedForRevision satisfies [approval.Repository].
func (r *ApprovalRepository) ExistsApprovedForRevision(ctx context.Context, tid tenancy.ID, quotationID string, revision int64) (bool, error) {
	tp, qp, err := tenantAndID(tid, quotationID)
	if err != nil {
		return false, err
	}
	var ok bool
	err = r.run(ctx, tid, func(ctx context.Context, q *db.Queries, _ pgx.Tx) error {
		var qerr error
		ok, qerr = q.ApprovedRequestForRevision(ctx, db.ApprovedRequestForRevisionParams{TenantID: tp, QuotationID: qp, RevisionNumber: &revision})
		if qerr != nil {
			return fmt.Errorf("orders repo: approved request for revision: %w", qerr)
		}
		return nil
	})
	return ok, err
}

// GetLatestForRevision satisfies [approval.Repository].
func (r *ApprovalRepository) GetLatestForRevision(ctx context.Context, tid tenancy.ID, quotationID string, revision int64) (*approval.Request, error) {
	tp, qp, err := tenantAndID(tid, quotationID)
	if err != nil {
		return nil, err
	}
	var out *approval.Request
	err = r.run(ctx, tid, func(ctx context.Context, q *db.Queries, _ pgx.Tx) error {
		rows, qerr := q.LatestRequestForRevision(ctx, db.LatestRequestForRevisionParams{TenantID: tp, QuotationID: qp, RevisionNumber: &revision})
		if qerr != nil {
			return fmt.Errorf("orders repo: latest request for revision: %w", qerr)
		}
		if len(rows) > 0 {
			out = approvalFromRow(rows[0])
		}
		return nil
	})
	return out, err
}

// ListByFilter satisfies [approval.Repository]: one keyset page, in the filter's order.
func (r *ApprovalRepository) ListByFilter(ctx context.Context, tid tenancy.ID, f approval.ListFilter) ([]*approval.Request, error) {
	tp, err := pgconv.ParseUUID("tenant id", tid.String())
	if err != nil {
		return nil, err
	}
	caller, err := pgconv.ParseUUID("caller", f.Caller.String())
	if err != nil {
		return nil, err
	}
	cursorAt, cursorID := pagination.FirstPageSortValue(), uuid.Max
	if f.Ascending {
		cursorAt, cursorID = time.Time{}, uuid.Nil
	}
	if f.CursorID != "" {
		if cursorID, err = uuid.Parse(f.CursorID.String()); err != nil {
			return nil, fmt.Errorf("orders repo: parse cursor id: %w", err)
		}
		cursorAt = f.CursorCreatedAt
	}
	limit := int32(min(max(f.Limit, 1), math.MaxInt32)) //nolint:gosec // bounded above
	var rows []db.OrdersApprovalRequest
	err = r.run(ctx, tid, func(ctx context.Context, q *db.Queries, _ pgx.Tx) error {
		var qerr error
		if f.Mine {
			mine := db.ListMyApprovalRequestsParams{
				TenantID: tp, Requester: caller, Kind: string(f.Kind),
				CursorCreatedAt: pgconv.PgRequiredTimestamp(cursorAt), CursorID: pgconv.PgUUID(cursorID), Limit: limit,
			}
			if f.Ascending {
				rows, qerr = q.ListMyApprovalRequestsAsc(ctx, db.ListMyApprovalRequestsAscParams(mine))
			} else {
				rows, qerr = q.ListMyApprovalRequests(ctx, mine)
			}
		} else {
			requesters := make([]pgtype.UUID, 0, len(f.Requesters))
			for _, m := range f.Requesters {
				p, perr := pgconv.ParseUUID("requester", m.String())
				if perr != nil {
					return perr
				}
				requesters = append(requesters, p)
			}
			var maxValue int64
			if f.MaxValue != nil {
				maxValue = *f.MaxValue
			}
			callerRank := int32(min(f.CallerRank, math.MaxInt32)) //nolint:gosec // bounded
			if f.OldestFirst {
				rows, qerr = q.OldestDecidableApprovalRequests(ctx, db.OldestDecidableApprovalRequestsParams{
					TenantID: tp, Kind: string(f.Kind), Caller: caller, CallerRank: callerRank,
					Bounded: f.Requesters != nil, Requesters: requesters,
					HasMax: f.MaxValue != nil, MaxValue: maxValue, Limit: limit,
				})
			} else {
				box := db.ListDecidableApprovalRequestsParams{
					TenantID: tp, Kind: string(f.Kind), Caller: caller, CallerRank: callerRank,
					Bounded: f.Requesters != nil, Requesters: requesters,
					HasMax: f.MaxValue != nil, MaxValue: maxValue,
					CursorCreatedAt: pgconv.PgRequiredTimestamp(cursorAt), CursorID: pgconv.PgUUID(cursorID), Limit: limit,
				}
				if f.Ascending {
					rows, qerr = q.ListDecidableApprovalRequestsAsc(ctx, db.ListDecidableApprovalRequestsAscParams(box))
				} else {
					rows, qerr = q.ListDecidableApprovalRequests(ctx, box)
				}
			}
		}
		if qerr != nil {
			return fmt.Errorf("orders repo: list approval requests: %w", qerr)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]*approval.Request, 0, len(rows))
	for _, row := range rows {
		out = append(out, approvalFromRow(row))
	}
	return out, nil
}

func tenantAndID(tid tenancy.ID, id string) (pgtype.UUID, pgtype.UUID, error) {
	tp, err := pgconv.ParseUUID("tenant id", tid.String())
	if err != nil {
		return pgtype.UUID{}, pgtype.UUID{}, err
	}
	ip, err := pgconv.ParseUUID("id", id)
	if err != nil {
		return pgtype.UUID{}, pgtype.UUID{}, err
	}
	return tp, ip, nil
}

func insertApprovalParams(a *approval.Request) (db.InsertApprovalRequestParams, error) {
	tp, ip, err := tenantAndID(a.TenantID(), a.ID().String())
	if err != nil {
		return db.InsertApprovalRequestParams{}, err
	}
	req, err := pgconv.ParseUUID("requester", a.Requester().String())
	if err != nil {
		return db.InsertApprovalRequestParams{}, err
	}
	s := a.Subject()
	var rev *int64
	if s.RevisionNumber > 0 {
		n := s.RevisionNumber
		rev = &n
	}
	return db.InsertApprovalRequestParams{
		ID: ip, TenantID: tp, Kind: string(a.Kind()),
		QuotationID: pgUUIDFromStringOrNull(s.QuotationID), RevisionNumber: rev,
		OrderID: pgUUIDFromStringOrNull(s.OrderID), InvoiceID: pgUUIDFromStringOrNull(s.InvoiceID),
		RequestedValue: a.RequestedValue(), LimitAtRequest: a.LimitAtRequest(),
		CreatedByMembershipID: req, RequesterRank: int32(min(a.RequesterRank(), math.MaxInt32)), //nolint:gosec // bounded
		Reason: a.Reason(), State: string(a.State()),
		DecidedByMembershipID: pgUUIDFromMembershipPtr(a.DecidedBy()), DecidedAt: pgconv.PgTimestampPtr(a.DecidedAt()),
		DecisionReason: a.DecisionReason(), WriteOffID: pgUUIDFromStringOrNull(a.WriteOffID()),
		CreatedAt:  pgconv.PgRequiredTimestamp(a.CreatedAt()),
		SubjectRef: s.Ref, CustomerLeadID: pgUUIDFromStringOrNull(s.CustomerLeadID),
	}, nil
}

func approvalFromRow(row db.OrdersApprovalRequest) *approval.Request {
	var rev int64
	if row.RevisionNumber != nil {
		rev = *row.RevisionNumber
	}
	return approval.UnmarshalFromDB(approval.Snapshot{
		ID: approval.ID(stringFromPgUUID(row.ID)), TenantID: tenancy.ID(stringFromPgUUID(row.TenantID)),
		Kind: approval.Kind(row.Kind),
		Subject: approval.Subject{
			QuotationID: stringFromPgUUID(row.QuotationID), RevisionNumber: rev,
			OrderID: stringFromPgUUID(row.OrderID), InvoiceID: stringFromPgUUID(row.InvoiceID),
			Ref: row.SubjectRef, CustomerLeadID: stringFromPgUUID(row.CustomerLeadID),
		},
		RequestedValue: row.RequestedValue, LimitAtRequest: row.LimitAtRequest,
		Requester: memberid.ID(stringFromPgUUID(row.CreatedByMembershipID)), RequesterRank: int(row.RequesterRank),
		Reason: row.Reason, State: approval.State(row.State),
		DecidedBy: membershipPtrFromPg(row.DecidedByMembershipID), DecidedAt: pgconv.TimePtrFromPg(row.DecidedAt),
		DecisionReason: row.DecisionReason, WriteOffID: stringFromPgUUID(row.WriteOffID),
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), Version: row.Version,
	})
}

func drainApprovalEvents(ctx context.Context, tx pgx.Tx, a *approval.Request) error {
	evs := a.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	tid, err := uuid.Parse(a.TenantID().String())
	if err != nil {
		return fmt.Errorf("orders repo: parse tenant id: %w", err)
	}
	return drainEventsToOutbox(ctx, tx, tid, asAny)
}
