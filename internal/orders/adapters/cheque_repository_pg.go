// cheque_repository_pg.go — the cheque register (migration 20261130040002). A cheque row, its
// allocations and its returns are one aggregate, written together. Every write also refreshes the
// receivables of the orders the cheque is allocated to (in_cheques_paise), in the same transaction, under
// the cheque customer's money lock the caller holds (the refresh checks it; receivables_pg.go). A cheque
// write locks no order: a cheque pays only its own customer's orders, and its payment and allocation
// inserts take only the KEY SHARE lock of their foreign keys.

package adapters

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// ChequeRepository is the pgx/sqlc-backed [cheque.Repository] and [query.ChequeReader].
// Tenant-scoped twice (TxScopeTenant semantics): statements filter tenant_id and the transaction
// binds the tenant GUC so RLS holds.
type ChequeRepository struct {
	pool *pgxpool.Pool
	tx   *pg.Transactor
	q    *db.Queries
}

// NewChequeRepository wires the repository.
func NewChequeRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ChequeRepository {
	return &ChequeRepository{pool: pool, tx: tx, q: db.New(pool)}
}

var (
	_ cheque.Repository  = (*ChequeRepository)(nil)
	_ query.ChequeReader = (*ChequeRepository)(nil)
)

// runTx joins the transaction on ctx (a second pooled connection taken while the caller holds
// one deadlocks the pool), else runs fn in a fresh tenant-scoped one.
func (r *ChequeRepository) runTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), fn)
}

func dateOut(p pgtype.Date) *time.Time {
	if !p.Valid {
		return nil
	}
	t := p.Time.UTC()
	return &t
}

// Add inserts the cheque with its allocations.
func (r *ChequeRepository) Add(ctx context.Context, c *cheque.Cheque) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, c)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(c.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, c)
	})
}

func (r *ChequeRepository) addOnTx(ctx context.Context, tx pgx.Tx, c *cheque.Cheque) error {
	q := r.q.WithTx(tx)
	ids, err := chequeIDs(c)
	if err != nil {
		return err
	}
	if err := q.InsertCheque(ctx, db.InsertChequeParams{
		ID: ids.id, TenantID: ids.tenant, CustomerLeadID: ids.lead, ChequeNumber: c.Number(), DraweeBank: c.DraweeBank(),
		DraweeKey: c.DraweeKey(), DraweeIfsc: c.DraweeIFSC(), DraweeMicr: c.DraweeMICR(), DrawerName: c.DrawerName(),
		AmountPaise: c.AmountPaise(), ChequeDate: pgconv.PgDate(c.ChequeDate()), ReceivedOn: pgconv.PgDate(c.ReceivedOn()),
		State: string(c.State()), Presentations: int32(c.Presentations()), //nolint:gosec // a handful at most
		Notes: c.Notes(), RecordedBy: ids.by, RecordedAt: pgconv.PgRequiredTimestamp(c.RecordedAt()),
	}); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_orders_cheques_active_number" {
			return cheque.ErrDuplicate
		}
		return fmt.Errorf("orders repo: insert cheque: %w", err)
	}
	if err := writeAllocationsAndRefresh(ctx, tx, q, c, ids, nil); err != nil {
		return err
	}
	return drainChequeEvents(ctx, tx, c)
}

// chequeChildren is the allocations and returns a cheque had when it was loaded: a write rewrites only
// what changed (review RCV-M6).
type chequeChildren struct {
	allocs  []cheque.Allocation
	returns []cheque.Return
	// corrections only grow: the ones past this count are new.
	corrections int
}

func childrenOf(c *cheque.Cheque) *chequeChildren {
	return &chequeChildren{allocs: c.Allocations(), returns: c.Returns(), corrections: len(c.Corrections())}
}

