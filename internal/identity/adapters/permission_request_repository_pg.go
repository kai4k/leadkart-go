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

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
)

//go:generate go run ./permreqsqlgen/gen

// PermissionRequestRepository is the pgx/sqlc-backed [permissionrequest.Repository].
// Tenant-scoped: all reads and writes run under [pg.TxScopeTenant].
// Joins an ambient UoW tx when present (ADR 0047).
type PermissionRequestRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewPermissionRequestRepository wires the repository.
func NewPermissionRequestRepository(pool *pgxpool.Pool, tx *pg.Transactor) *PermissionRequestRepository {
	return &PermissionRequestRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [permissionrequest.Repository]. Translates SQLSTATE 23505
// on uq_permission_requests_pending to [permissionrequest.ErrPendingRequestExists].
// GUC bound from req.TenantID() (ADR 0062).
func (r *PermissionRequestRepository) Add(ctx context.Context, req *permissionrequest.Request) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, req)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(req.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, req)
	})
}

func (r *PermissionRequestRepository) addOnTx(
	ctx context.Context,
	tx pgx.Tx,
	req *permissionrequest.Request,
) error {
	q := r.q.WithTx(tx)
	if err := insertPermissionRequestRow(ctx, q, req); err != nil {
		return err
	}
	return drainPermissionRequestEvents(ctx, tx, req)
}

// runInTxTenant joins an ambient UoW tx when present, else opens a tenant tx
// (ADR 0067 UoW-join contract), so approval reads see the held tenant lock.
func (r *PermissionRequestRepository) runInTxTenant(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), fn)
}

// GetByID satisfies [permissionrequest.Repository]. GUC bound from the
// explicit tenantID parameter (ADR 0062); joins an ambient UoW transaction.
func (r *PermissionRequestRepository) GetByID(
	ctx context.Context,
	tenantID tenancy.ID,
	id permissionrequest.ID,
) (*permissionrequest.Request, error) {
	var out *permissionrequest.Request
	err := r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		got, err := loadPermissionRequest(ctx, q, id)
		if err != nil {
			return err
		}
		out = got
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateByID satisfies [permissionrequest.Repository]. TDL UpdateFn
// pattern: load → updateFn → persist → drain events. GUC bound from
// tenantID (ADR 0062). Approve/Deny/Cancel all route here.
func (r *PermissionRequestRepository) UpdateByID(
	ctx context.Context,
	tenantID tenancy.ID,
	id permissionrequest.ID,
	updateFn func(*permissionrequest.Request) (bool, error),
) error {
	// Join an ambient UoW tx when present (e.g. Approve writes both the
	// request decision and the membership grant in the same commit).
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, id, updateFn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, id, updateFn)
	})
}

func (r *PermissionRequestRepository) updateOnTx(
	ctx context.Context,
	tx pgx.Tx,
	id permissionrequest.ID,
	updateFn func(*permissionrequest.Request) (bool, error),
) error {
	q := r.q.WithTx(tx)
	req, err := loadPermissionRequestForUpdate(ctx, q, id)
	if err != nil {
		return err
	}
	shouldPersist, err := updateFn(req)
	if err != nil {
		return err
	}
	if !shouldPersist {
		return nil
	}
	if err := persistPermissionRequestDecision(ctx, q, req); err != nil {
		return err
	}
	return drainPermissionRequestEvents(ctx, tx, req)
}

