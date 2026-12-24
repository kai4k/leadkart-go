// batch_register_pg.go — the company batch register (GET /inventory/batches), one walk per sort (ADR 0089).

//go:generate go run ./batchsqlgen/gen
//go:generate go run ./productsqlgen/gen

package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// BatchRegisterReader is the pgx/sqlc-backed [query.BatchRegisterReader]. Tenant-scoped via TxScopeTenant: a
// read joins the caller's transaction or opens one REPEATABLE READ tenant transaction with the explicit
// tenantID (ADR 0062), so the walk and the page's rows see one snapshot.
type BatchRegisterReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewBatchRegisterReader constructs a BatchRegisterReader.
func NewBatchRegisterReader(pool *pgxpool.Pool, tx *pg.Transactor) *BatchRegisterReader {
	return &BatchRegisterReader{tx: tx, q: db.New(pool)}
}

var _ query.BatchRegisterReader = (*BatchRegisterReader)(nil)

// CountRegister satisfies [query.BatchRegisterReader]: the matches of the filters, at most limit.
func (r *BatchRegisterReader) CountRegister(ctx context.Context, tenantID tenancy.ID, f query.RegisterFilter, limit int) (int, error) {
	a, err := registerArgsOf(tenantID, f, listquery.Sort{}, pagination.Cursor{})
	if err != nil {
		return 0, err
	}
	var n int64
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		n, qerr = r.q.WithTx(tx).CountBatchesCapped(ctx, db.CountBatchesCappedParams{
			TenantID: a.tenant, ProductID: a.product, Status: a.status, HasStock: a.hasStock,
			Maker: a.maker, NumberPrefix: a.prefix, ExpiryFrom: a.from, ExpiryTo: a.to,
			RowCap: int32(limit), //nolint:gosec // limit is the export's row cap + 1
		})
		if qerr != nil {
			return fmt.Errorf("batch register: count: %w", qerr)
		}
		return nil
	})
	return int(n), err
}

// ListRegister satisfies [query.BatchRegisterReader]: a walk of the sort's index under the list scan budget
// ([pagination.ScanBudget]), then the page's rows by id.
func (r *BatchRegisterReader) ListRegister(ctx context.Context, tenantID tenancy.ID, f query.RegisterFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (query.BatchRegisterScan, error) {
	a, err := registerArgsOf(tenantID, f, sort, cursor)
	if err != nil {
		return query.BatchRegisterScan{}, err
	}
	var scan query.BatchRegisterScan
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		keys, resume, qerr := walkRegister(ctx, q, sort, cursor, a, limit)
		if qerr != nil {
			return qerr
		}
		rows, qerr := registerBatchesByKeys(ctx, q, a.tenant, keys)
		if qerr != nil {
			return qerr
		}
		scan = query.BatchRegisterScan{Rows: rows, Resume: resume}
		return nil
	})
	if err != nil {
		return query.BatchRegisterScan{}, fmt.Errorf("batch register: %w", err)
	}
	return scan, nil
}

// registerArgs are the values the register's statements bind: the filters and the keyset bound.
type registerArgs struct {
	tenant, product, cursorID pgtype.UUID
	status, maker, prefix     string
	hasStock                  bool
	from, to                  pgtype.Date
	cursorDate                pgtype.Date
	cursorNum                 int64
	cursorAt                  pgtype.Timestamptz
}

// registerArgsOf binds a register read. The first page starts at the sort's bound (never a NULL arm): below
// every row for the ascending expiry walk, above every row for the descending ones.
func registerArgsOf(tenantID tenancy.ID, f query.RegisterFilter, sort listquery.Sort, c pagination.Cursor) (registerArgs, error) {
	a := registerArgs{
		status: f.Status, maker: f.Maker, prefix: f.NumberPrefix, hasStock: f.HasStock,
		from: pgconv.PgDate(orZero(f.ExpiryFrom)), to: pgconv.PgDate(orZero(f.ExpiryTo)),
		cursorDate: pgconv.PgDateBeforeAll(),
		cursorNum:  pagination.FirstPageNum(true),
		cursorAt:   pgconv.PgRequiredTimestamp(pagination.FirstPageSortValue()),
		cursorID:   pgconv.PgUUID(uuid.Max),
	}
	if !sort.Desc() {
		a.cursorID = pgconv.PgUUID(uuid.Nil)
	}
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return a, fmt.Errorf("batch register: tenant id: %w", err)
	}
	a.tenant = pgconv.PgUUID(tid)
	if f.ProductID != "" {
		pid, err := uuid.Parse(f.ProductID)
		if err != nil {
			return a, fmt.Errorf("batch register: product id: %w", err)
		}
		a.product = pgconv.PgUUID(pid)
	}
	if c.ID == "" {
		return a, nil
	}
	id, err := uuid.Parse(c.ID)
	if err != nil {
		return a, fmt.Errorf("batch register: cursor id: %w", err)
	}
	a.cursorID = pgconv.PgUUID(id)
	if !c.SortValue.IsZero() {
		a.cursorDate, a.cursorAt = pgconv.PgDate(c.SortValue), pgconv.PgRequiredTimestamp(c.SortValue)
	}
	if c.Num != nil {
		a.cursorNum = *c.Num
	}
	return a, nil
}