func sameAllocations(a, b []cheque.Allocation) bool {
	key := func(x cheque.Allocation, y cheque.Allocation) int { return strings.Compare(x.OrderID, y.OrderID) }
	a, b = slices.Clone(a), slices.Clone(b)
	slices.SortFunc(a, key)
	slices.SortFunc(b, key)
	return slices.EqualFunc(a, b, func(x, y cheque.Allocation) bool { return x.OrderID == y.OrderID && x.AmountPaise == y.AmountPaise })
}

func sameDate(a, b *time.Time) bool { return (a == nil) == (b == nil) && (a == nil || a.Equal(*b)) }

// sameReturn compares the facts a later step can change (the notice, settlement and complaint dates).
func sameReturn(a, b cheque.Return) bool {
	return a.Presentation == b.Presentation && sameDate(a.NoticeSentOn, b.NoticeSentOn) && sameDate(a.NoticeServedOn, b.NoticeServedOn) &&
		sameDate(a.SettledOn, b.SettledOn) && sameDate(a.ComplaintFiledOn, b.ComplaintFiledOn)
}

func returnChanged(r cheque.Return, prior *chequeChildren) bool {
	if prior == nil {
		return true
	}
	for _, p := range prior.returns {
		if p.Presentation == r.Presentation {
			return !sameReturn(p, r)
		}
	}
	return true
}

// drainChequeEvents writes the domain events the cheque recorded to the outbox, in the
// transaction that persisted it: the five that cross modules (recorded, deposited, cleared,
// bounced, notice sent) as integration events, the rest suppressed by the mapping. A persisted
// change with no event is a bug (Tasks and Notifications would never hear of a bounce).
func drainChequeEvents(ctx context.Context, tx pgx.Tx, c *cheque.Cheque) error {
	evs := c.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	tid, err := uuid.Parse(c.TenantID().String())
	if err != nil {
		return fmt.Errorf("orders repo: parse tenant id: %w", err)
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	return drainEventsToOutbox(ctx, tx, tid, asAny)
}

// GetByID returns the cheque with its allocations and returns, or [cheque.ErrNotFound].
func (r *ChequeRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id cheque.ID) (*cheque.Cheque, error) {
	var out *cheque.Cheque
	err := r.runTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		c, err := r.load(ctx, r.q.WithTx(tx), tenantID, id, false)
		out = c
		return err
	})
	return out, err
}

// ListByIDs satisfies [cheque.Repository]: the named cheques, unlocked, in id order, in one read (a deposit slip takes
// their customers' money locks before it locks any cheque). An id that names no cheque of the company is absent.
func (r *ChequeRepository) ListByIDs(ctx context.Context, tenantID tenancy.ID, ids []cheque.ID) ([]*cheque.Cheque, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	list := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		u, perr := uuid.Parse(id.String())
		if perr != nil {
			continue // a malformed id names nothing
		}
		list = append(list, pgconv.PgUUID(u))
	}
	var out []*cheque.Cheque
	err = r.runTx(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		rows, qerr := q.ListChequesByIDs(ctx, db.ListChequesByIDsParams{TenantID: tid, Ids: list})
		if qerr != nil {
			return fmt.Errorf("orders repo: list cheques: %w", qerr)
		}
		if len(rows) == 0 {
			return nil
		}
		out, qerr = r.hydrate(ctx, q, tid, rows)
		return qerr
	})
	return out, err
}

// UpdateByID loads the cheque FOR NO KEY UPDATE (GetChequeForUpdate), runs fn and persists on (true, nil).
func (r *ChequeRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id cheque.ID, fn func(*cheque.Cheque) (bool, error)) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, tenantID, id, fn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, tenantID, id, fn)
	})
}