// GetPendingForMembership satisfies [permissionrequest.Repository]. GUC
// bound from the explicit tenantID parameter (ADR 0062).
func (r *PermissionRequestRepository) GetPendingForMembership(
	ctx context.Context,
	tenantID tenancy.ID,
	m memberid.ID,
) ([]*permissionrequest.Request, error) {
	mid, err := uuid.Parse(m.String())
	if err != nil {
		return nil, fmt.Errorf("permreq repo: parse membership id %q: %w", m, err)
	}
	var out []*permissionrequest.Request
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListPendingPermissionRequestsForMembership(ctx, pgconv.PgUUID(mid))
		if err != nil {
			return fmt.Errorf("permreq repo: list pending for membership: %w", err)
		}
		out = make([]*permissionrequest.Request, 0, len(rows))
		for _, row := range rows {
			got, perr := rowToPermissionRequest(row)
			if perr != nil {
				return perr
			}
			out = append(out, got)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListPendingInTenant satisfies [permissionrequest.Repository]: a scan-budgeted walk of the tenant's pending index
// in either direction, the filters as residuals, then the walked rows by id. A walk that stops at its budget
// before the page fills answers the short page with a cursor at the last row it looked at.
func (r *PermissionRequestRepository) ListPendingInTenant(
	ctx context.Context,
	tenantID tenancy.ID,
	filter permissionrequest.QueueFilter,
	pageSize int,
	cursor pagination.Cursor,
) (pagination.Page[*permissionrequest.Request], error) {
	none := pagination.Page[*permissionrequest.Request]{}
	if pageSize <= 0 {
		pageSize = pagination.DefaultPageSize
	}
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return none, fmt.Errorf("permreq repo: parse tenant id %q: %w", tenantID, err)
	}
	// A first page starts at the date bound it walks away from: two bounds on one column leave a generic plan reading
	// from the cursor's and testing the other on every row.
	at, afterID := pagination.FirstPageTime(filter.NewestFirst), uuid.Nil
	if filter.NewestFirst {
		afterID = uuid.Max
		if filter.CreatedBefore != nil {
			at, afterID = *filter.CreatedBefore, uuid.Nil
		}
	} else if filter.CreatedFrom != nil {
		at = *filter.CreatedFrom
	}
	if cursor.ID != "" {
		if afterID, err = uuid.Parse(cursor.ID); err != nil {
			return none, fmt.Errorf("permreq repo: %w", pagination.ErrInvalidCursor)
		}
		at = cursor.SortValue
	}
	requesters, err := membershipUUIDs(filter.Requesters)
	if err != nil {
		return none, err
	}
	limit := pageSize + 1
	arg := db.WalkPendingPermissionRequestsAscParams{
		WalkTenant: pgconv.PgUUID(tid), CursorAt: pgconv.PgRequiredTimestamp(at), CursorID: pgconv.PgUUID(afterID),
		CreatedFrom: pgconv.PgTimestampPtr(filter.CreatedFrom), CreatedBefore: pgconv.PgTimestampPtr(filter.CreatedBefore),
		RequesterIds: requesters, Narrowed: !filter.ReportsTo.IsZero(),
		HasResidual: len(requesters) > 0 || !filter.ReportsTo.IsZero(),
		ScanBudget:  int32(pagination.ScanBudget), PageSize: int32(limit), //nolint:gosec // bounded by pagination.ClampPageSize (≤200)
	}

	var items []*permissionrequest.Request
	var resume *pagination.Cursor
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		if arg.Narrowed {
			manager, perr := uuid.Parse(filter.ReportsTo.String())
			if perr != nil {
				return fmt.Errorf("permreq repo: parse manager id %q: %w", filter.ReportsTo, perr)
			}
			under, qerr := q.ListPermissionRequestUnder(ctx, pgconv.PgUUID(manager))
			if qerr != nil {
				return fmt.Errorf("permreq repo: list reports: %w", qerr)
			}
			if len(under) == 0 {
				return nil // nobody is under this manager, so no request can match
			}
			arg.UnderIds = under
		}
		keys, stop, qerr := walkPending(ctx, q, arg, filter.NewestFirst, limit)
		if qerr != nil {
			return fmt.Errorf("permreq repo: walk pending: %w", qerr)
		}
		if stop != nil {
			resume = &pagination.Cursor{Key: filter.Sort(), SortValue: stop.at, ID: stop.id.String()}
		}
		items, qerr = pendingByKeys(ctx, q, arg.WalkTenant, keys)
		return qerr
	})
	if err != nil {
		return none, err
	}
	return pagination.BuildWalkPage(items, pageSize, resume, pagination.BindTenant(pagination.ListIdentityPermissionRequests, tenantID),
		func(req *permissionrequest.Request) pagination.Cursor {
			return pagination.Cursor{Key: filter.Sort(), SortValue: req.CreatedAt(), ID: req.ID().String()}
		})
}

