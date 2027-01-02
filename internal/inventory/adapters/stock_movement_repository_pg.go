package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters/db"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// StockMovementRepository is the pgx/sqlc-backed [stockmovement.Repository].
// Append-only (no UpdateByID). Joins the surrounding UoW tx so the
// multi-aggregate write (Batch UPDATE + Movement INSERT) is single-tx (ADR 0008).
type StockMovementRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewStockMovementRepository constructs a StockMovementRepository.
func NewStockMovementRepository(pool *pgxpool.Pool, tx *pg.Transactor) *StockMovementRepository {
	return &StockMovementRepository{pool: pool, tx: tx, q: db.New(pool)}
}

// Add satisfies [stockmovement.Repository]. Joins surrounding UoW tx;
// GUC bound from m.TenantID() (ADR 0062).
func (r *StockMovementRepository) Add(ctx context.Context, m *stockmovement.Movement) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, m)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(m.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, m)
	})
}

func (r *StockMovementRepository) addOnTx(ctx context.Context, tx pgx.Tx, m *stockmovement.Movement) error {
	q := r.q.WithTx(tx)
	if err := insertMovementRow(ctx, q, m); err != nil {
		return err
	}
	return drainMovementEvents(ctx, tx, m)
}

// GetByID satisfies [stockmovement.Repository]. GUC bound from tenantID (ADR 0062).
func (r *StockMovementRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id stockmovement.ID) (*stockmovement.Movement, error) {
	var out *stockmovement.Movement
	err := r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		mid, perr := uuid.Parse(id.String())
		if perr != nil {
			return fmt.Errorf("movement repo: parse id: %w", perr)
		}
		row, err := q.GetStockMovementByID(ctx, pgconv.PgUUID(mid))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return stockmovement.ErrNotFound
			}
			return fmt.Errorf("movement repo: get by id: %w", err)
		}
		out = rowToMovement(row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListByBatchPage satisfies [stockmovement.Repository]. Keyset on
// (occurred_at DESC, id DESC) via idx_movements_batch_keyset.
// GUC bound from tenantID (ADR 0062).
func (r *StockMovementRepository) ListByBatchPage(ctx context.Context, tenantID tenancy.ID, batchID batch.ID, req stockmovement.PageRequest) (pagination.Page[*stockmovement.Movement], error) {
	bid, err := uuid.Parse(batchID.String())
	if err != nil {
		return pagination.Page[*stockmovement.Movement]{}, fmt.Errorf("movement repo: parse batch id: %w", err)
	}

	cursorOccurredAt := pgconv.PgRequiredTimestamp(pagination.FirstPageSortValue())
	cursorID := pgconv.PgUUID(uuid.Max)
	if req.Cursor.ID != "" {
		cursorOccurredAt = pgconv.PgRequiredTimestamp(req.Cursor.SortValue)
		uid, perr := uuid.Parse(req.Cursor.ID)
		if perr != nil {
			return pagination.Page[*stockmovement.Movement]{}, fmt.Errorf("movement repo: parse cursor id: %w", perr)
		}
		cursorID = pgconv.PgUUID(uid)
	}
	filterType := string(req.Filter.Type)

	var out []*stockmovement.Movement
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, err := q.ListMovementsByBatchPage(ctx, db.ListMovementsByBatchPageParams{
			BatchID:          pgconv.PgUUID(bid),
			CursorOccurredAt: cursorOccurredAt,
			CursorID:         cursorID,
			Type:             filterType,
			//nolint:gosec // pageSize clamped to MaxPageSize (200)
			Limit: int32(req.PageSize + 1),
		})
		if err != nil {
			return fmt.Errorf("movement repo: list page: %w", err)
		}
		for _, row := range rows {
			out = append(out, rowToMovement(row))
		}
		return nil
	})
	if err != nil {
		return pagination.Page[*stockmovement.Movement]{}, err
	}
	page, err := pagination.BuildPage(out, req.PageSize, pagination.BindTenant(pagination.ListInventoryBatchMoves, tenantID), func(m *stockmovement.Movement) pagination.Cursor {
		return pagination.Cursor{SortValue: m.OccurredAt(), ID: m.ID().String()}
	})
	if err != nil {
		return pagination.Page[*stockmovement.Movement]{}, err
	}
	if page.Items == nil {
		page.Items = []*stockmovement.Movement{}
	}
	return page, nil
}

