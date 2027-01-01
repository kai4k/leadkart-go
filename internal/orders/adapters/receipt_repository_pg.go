// receipt_repository_pg.go — the pgx/sqlc-backed [receipt.Repository] (migration 20261217010001). A receipt is customer
// money (M): it is written only in the caller's money transaction, under the customer's money lock (P), which every
// write checks ([requireMoneyLocks]; [ErrMoneyLockNotHeld] otherwise, [ErrNoTx] outside a transaction). A change locks
// the row FOR NO KEY UPDATE (R3), so a foreign key naming the receipt (KEY SHARE) never waits for it.

package adapters

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// uqReceiptReference is the partial unique key of a non-empty reference (a transfer's is exempt).
const uqReceiptReference = "uq_orders_receipts_reference"

// ReceiptRepository is the pgx/sqlc-backed [receipt.Repository].
type ReceiptRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewReceiptRepository wires the repository.
func NewReceiptRepository(pool *pgxpool.Pool, tx *pg.Transactor) *ReceiptRepository {
	return &ReceiptRepository{tx: tx, q: db.New(pool)}
}

var _ receipt.Repository = (*ReceiptRepository)(nil)

// Add satisfies [receipt.Repository]: the receipt inserted and its events drained, in the caller's transaction under
// the customer's money lock. A non-empty reference the company has already is [receipt.ErrDuplicateReference].
func (r *ReceiptRepository) Add(ctx context.Context, rc *receipt.Receipt) error {
	params, err := insertReceiptParams(rc)
	if err != nil {
		return err
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	if err := requireMoneyLocks(ctx, tx, params.TenantID, []pgtype.UUID{params.CustomerLeadID}); err != nil {
		return err
	}
	if err := r.q.WithTx(tx).InsertReceipt(ctx, params); err != nil {
		if isUniqueViolation(err, uqReceiptReference) {
			return fmt.Errorf("orders repo: insert receipt: %w", receipt.ErrDuplicateReference)
		}
		return fmt.Errorf("orders repo: insert receipt: %w", err)
	}
	return drainReceiptEvents(ctx, tx, params.TenantID, rc)
}

// GetByID satisfies [receipt.Repository]: the receipt, unlocked; a malformed id names nothing ([receipt.ErrNotFound]).
// Joins the caller's transaction when there is one.
func (r *ReceiptRepository) GetByID(ctx context.Context, tenantID tenancy.ID, id receipt.ID) (*receipt.Receipt, error) {
	tid, rid, err := tenantAndID(tenantID, id.String())
	if err != nil {
		return nil, receipt.ErrNotFound
	}
	var out *receipt.Receipt
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := r.q.WithTx(tx).GetReceipt(ctx, db.GetReceiptParams{TenantID: tid, ID: rid})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return receipt.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("orders repo: get receipt: %w", qerr)
		}
		out, qerr = receiptFromRow(row.OrdersReceipt)
		if qerr != nil {
			return qerr
		}
		return nil
	})
	return out, err
}

// UpdateByID satisfies [receipt.Repository]: in the caller's transaction, the customer's money lock checked (against an
// unlocked read of the immutable customer, so a caller without it never takes or waits for the row), the row locked
// FOR NO KEY UPDATE, the mutator run; (true, nil) writes the moving parts at the version read and drains the events. A
// malformed or unknown id is [receipt.ErrNotFound].
func (r *ReceiptRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, id receipt.ID, mutator func(*receipt.Receipt) (bool, error)) error {
	tid, rid, err := tenantAndID(tenantID, id.String())
	if err != nil {
		return receipt.ErrNotFound
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	q := r.q.WithTx(tx)
	// The customer never changes, so it is read unlocked: a caller without the money lock is refused before it takes
	// (or waits for) the row (R2: P before any M row).
	known, err := q.GetReceipt(ctx, db.GetReceiptParams{TenantID: tid, ID: rid})
	if errors.Is(err, pgx.ErrNoRows) {
		return receipt.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("orders repo: read receipt: %w", err)
	}
	if err := requireMoneyLocks(ctx, tx, tid, []pgtype.UUID{known.OrdersReceipt.CustomerLeadID}); err != nil {
		return err
	}
	row, err := q.GetReceiptForUpdate(ctx, db.GetReceiptForUpdateParams{TenantID: tid, ID: rid})
	if errors.Is(err, pgx.ErrNoRows) {
		return receipt.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("orders repo: lock receipt: %w", err)
	}
	rc, err := receiptFromRow(row.OrdersReceipt)
	if err != nil {
		return err
	}
	changed, err := mutator(rc)
	if err != nil || !changed {
		return err
	}
	params, err := updateReceiptParams(rc, tid, rid, row.OrdersReceipt.Version)
	if err != nil {
		return err
	}
	n, err := q.UpdateReceipt(ctx, params)
	if err != nil {
		return fmt.Errorf("orders repo: update receipt: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("orders repo: update receipt %s: the locked row moved (version %d)", id, row.OrdersReceipt.Version)
	}
	return drainReceiptEvents(ctx, tx, tid, rc)
}

// GetByIDs satisfies [receipt.Repository]: the receipts named that are there, unlocked, in id order, in one read. Joins
// the caller's transaction when there is one.
func (r *ReceiptRepository) GetByIDs(ctx context.Context, tenantID tenancy.ID, ids []receipt.ID) ([]*receipt.Receipt, error) {
	if len(ids) == 0 {
		return []*receipt.Receipt{}, nil
	}
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, err
	}
	raw := make([]string, len(ids))
	for i, id := range ids {
		raw[i] = id.String()
	}
	pids, err := pgconv.ParseUUIDs("receipt id", raw)
	if err != nil {
		return nil, err
	}
	var out []*receipt.Receipt
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := r.q.WithTx(tx).GetReceiptsByIDs(ctx, db.GetReceiptsByIDsParams{TenantID: tid, Ids: pids})
		if qerr != nil {
			return fmt.Errorf("orders repo: get receipts: %w", qerr)
		}
		out = make([]*receipt.Receipt, 0, len(rows))
		for _, row := range rows {
			rc, rerr := receiptFromRow(row.OrdersReceipt)
			if rerr != nil {
				return rerr
			}
			out = append(out, rc)
		}
		return nil
	})
	return out, err
}

