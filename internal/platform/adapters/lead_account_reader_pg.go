package adapters

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/platform/adapters/db"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
)

// LeadAccountReader is the pgx/sqlc read model of the staff's entitlement list ([query.EntitlementReader]). Staff
// read every company, so every read runs in a platform-scoped transaction, never TxScopeTenant (the list is not a
// tenant-scoped read; TestArch_RepoTenantScopedReadsUseTxScopeTenant holds the tenant readers). Each offered sort is a statement of its
// own over its own index; the end-date sort walks its dated rows, then the rows with no end date by id.
type LeadAccountReader struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewLeadAccountReader wires the reader.
func NewLeadAccountReader(pool *pgxpool.Pool, tx *pg.Transactor) *LeadAccountReader {
	return &LeadAccountReader{pool: pool, tx: tx, q: db.New(pool)}
}

var _ query.EntitlementReader = (*LeadAccountReader)(nil)

// ListEntitlements answers up to limit rows of the sort after cursor.
func (r *LeadAccountReader) ListEntitlements(
	ctx context.Context, sort listquery.Sort, f query.EntitlementFilter, cursor pagination.Cursor, today time.Time, limit int,
) ([]query.EntitlementView, error) {
	var out []query.EntitlementView
	err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		var err error
		switch sort.Key {
		case query.SortAllowanceUsed:
			out, err = r.byAllowanceUsed(ctx, q, f, cursor, today, limit)
		case query.SortEndsOn:
			out, err = r.byEndsOn(ctx, q, f, cursor, today, limit)
		case query.SortCompanyName:
			out, err = r.byCompanyName(ctx, q, f, cursor, today, limit)
		default:
			err = fmt.Errorf("sort %q is not offered", sort.String())
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("lead account reader: %w", err)
	}
	return out, nil
}

// entitlementArgs are the filter and bound arguments every statement shares.
type entitlementArgs struct {
	modes      []string
	noEnd      pgtype.Date // the day a company with no end date counts as ending on
	endsBefore pgtype.Date // the rows kept end before this day
	qFrom      *string
	qTo        *string
	pageSize   int32
	ended      bool
}

// argsOf binds the arguments: the optional filters nil when off, and always the end-date pair that keeps every company
// (off) or only those whose end date has passed (on).
func argsOf(f query.EntitlementFilter, today time.Time, limit int) entitlementArgs {
	first, last := pgconv.PgDateBeforeAll(), pgconv.PgDate(time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)) // year 1 is Go's zero time, which PgDate maps to NULL
	a := entitlementArgs{
		modes: nilIfEmptySlice(f.Modes), ended: f.Ended,
		noEnd: first, endsBefore: last,
		pageSize: int32(min(limit, pagination.MaxPageSize+1)), //nolint:gosec // G115: a page size, at most MaxPageSize+1
	}
	if f.PrefixFrom != "" {
		a.qFrom, a.qTo = &f.PrefixFrom, &f.PrefixTo
	}
	if f.Ended {
		a.noEnd, a.endsBefore = last, pgconv.PgDate(today)
	}
	return a
}

func (r *LeadAccountReader) byAllowanceUsed(ctx context.Context, q *db.Queries, f query.EntitlementFilter, c pagination.Cursor, today time.Time, limit int) ([]query.EntitlementView, error) {
	a := argsOf(f, today, limit)
	num, id := int64(math.MaxInt32), uuid.Max
	if c.ID != "" {
		id = cursorID(c)
		if c.Num != nil {
			num = min(*c.Num, math.MaxInt32)
		}
	}
	rows, err := q.ListLeadAccountsByAllowanceUsedDesc(ctx, db.ListLeadAccountsByAllowanceUsedDescParams{
		CursorNum: int32(num), CursorID: pgconv.PgUUID(id), Modes: a.modes, NoEnd: a.noEnd, EndsBefore: a.endsBefore, QFrom: a.qFrom, QTo: a.qTo, PageSize: a.pageSize, //nolint:gosec // G115: clamped to MaxInt32 above
	})
	return viewsOf(rows, func(r db.ListLeadAccountsByAllowanceUsedDescRow) entitlementRow { return entitlementRow(r) }, today), err
}