func (r *ChequeRepository) updateOnTx(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, id cheque.ID, fn func(*cheque.Cheque) (bool, error)) error {
	q := r.q.WithTx(tx)
	c, err := r.load(ctx, q, tenantID, id, true)
	if err != nil {
		return err
	}
	prior := childrenOf(c)
	persist, err := fn(c)
	if err != nil || !persist {
		return err
	}
	ids, err := chequeIDs(c)
	if err != nil {
		return err
	}
	if err := q.UpdateChequeState(ctx, db.UpdateChequeStateParams{
		State: string(c.State()), Presentations: int32(c.Presentations()), //nolint:gosec // a handful at most
		DepositedOn: datePtr(c.DepositedOn()), ClearedOn: datePtr(c.ClearedOn()), BouncedOn: datePtr(c.BouncedOn()),
		ReturnedOn: datePtr(c.ReturnedOn()), ReturnedReason: c.ReturnedReason(),
		TenantID: ids.tenant, ID: ids.id,
	}); err != nil {
		return fmt.Errorf("orders repo: update cheque: %w", err)
	}
	if err := writeAllocationsAndRefresh(ctx, tx, q, c, ids, prior); err != nil {
		return err
	}
	return drainChequeEvents(ctx, tx, c)
}

// optionalUUID is NULL for "" and the parsed id otherwise.
func optionalUUID(what, s string) (pgtype.UUID, error) {
	if s == "" {
		return pgtype.UUID{}, nil
	}
	return parseUUID(what, s)
}

// optionalID is "" for NULL.
func optionalID(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return pgconv.UUIDFromPg(u).String()
}

type chequeIDsOf struct{ id, tenant, lead, by pgtype.UUID }

func chequeIDs(c *cheque.Cheque) (chequeIDsOf, error) {
	var out chequeIDsOf
	for _, p := range []struct {
		dst  *pgtype.UUID
		what string
		val  string
	}{{&out.id, "cheque id", c.ID().String()}, {&out.tenant, "tenant id", c.TenantID().String()},
		{&out.lead, "customer lead id", c.CustomerLeadID()}, {&out.by, "membership id", string(c.CreatedBy())}} {
		id, err := uuid.Parse(p.val)
		if err != nil {
			return out, fmt.Errorf("orders repo: parse %s: %w", p.what, err)
		}
		*p.dst = pgconv.PgUUID(id)
	}
	return out, nil
}

// allocationOrders is the sorted, distinct set of the orders whose receivable the cheque feeds: those it
// is allocated to and those its returns charged the bounce charge to, plus extra.
func allocationOrders(c *cheque.Cheque, extra []string) []string {
	set := slices.Clone(extra)
	for _, a := range c.Allocations() {
		set = append(set, a.OrderID)
	}
	for _, r := range c.Returns() {
		if r.ChargedOrderID != "" {
			set = append(set, r.ChargedOrderID)
		}
	}
	slices.Sort(set)
	return slices.Compact(set)
}

// writeAllocations rewrites the cheque's allocations when they changed since prior (nil for a new
// cheque), each line stamped with the member who allocated it.
func writeAllocations(ctx context.Context, q *db.Queries, c *cheque.Cheque, ids chequeIDsOf, prior *chequeChildren) error {
	if prior != nil && sameAllocations(prior.allocs, c.Allocations()) {
		return nil
	}
	if err := q.DeleteChequeAllocations(ctx, db.DeleteChequeAllocationsParams{TenantID: ids.tenant, ChequeID: ids.id}); err != nil {
		return fmt.Errorf("orders repo: clear cheque allocations: %w", err)
	}
	for _, a := range c.Allocations() {
		oid, err := parseUUID("allocation order id", a.OrderID)
		if err != nil {
			return err
		}
		by := ids.by
		if a.By != "" {
			if by, err = parseUUID("allocation member id", string(a.By)); err != nil {
				return err
			}
		}
		if err := q.InsertChequeAllocation(ctx, db.InsertChequeAllocationParams{
			TenantID: ids.tenant, ChequeID: ids.id, OrderID: oid, AmountPaise: a.AmountPaise, CreatedBy: by,
		}); err != nil {
			return fmt.Errorf("orders repo: insert cheque allocation: %w", err)
		}
	}
	return nil
}

