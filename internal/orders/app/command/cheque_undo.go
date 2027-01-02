package command

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// UndoChequeCommand takes back the last step recorded on a cheque by mistake (orders.cheques.reconcile).
type UndoChequeCommand struct {
	TenantID tenancy.ID
	ChequeID cheque.ID
	Reason   string
	By       memberid.ID
}

// UndoChequeDepositHandler puts a wrongly deposited cheque back in hand.
type UndoChequeDepositHandler struct {
	money chequeMoney
	now   func() time.Time
}

// NewUndoChequeDepositHandler wires the handler.
func NewUndoChequeDepositHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, now func() time.Time) UndoChequeDepositHandler {
	if now == nil {
		panic("command: NewUndoChequeDepositHandler needs the clock")
	}
	return UndoChequeDepositHandler{money: newChequeMoney(uow, money, cheques), now: now}
}

// Handle undoes the deposit.
func (h UndoChequeDepositHandler) Handle(ctx context.Context, cmd UndoChequeCommand) error {
	now := h.now().UTC()
	err := h.money.update(ctx, cmd.TenantID, cmd.ChequeID, func(_ context.Context, c *cheque.Cheque) (bool, error) {
		return true, c.UndoDeposit(cmd.Reason, cmd.By, now)
	})
	if err != nil {
		return fmt.Errorf("orders undo_cheque_deposit: %w", err)
	}
	return nil
}

// UndoChequeSettlementHandler reopens a bounced cheque recorded as settled by mistake.
type UndoChequeSettlementHandler struct {
	money chequeMoney
	now   func() time.Time
}

// NewUndoChequeSettlementHandler wires the handler.
func NewUndoChequeSettlementHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository, now func() time.Time) UndoChequeSettlementHandler {
	if now == nil {
		panic("command: NewUndoChequeSettlementHandler needs the clock")
	}
	return UndoChequeSettlementHandler{money: newChequeMoney(uow, money, cheques), now: now}
}

// Handle undoes the settlement.
func (h UndoChequeSettlementHandler) Handle(ctx context.Context, cmd UndoChequeCommand) error {
	now := h.now().UTC()
	err := h.money.update(ctx, cmd.TenantID, cmd.ChequeID, func(_ context.Context, c *cheque.Cheque) (bool, error) {
		return true, c.UndoSettlement(cmd.Reason, cmd.By, now)
	})
	if err != nil {
		return fmt.Errorf("orders undo_cheque_settlement: %w", err)
	}
	return nil
}

// UndoChequeClearanceHandler takes a wrong clearance back: one cheque_return payment per cleared line, naming it, and
// one orders.cheque_payment_returned.v1 so an order whose token that line paid gives it back.
type UndoChequeClearanceHandler struct {
	money    chequeMoney
	now      func() time.Time
	payments payment.Repository
	events   OutboxEnqueuer
	newPayID func() payment.ID
}

// NewUndoChequeClearanceHandler wires the handler.
func NewUndoChequeClearanceHandler(uow pg.UnitOfWork, money MoneyLocker, cheques cheque.Repository,
	payments payment.Repository, events OutboxEnqueuer, now func() time.Time, newPayID func() payment.ID,
) UndoChequeClearanceHandler {
	if payments == nil || events == nil || now == nil || newPayID == nil {
		panic("command: NewUndoChequeClearanceHandler requires every dependency")
	}
	return UndoChequeClearanceHandler{
		money: newChequeMoney(uow, money, cheques), now: now,
		payments: payments, events: events, newPayID: newPayID,
	}
}

// Handle undoes the clearance.
func (h UndoChequeClearanceHandler) Handle(ctx context.Context, cmd UndoChequeCommand) error {
	now := h.now().UTC()
	tenantUUID, err := uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return fmt.Errorf("orders undo_cheque_clearance: parse the tenant id: %w", err)
	}
	err = h.money.write(ctx, cmd.TenantID, cmd.ChequeID, func(ctx context.Context) error {
		return h.money.cheques.UpdateByID(ctx, cmd.TenantID, cmd.ChequeID, func(c *cheque.Cheque) (bool, error) {
			presentation, allocs := c.Presentations(), c.Allocations()
			if err := c.UndoClearance(cmd.Reason, cmd.By, now); err != nil {
				return false, err
			}
			// order id order, as the clearance wrote them
			slices.SortFunc(allocs, func(a, b cheque.Allocation) int { return strings.Compare(a.OrderID, b.OrderID) })
			for _, a := range allocs {
				if err := h.takeBack(ctx, cmd, tenantUUID, order.ID(a.OrderID), presentation, now); err != nil {
					return false, err
				}
			}
			return true, nil
		})
	})
	if err != nil {
		return fmt.Errorf("orders undo_cheque_clearance: %w", err)
	}
	return nil
}

func (h UndoChequeClearanceHandler) takeBack(ctx context.Context, cmd UndoChequeCommand, tenantUUID uuid.UUID, oid order.ID, presentation int, now time.Time) error {
	paid, err := h.payments.ListByOrder(ctx, cmd.TenantID, oid)
	if err != nil {
		return fmt.Errorf("read the payments a cheque made: %w", err)
	}
	cleared, ok := liveClearedPayment(paid, cmd.ChequeID, presentation)
	if !ok {
		return fmt.Errorf("the cleared payment of cheque %s presentation %d on order %s is missing", cmd.ChequeID, presentation, oid)
	}
	back, err := payment.NewReversal(cleared, payment.ReversalInput{ID: h.newPayID(), Reason: cmd.Reason, By: cmd.By, At: now})
	if err != nil {
		return err
	}
	if err := h.payments.Add(ctx, back); err != nil {
		return err
	}
	if err := h.events.EnqueueInTx(ctx, integrationevents.ChequePaymentReturnedV1{
		TenantIDClaim: tenantUUID, OrderID: oid.String(), PaymentID: cleared.ID().String(), ChequeID: cmd.ChequeID.String(),
		Presentation: presentation, ByMembershipID: cmd.By.String(), ReturnedAtUTC: now,
	}); err != nil {
		return fmt.Errorf("record the returned cheque line: %w", err)
	}
	return nil
}

// liveClearedPayment is the payment the presentation's clearance wrote that nothing has taken back (one per order:
// a cheque allocates an order once).
func liveClearedPayment(paid []*payment.Payment, id cheque.ID, presentation int) (*payment.Payment, bool) {
	for _, p := range paid {
		if p.ChequeID() == id.String() && p.ChequePresentation() == presentation && p.Kind() != payment.KindChequeReturn &&
			!payment.ChequeLineTakenBack(paid, p.ID(), p.ChequeID(), presentation) {
			return p, true
		}
	}
	return nil, false
}