// ListEarmarkedByOrder satisfies [receipt.Repository]: the ids of the order's receipts still earmarked (pending or
// held, not cancelled), in id order. Joins the caller's transaction when there is one.
func (r *ReceiptRepository) ListEarmarkedByOrder(ctx context.Context, tenantID tenancy.ID, orderID string) ([]receipt.ID, error) {
	tid, oid, err := tenantAndID(tenantID, orderID)
	if err != nil {
		return nil, err
	}
	var out []receipt.ID
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		ids, qerr := r.q.WithTx(tx).ListEarmarkedReceiptIDsByOrder(ctx, db.ListEarmarkedReceiptIDsByOrderParams{TenantID: tid, OrderID: oid})
		if qerr != nil {
			return fmt.Errorf("orders repo: list earmarked receipts: %w", qerr)
		}
		out = make([]receipt.ID, 0, len(ids))
		for _, id := range ids {
			out = append(out, receipt.ID(pgconv.UUIDFromPg(id).String()))
		}
		slices.SortFunc(out, func(a, b receipt.ID) int { return strings.Compare(a.String(), b.String()) })
		return nil
	})
	return out, err
}

// GetHeldPaiseOfOrder satisfies [receipt.Repository]: the sum of the amounts of the order's held receipts. Joins the
// caller's transaction when there is one.
func (r *ReceiptRepository) GetHeldPaiseOfOrder(ctx context.Context, tenantID tenancy.ID, orderID string) (int64, error) {
	tid, oid, err := tenantAndID(tenantID, orderID)
	if err != nil {
		return 0, err
	}
	var out int64
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		held, qerr := r.q.WithTx(tx).GetHeldPaiseOfOrder(ctx, db.GetHeldPaiseOfOrderParams{TenantID: tid, OrderID: oid})
		if qerr != nil {
			return fmt.Errorf("orders repo: held paise of order: %w", qerr)
		}
		out = held
		return nil
	})
	return out, err
}

// isUniqueViolation reports whether err is a 23505 on the constraint named.
func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}

func insertReceiptParams(rc *receipt.Receipt) (db.InsertReceiptParams, error) {
	cancelJSON, cancelAt, err := marshalCancelRequest(rc)
	if err != nil {
		return db.InsertReceiptParams{}, err
	}
	tid, rid, err := tenantAndID(rc.TenantID(), rc.ID().String())
	if err != nil {
		return db.InsertReceiptParams{}, err
	}
	seller, buyer, err := marshalParties(rc.Parties())
	if err != nil {
		return db.InsertReceiptParams{}, err
	}
	p := db.InsertReceiptParams{
		Seller: seller, Buyer: buyer,
		ID: rid, TenantID: tid, NumberSeq: rc.NumberSeq(), AmountPaise: rc.AmountPaise(), Method: string(rc.Method()),
		Reference: rc.Reference(), ReceivedOn: pgconv.PgDate(rc.ReceivedOn()), Notes: rc.Notes(), OnAccountPaise: rc.OnAccountPaise(),
		RefundedPaise: rc.RefundedPaise(), Earmark: string(rc.Earmark()), EarmarkReason: string(rc.EarmarkReason()), Version: rc.Version(),
		CreatedAt: pgconv.PgRequiredTimestamp(rc.CreatedAt()), CancelledAt: pgconv.PgTimestampPtr(rc.CancelledAt()),
		CancelReason: rc.CancelReason(), CancelOrderRequest: cancelJSON, CancelRequestedAt: pgconv.PgTimestampPtr(cancelAt),
	}
	for _, f := range [...]struct {
		what, v  string
		dst      *pgtype.UUID
		optional bool
	}{
		{"customer lead id", rc.CustomerLeadID(), &p.CustomerLeadID, false},
		{"created by", rc.CreatedBy().MembershipID.String(), &p.CreatedByMembershipID, true},
		{"created by operator person id", rc.CreatedBy().OperatorPersonID, &p.OperatorPersonID, true},
		{"from order id", rc.FromOrderID(), &p.FromOrderID, true},
		{"order id", rc.OrderID(), &p.OrderID, true},
		{"cancelled by membership id", rc.CancelledBy().MembershipID.String(), &p.CancelledByMembershipID, true},
		{"cancelled by operator person id", rc.CancelledBy().OperatorPersonID, &p.CancelledByOperatorPersonID, true},
	} {
		if *f.dst, err = parseIDField(f.what, f.v, f.optional); err != nil {
			return db.InsertReceiptParams{}, err
		}
	}
	return p, nil
}