// writeAllocationsAndRefresh writes what changed of the cheque's allocations and returns since prior
// (everything for a new cheque), then refreshes the receivable of every order the cheque fed before or
// feeds now (the caller holds the customer's money lock).
func writeAllocationsAndRefresh(ctx context.Context, tx pgx.Tx, q *db.Queries, c *cheque.Cheque, ids chequeIDsOf, prior *chequeChildren) error {
	if err := writeAllocations(ctx, q, c, ids, prior); err != nil {
		return err
	}
	var before []string
	if prior != nil {
		before = allocationOrders(cheque.UnmarshalFromDB(cheque.Snapshot{Allocations: prior.allocs, Returns: prior.returns}), nil)
	}
	for _, rt := range c.Returns() {
		if !returnChanged(rt, prior) {
			continue
		}
		charged, err := optionalUUID("charged order id", rt.ChargedOrderID)
		if err != nil {
			return err
		}
		by := ids.by
		if rt.RecordedBy != "" {
			if by, err = parseUUID("return recorder id", string(rt.RecordedBy)); err != nil {
				return err
			}
		}
		if err := q.UpsertChequeReturn(ctx, db.UpsertChequeReturnParams{
			ID: pgconv.PgUUID(uuid.New()), TenantID: ids.tenant, ChequeID: ids.id, Presentation: int32(rt.Presentation), //nolint:gosec // a handful at most
			Reason: string(rt.Reason), S138Eligible: rt.S138Eligible, MemoReceivedOn: pgconv.PgDate(rt.MemoReceivedOn),
			BankChargePaise: rt.BankChargePaise, CustomerChargePaise: rt.CustomerChargePaise, ChargedOrderID: charged, RecordedBy: by,
			RecordedAt: pgconv.PgRequiredTimestamp(rt.RecordedAt), NoticeSentOn: datePtr(rt.NoticeSentOn),
			NoticeServedOn: datePtr(rt.NoticeServedOn), SettledOn: datePtr(rt.SettledOn), ComplaintFiledOn: datePtr(rt.ComplaintFiledOn),
		}); err != nil {
			return fmt.Errorf("orders repo: upsert cheque return: %w", err)
		}
	}
	var stored int
	if prior != nil {
		stored = prior.corrections
	}
	for _, x := range c.Corrections()[stored:] {
		by, err := parseUUID("correction member id", string(x.By))
		if err != nil {
			return err
		}
		if err := q.InsertChequeCorrection(ctx, db.InsertChequeCorrectionParams{
			ID: pgconv.PgUUID(uuid.New()), TenantID: ids.tenant, ChequeID: ids.id, Step: string(x.Step),
			Presentation: int32(x.Presentation), //nolint:gosec // a handful at most
			UndoneDate:   pgconv.PgDate(x.UndoneDate), Reason: x.Reason, RecordedBy: by, RecordedAt: pgconv.PgRequiredTimestamp(x.At),
		}); err != nil {
			return fmt.Errorf("orders repo: insert cheque correction: %w", err)
		}
	}
	for _, o := range allocationOrders(c, before) {
		oid, err := uuid.Parse(o)
		if err != nil {
			return fmt.Errorf("orders repo: parse allocation order id %q: %w", o, err)
		}
		if err := refreshReceivable(ctx, tx, ids.tenant, pgconv.PgUUID(oid)); err != nil {
			return err
		}
	}
	return oweChargesOfReturns(ctx, tx, ids.tenant, c, prior)
}

// oweChargesOfReturns posts the charge of each changed return whose order already stands cancelled without a bill.
func oweChargesOfReturns(ctx context.Context, tx pgx.Tx, tenantID pgtype.UUID, c *cheque.Cheque, prior *chequeChildren) error {
	for _, rt := range c.Returns() {
		if rt.CustomerChargePaise == 0 || !returnChanged(rt, prior) {
			continue
		}
		charged, err := parseUUID("charged order id", rt.ChargedOrderID)
		if err != nil {
			return err
		}
		if err := oweBounceCharges(ctx, tx, tenantID, charged); err != nil {
			return err
		}
	}
	return nil
}