// ListOutstandingReservationsForOrder returns the net still-held reserved
// quantity per batch for an order — the release/consume handlers iterate these
// to know which batches to release/ship (ADR 0063 §4). Joins the ambient UoW
// tx when present. Satisfies command.ReservationLedger.
func (r *StockMovementRepository) ListOutstandingReservationsForOrder(ctx context.Context, tenantID tenancy.ID, orderRef string) ([]stockmovement.OutstandingReservation, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("movement repo: parse tenant id: %w", err)
	}
	ref := orderRef
	run := func(ctx context.Context, tx pgx.Tx) ([]stockmovement.OutstandingReservation, error) {
		rows, qerr := r.q.WithTx(tx).ListOutstandingReservationsForSource(ctx, db.ListOutstandingReservationsForSourceParams{
			TenantID:        pgconv.PgUUID(tid),
			SourceReference: &ref,
		})
		if qerr != nil {
			return nil, fmt.Errorf("movement repo: list outstanding reservations: %w", qerr)
		}
		out := make([]stockmovement.OutstandingReservation, 0, len(rows))
		for _, row := range rows {
			out = append(out, stockmovement.OutstandingReservation{
				BatchID:   batch.ID(pgconv.UUIDFromPg(row.BatchID).String()),
				ProductID: product.ID(pgconv.UUIDFromPg(row.ProductID).String()),
				Quantity:  row.NetReserved,
			})
		}
		return out, nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	var out []stockmovement.OutstandingReservation
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		got, qerr := run(ctx, tx)
		if qerr != nil {
			return qerr
		}
		out = got
		return nil
	})
	return out, err
}

// ListPickingLines satisfies [query.PickingListReader].
func (r *StockMovementRepository) ListPickingLines(ctx context.Context, tenantID tenancy.ID, orderRef string) ([]query.PickingLine, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("movement repo: parse tenant id: %w", err)
	}
	var out []query.PickingLine
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListPickingLinesForOrder(ctx, db.ListPickingLinesForOrderParams{
			TenantID:        pgconv.PgUUID(tid),
			SourceReference: &orderRef,
		})
		if qerr != nil {
			return fmt.Errorf("movement repo: list picking lines: %w", qerr)
		}
		out = make([]query.PickingLine, 0, len(rows))
		for _, row := range rows {
			out = append(out, query.PickingLine{
				ProductName: row.ProductName, BatchNumber: row.BatchNumber,
				ExpiryDate: row.ExpiryDate.Time, Quantity: row.Quantity,
			})
		}
		return nil
	})
	return out, err
}

// CountUnsellableBatchesHeldByOrder counts the batches an order still holds units on
// that expire before minSellable, the first expiry that may still be sold. Joins the
// ambient tx when present, else opens its own tenant-scoped read tx. Satisfies
// query.HeldStockReader.
func (r *StockMovementRepository) CountUnsellableBatchesHeldByOrder(ctx context.Context, tenantID tenancy.ID, orderRef string, minSellable time.Time) (int64, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return 0, fmt.Errorf("movement repo: parse tenant id: %w", err)
	}
	ref := orderRef
	run := func(ctx context.Context, tx pgx.Tx) (int64, error) {
		return r.q.WithTx(tx).CountUnsellableBatchesHeldByOrder(ctx, db.CountUnsellableBatchesHeldByOrderParams{
			TenantID:        pgconv.PgUUID(tid),
			MinSellable:     pgconv.PgDate(minSellable),
			SourceReference: &ref,
		})
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	var n int64
	err = r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		got, qerr := run(ctx, tx)
		if qerr != nil {
			return fmt.Errorf("movement repo: count expired held batches: %w", qerr)
		}
		n = got
		return nil
	})
	return n, err
}