func updateReceiptParams(rc *receipt.Receipt, tid, rid pgtype.UUID, priorVersion int64) (db.UpdateReceiptParams, error) {
	cancelJSON, cancelAt, err := marshalCancelRequest(rc)
	if err != nil {
		return db.UpdateReceiptParams{}, err
	}
	by := rc.CancelledBy()
	byMember, err := optionalUUID("cancelled by membership id", by.MembershipID.String())
	if err != nil {
		return db.UpdateReceiptParams{}, err
	}
	byPerson, err := optionalUUID("cancelled by operator person id", by.OperatorPersonID)
	if err != nil {
		return db.UpdateReceiptParams{}, err
	}
	return db.UpdateReceiptParams{
		TenantID: tid, ID: rid, PriorVersion: priorVersion, OnAccountPaise: rc.OnAccountPaise(), RefundedPaise: rc.RefundedPaise(),
		Earmark: string(rc.Earmark()), EarmarkReason: string(rc.EarmarkReason()), Version: rc.Version(),
		CancelledAt: pgconv.PgTimestampPtr(rc.CancelledAt()), CancelReason: rc.CancelReason(),
		CancelledByMembershipID: byMember, CancelledByOperatorPersonID: byPerson, TokenRequestedAt: pgconv.PgTimestampPtr(rc.TokenRequestedAt()),
		CancelOrderRequest: cancelJSON, CancelRequestedAt: pgconv.PgTimestampPtr(cancelAt),
	}, nil
}

// parseIDField is a required uuid, or an optional one (NULL for "").
func parseIDField(what, v string, optional bool) (pgtype.UUID, error) {
	if optional {
		return optionalUUID(what, v)
	}
	return pgconv.ParseUUID(what, v)
}

// receiptFromRow rehydrates a receipt.
func receiptFromRow(row db.OrdersReceipt) (*receipt.Receipt, error) {
	cancelRequest, err := unmarshalCancelRequest(row.CancelOrderRequest, pgconv.TimePtrFromPg(row.CancelRequestedAt))
	if err != nil {
		return nil, err
	}
	parties, err := unmarshalParties(row.Seller, row.Buyer, optionalID(row.CustomerLeadID))
	if err != nil {
		return nil, err
	}
	return receipt.UnmarshalFromDB(receipt.Snapshot{CancelRequest: cancelRequest, Parties: parties,
		ID: receipt.ID(optionalID(row.ID)), TenantID: tenancy.ID(optionalID(row.TenantID)), NumberSeq: row.NumberSeq,
		CustomerLeadID: optionalID(row.CustomerLeadID), AmountPaise: row.AmountPaise, Method: payment.Method(row.Method),
		FromOrderID: optionalID(row.FromOrderID), Reference: row.Reference, ReceivedOn: pgconv.TimeFromPgDate(row.ReceivedOn), Notes: row.Notes,
		OnAccountPaise: row.OnAccountPaise, RefundedPaise: row.RefundedPaise, OrderID: optionalID(row.OrderID),
		Earmark: receipt.Earmark(row.Earmark), EarmarkReason: receipt.ReleaseReason(row.EarmarkReason), Version: row.Version,
		CreatedAt: pgconv.TimeFromPg(row.CreatedAt), CreatedBy: creditapplication.Author{MembershipID: memberid.ID(optionalID(row.CreatedByMembershipID)), OperatorPersonID: optionalID(row.OperatorPersonID)},
		TokenRequestedAt: pgconv.TimePtrFromPg(row.TokenRequestedAt),
		CancelledAt:      pgconv.TimePtrFromPg(row.CancelledAt), CancelReason: row.CancelReason,
		CancelledBy: creditapplication.Author{MembershipID: memberid.ID(optionalID(row.CancelledByMembershipID)),
			OperatorPersonID: optionalID(row.CancelledByOperatorPersonID)},
	}), nil
}

// drainReceiptEvents writes the receipt's events to the outbox in the transaction that persisted it.
func drainReceiptEvents(ctx context.Context, tx pgx.Tx, tenantID pgtype.UUID, rc *receipt.Receipt) error {
	evs := rc.PullEvents()
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	return drainEventsToOutbox(ctx, tx, pgconv.UUIDFromPg(tenantID), asAny)
}