// load reads one cheque with its children; forUpdate takes the row lock first.
func (r *ChequeRepository) load(ctx context.Context, q *db.Queries, tenantID tenancy.ID, id cheque.ID, forUpdate bool) (*cheque.Cheque, error) {
	tid, err := uuid.Parse(tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("orders repo: parse tenant id: %w", err)
	}
	cid, err := uuid.Parse(id.String())
	if err != nil {
		return nil, cheque.ErrNotFound // a malformed id names nothing
	}
	var row db.OrdersCheque
	if forUpdate {
		row, err = q.GetChequeForUpdate(ctx, db.GetChequeForUpdateParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(cid)})
	} else {
		row, err = q.GetCheque(ctx, db.GetChequeParams{TenantID: pgconv.PgUUID(tid), ID: pgconv.PgUUID(cid)})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, cheque.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("orders repo: get cheque: %w", err)
	}
	got, err := r.hydrate(ctx, q, pgconv.PgUUID(tid), []db.OrdersCheque{row})
	if err != nil {
		return nil, err
	}
	return got[0], nil
}

// hydrate turns rows into aggregates with two reads for the whole batch (never one per row).
func (r *ChequeRepository) hydrate(ctx context.Context, q *db.Queries, tid pgtype.UUID, rows []db.OrdersCheque) ([]*cheque.Cheque, error) {
	idList := make([]pgtype.UUID, len(rows))
	for i, row := range rows {
		idList[i] = row.ID
	}
	allocs, err := q.ListChequeAllocations(ctx, db.ListChequeAllocationsParams{TenantID: tid, ChequeIds: idList})
	if err != nil {
		return nil, fmt.Errorf("orders repo: list cheque allocations: %w", err)
	}
	rets, err := q.ListChequeReturns(ctx, db.ListChequeReturnsParams{TenantID: tid, ChequeIds: idList})
	if err != nil {
		return nil, fmt.Errorf("orders repo: list cheque returns: %w", err)
	}
	fixes, err := q.ListChequeCorrections(ctx, db.ListChequeCorrectionsParams{TenantID: tid, ChequeIds: idList})
	if err != nil {
		return nil, fmt.Errorf("orders repo: list cheque corrections: %w", err)
	}
	byFix := map[string][]cheque.Correction{}
	for _, x := range fixes {
		k := pgconv.UUIDFromPg(x.ChequeID).String()
		byFix[k] = append(byFix[k], cheque.Correction{
			Step: cheque.Step(x.Step), Presentation: int(x.Presentation), UndoneDate: pgconv.TimeFromPgDate(x.UndoneDate), Reason: x.Reason,
			By: memberid.ID(pgconv.UUIDFromPg(x.CreatedByMembershipID).String()), At: pgconv.TimeFromPg(x.RecordedAt),
		})
	}
	byAlloc := map[string][]cheque.Allocation{}
	for _, a := range allocs {
		k := pgconv.UUIDFromPg(a.ChequeID).String()
		byAlloc[k] = append(byAlloc[k], cheque.Allocation{
			OrderID: pgconv.UUIDFromPg(a.OrderID).String(), AmountPaise: a.AmountPaise,
			By: memberid.ID(pgconv.UUIDFromPg(a.CreatedByMembershipID).String()),
		})
	}
	byRet := map[string][]cheque.Return{}
	for _, x := range rets {
		k := pgconv.UUIDFromPg(x.ChequeID).String()
		byRet[k] = append(byRet[k], cheque.Return{
			Presentation: int(x.Presentation), Reason: cheque.ReturnReason(x.Reason), S138Eligible: x.S138Eligible,
			MemoReceivedOn: pgconv.TimeFromPgDate(x.MemoReceivedOn), BankChargePaise: x.BankChargePaise,
			CustomerChargePaise: x.CustomerChargePaise, ChargedOrderID: optionalID(x.ChargedOrderID),
			RecordedBy: memberid.ID(pgconv.UUIDFromPg(x.CreatedByMembershipID).String()), NoticeSentOn: dateOut(x.NoticeSentOn), NoticeServedOn: dateOut(x.NoticeServedOn),
			SettledOn: dateOut(x.SettledOn), ComplaintFiledOn: dateOut(x.ComplaintFiledOn), RecordedAt: pgconv.TimeFromPg(x.RecordedAt),
		})
	}
	out := make([]*cheque.Cheque, 0, len(rows))
	for _, row := range rows {
		k := pgconv.UUIDFromPg(row.ID).String()
		out = append(out, cheque.UnmarshalFromDB(cheque.Snapshot{
			ID: cheque.ID(k), TenantID: tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
			CustomerLeadID: pgconv.UUIDFromPg(row.CustomerLeadID).String(), Number: row.ChequeNumber, DraweeBank: row.DraweeBank,
			DraweeIFSC: row.DraweeIfsc, DraweeMICR: row.DraweeMicr, DrawerName: row.DrawerName, AmountPaise: row.AmountPaise,
			ChequeDate: pgconv.TimeFromPgDate(row.ChequeDate), ReceivedOn: pgconv.TimeFromPgDate(row.ReceivedOn),
			State: cheque.State(row.State), Presentations: int(row.Presentations), DepositedOn: dateOut(row.DepositedOn),
			ClearedOn: dateOut(row.ClearedOn), BouncedOn: dateOut(row.BouncedOn), ReturnedOn: dateOut(row.ReturnedOn),
			ReturnedReason: row.ReturnedReason, Notes: row.Notes, Allocations: byAlloc[k], Returns: byRet[k], Corrections: byFix[k],
			CreatedBy: memberid.ID(pgconv.UUIDFromPg(row.CreatedByMembershipID).String()), RecordedAt: pgconv.TimeFromPg(row.RecordedAt),
		}))
	}
	return out, nil
}