// FirstHeldBatchMissingForInvoice answers a batch the order still holds units on that misses its batch
// number or its printed MRP, and that field (a missing number first, then the lowest batch number). Joins the ambient tx when present, else opens its own tenant-scoped
// read tx. Satisfies query.HeldInvoiceGapReader.
func (r *StockMovementRepository) FirstHeldBatchMissingForInvoice(ctx context.Context, tenantID tenancy.ID, orderRef string) (query.HeldGap, bool, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return query.HeldGap{}, false, fmt.Errorf("movement repo: parse tenant id: %w", err)
	}
	ref := orderRef
	var (
		out   query.HeldGap
		found bool
	)
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).FirstHeldBatchMissingForInvoice(ctx, db.FirstHeldBatchMissingForInvoiceParams{TenantID: pgconv.PgUUID(tid), SourceReference: &ref})
		if qerr != nil {
			return fmt.Errorf("movement repo: held batch missing for the invoice: %w", qerr)
		}
		if len(rows) > 0 {
			out, found = query.HeldGap{Batch: query.BatchRef{ID: pgconv.UUIDFromPg(rows[0].ID).String(), Number: rows[0].BatchNumber}, Field: rows[0].MissingField}, true
		}
		return nil
	})
	return out, found, err
}

// ----- Helpers ---------------------------------------------------------------

func insertMovementRow(ctx context.Context, q *db.Queries, m *stockmovement.Movement) error {
	mid, err := uuid.Parse(m.ID().String())
	if err != nil {
		return fmt.Errorf("stock movement repo: parse id: %w", err)
	}
	bid, err := uuid.Parse(m.BatchID().String())
	if err != nil {
		return fmt.Errorf("stock movement repo: parse batch_id: %w", err)
	}
	pid, err := uuid.Parse(m.ProductID().String())
	if err != nil {
		return fmt.Errorf("stock movement repo: parse product_id: %w", err)
	}
	tid, err := uuid.Parse(m.TenantID().String())
	if err != nil {
		return fmt.Errorf("stock movement repo: parse tenant_id: %w", err)
	}
	aid, err := uuid.Parse(m.ActorMembershipID().String())
	if err != nil {
		return fmt.Errorf("stock movement repo: parse actor_membership_id: %w", err)
	}
	var reverses pgtype.UUID
	if id := m.ReversesMovementID(); id != "" {
		if reverses, err = pgconv.ParseUUID("reversed movement id", id.String()); err != nil {
			return fmt.Errorf("stock movement repo: %w", err)
		}
	}
	err = q.InsertStockMovement(ctx, db.InsertStockMovementParams{
		ID:                  pgconv.PgUUID(mid),
		BatchID:             pgconv.PgUUID(bid),
		ProductID:           pgconv.PgUUID(pid),
		TenantID:            pgconv.PgUUID(tid),
		Type:                string(m.Type()),
		Quantity:            m.Quantity(),
		QuantityOnHandAfter: m.QuantityOnHandAfter(),
		Reason:              m.Reason(),
		ActorMembershipID:   pgconv.PgUUID(aid),
		SourceReference:     m.SourceReference(),
		OccurredAt:          pgconv.PgRequiredTimestamp(m.OccurredAt()),
		Correctable:         m.Correctable(),
		ReversesMovementID:  reverses,
	})
	if isUniqueViolationOn(err, "uq_stock_movements_reverses") {
		return stockmovement.ErrAlreadyReversed
	}
	return err
}

func drainMovementEvents(ctx context.Context, tx pgx.Tx, m *stockmovement.Movement) error {
	evs := m.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	tid, err := uuid.Parse(m.TenantID().String())
	if err != nil {
		return err
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return fmt.Errorf("movement repo: map events: %w", err)
	}
	return writeOutboxEvents(ctx, tx, tid, mapped)
}

