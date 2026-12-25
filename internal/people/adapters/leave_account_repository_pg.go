package adapters

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/adapters/db"
	"github.com/leadkart/leadkart-go/internal/people/app/query"
	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
)

// LeaveAccountRepository stores [leaveaccount.Account] and reads the request list.
type LeaveAccountRepository struct{ store }

// NewLeaveAccountRepository wires the repository.
func NewLeaveAccountRepository(pool *pgxpool.Pool, tx *pg.Transactor) *LeaveAccountRepository {
	return &LeaveAccountRepository{newStore(pool, tx)}
}

var (
	_ leaveaccount.Repository = (*LeaveAccountRepository)(nil)
	_ query.LeaveReadModel    = (*LeaveAccountRepository)(nil)
)

// UpdateByKeys satisfies [leaveaccount.Repository]. The account row is the lock every change of
// the member's year takes, so two applications cannot both spend the last day.
func (r *LeaveAccountRepository) UpdateByKeys(ctx context.Context, tenantID tenancy.ID, member string, year int, newID leaveaccount.ID,
	fn func(*leaveaccount.Account) (bool, error),
) error {
	ids, err := parseUUIDs(member, string(newID))
	if err != nil {
		return err
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		if err := q.OpenLeaveAccount(ctx, db.OpenLeaveAccountParams{
			ID: pgconv.PgUUID(ids[1]), TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(ids[0]),
			LeaveYear: int32(year), //nolint:gosec // a calendar year
		}); err != nil {
			return fmt.Errorf("people repo: open leave account: %w", err)
		}
		row, err := q.GetLeaveAccountForUpdate(ctx, db.GetLeaveAccountForUpdateParams{
			TenantID: pgconv.PgUUID(tid), MembershipID: pgconv.PgUUID(ids[0]), LeaveYear: int32(year), //nolint:gosec // a calendar year
		})
		if err != nil {
			return fmt.Errorf("people repo: lock leave account: %w", err)
		}
		return applyLocked(ctx, tx, q, tid, row, fn)
	})
}

// UpdateByID satisfies [leaveaccount.Repository].
func (r *LeaveAccountRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id leaveaccount.ID, fn func(*leaveaccount.Account) (bool, error)) error {
	aid, err := uuid.Parse(string(id))
	if err != nil {
		return leaveaccount.ErrRequestNotFound
	}
	return r.runInTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetLeaveAccountByIDForUpdate(ctx, db.GetLeaveAccountByIDForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(aid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return leaveaccount.ErrRequestNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: lock leave account: %w", err)
		}
		return applyLocked(ctx, tx, q, tid, db.PeopleLeaveAccount(row), fn)
	})
}

// applyLocked runs fn on the locked account and stores what it changed.
func applyLocked(ctx context.Context, tx pgx.Tx, q *db.Queries, tid uuid.UUID, row db.PeopleLeaveAccount,
	fn func(*leaveaccount.Account) (bool, error),
) error {
	loaded, err := loadAccounts(ctx, q, tid, []db.PeopleLeaveAccount{row})
	if err != nil {
		return err
	}
	a := loaded[uuidString(row.MembershipID)]
	before := a.Snapshot()
	persist, err := fn(a)
	if err != nil || !persist {
		return err
	}
	if err := saveAccount(ctx, q, tid, before, a.Snapshot()); err != nil {
		return err
	}
	return publish(ctx, tx, tid, a.PullEvents())
}

