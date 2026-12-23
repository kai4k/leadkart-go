// order_money_pg.go — the pgx/sqlc-backed read of the money on an order a cancel frees (apply credit plan 2 Task 9):
// the order's money facts in one statement (GetOrderMoneyFacts) and the cheques allocated to it still in hand or
// deposited (ListChequesInHandForOrder), whether a payment of the company has a reference already (a cancel's refund,
// PaymentReferenceTaken), and whether a token_paid order's token money still stands (LiveTokenPaise, the
// confirm's check), each in the caller's transaction when there is one (the money lock's, or the order's and the money
// lock's), so what is measured is what the caller's locks hold still.

package adapters

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// OrderMoney is the pgx/sqlc-backed reader of an order's money (command.OrderMoneyReader,
// query.SettlementAftermathReader, command.TokenLiveReader).
type OrderMoney struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewOrderMoney wires the reader.
func NewOrderMoney(pool *pgxpool.Pool, tx *pg.Transactor) *OrderMoney {
	return &OrderMoney{tx: tx, q: db.New(pool)}
}

// GetOrderMoneyFacts reads what the order's money stands at, leaving exceptReceiptID ("" for none) out of the earmarked
// figures, or [order.ErrNotFound]. Joins the caller's transaction when there is one.
func (m *OrderMoney) GetOrderMoneyFacts(ctx context.Context, tid tenancy.ID, orderID, exceptReceiptID string) (order.MoneyFacts, error) {
	tenantID, oid, err := tenantAndID(tid, orderID)
	if err != nil {
		return order.MoneyFacts{}, order.ErrNotFound
	}
	except, err := optionalUUID("except receipt id", exceptReceiptID)
	if err != nil {
		return order.MoneyFacts{}, err
	}
	var out order.MoneyFacts
	err = m.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := m.q.WithTx(tx).GetOrderMoneyFacts(ctx, db.GetOrderMoneyFactsParams{TenantID: tenantID, OrderID: oid, ExceptReceiptID: except})
		if errors.Is(qerr, pgx.ErrNoRows) {
			return order.ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("orders repo: order money facts: %w", qerr)
		}
		out = order.MoneyFacts{State: order.State(row.State), Invoiced: row.Invoiced, ReceivableOpen: row.ReceivableOpen,
			BilledPaise: row.BilledPaise, CreditedPaise: row.CreditedPaise, WrittenOffPaise: row.WrittenOffPaise,
			OutstandingPaise: row.OutstandingPaise, EarmarkedPaise: row.EarmarkedPaise, NetPaymentsPaise: row.NetPaymentsPaise,
			NewestEarmarkedOn: pgconv.TimeFromPgDate(row.NewestEarmarkedOn), NewestPaymentAt: pgconv.TimeFromPg(row.NewestPaymentAt),
			NewestAppliedOn: pgconv.TimeFromPgDate(row.NewestAppliedOn)}
		return nil
	})
	return out, err
}

// ListChequesInHandForOrder reads the cheques allocated to the order still in hand or deposited, in id order. Joins the
// caller's transaction when there is one.
func (m *OrderMoney) ListChequesInHandForOrder(ctx context.Context, tid tenancy.ID, orderID string) ([]order.ChequeRef, error) {
	tenantID, oid, err := tenantAndID(tid, orderID)
	if err != nil {
		return []order.ChequeRef{}, nil // a malformed id names no order, so no cheque of one
	}
	var out []order.ChequeRef
	err = m.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		rows, qerr := m.q.WithTx(tx).ListChequesInHandForOrder(ctx, db.ListChequesInHandForOrderParams{TenantID: tenantID, OrderID: oid})
		if qerr != nil {
			return fmt.Errorf("orders repo: cheques in hand for order: %w", qerr)
		}
		out = make([]order.ChequeRef, 0, len(rows))
		for _, r := range rows {
			out = append(out, order.ChequeRef{ID: optionalID(r.ID), Number: r.ChequeNumber, AmountPaise: r.AmountPaise, Status: r.State})
		}
		return nil
	})
	slices.SortFunc(out, func(a, b order.ChequeRef) int { return cmp.Compare(a.ID, b.ID) })
	return out, err
}

