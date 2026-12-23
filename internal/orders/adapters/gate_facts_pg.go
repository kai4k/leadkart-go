package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	db "github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// GateFacts is the pg-backed [query.GateFactsReader]: the company's rules from the policy replica, the token money, the
// invoice's receivable and the order's share of its uncleared cheques, all key reads in one tenant transaction.
type GateFacts struct {
	tx          *pg.Transactor
	q           *db.Queries
	money       *OrderMoney
	receivables *ReceivableStore
	policy      *PolicyReplicaRepository
}

var _ query.GateFactsReader = (*GateFacts)(nil)

// NewGateFacts wires the reader.
func NewGateFacts(pool *pgxpool.Pool, tx *pg.Transactor) *GateFacts {
	return &GateFacts{
		tx: tx, q: db.New(pool), money: NewOrderMoney(pool, tx),
		receivables: NewReceivableStore(pool, tx), policy: NewPolicyReplicaRepository(pool, tx),
	}
}

// GateFacts satisfies [query.GateFactsReader], joining the transaction on ctx when there is one.
func (g *GateFacts) GateFacts(ctx context.Context, tid tenancy.ID, o *order.Order) (query.GateFacts, error) {
	var f query.GateFacts
	read := func(ctx context.Context) error { return g.read(ctx, tid, o, &f) }
	var err error
	if _, joined := pg.TxFromContext(ctx); joined {
		err = read(ctx)
	} else {
		err = g.tx.WithinTenantTx(ctx, tenancy.ID(tid), read)
	}
	if err != nil {
		return query.GateFacts{}, fmt.Errorf("orders gate facts: %w", err)
	}
	return f, nil
}

func (g *GateFacts) read(ctx context.Context, tid tenancy.ID, o *order.Order, f *query.GateFacts) error {
	v, err := g.policy.ReadPolicy(ctx, tid)
	if err != nil {
		return err
	}
	// policy-reads: payment.dispatch_gate payment.cheque_in_hand_meets_gate
	f.Payment, f.Waived = v.Policy.Payment, o.AdvanceWaived()
	if confirmed := o.AdvanceRequiredPaise(); confirmed != nil && o.ConfirmedAt() != nil {
		f.AdvanceRequiredPaise = *confirmed
	} else {
		f.AdvanceRequiredPaise = commercepolicy.AdvanceRequiredPaise(f.Payment, o.GrandTotalPaise())
	}
	if ref, ok := o.TokenRef(); ok {
		if f.AdvancePaidPaise, err = g.money.LiveTokenPaise(ctx, tid, ref); err != nil {
			return err
		}
	}
	if o.InvoiceID() != "" {
		r, err := g.receivables.Get(ctx, tid, o.InvoiceID())
		switch {
		case errors.Is(err, receivable.ErrNotFound): // the invoice's money is not booked yet
		case err != nil:
			return err
		default:
			f.OutstandingPaise = &r.OutstandingPaise
			f.InvoicePaidPaise = max(r.ReceivedPaise+r.AppliedInPaise-r.AppliedOutPaise, 0)
		}
	}
	f.ChequesInHandPaise, err = g.chequeShare(ctx, tid, o.ID())
	return err
}

// chequeShare is the sum the order's uncleared cheques allocate to it.
func (g *GateFacts) chequeShare(ctx context.Context, tid tenancy.ID, id order.ID) (int64, error) {
	tenantID, orderID, err := tenantAndID(tid, id.String())
	if err != nil {
		return 0, fmt.Errorf("cheques in hand: %w", err)
	}
	var total int64
	err = g.tx.JoinTxPgxTenant(ctx, tenancy.ID(tid), func(ctx context.Context, tx pgx.Tx) error {
		var qerr error
		total, qerr = g.q.WithTx(tx).SumChequesInHandAllocatedToOrder(ctx, db.SumChequesInHandAllocatedToOrderParams{TenantID: tenantID, OrderID: orderID})
		return qerr
	})
	if err != nil {
		return 0, fmt.Errorf("cheques in hand: %w", err)
	}
	return total, nil
}

// DispatchMet judges the company's dispatch rule on the order's money, for the step that lets goods leave.
func (g *GateFacts) DispatchMet(ctx context.Context, tid tenancy.ID, o *order.Order) (bool, error) {
	f, err := g.GateFacts(ctx, tid, o)
	if err != nil {
		return false, err
	}
	return f.DispatchGate().Met, nil
}