// saveAccount writes what the change added or moved; entries only ever grow.
func saveAccount(ctx context.Context, q *db.Queries, tid uuid.UUID, before, after leaveaccount.Snapshot) error {
	ids, err := parseUUIDs(string(after.ID), after.Member)
	if err != nil {
		return err
	}
	account, member := pgconv.PgUUID(ids[0]), pgconv.PgUUID(ids[1])
	for _, e := range after.Entries[len(before.Entries):] {
		idv, err := parseUUIDs(string(e.ID), string(e.TypeID))
		if err != nil {
			return err
		}
		if err := q.InsertLeaveEntry(ctx, db.InsertLeaveEntryParams{
			ID: pgconv.PgUUID(idv[0]), TenantID: pgconv.PgUUID(tid), AccountID: account, LeaveTypeID: pgconv.PgUUID(idv[1]),
			Kind: string(e.Kind), HalfDays: int32(e.HalfDays), Reason: e.Reason, //nolint:gosec // bounded by the domain
			ByMembershipID: optionalUUID(e.By), At: pgconv.PgRequiredTimestamp(e.At),
		}); err != nil {
			return fmt.Errorf("people repo: add leave entry: %w", err)
		}
	}
	for i, req := range after.Requests {
		switch {
		case i >= len(before.Requests):
			err = insertLeaveRequest(ctx, q, tid, account, member, req)
		case req != before.Requests[i]:
			err = updateLeaveRequest(ctx, q, tid, req)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func insertLeaveRequest(ctx context.Context, q *db.Queries, tid uuid.UUID, account, member pgtype.UUID, r leaveaccount.Request) error {
	ids, err := parseUUIDs(string(r.ID), string(r.TypeID))
	if err != nil {
		return err
	}
	if err := q.InsertLeaveRequest(ctx, db.InsertLeaveRequestParams{
		ID: pgconv.PgUUID(ids[0]), TenantID: pgconv.PgUUID(tid), AccountID: account, MembershipID: member,
		LeaveTypeID: pgconv.PgUUID(ids[1]), FromDate: pgconv.PgDate(r.From), ToDate: pgconv.PgDate(r.To),
		FromHalf: string(r.FromHalf), ToHalf: string(r.ToHalf), HalfDays: int32(r.HalfDays), Reason: r.Reason, //nolint:gosec // bounded by the dates
		State: string(r.State), AppliedAt: pgconv.PgRequiredTimestamp(r.AppliedAt), ManagerAtApply: optionalUUID(r.ManagerAtApply),
		DecidedBy: optionalUUID(r.DecidedBy), DecidedAt: pgconv.PgTimestamp(r.DecidedAt), DecisionReason: r.DecisionReason,
		CancelledBy: optionalUUID(r.CancelledBy), CancelledAt: pgconv.PgTimestamp(r.CancelledAt), CancelReason: r.CancelReason,
	}); err != nil {
		return fmt.Errorf("people repo: add leave request: %w", err)
	}
	return nil
}

func updateLeaveRequest(ctx context.Context, q *db.Queries, tid uuid.UUID, r leaveaccount.Request) error {
	ids, err := parseUUIDs(string(r.ID))
	if err != nil {
		return err
	}
	if err := q.UpdateLeaveRequest(ctx, db.UpdateLeaveRequestParams{
		TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(ids[0]), State: string(r.State),
		DecidedBy: optionalUUID(r.DecidedBy), DecidedAt: pgconv.PgTimestamp(r.DecidedAt), DecisionReason: r.DecisionReason,
		CancelledBy: optionalUUID(r.CancelledBy), CancelledAt: pgconv.PgTimestamp(r.CancelledAt), CancelReason: r.CancelReason,
	}); err != nil {
		return fmt.Errorf("people repo: update leave request: %w", err)
	}
	return nil
}

// loadAccounts rehydrates the accounts with their entries and requests, keyed by member.
func loadAccounts(ctx context.Context, q *db.Queries, tid uuid.UUID, rows []db.PeopleLeaveAccount) (map[string]*leaveaccount.Account, error) {
	ids := make([]pgtype.UUID, len(rows))
	members := make([]pgtype.UUID, len(rows))
	for i, row := range rows {
		ids[i], members[i] = row.ID, row.MembershipID
	}
	entries, err := q.ListLeaveEntries(ctx, db.ListLeaveEntriesParams{TenantID: pgconv.PgUUID(tid), Accounts: ids})
	if err != nil {
		return nil, fmt.Errorf("people repo: list leave entries: %w", err)
	}
	requests, err := q.ListLeaveRequestsOfAccounts(ctx, db.ListLeaveRequestsOfAccountsParams{TenantID: pgconv.PgUUID(tid), Members: members, Accounts: ids})
	if err != nil {
		return nil, fmt.Errorf("people repo: list leave requests: %w", err)
	}
	snaps := make(map[pgtype.UUID]*leaveaccount.Snapshot, len(rows))
	for _, row := range rows {
		snaps[row.ID] = &leaveaccount.Snapshot{
			ID: leaveaccount.ID(uuidString(row.ID)), TenantID: tenancy.ID(uuidString(row.TenantID)),
			Member: uuidString(row.MembershipID), Year: int(row.LeaveYear),
		}
	}
	for _, e := range entries {
		s := snaps[e.AccountID]
		s.Entries = append(s.Entries, leaveaccount.Entry{
			ID: leaveaccount.EntryID(uuidString(e.ID)), TypeID: leavetype.ID(uuidString(e.LeaveTypeID)), Kind: leaveaccount.Kind(e.Kind),
			HalfDays: int(e.HalfDays), Reason: e.Reason, By: uuidString(e.ByMembershipID), At: pgconv.TimeFromPg(e.At),
		})
	}
	for _, r := range requests {
		s := snaps[r.AccountID]
		s.Requests = append(s.Requests, toLeaveRow(r).Request)
	}
	out := make(map[string]*leaveaccount.Account, len(snaps))
	for _, s := range snaps {
		out[s.Member] = leaveaccount.UnmarshalFromDB(*s)
	}
	return out, nil
}

// Accounts satisfies [query.LeaveReadModel]: the stored accounts of the members, keyed by member.
func (r *LeaveAccountRepository) Accounts(ctx context.Context, tenantID tenancy.ID, members []string, year int) (map[string]*leaveaccount.Account, error) {
	var out map[string]*leaveaccount.Account
	err := r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		rows, err := q.ListLeaveAccounts(ctx, db.ListLeaveAccountsParams{
			TenantID: pgconv.PgUUID(tid), Members: memberUUIDs(members), LeaveYear: int32(year), //nolint:gosec // a calendar year
		})
		if err != nil {
			return fmt.Errorf("people repo: list leave accounts: %w", err)
		}
		out, err = loadAccounts(ctx, q, tid, rows)
		return err
	})
	return out, err
}

// GetByKeys satisfies [leaveaccount.Repository].
func (r *LeaveAccountRepository) GetByKeys(ctx context.Context, tenantID tenancy.ID, member string, year int, newID leaveaccount.ID) (*leaveaccount.Account, error) {
	found, err := r.Accounts(ctx, tenantID, []string{member}, year)
	if err != nil {
		return nil, err
	}
	if a, ok := found[member]; ok {
		return a, nil
	}
	return leaveaccount.New(newID, tenantID, member, year)
}

// GetRequestKeys satisfies [leaveaccount.Repository].
func (r *LeaveAccountRepository) GetRequestKeys(ctx context.Context, tenantID tenancy.ID, id leaveaccount.RequestID) (account leaveaccount.ID, member string, year int, err error) {
	rid, err := uuid.Parse(string(id))
	if err != nil {
		return "", "", 0, leaveaccount.ErrRequestNotFound
	}
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetLeaveRequestKeys(ctx, db.GetLeaveRequestKeysParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(rid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return leaveaccount.ErrRequestNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: leave request keys: %w", err)
		}
		account, member, year = leaveaccount.ID(uuidString(row.AccountID)), uuidString(row.MembershipID), int(row.LeaveYear)
		return nil
	})
	return account, member, year, err
}