// pendingWalkKey is a position in the pending index.
type pendingWalkKey struct {
	at time.Time
	id uuid.UUID
}

// walkPending runs the walk of one direction and resolves it: the matching keys in order and where it stopped early.
func walkPending(ctx context.Context, q *db.Queries, a db.WalkPendingPermissionRequestsAscParams, desc bool, limit int) ([]pendingWalkKey, *pendingWalkKey, error) {
	var rows []db.WalkPendingPermissionRequestsAscRow
	var err error
	if desc {
		var got []db.WalkPendingPermissionRequestsDescRow
		got, err = q.WalkPendingPermissionRequestsDesc(ctx, db.WalkPendingPermissionRequestsDescParams(a))
		for _, x := range got {
			rows = append(rows, db.WalkPendingPermissionRequestsAscRow(x))
		}
	} else {
		rows, err = q.WalkPendingPermissionRequestsAsc(ctx, a)
	}
	if err != nil {
		return nil, nil, err
	}
	walk := make([]pagination.WalkRow[pendingWalkKey], len(rows))
	for i, x := range rows {
		walk[i] = pagination.WalkRow[pendingWalkKey]{
			Key:     pendingWalkKey{at: pgconv.TimeFromPg(x.CreatedAt), id: pgconv.UUIDFromPg(x.ID)},
			Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N,
		}
	}
	keys, stop := pagination.ResolveWalk(walk, limit, pagination.ScanBudget)
	return keys, stop, nil
}

// pendingByKeys reads the walked requests, in the walk's order.
func pendingByKeys(ctx context.Context, q *db.Queries, tenantID pgtype.UUID, keys []pendingWalkKey) ([]*permissionrequest.Request, error) {
	out := make([]*permissionrequest.Request, 0, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	ids := make([]pgtype.UUID, len(keys))
	for i, k := range keys {
		ids[i] = pgconv.PgUUID(k.id)
	}
	rows, err := q.ListPendingPermissionRequestsByIDs(ctx, db.ListPendingPermissionRequestsByIDsParams{TenantID: tenantID, Ids: ids})
	if err != nil {
		return nil, fmt.Errorf("permreq repo: read walked requests: %w", err)
	}
	byID := make(map[uuid.UUID]db.IdentityPermissionRequest, len(rows))
	for _, row := range rows {
		byID[pgconv.UUIDFromPg(row.ID)] = db.IdentityPermissionRequest(row)
	}
	for _, k := range keys {
		row, ok := byID[k.id]
		if !ok {
			continue // decided between the walk and this read
		}
		req, err := rowToPermissionRequest(row)
		if err != nil {
			return nil, err
		}
		out = append(out, req)
	}
	return out, nil
}

func membershipUUIDs(members []memberid.ID) ([]pgtype.UUID, error) {
	out := make([]pgtype.UUID, len(members))
	for i, m := range members {
		u, err := uuid.Parse(m.String())
		if err != nil {
			return nil, fmt.Errorf("permreq repo: parse member id %q: %w", m, err)
		}
		out[i] = pgconv.PgUUID(u)
	}
	return out, nil
}

// ListOldestPending satisfies [permissionrequest.Repository]: ONE statement reads the set filter
// keeps, cut at window, and answers its size with its oldest rows (reviews FG-I1, FA-I4), so the
// count and the rows are one set. GUC bound from tenantID.
func (r *PermissionRequestRepository) ListOldestPending(ctx context.Context, tenantID tenancy.ID, filter permissionrequest.PendingFilter, rows, window int) (permissionrequest.OldestPending, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return permissionrequest.OldestPending{}, fmt.Errorf("permreq repo: parse tenant id %q: %w", tenantID, err)
	}
	manager, err := optionalMembership(filter.ReportsTo, "manager")
	if err != nil {
		return permissionrequest.OldestPending{}, err
	}
	skip, err := optionalMembership(filter.Excluding, "excluded")
	if err != nil {
		return permissionrequest.OldestPending{}, err
	}
	var floor *int32 // NULL: rank does not bind the caller
	if filter.RankBound {
		f := int32(filter.RankFloor) //nolint:gosec // a rank, 0..99
		floor = &f
	}
	var limit *int32 // NULL: count them all
	if window > 0 {
		w := int32(window) //nolint:gosec // the caller's window (101)
		limit = &w
	}
	var got []db.ListOldestDecidablePermissionRequestsInTenantRow
	err = r.runInTxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		res, qerr := r.q.WithTx(tx).ListOldestDecidablePermissionRequestsInTenant(ctx, db.ListOldestDecidablePermissionRequestsInTenantParams{
			TenantID: pgconv.PgUUID(tid), ReportsTo: manager, Excluding: skip, RankFloor: floor,
			WindowSize: limit,
			// At least one row, so the window count arrives even when no row is wanted.
			RowLimit: int32(max(rows, 1)), //nolint:gosec // the widget's rows (5)
		})
		if qerr != nil {
			return fmt.Errorf("permreq repo: list oldest decidable: %w", qerr)
		}
		got = res
		return nil
	})
	if err != nil {
		return permissionrequest.OldestPending{}, err
	}
	var out permissionrequest.OldestPending
	for i, row := range got {
		out.Waiting = int(row.Waiting)
		if i >= rows {
			break
		}
		req, perr := rowToPermissionRequest(db.IdentityPermissionRequest{
			ID: row.ID, TenantID: row.TenantID, RequesterMembershipID: row.RequesterMembershipID,
			PermissionConstant: row.PermissionConstant, DurationDays: row.DurationDays, Reason: row.Reason,
			State: row.State, ApproverMembershipID: row.ApproverMembershipID, DecidedAt: row.DecidedAt,
			DecisionReason: row.DecisionReason, GrantedOverrideID: row.GrantedOverrideID,
			ExpiresAt: row.ExpiresAt, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		})
		if perr != nil {
			return permissionrequest.OldestPending{}, perr
		}
		out.Requests = append(out.Requests, req)
	}
	return out, nil
}