func rowToMovement(row db.InventoryStockMovement) *stockmovement.Movement {
	mid := stockmovement.ID(pgconv.UUIDFromPg(row.ID).String())
	bid := batch.ID(pgconv.UUIDFromPg(row.BatchID).String())
	pid := product.ID(pgconv.UUIDFromPg(row.ProductID).String())
	tid := tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String())
	var aid memberid.ID // NULL when LeadKart staff posted an imported opening stock (operator_person_id)
	if row.ActorMembershipID.Valid {
		aid = memberid.ID(pgconv.UUIDFromPg(row.ActorMembershipID).String())
	}
	return stockmovement.UnmarshalFromDB(stockmovement.Snapshot{
		ID:                  mid,
		BatchID:             bid,
		ProductID:           pid,
		TenantID:            tid,
		Type:                batch.MovementType(row.Type),
		Quantity:            row.Quantity,
		QuantityOnHandAfter: row.QuantityOnHandAfter,
		Reason:              row.Reason,
		ActorMembershipID:   aid,
		OperatorPersonID:    pgconv.UUIDFromPg(row.OperatorPersonID),
		SourceReference:     row.SourceReference,
		OccurredAt:          pgconv.TimeFromPg(row.OccurredAt),
		Correctable:         row.Correctable,
		ReversesMovementID:  reversedID(row.ReversesMovementID),
	})
}

func reversedID(id pgtype.UUID) stockmovement.ID {
	if !id.Valid {
		return ""
	}
	return stockmovement.ID(pgconv.UUIDFromPg(id).String())
}

// ListByReference satisfies [stockmovement.Repository]: oldest first.
func (r *StockMovementRepository) ListByReference(ctx context.Context, tenantID tenancy.ID, sourceReference string) ([]*stockmovement.Movement, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("movement repo: %w", err)
	}
	var out []*stockmovement.Movement
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ListMovementsByReference(ctx, db.ListMovementsByReferenceParams{TenantID: tid, SourceReference: &sourceReference})
		if qerr != nil {
			return fmt.Errorf("movement repo: by reference: %w", qerr)
		}
		for _, row := range rows {
			out = append(out, rowToMovement(row))
		}
		return nil
	})
	return out, err
}

// ListReversed satisfies [stockmovement.Repository]: which of ids the ledger already reverses.
func (r *StockMovementRepository) ListReversed(ctx context.Context, tenantID tenancy.ID, ids []stockmovement.ID) (map[stockmovement.ID]bool, error) {
	texts := make([]string, len(ids))
	for i, id := range ids {
		texts[i] = id.String()
	}
	found, err := r.findAmong(ctx, tenantID, texts, func(ctx context.Context, q *db.Queries, tid pgtype.UUID, ids []pgtype.UUID) ([]pgtype.UUID, error) {
		return q.ListReversedMovements(ctx, db.ListReversedMovementsParams{TenantID: tid, Ids: ids})
	})
	if err != nil {
		return nil, err
	}
	out := make(map[stockmovement.ID]bool, len(found))
	for _, id := range found {
		out[reversedID(id)] = true
	}
	return out, nil
}

// UndoneMovements is which of ids are reversed, or have a reversal waiting for approval.
func (r *StockMovementRepository) UndoneMovements(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]bool, error) {
	found, err := r.findAmong(ctx, tenantID, ids, func(ctx context.Context, q *db.Queries, tid pgtype.UUID, ids []pgtype.UUID) ([]pgtype.UUID, error) {
		return q.ListUndoneMovements(ctx, db.ListUndoneMovementsParams{TenantID: tid, Ids: ids})
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(found))
	for _, id := range found {
		out[reversedID(id).String()] = true
	}
	return out, nil
}

func (r *StockMovementRepository) findAmong(ctx context.Context, tenantID tenancy.ID, ids []string,
	list func(context.Context, *db.Queries, pgtype.UUID, []pgtype.UUID) ([]pgtype.UUID, error),
) ([]pgtype.UUID, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("movement repo: %w", err)
	}
	keys := make([]pgtype.UUID, len(ids))
	for i, id := range ids {
		if keys[i], err = pgconv.ParseUUID("movement id", id); err != nil {
			return nil, fmt.Errorf("movement repo: %w", err)
		}
	}
	var out []pgtype.UUID
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		if out, qerr = list(ctx, r.q.WithTx(tx), tid, keys); qerr != nil {
			return fmt.Errorf("movement repo: reversals: %w", qerr)
		}
		return nil
	})
	return out, err
}