// GetRequest satisfies [query.LeaveReadModel].
func (r *LeaveAccountRepository) GetRequest(ctx context.Context, tenantID tenancy.ID, id leaveaccount.RequestID) (query.LeaveRow, error) {
	rid, err := uuid.Parse(string(id))
	if err != nil {
		return query.LeaveRow{}, leaveaccount.ErrRequestNotFound
	}
	var out query.LeaveRow
	err = r.runInTx(ctx, tenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		row, err := q.GetLeaveRequest(ctx, db.GetLeaveRequestParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(rid)})
		if errors.Is(err, pgx.ErrNoRows) {
			return leaveaccount.ErrRequestNotFound
		}
		if err != nil {
			return fmt.Errorf("people repo: get leave request: %w", err)
		}
		out = toLeaveRow(row)
		return nil
	})
	return out, err
}

// Overlapping satisfies [query.LeaveReadModel].
func (r *LeaveAccountRepository) Overlapping(ctx context.Context, f query.OverlapFilter) ([]query.LeaveRow, error) {
	var out []query.LeaveRow
	err := r.runInTx(ctx, f.TenantID, func(ctx context.Context, _ pgx.Tx, q *db.Queries, tid uuid.UUID) error {
		rows, err := q.ListLeaveRequestsOverlapping(ctx, db.ListLeaveRequestsOverlappingParams{
			TenantID: pgconv.PgUUID(tid), FromDate: pgconv.PgDate(f.From), ToDate: pgconv.PgDate(f.To),
			States: stateStrings(f.States), Members: memberUUIDs(f.Members),
		})
		if err != nil {
			return fmt.Errorf("people repo: overlapping leave: %w", err)
		}
		for _, row := range rows {
			out = append(out, toLeaveRow(row))
		}
		return nil
	})
	return out, err
}