// optionalMembership is a nullable membership parameter: NULL for the zero id.
func optionalMembership(id memberid.ID, what string) (pgtype.UUID, error) {
	if id.IsZero() {
		return pgtype.UUID{}, nil
	}
	u, err := uuid.Parse(id.String())
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("permreq repo: parse %s id %q: %w", what, id, err)
	}
	return pgconv.PgUUID(u), nil
}

// requesterHistorySort is the one order of the requester's history; its cursors are bound to it.
const requesterHistorySort = "created:desc"

// ListByRequester satisfies [permissionrequest.Repository]. Returns
// keyset-paginated request history (all states). GUC bound from tenantID
// (ADR 0062).
func (r *PermissionRequestRepository) ListByRequester(
	ctx context.Context,
	tenantID tenancy.ID,
	requester memberid.ID,
	pageSize int,
	cursor pagination.Cursor,
) (pagination.Page[*permissionrequest.Request], error) {
	requesterUUID, err := uuid.Parse(requester.String())
	if err != nil {
		return pagination.Page[*permissionrequest.Request]{},
			fmt.Errorf("permreq repo: parse requester id %q: %w", requester, err)
	}
	beforeAt, beforeID := cursorOrPermReqSentinel(cursor)
	limit := pageSize + 1
	var rows []db.IdentityPermissionRequest
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		got, qerr := q.ListPermissionRequestsByRequesterPage(ctx, db.ListPermissionRequestsByRequesterPageParams{
			RequesterMembershipID: pgconv.PgUUID(requesterUUID),
			Column2:               pgconv.PgRequiredTimestamp(beforeAt),
			Column3:               pgconv.PgUUID(beforeID),
			Limit:                 int32(limit), //nolint:gosec // bounded by pagination.ClampPageSize (≤200)
		})
		if qerr != nil {
			return fmt.Errorf("permreq repo: list by requester: %w", qerr)
		}
		rows = got
		return nil
	})
	if err != nil {
		return pagination.Page[*permissionrequest.Request]{}, err
	}
	items := make([]*permissionrequest.Request, 0, len(rows))
	for _, row := range rows {
		got, perr := rowToPermissionRequest(row)
		if perr != nil {
			return pagination.Page[*permissionrequest.Request]{}, perr
		}
		items = append(items, got)
	}
	return pagination.BuildPage(items, pageSize, pagination.BindTenant(pagination.ListIdentityMyPermissionRequests, tenantID), func(req *permissionrequest.Request) pagination.Cursor {
		return pagination.Cursor{Key: requesterHistorySort, SortValue: req.CreatedAt(), ID: req.ID().String()}
	})
}