// orZero is the date of an open end: the zero time binds as NULL.
func orZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// hasResidual says whether any filter is left over the walk's index: a walk with none stops at the page, one
// with some reads up to the scan budget to fill it.
func (a registerArgs) hasResidual(sort listquery.Sort) bool {
	datesResidual := sort.Key != "expiry" && (a.from.Valid || a.to.Valid)
	return a.product.Valid || a.status == query.RegisterStatusSellable || a.status == query.RegisterStatusQuarantined || a.hasStock || a.maker != "" || a.prefix != "" || datesResidual
}

// registerWalk is one walk of an index: at most page matches within budget steps.
type registerWalk func(ctx context.Context, q *db.Queries, a registerArgs, residual bool, budget, page int32) ([]db.WalkBatchesByExpiryAscRow, error)

// walkRegister runs the sort's walk and answers the keys of the matching batches in order, at most limit, and
// where to resume when the walk spent its budget first. The expiry order is two segments, dated then undated;
// a bound on the expiry leaves the undated ones out.
func walkRegister(ctx context.Context, q *db.Queries, sort listquery.Sort, c pagination.Cursor, a registerArgs, limit int) ([]query.RegisterKey, *pagination.Cursor, error) {
	residual := a.hasResidual(sort)
	segment := func(walk registerWalk, a registerArgs) walkSegment[query.RegisterKey] {
		return func(budget, page int32) ([]pagination.WalkRow[query.RegisterKey], error) {
			rows, err := walk(ctx, q, a, residual, budget, page)
			return walkRows(rows), err
		}
	}
	switch sort.String() {
	case "quantity:desc":
		return runWalk(sort, limit, segment(walkByQuantity, a), nil)
	case "received:desc":
		return runWalk(sort, limit, segment(walkByReceived, a), nil)
	case "expiry:asc":
		var dated, undated walkSegment[query.RegisterKey]
		rest := a
		if !c.Null {
			dated = segment(walkByExpiry, a)
			rest.cursorID = pgconv.PgUUID(uuid.Nil) // the undated segment starts at its first batch
		}
		if !a.from.Valid && !a.to.Valid {
			undated = segment(walkByExpiryNulls, rest)
		}
		return runWalk(sort, limit, dated, undated)
	default:
		return nil, nil, fmt.Errorf("batch register: no statement for the sort %q", sort)
	}
}

// walkRows are a walk's rows as [pagination.ResolveWalk] reads them.
func walkRows(rows []db.WalkBatchesByExpiryAscRow) []pagination.WalkRow[query.RegisterKey] {
	out := make([]pagination.WalkRow[query.RegisterKey], len(rows))
	for i, x := range rows {
		out[i] = pagination.WalkRow[query.RegisterKey]{
			Key: query.RegisterKey{
				ID: idString(x.ID), ExpiryDate: pgconv.TimeFromPgDate(x.ExpiryDate),
				QuantityOnHand: x.QuantityOnHand, CreatedAt: pgconv.TimeFromPg(x.CreatedAt),
			},
			Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N,
		}
	}
	return out
}

func idString(id pgtype.UUID) string { return pgconv.UUIDFromPg(id).String() }