// PaymentReferenceTaken reports whether a payment of the company has the reference already, compared as stored (one
// probe of uq_orders_payments_external_reference). An empty reference is never taken. Joins the caller's transaction when
// there is one; a cancel reads it before any lock, so it runs on its own.
func (m *OrderMoney) PaymentReferenceTaken(ctx context.Context, tid tenancy.ID, reference string) (bool, error) {
	if reference == "" {
		return false, nil
	}
	tenantID, err := pgconv.ParseUUID("tenant id", tid.String())
	if err != nil {
		return false, err
	}
	var taken bool
	err = m.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		if taken, qerr = m.q.WithTx(tx).IsPaymentReferenceTaken(ctx, db.IsPaymentReferenceTakenParams{TenantID: tenantID, Reference: reference}); qerr != nil {
			return fmt.Errorf("orders repo: payment reference taken: %w", qerr)
		}
		return nil
	})
	return taken, err
}

// GetReturnsAfterSettlement satisfies query.SettlementAftermathReader: in one statement, the cheque returns recorded on
// the order after settledAt and the settlement's order_transfer receipt while it stands. A malformed id names no order:
// nothing returned.
func (m *OrderMoney) GetReturnsAfterSettlement(ctx context.Context, tid tenancy.ID, orderID string, settledAt time.Time) (query.ReturnsAfterSettlement, error) {
	tenantID, oid, err := tenantAndID(tid, orderID)
	if err != nil {
		return query.ReturnsAfterSettlement{}, nil
	}
	var out query.ReturnsAfterSettlement
	err = m.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		row, qerr := m.q.WithTx(tx).GetReturnsAfterSettlement(ctx, db.GetReturnsAfterSettlementParams{TenantID: tenantID, OrderID: oid,
			SettledAt: pgconv.PgRequiredTimestamp(settledAt)})
		if qerr != nil {
			return fmt.Errorf("orders repo: returns after the settlement: %w", qerr)
		}
		out = query.ReturnsAfterSettlement{ReturnedPaise: row.ReturnedPaise, TransferReceiptID: optionalID(row.TransferReceiptID)}
		return nil
	})
	return out, err
}

// ChequeReturnedSincePaise satisfies command.OrderMoneyReader: the cheque_return payments of the order recorded after
// since (GetReturnsAfterSettlement's sum, through the order's payments index), in the caller's transaction. A
// malformed id names no order: 0.
func (m *OrderMoney) ChequeReturnedSincePaise(ctx context.Context, tid tenancy.ID, orderID string, since time.Time) (int64, error) {
	got, err := m.GetReturnsAfterSettlement(ctx, tid, orderID, since)
	return got.ReturnedPaise, err
}

// LiveTokenPaise satisfies command.TokenLiveReader: what the money an order names as its token still pays of it, in one
// statement by the ref's kind (ReceiptTokenLivePaise, ChequeTokenLivePaise). A malformed id names no money: 0.
// Joins the caller's transaction when there is one (the confirm's, under the customer's money lock).
func (m *OrderMoney) LiveTokenPaise(ctx context.Context, tid tenancy.ID, ref order.TokenRef) (int64, error) {
	tenantID, id, err := tenantAndID(tid, ref.ID)
	if err != nil {
		return 0, nil
	}
	var live int64
	err = m.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		switch ref.Kind {
		case order.TokenReceipt:
			live, qerr = m.q.WithTx(tx).ReceiptTokenLivePaise(ctx, db.ReceiptTokenLivePaiseParams{TenantID: tenantID, ReceiptID: id})
		case order.TokenChequePayment:
			live, qerr = m.q.WithTx(tx).ChequeTokenLivePaise(ctx, db.ChequeTokenLivePaiseParams{TenantID: tenantID, PaymentID: id})
		default:
			return fmt.Errorf("orders repo: token liveness: %w: token kind %q", order.ErrInvalid, ref.Kind)
		}
		if qerr != nil {
			return fmt.Errorf("orders repo: token liveness: %w", qerr)
		}
		return nil
	})
	return live, err
}