// ----- Helpers --------------------------------------------------------------

func loadPermissionRequest(
	ctx context.Context,
	q *db.Queries,
	id permissionrequest.ID,
) (*permissionrequest.Request, error) {
	return loadPermissionRequestWith(ctx, q, id, false)
}

// loadPermissionRequestForUpdate reads the request under its row lock (writers:
// UpdateByID), so approve, deny and cancel of one request cannot interleave.
func loadPermissionRequestForUpdate(
	ctx context.Context,
	q *db.Queries,
	id permissionrequest.ID,
) (*permissionrequest.Request, error) {
	return loadPermissionRequestWith(ctx, q, id, true)
}

// loadPermissionRequestWith is the one load body; forUpdate picks the locking query.
func loadPermissionRequestWith(
	ctx context.Context,
	q *db.Queries,
	id permissionrequest.ID,
	forUpdate bool,
) (*permissionrequest.Request, error) {
	rid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, fmt.Errorf("permreq repo: parse id %q: %w", id, err)
	}
	var row db.IdentityPermissionRequest
	if forUpdate {
		row, err = q.GetPermissionRequestByIDForUpdate(ctx, pgconv.PgUUID(rid))
	} else {
		row, err = q.GetPermissionRequestByID(ctx, pgconv.PgUUID(rid))
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, permissionrequest.ErrNotFound
		}
		return nil, fmt.Errorf("permreq repo: get by id: %w", err)
	}
	return rowToPermissionRequest(row)
}

func insertPermissionRequestRow(
	ctx context.Context,
	q *db.Queries,
	req *permissionrequest.Request,
) error {
	rid, err := uuid.Parse(req.ID().String())
	if err != nil {
		return fmt.Errorf("permreq repo: parse id %q: %w", req.ID(), err)
	}
	tid, err := uuid.Parse(req.TenantID().String())
	if err != nil {
		return fmt.Errorf("permreq repo: parse tenant id %q: %w", req.TenantID(), err)
	}
	mid, err := uuid.Parse(req.RequesterMembershipID().String())
	if err != nil {
		return fmt.Errorf("permreq repo: parse requester id %q: %w", req.RequesterMembershipID(), err)
	}
	err = q.InsertPermissionRequest(ctx, db.InsertPermissionRequestParams{
		ID:                    pgconv.PgUUID(rid),
		TenantID:              pgconv.PgUUID(tid),
		RequesterMembershipID: pgconv.PgUUID(mid),
		PermissionConstant:    req.Permission().Name(),
		DurationDays:          int32(req.DurationDays()), //nolint:gosec // bounded [1,90] by aggregate
		Reason:                req.Reason(),
		CreatedAt:             pgconv.PgRequiredTimestamp(req.CreatedAt()),
	})
	if err != nil {
		if isPendingRequestUniqueViolation(err) {
			return permissionrequest.ErrPendingRequestExists
		}
		return fmt.Errorf("permreq repo: insert: %w", err)
	}
	return nil
}