// OrderRefs satisfies [query.ChequeReader]: the order and invoice numbers of the given orders, in one read.
func (r *ChequeRepository) OrderRefs(ctx context.Context, tenantID tenancy.ID, orderIDs []string) (map[string]query.OrderRef, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	ids := make([]pgtype.UUID, 0, len(orderIDs))
	for _, id := range orderIDs {
		u, perr := parseUUID("order id", id)
		if perr != nil {
			return nil, perr
		}
		ids = append(ids, u)
	}
	out := make(map[string]query.OrderRef, len(ids))
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).ChequeAllocationOrderRefs(ctx, db.ChequeAllocationOrderRefsParams{TenantID: tid, OrderIds: ids})
		if qerr != nil {
			return fmt.Errorf("orders repo: name the allocated orders: %w", qerr)
		}
		for _, row := range rows {
			out[pgconv.UUIDFromPg(row.ID).String()] = query.OrderRef{
				OrderNumber: documentnumber.Format(documentnumber.KindSalesOrder, row.NumberSeq), InvoiceNumber: row.InvoiceNumber,
			}
		}
		return nil
	})
	return out, err
}

// ListCheques satisfies [query.ChequeReader]: keyset in filter.Sort order, the cheque id breaking ties.
func (r *ChequeRepository) ListCheques(ctx context.Context, tenantID tenancy.ID, f query.ChequeFilter, cursor pagination.Cursor, limit int) ([]*cheque.Cheque, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	params, err := chequePageParams(tenantID, f, cursor, limit)
	if err != nil {
		return nil, err
	}
	var out []*cheque.Cheque
	// custom plans: every filter is optional, and a generic plan prices them all at one row and sorts the register
	err = r.tx.JoinTxPgxTenantCustomPlans(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		typed, qerr := listChequeRows(ctx, q, params)
		if qerr != nil {
			return fmt.Errorf("orders repo: list cheques: %w", qerr)
		}
		if len(typed) == 0 {
			return nil
		}
		out, qerr = r.hydrate(ctx, q, tid, typed)
		return qerr
	})
	return out, err
}