// ListRequests satisfies [query.LeaveReadModel].
func (r *LeaveAccountRepository) ListRequests(ctx context.Context, in query.ListLeaveRequestsQuery) (pagination.Page[query.LeaveRow], error) {
	tid, err := uuid.Parse(in.TenantID.String())
	if err != nil {
		return pagination.Page[query.LeaveRow]{}, fmt.Errorf("people repo: parse tenant id: %w", err)
	}
	base := db.ListLeaveRequestsByFromAscParams{
		TenantID: pgconv.PgUUID(tid), Members: memberUUIDs(in.Members), FromFrom: pgconv.PgDate(in.From), FromTo: pgconv.PgDate(in.To),
		CursorID: optionalUUID(in.Cursor.ID), CursorValue: pgconv.PgDate(in.Cursor.SortValue),
	}
	if in.State.String() != "" {
		base.States = []string{string(in.State)}
	}
	if in.TypeID != "" {
		base.Types = memberUUIDs([]string{string(in.TypeID)})
	}
	key, dir := query.LeaveSortFrom, ":desc"
	if in.ByApplied {
		key = query.LeaveSortApplied
	}
	if in.Ascending {
		dir = ":asc"
	}
	return pg.KeysetPage(ctx, r.tx, in.TenantID, in.PageSize, pagination.ListPeopleLeaveRequests,
		func(ctx context.Context, tx pgx.Tx, limit int32) ([]db.PeopleLeaveRequest, error) {
			p := base
			p.PageSize = limit
			return listLeaveRequests(ctx, r.q.WithTx(tx), p, in)
		},
		toLeaveRow,
		func(row query.LeaveRow) pagination.Cursor {
			at := row.Request.From
			if in.ByApplied {
				at = row.Request.AppliedAt
			}
			return pagination.Cursor{Key: key + dir, SortValue: at, ID: string(row.Request.ID)}
		})
}

func listLeaveRequests(ctx context.Context, q *db.Queries, p db.ListLeaveRequestsByFromAscParams, in query.ListLeaveRequestsQuery) ([]db.PeopleLeaveRequest, error) {
	if !in.ByApplied {
		if in.Ascending {
			return q.ListLeaveRequestsByFromAsc(ctx, p)
		}
		return q.ListLeaveRequestsByFromDesc(ctx, db.ListLeaveRequestsByFromDescParams(p))
	}
	a := db.ListLeaveRequestsByAppliedAscParams{
		TenantID: p.TenantID, Members: p.Members, States: p.States, Types: p.Types, FromFrom: p.FromFrom, FromTo: p.FromTo,
		CursorID: p.CursorID, CursorValue: pgconv.PgTimestamp(in.Cursor.SortValue), PageSize: p.PageSize,
	}
	if in.Ascending {
		return q.ListLeaveRequestsByAppliedAsc(ctx, a)
	}
	return q.ListLeaveRequestsByAppliedDesc(ctx, db.ListLeaveRequestsByAppliedDescParams(a))
}

func stateStrings(in []leaveaccount.State) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = string(s)
	}
	return out
}

// memberUUIDs keeps nil as nil, which the queries read as "everyone".
func memberUUIDs(members []string) []pgtype.UUID {
	if members == nil {
		return nil
	}
	out := make([]pgtype.UUID, 0, len(members))
	for _, m := range slices.Compact(slices.Clone(members)) {
		if id, err := uuid.Parse(m); err == nil {
			out = append(out, pgconv.PgUUID(id))
		}
	}
	return out
}

func toLeaveRow(r db.PeopleLeaveRequest) query.LeaveRow {
	return query.LeaveRow{Member: uuidString(r.MembershipID), Request: leaveaccount.Request{
		ID: leaveaccount.RequestID(uuidString(r.ID)), TypeID: leavetype.ID(uuidString(r.LeaveTypeID)),
		Span: leaveaccount.Span{
			From: pgconv.TimeFromPgDate(r.FromDate), To: pgconv.TimeFromPgDate(r.ToDate),
			FromHalf: leaveaccount.Half(r.FromHalf), ToHalf: leaveaccount.Half(r.ToHalf),
		},
		HalfDays: int(r.HalfDays), Reason: r.Reason, State: leaveaccount.State(r.State),
		AppliedAt: pgconv.TimeFromPg(r.AppliedAt), ManagerAtApply: uuidString(r.ManagerAtApply),
		DecidedBy: uuidString(r.DecidedBy), DecidedAt: pgconv.TimeFromPg(r.DecidedAt), DecisionReason: r.DecisionReason,
		CancelledBy: uuidString(r.CancelledBy), CancelledAt: pgconv.TimeFromPg(r.CancelledAt), CancelReason: r.CancelReason,
	}}
}