func walkByExpiry(ctx context.Context, q *db.Queries, a registerArgs, residual bool, budget, page int32) ([]db.WalkBatchesByExpiryAscRow, error) {
	return q.WalkBatchesByExpiryAsc(ctx, db.WalkBatchesByExpiryAscParams{
		ScanBudget: budget, CursorDate: a.cursorDate, CursorID: a.cursorID, ProductID: a.product, Status: a.status, HasStock: a.hasStock,
		Maker: a.maker, NumberPrefix: a.prefix, WalkTenant: a.tenant, ExpiryFrom: a.from, ExpiryTo: a.to, HasResidual: residual, PageSize: page,
	})
}

func walkByExpiryNulls(ctx context.Context, q *db.Queries, a registerArgs, residual bool, budget, page int32) ([]db.WalkBatchesByExpiryAscRow, error) {
	got, err := q.WalkBatchesByExpiryNullsAsc(ctx, db.WalkBatchesByExpiryNullsAscParams{
		ScanBudget: budget, CursorID: a.cursorID, ProductID: a.product, Status: a.status, HasStock: a.hasStock,
		Maker: a.maker, NumberPrefix: a.prefix, WalkTenant: a.tenant, ExpiryFrom: a.from, ExpiryTo: a.to, HasResidual: residual, PageSize: page,
	})
	rows := make([]db.WalkBatchesByExpiryAscRow, len(got))
	for i, x := range got {
		rows[i] = db.WalkBatchesByExpiryAscRow(x)
	}
	return rows, err
}

func walkByQuantity(ctx context.Context, q *db.Queries, a registerArgs, residual bool, budget, page int32) ([]db.WalkBatchesByExpiryAscRow, error) {
	got, err := q.WalkBatchesByQuantityDesc(ctx, db.WalkBatchesByQuantityDescParams{
		ScanBudget: budget, CursorNum: a.cursorNum, CursorID: a.cursorID, ProductID: a.product, Status: a.status, HasStock: a.hasStock,
		Maker: a.maker, NumberPrefix: a.prefix, ExpiryFrom: a.from, ExpiryTo: a.to, WalkTenant: a.tenant, HasResidual: residual, PageSize: page,
	})
	rows := make([]db.WalkBatchesByExpiryAscRow, len(got))
	for i, x := range got {
		rows[i] = db.WalkBatchesByExpiryAscRow(x)
	}
	return rows, err
}

func walkByReceived(ctx context.Context, q *db.Queries, a registerArgs, residual bool, budget, page int32) ([]db.WalkBatchesByExpiryAscRow, error) {
	got, err := q.WalkBatchesByReceivedDesc(ctx, db.WalkBatchesByReceivedDescParams{
		ScanBudget: budget, CursorAt: a.cursorAt, CursorID: a.cursorID, ProductID: a.product, Status: a.status, HasStock: a.hasStock,
		Maker: a.maker, NumberPrefix: a.prefix, ExpiryFrom: a.from, ExpiryTo: a.to, WalkTenant: a.tenant, HasResidual: residual, PageSize: page,
	})
	rows := make([]db.WalkBatchesByExpiryAscRow, len(got))
	for i, x := range got {
		rows[i] = db.WalkBatchesByExpiryAscRow(x)
	}
	return rows, err
}

// registerBatchesByKeys reads the batches of the keys a walk answered, in the keys' order. The walk and this
// read share one snapshot and a batch is never deleted, so every key has its row.
func registerBatchesByKeys(ctx context.Context, q *db.Queries, tid pgtype.UUID, keys []query.RegisterKey) ([]query.RegisterBatch, error) {
	out := make([]query.RegisterBatch, 0, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	ids := make([]pgtype.UUID, len(keys))
	for i, k := range keys {
		id, err := uuid.Parse(k.ID)
		if err != nil {
			return nil, fmt.Errorf("a walk answered the id %q: %w", k.ID, err)
		}
		ids[i] = pgconv.PgUUID(id)
	}
	rows, err := q.ListRegisterBatchesByIDs(ctx, db.ListRegisterBatchesByIDsParams{TenantID: tid, Ids: ids})
	if err != nil {
		return nil, err
	}
	byID := make(map[string]query.RegisterBatch, len(rows))
	for _, x := range rows {
		b, err := rowToBatch(x.InventoryBatch)
		if err != nil {
			return nil, err
		}
		byID[b.ID().String()] = query.RegisterBatch{Batch: b, ProductName: x.ProductName}
	}
	for _, k := range keys {
		if row, ok := byID[k.ID]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}
