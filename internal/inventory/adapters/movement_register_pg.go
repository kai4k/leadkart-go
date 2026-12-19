// movement_register_pg.go — the company movement register (GET /inventory/movements), one walk per seek (ADR 0089).

//go:generate go run ./movementsqlgen/gen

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
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// MovementRegisterReader is the pgx/sqlc-backed [query.MovementRegisterReader]. Tenant-scoped via TxScopeTenant:
// a read joins the caller's transaction or opens one REPEATABLE READ tenant transaction with the explicit
// tenantID (ADR 0062), so the walk and the page's rows see one snapshot.
type MovementRegisterReader struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewMovementRegisterReader constructs a MovementRegisterReader.
func NewMovementRegisterReader(pool *pgxpool.Pool, tx *pg.Transactor) *MovementRegisterReader {
	return &MovementRegisterReader{tx: tx, q: db.New(pool)}
}

var _ query.MovementRegisterReader = (*MovementRegisterReader)(nil)

// ListRegister satisfies [query.MovementRegisterReader]: a walk of an (occurred_at, id) index under the list
// scan budget ([pagination.ScanBudget]), then the page's rows by id.
func (r *MovementRegisterReader) ListRegister(ctx context.Context, tenantID tenant.ID, f query.MovementRegisterFilter, sort listquery.Sort, cursor pagination.Cursor, limit int) (query.MovementRegisterScan, error) {
	a, err := movementWalkArgs(tenantID, f, sort, cursor)
	if err != nil {
		return query.MovementRegisterScan{}, err
	}
	walk, residual := movementWalkOf(f, sort)
	a.HasResidual = residual
	a.ScanBudget = int32(pagination.ScanBudget)
	a.PageSize = int32(limit) //nolint:gosec // G115: a clamped page size + 1
	var scan query.MovementRegisterScan
	err = r.tx.JoinTxPgxTenantSnapshot(ctx, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, qerr := walk(ctx, q, a)
		if qerr != nil {
			return qerr
		}
		keys, stop := pagination.ResolveWalk(movementWalkRows(rows), limit, pagination.ScanBudget)
		if stop != nil {
			next := stop.Cursor(sort)
			scan.Resume = &next
		}
		scan.Rows, qerr = registerMovementsByKeys(ctx, q, a.WalkTenant, keys)
		return qerr
	})
	if err != nil {
		return query.MovementRegisterScan{}, fmt.Errorf("movement register: %w", err)
	}
	return scan, nil
}

// movementWalkArgs binds the filters and the keyset bound. The first page starts at the sort's bound (never a
// NULL arm): above every row for newest first, below every row for oldest first.
func movementWalkArgs(tenantID tenant.ID, f query.MovementRegisterFilter, sort listquery.Sort, c pagination.Cursor) (db.WalkMovementsDescParams, error) {
	var a db.WalkMovementsDescParams
	a.Types = make([]string, len(f.Types))
	for i, t := range f.Types {
		a.Types[i] = string(t)
	}
	at, id := pagination.FirstPageSortValue(), uuid.Max
	if !sort.Desc() {
		at, id = time.Time{}, uuid.Nil
	}
	if c.ID != "" {
		var err error
		if id, err = uuid.Parse(c.ID); err != nil {
			return a, fmt.Errorf("movement register: cursor id: %w", err)
		}
		at = c.SortValue
	}
	a.CursorAt, a.CursorID = pgconv.PgRequiredTimestamp(at), pgconv.PgUUID(id)
	a.OccurredFrom, a.OccurredBefore = pgconv.PgTimestamp(orZero(f.OccurredFrom)), pgconv.PgTimestamp(orZero(f.OccurredBefore))
	for _, v := range []struct {
		name, raw string
		into      *pgtype.UUID
	}{{"tenant", tenantID.String(), &a.WalkTenant}, {"product", f.ProductID, &a.ProductID}, {"batch", f.BatchID, &a.BatchID}} {
		if v.raw == "" {
			continue
		}
		parsed, err := uuid.Parse(v.raw)
		if err != nil {
			return a, fmt.Errorf("movement register: %s id: %w", v.name, err)
		}
		*v.into = pgconv.PgUUID(parsed)
	}
	return a, nil
}

// movementWalk runs one walk statement. Every walk binds the same parameters and answers the same columns.
type movementWalk func(ctx context.Context, q *db.Queries, a db.WalkMovementsDescParams) ([]db.WalkMovementsDescRow, error)

// movementWalkOf picks the walk whose index serves the most selective filter asked (a batch, else a medicine,
// else a single type, else the company) and says whether any filter is left over that index.
func movementWalkOf(f query.MovementRegisterFilter, sort listquery.Sort) (movementWalk, bool) {
	var newest, oldest movementWalk
	var residual bool
	switch {
	case f.BatchID != "":
		newest, oldest, residual = walkMovementsOfBatchDesc, walkMovementsOfBatchAsc, f.ProductID != "" || len(f.Types) > 0
	case f.ProductID != "":
		newest, oldest, residual = walkMovementsOfProductDesc, walkMovementsOfProductAsc, len(f.Types) > 0
	case len(f.Types) == 1:
		newest, oldest = walkMovementsOfTypeDesc, walkMovementsOfTypeAsc
	default:
		newest, oldest, residual = walkMovementsDesc, walkMovementsAsc, len(f.Types) > 0
	}
	if sort.Desc() {
		return newest, residual
	}
	return oldest, residual
}