// chequePageParams binds one page of the register for filter.Sort's statement. It returns the params struct of that
// statement. The first page binds the order's own end.
func chequePageParams(tenantID tenancy.ID, f query.ChequeFilter, cursor pagination.Cursor, limit int) (any, error) {
	tid, err := parseTenantUUID(tenantID)
	if err != nil {
		return nil, err
	}
	lead := pgtype.UUID{}
	if f.CustomerLeadID != "" {
		if lead, err = parseUUID("customer lead id", f.CustomerLeadID); err != nil {
			return nil, err
		}
	}
	leadIDs, err := pgconv.ParseUUIDs("orders cheques: scoped lead id", f.LeadIDs)
	if err != nil {
		return nil, err
	}
	desc := f.Sort.Dir == listquery.Desc
	id := pgconv.PgUUID(uuid.Nil)
	if desc {
		id = pgconv.PgUUID(uuid.Max)
	}
	if cursor.ID != "" {
		if id, err = parseUUID("cursor id", cursor.ID); err != nil {
			return nil, err
		}
	}
	p := db.ListChequesPageParams{
		TenantID: tid, State: f.State, CustomerLeadID: lead, DueBy: datePtr(f.DueBy), DatedAfter: datePtr(f.DatedAfter),
		AmountMin: f.AmountMin, AmountMax: f.AmountMax, BankPrefix: f.BankPrefix, NumberPrefix: f.NumberPrefix,
		RestrictLeads: f.RestrictToLeads, LeadIds: leadIDs, CursorID: id,
		//nolint:gosec // limit is a clamped page size + 1 (at most 201)
		RowLimit: int32(limit),
	}
	if f.Sort.Key == query.ChequeSortAmount {
		amount := pagination.FirstPageNum(desc)
		if cursor.ID != "" && cursor.Num != nil {
			amount = *cursor.Num
		}
		return db.ListChequesByAmountDescParams{
			TenantID: p.TenantID, State: p.State, CustomerLeadID: p.CustomerLeadID, DueBy: p.DueBy, DatedAfter: p.DatedAfter,
			AmountMin: p.AmountMin, AmountMax: p.AmountMax, BankPrefix: p.BankPrefix, NumberPrefix: p.NumberPrefix,
			RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, CursorAmount: amount, CursorID: p.CursorID, RowLimit: p.RowLimit,
		}, nil
	}
	switch {
	case cursor.ID != "":
		p.CursorDate = pgconv.PgDate(cursor.SortValue)
	case desc:
		p.CursorDate = pgconv.PgDateAfterAll()
	default:
		p.CursorDate = pgconv.PgDateBeforeAll()
	}
	switch {
	case !desc:
		return p, nil
	case len(p.State) > 0: // one state walks the state index backwards
		return db.ListChequesPageNewestParams(p), nil
	}
	// ListChequesByDateDesc has no state arm: reached only with no state asked (the case above takes the rest)
	return db.ListChequesByDateDescParams{
		TenantID: p.TenantID, CustomerLeadID: p.CustomerLeadID, DueBy: p.DueBy, DatedAfter: p.DatedAfter,
		AmountMin: p.AmountMin, AmountMax: p.AmountMax, BankPrefix: p.BankPrefix, NumberPrefix: p.NumberPrefix,
		RestrictLeads: p.RestrictLeads, LeadIds: p.LeadIds, CursorDate: p.CursorDate, CursorID: p.CursorID, RowLimit: p.RowLimit,
	}, nil
}

// listChequeRows runs the statement whose params chequePageParams bound.
func listChequeRows(ctx context.Context, q *db.Queries, params any) ([]db.OrdersCheque, error) {
	switch p := params.(type) {
	case db.ListChequesPageNewestParams:
		return q.ListChequesPageNewest(ctx, p)
	case db.ListChequesByDateDescParams:
		return q.ListChequesByDateDesc(ctx, p)
	case db.ListChequesByAmountDescParams:
		return q.ListChequesByAmountDesc(ctx, p)
	case db.ListChequesPageParams:
		return q.ListChequesPage(ctx, p)
	}
	return nil, fmt.Errorf("no cheque list statement for %T", params)
}
