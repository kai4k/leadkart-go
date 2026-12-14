package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// The cheque register's money events toward the order (one aggregate per transaction, owner 2026-12-15): a money
// write never moves an order. A cleared cheque line is a full payment, and the order takes it as its token in its own
// transaction when it is waiting for one; a line taken back after clearance gives the token back. Recorded in the
// money transaction, one per line written, by the clearance and the bounce. TenantScoped. In-module: Orders consumes
// them (the take and return cheque token subscribers).

// OrderPaidByChequeV1 signals a cleared cheque line paid an order: PaymentID is the full payment it wrote, on the
// cheque's Presentation that cleared.
type OrderPaidByChequeV1 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	OrderID        string    `json:"order_id"`
	PaymentID      string    `json:"payment_id"`
	ChequeID       string    `json:"cheque_id"`
	Presentation   int       `json:"presentation"`
	AmountPaise    int64     `json:"amount_paise"`
	ByMembershipID string    `json:"by_membership_id"`
	PaidAtUTC      time.Time `json:"paid_at_utc"`
}

// TopicOrderPaidByChequeV1 is the canonical wire alias.
const TopicOrderPaidByChequeV1 = "orders.order_paid_by_cheque.v1"

// Topic returns the canonical wire alias.
func (OrderPaidByChequeV1) Topic() string { return TopicOrderPaidByChequeV1 }

// OccurredAt returns the domain timestamp.
func (e OrderPaidByChequeV1) OccurredAt() time.Time { return e.PaidAtUTC }

// TenantID satisfies [TenantScoped].
func (e OrderPaidByChequeV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ChequePaymentReturnedV1 signals a cleared cheque line was taken back (the cheque bounced after it cleared): PaymentID
// is the CLEARED payment the cheque_return reverses, so an order whose token it paid gives the token back.
type ChequePaymentReturnedV1 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	OrderID        string    `json:"order_id"`
	PaymentID      string    `json:"payment_id"`
	ChequeID       string    `json:"cheque_id"`
	Presentation   int       `json:"presentation"`
	ByMembershipID string    `json:"by_membership_id"`
	ReturnedAtUTC  time.Time `json:"returned_at_utc"`
}

// TopicChequePaymentReturnedV1 is the canonical wire alias.
const TopicChequePaymentReturnedV1 = "orders.cheque_payment_returned.v1"

// Topic returns the canonical wire alias.
func (ChequePaymentReturnedV1) Topic() string { return TopicChequePaymentReturnedV1 }

// OccurredAt returns the domain timestamp.
func (e ChequePaymentReturnedV1) OccurredAt() time.Time { return e.ReturnedAtUTC }

// TenantID satisfies [TenantScoped].
func (e ChequePaymentReturnedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OrderPaidByChequeV1{}
	_              = register(OrderPaidByChequeV1{})
	_ TenantScoped = ChequePaymentReturnedV1{}
	_              = register(ChequePaymentReturnedV1{})
)