func (r *LeadAccountReader) byCompanyName(ctx context.Context, q *db.Queries, f query.EntitlementFilter, c pagination.Cursor, today time.Time, limit int) ([]query.EntitlementView, error) {
	a := argsOf(f, today, limit)
	text, id := pagination.FirstPageText(false), uuid.Nil
	if c.ID != "" {
		id = cursorID(c)
		if c.Text != nil {
			text = *c.Text
		}
	}
	rows, err := q.ListLeadAccountsByCompanyNameAsc(ctx, db.ListLeadAccountsByCompanyNameAscParams{
		CursorText: text, CursorID: pgconv.PgUUID(id), Modes: a.modes, NoEnd: a.noEnd, EndsBefore: a.endsBefore, QFrom: a.qFrom, QTo: a.qTo, PageSize: a.pageSize,
	})
	return viewsOf(rows, func(r db.ListLeadAccountsByCompanyNameAscRow) entitlementRow { return entitlementRow(r) }, today), err
}

// byEndsOn walks the dated rows soonest first, then (ended filter off) the rows with no end date by id.
func (r *LeadAccountReader) byEndsOn(ctx context.Context, q *db.Queries, f query.EntitlementFilter, c pagination.Cursor, today time.Time, limit int) ([]query.EntitlementView, error) {
	a := argsOf(f, today, limit)
	var out []query.EntitlementView
	nullID := uuid.Nil
	if c.Null {
		nullID = cursorID(c)
	} else {
		date, id := pgconv.PgDateBeforeAll(), uuid.Nil
		if c.ID != "" {
			date, id = pgconv.PgDate(c.SortValue), cursorID(c)
		}
		rows, err := q.ListLeadAccountsByEndsOnAsc(ctx, db.ListLeadAccountsByEndsOnAscParams{
			CursorDate: date, CursorID: pgconv.PgUUID(id), Modes: a.modes, NoEnd: a.noEnd, EndsBefore: a.endsBefore, QFrom: a.qFrom, QTo: a.qTo, PageSize: a.pageSize,
		})
		if err != nil {
			return nil, err
		}
		out = viewsOf(rows, func(r db.ListLeadAccountsByEndsOnAscRow) entitlementRow { return entitlementRow(r) }, today)
		if len(out) >= limit {
			return out, nil
		}
		limit -= len(out)
		a.pageSize = int32(min(limit, pagination.MaxPageSize+1)) //nolint:gosec // G115: a page size
	}
	rows, err := q.ListLeadAccountsWithoutEndAsc(ctx, db.ListLeadAccountsWithoutEndAscParams{
		CursorID: pgconv.PgUUID(nullID), Modes: a.modes, NoEnd: a.noEnd, EndsBefore: a.endsBefore, QFrom: a.qFrom, QTo: a.qTo, PageSize: a.pageSize,
	})
	if err != nil {
		return nil, err
	}
	return append(out, viewsOf(rows, func(r db.ListLeadAccountsWithoutEndAscRow) entitlementRow { return entitlementRow(r) }, today)...), nil
}

// entitlementRow is the one row shape the four statements share (their sqlc row types are identical field for field).
type entitlementRow = db.ListLeadAccountsByAllowanceUsedDescRow

func viewsOf[R any](rows []R, as func(R) entitlementRow, today time.Time) []query.EntitlementView { // arch-test:bare-any-generic — a row-type adapter over the four sqlc row types.
	out := make([]query.EntitlementView, 0, len(rows))
	for _, raw := range rows {
		row := as(raw)
		v := query.EntitlementView{
			TenantID: pgconv.UUIDFromPg(row.TenantID).String(), CompanyName: row.CompanyName, Slug: row.CompanySlug,
			Mode: row.PricingMode, AllowanceTotal: intPtr(row.AllowanceTotal), AllowanceUsed: int(row.AllowanceUsed),
			DailyCap: intPtr(row.DailyCap), SetAt: pgconv.TimePtrFromPg(row.EntitlementSetAt),
		}
		if row.CompanyNameKey != nil {
			v.NameKey = *row.CompanyNameKey
		}
		if row.EndsOn.Valid {
			d := pgconv.TimeFromPgDate(row.EndsOn)
			v.EndsOn = &d
		}
		if row.EntitlementSetByPersonID.Valid {
			v.SetByPersonID = pgconv.UUIDFromPg(row.EntitlementSetByPersonID).String()
		}
		if row.UsedOn.Valid && pgconv.TimeFromPgDate(row.UsedOn).Equal(today) {
			v.UsedToday = int(row.UsedToday)
		}
		out = append(out, v)
	}
	return out
}

// cursorID is the id a decoded cursor stands on (pagination.DecodeFor holds it to a canonical UUID). A zero cursor
// (the first page) has none and answers uuid.Nil, the bound the callers replace.
func cursorID(c pagination.Cursor) uuid.UUID {
	id, err := uuid.Parse(c.ID)
	if err != nil {
		return uuid.Nil
	}
	return id
}