// AddMany satisfies [stockmovement.Repository]: the opening stock of one import chunk
// (stockmovement.NewImported, inbound only) in ONE multi-row statement (INSERT ... SELECT FROM unnest;
// never COPY, which row-level security refuses), in the ambient unit of work or a tenant-scoped
// transaction of its own. Each movement opens its batch, so its on-hand after is its quantity. A
// movement with events is refused (this path would lose them).
func (r *StockMovementRepository) AddMany(ctx context.Context, tenantID tenancy.ID, ms []*stockmovement.Movement) error {
	if len(ms) == 0 {
		return nil
	}
	rows, err := insertMovementsParams(tenantID, ms)
	if err != nil {
		return err
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertStockMovements(ctx, rows); err != nil {
			return fmt.Errorf("movement repo: insert many: %w", err)
		}
		return nil
	}
	if tx, ok := pg.TxFromContext(ctx); ok {
		return run(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), run)
}

// insertMovementsParams is the column arrays of [StockMovementRepository.AddMany], one element per
// movement; the author not set travels NULL, as a movement without a source reference.
func insertMovementsParams(tenantID tenancy.ID, ms []*stockmovement.Movement) (db.InsertStockMovementsParams, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return db.InsertStockMovementsParams{}, fmt.Errorf("movement repo: %w", err)
	}
	n := len(ms)
	rows := db.InsertStockMovementsParams{
		TenantID: tid, Ids: make([]pgtype.UUID, 0, n), BatchIds: make([]pgtype.UUID, 0, n), ProductIds: make([]pgtype.UUID, 0, n),
		Quantities: make([]int64, 0, n), Reasons: make([]string, 0, n), ActorMembershipIds: make([]pgtype.UUID, 0, n),
		OperatorPersonIds: make([]pgtype.UUID, 0, n), SourceReferences: make([]string, 0, n), OccurredAts: make([]pgtype.Timestamptz, 0, n),
	}
	for _, m := range ms {
		switch {
		case m.TenantID() != tenantID:
			return db.InsertStockMovementsParams{}, fmt.Errorf("movement repo: insert many: a movement of %s in the batch of %s", m.TenantID(), tenantID)
		case len(m.PullEvents()) > 0:
			return db.InsertStockMovementsParams{}, fmt.Errorf("movement repo: insert many: movement %s has events this path would lose", m.ID())
		case m.Type() != batch.MovementInbound || m.QuantityOnHandAfter() != m.Quantity():
			return db.InsertStockMovementsParams{}, fmt.Errorf("movement repo: insert many: movement %s is not the opening stock of its batch", m.ID())
		}
		ids := make([]pgtype.UUID, 3)
		for i, s := range []struct{ name, val string }{{"movement id", m.ID().String()}, {"batch id", m.BatchID().String()}, {"product id", m.ProductID().String()}} {
			if ids[i], err = pgconv.ParseUUID(s.name, s.val); err != nil {
				return db.InsertStockMovementsParams{}, fmt.Errorf("movement repo: %w", err)
			}
		}
		rows.Ids = append(rows.Ids, ids[0])
		rows.BatchIds = append(rows.BatchIds, ids[1])
		rows.ProductIds = append(rows.ProductIds, ids[2])
		rows.Quantities = append(rows.Quantities, m.Quantity())
		rows.Reasons = append(rows.Reasons, m.Reason())
		rows.ActorMembershipIds = append(rows.ActorMembershipIds, optionalUUID(m.ActorMembershipID().String()))
		rows.OperatorPersonIds = append(rows.OperatorPersonIds, pgconv.PgUUIDOrNull(m.OperatorPersonID()))
		var ref string // none travels NULL (NULLIF)
		if r := m.SourceReference(); r != nil {
			ref = *r
		}
		rows.SourceReferences = append(rows.SourceReferences, ref)
		rows.OccurredAts = append(rows.OccurredAts, pgconv.PgRequiredTimestamp(m.OccurredAt()))
	}
	return rows, nil
}