// movementWalkRows are a walk's rows as [pagination.ResolveWalk] reads them.
func movementWalkRows(rows []db.WalkMovementsDescRow) []pagination.WalkRow[query.MovementKey] {
	out := make([]pagination.WalkRow[query.MovementKey], len(rows))
	for i, x := range rows {
		out[i] = pagination.WalkRow[query.MovementKey]{
			Key:     query.MovementKey{ID: idString(x.ID), OccurredAt: pgconv.TimeFromPg(x.OccurredAt)},
			Matched: x.Matched, IsLast: x.IsLast, Scanned: x.Scanned, N: x.N,
		}
	}
	return out
}

func walkMovementsDesc(ctx context.Context, q *db.Queries, a db.WalkMovementsDescParams) ([]db.WalkMovementsDescRow, error) {
	return q.WalkMovementsDesc(ctx, a)
}

// sameWalk adapts another walk's generated parameter and row types, which have the same fields.
func sameWalk[R any](rows []R, err error, convert func(R) db.WalkMovementsDescRow) ([]db.WalkMovementsDescRow, error) {
	out := make([]db.WalkMovementsDescRow, len(rows))
	for i, x := range rows {
		out[i] = convert(x)
	}
	return out, err
}

func walkMovementsAsc(ctx context.Context, q *db.Queries, a db.WalkMovementsDescParams) ([]db.WalkMovementsDescRow, error) {
	rows, err := q.WalkMovementsAsc(ctx, db.WalkMovementsAscParams(a))
	return sameWalk(rows, err, func(x db.WalkMovementsAscRow) db.WalkMovementsDescRow { return db.WalkMovementsDescRow(x) })
}

func walkMovementsOfTypeDesc(ctx context.Context, q *db.Queries, a db.WalkMovementsDescParams) ([]db.WalkMovementsDescRow, error) {
	rows, err := q.WalkMovementsOfTypeDesc(ctx, db.WalkMovementsOfTypeDescParams(a))
	return sameWalk(rows, err, func(x db.WalkMovementsOfTypeDescRow) db.WalkMovementsDescRow { return db.WalkMovementsDescRow(x) })
}

func walkMovementsOfTypeAsc(ctx context.Context, q *db.Queries, a db.WalkMovementsDescParams) ([]db.WalkMovementsDescRow, error) {
	rows, err := q.WalkMovementsOfTypeAsc(ctx, db.WalkMovementsOfTypeAscParams(a))
	return sameWalk(rows, err, func(x db.WalkMovementsOfTypeAscRow) db.WalkMovementsDescRow { return db.WalkMovementsDescRow(x) })
}

func walkMovementsOfProductDesc(ctx context.Context, q *db.Queries, a db.WalkMovementsDescParams) ([]db.WalkMovementsDescRow, error) {
	rows, err := q.WalkMovementsOfProductDesc(ctx, db.WalkMovementsOfProductDescParams(a))
	return sameWalk(rows, err, func(x db.WalkMovementsOfProductDescRow) db.WalkMovementsDescRow { return db.WalkMovementsDescRow(x) })
}

func walkMovementsOfProductAsc(ctx context.Context, q *db.Queries, a db.WalkMovementsDescParams) ([]db.WalkMovementsDescRow, error) {
	rows, err := q.WalkMovementsOfProductAsc(ctx, db.WalkMovementsOfProductAscParams(a))
	return sameWalk(rows, err, func(x db.WalkMovementsOfProductAscRow) db.WalkMovementsDescRow { return db.WalkMovementsDescRow(x) })
}

func walkMovementsOfBatchDesc(ctx context.Context, q *db.Queries, a db.WalkMovementsDescParams) ([]db.WalkMovementsDescRow, error) {
	rows, err := q.WalkMovementsOfBatchDesc(ctx, db.WalkMovementsOfBatchDescParams(a))
	return sameWalk(rows, err, func(x db.WalkMovementsOfBatchDescRow) db.WalkMovementsDescRow { return db.WalkMovementsDescRow(x) })
}

func walkMovementsOfBatchAsc(ctx context.Context, q *db.Queries, a db.WalkMovementsDescParams) ([]db.WalkMovementsDescRow, error) {
	rows, err := q.WalkMovementsOfBatchAsc(ctx, db.WalkMovementsOfBatchAscParams(a))
	return sameWalk(rows, err, func(x db.WalkMovementsOfBatchAscRow) db.WalkMovementsDescRow { return db.WalkMovementsDescRow(x) })
}

// registerMovementsByKeys reads the movements of the keys a walk answered, in the keys' order. The ledger is
// append-only and the walk shares this snapshot, so every key has its row.
func registerMovementsByKeys(ctx context.Context, q *db.Queries, tid pgtype.UUID, keys []query.MovementKey) ([]query.MovementRegisterView, error) {
	out := make([]query.MovementRegisterView, 0, len(keys))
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
	rows, err := q.ListRegisterMovementsByIDs(ctx, db.ListRegisterMovementsByIDsParams{TenantID: tid, Ids: ids})
	if err != nil {
		return nil, err
	}
	byID := make(map[string]query.MovementRegisterView, len(rows))
	for _, x := range rows {
		view := query.NewMovementView(rowToMovement(x.InventoryStockMovement))
		byID[view.ID] = query.MovementRegisterView{MovementView: view, BatchNumber: x.BatchNumber, ProductName: x.ProductName}
	}
	for _, k := range keys {
		if row, ok := byID[k.ID]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}