func persistPermissionRequestDecision(
	ctx context.Context,
	q *db.Queries,
	req *permissionrequest.Request,
) error {
	rid, err := uuid.Parse(req.ID().String())
	if err != nil {
		return fmt.Errorf("permreq repo: parse id %q: %w", req.ID(), err)
	}
	approverPg := pgtype.UUID{}
	if id := req.ApproverMembershipID(); !id.IsZero() {
		auid, perr := uuid.Parse(id.String())
		if perr != nil {
			return fmt.Errorf("permreq repo: parse approver id %q: %w", id, perr)
		}
		approverPg = pgconv.PgUUID(auid)
	}
	decisionReason := pgconv.ZeroToNil(req.DecisionReason())
	grantedPg := pgconv.PgUUIDOrNull(req.GrantedOverrideID())
	err = q.UpdatePermissionRequestDecision(ctx, db.UpdatePermissionRequestDecisionParams{
		ID:                   pgconv.PgUUID(rid),
		State:                string(req.State()),
		ApproverMembershipID: approverPg,
		DecidedAt:            pgconv.PgTimestamp(req.DecidedAt()),
		DecisionReason:       decisionReason,
		GrantedOverrideID:    grantedPg,
		ExpiresAt:            pgconv.PgTimestamp(req.ExpiresAt()),
		UpdatedAt:            pgconv.PgRequiredTimestamp(req.UpdatedAt()),
	})
	if err != nil {
		return fmt.Errorf("permreq repo: update decision: %w", err)
	}
	return nil
}

func drainPermissionRequestEvents(ctx context.Context, tx pgx.Tx, req *permissionrequest.Request) error {
	evs := req.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	tid, err := uuid.Parse(req.TenantID().String())
	if err != nil {
		return fmt.Errorf("permreq repo: parse tenant id %q: %w", req.TenantID(), err)
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return fmt.Errorf("permreq repo: map events: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}

func rowToPermissionRequest(row db.IdentityPermissionRequest) (*permissionrequest.Request, error) {
	perm, err := permission.TryFromConstant(row.PermissionConstant)
	if err != nil {
		return nil, fmt.Errorf("permreq repo: unknown permission %q in row: %w",
			row.PermissionConstant, err)
	}
	approverID := memberid.ID("")
	if a := pgconv.UUIDFromPg(row.ApproverMembershipID); a != uuid.Nil {
		approverID = memberid.ID(a.String())
	}
	decisionReason := ""
	if row.DecisionReason != nil {
		decisionReason = *row.DecisionReason
	}
	return permissionrequest.UnmarshalFromDB(permissionrequest.Snapshot{
		ID:                    permissionrequest.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:              tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		RequesterMembershipID: memberid.ID(pgconv.UUIDFromPg(row.RequesterMembershipID).String()),
		Permission:            perm,
		DurationDays:          int(row.DurationDays),
		Reason:                row.Reason,
		State:                 permissionrequest.State(row.State),
		ApproverMembershipID:  approverID,
		DecidedAt:             pgconv.TimeFromPg(row.DecidedAt),
		DecisionReason:        decisionReason,
		GrantedOverrideID:     pgconv.UUIDFromPg(row.GrantedOverrideID),
		ExpiresAt:             pgconv.TimeFromPg(row.ExpiresAt),
		CreatedAt:             pgconv.TimeFromPg(row.CreatedAt),
		UpdatedAt:             pgconv.TimeFromPg(row.UpdatedAt),
	}), nil
}

// constraintPermissionRequestsPending names the partial unique index
// (migration 20260523000003) enforcing at-most-one-pending per
// (requester_membership_id, permission_constant).
const constraintPermissionRequestsPending = "uq_permission_requests_pending"

func isPendingRequestUniqueViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return false
	}
	if pgErr.Code != pg.SQLStateUniqueViolation {
		return false
	}
	return pgErr.ConstraintName == constraintPermissionRequestsPending
}

// cursorOrPermReqSentinel maps no cursor (or a malformed id) to the shared
// first-page sentinel: far-future timestamp + all-FF UUID admits all rows.
func cursorOrPermReqSentinel(c pagination.Cursor) (time.Time, uuid.UUID) {
	if c.ID == "" && c.SortValue.IsZero() {
		return pagination.FirstPageSortValue(), uuid.Max
	}
	id, err := uuid.Parse(c.ID)
	if err != nil {
		return pagination.FirstPageSortValue(), uuid.Max
	}
	return c.SortValue, id
}
