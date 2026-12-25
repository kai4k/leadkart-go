package integrationevents_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

var creditAt = time.Date(2026, 12, 15, 10, 30, 0, 0, time.UTC)

func newUUID() string { return uuid.NewString() }

// wireKeys is the JSON object an event marshals to, for the omitted-field checks.
func wireKeys(t *testing.T, e integrationevents.Event) map[string]any {
	t.Helper()
	raw, err := json.Marshal(e)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// A receipt's record is orders.receipt_recorded.v2 with its number and recorder; a plain receipt names no order and no
// source order on the wire, a token names its order and a transfer its source order.
func TestFromDomainEvent_ReceiptRecorded(t *testing.T) {
	t.Parallel()
	tid, id, lead, by, order := newUUID(), newUUID(), newUUID(), newUUID(), newUUID()
	plain := receipt.Recorded{ReceiptID: receipt.ID(id), TenantID: tenancy.ID(tid), Number: "RCT-0007", CustomerLeadID: lead,
		AmountPaise: 10000, OnAccountPaise: 4000, By: creditapplication.Author{MembershipID: memberid.ID(by)}, At: creditAt, ReceivedOn: creditAt}
	got, err := integrationevents.FromDomainEvent(plain)
	require.NoError(t, err)
	require.Equal(t, integrationevents.ReceiptRecordedV2{TenantIDClaim: uuid.MustParse(tid), ReceiptID: id, Number: "RCT-0007", CustomerLeadID: lead,
		AmountPaise: 10000, OnAccountPaise: 4000, RecordedByMembershipID: by, OccurredAtUTC: creditAt, ReceivedOn: creditAt.Format(time.DateOnly)}, got)
	require.Equal(t, "orders.receipt_recorded.v2", got.Topic())
	keys := wireKeys(t, got)
	require.NotContains(t, keys, "order_id")
	require.NotContains(t, keys, "from_order_id")

	token := plain
	token.OrderID = order
	_, err = integrationevents.FromDomainEvent(token)
	require.ErrorIs(t, err, integrationevents.ErrInvalidUUID, "a token names the actor its order moves with")
	token.Actor = memberid.ID(by)
	got, err = integrationevents.FromDomainEvent(token)
	require.NoError(t, err)
	require.Equal(t, order, got.(integrationevents.ReceiptRecordedV2).OrderID)
	require.Equal(t, by, got.(integrationevents.ReceiptRecordedV2).ByMembershipID)

	transfer := plain
	transfer.FromOrderID = order
	got, err = integrationevents.FromDomainEvent(transfer)
	require.NoError(t, err)
	require.Equal(t, order, got.(integrationevents.ReceiptRecordedV2).FromOrderID)

	bad := plain
	bad.By = creditapplication.Author{}
	_, err = integrationevents.FromDomainEvent(bad)
	require.ErrorIs(t, err, integrationevents.ErrInvalidUUID, "the recorder is required")

	// Support recorded it: the operator person is the author, and the event names no membership.
	person := newUUID()
	staff := plain
	staff.By = creditapplication.Author{OperatorPersonID: person}
	staff.OrderID, staff.Actor = order, memberid.ID(by) // the session membership moves the order; it is not the author
	got, err = integrationevents.FromDomainEvent(staff)
	require.NoError(t, err)
	ev := got.(integrationevents.ReceiptRecordedV2)
	require.Equal(t, person, ev.RecordedByOperatorPersonID)
	require.Empty(t, ev.RecordedByMembershipID)
}

// A receipt's cancel is orders.receipt_cancelled.v1: by_membership_id is the actor the order's step moves the order with
// (a member's own membership, or an operator's session membership, F8) and the author pair says who cancelled it (the
// member, or the operator person). The person's word to the order travels with it: order_choice with the order's state
// it was made on (order_state_seen), and for cancel_order the money choice, the refund instruction and the money they
// were shown.
func TestFromDomainEvent_ReceiptCancelled(t *testing.T) {
	t.Parallel()
	tid, id, lead, by, ord := newUUID(), newUUID(), newUUID(), newUUID(), newUUID()
	e := receipt.Cancelled{ReceiptID: receipt.ID(id), TenantID: tenancy.ID(tid), CustomerLeadID: lead, OrderID: ord, AmountPaise: 10000,
		Reason: "entered twice", By: creditapplication.Author{MembershipID: memberid.ID(by)}, Actor: memberid.ID(by), At: creditAt}
	got, err := integrationevents.FromDomainEvent(e)
	require.NoError(t, err)
	require.Equal(t, integrationevents.ReceiptCancelledV1{TenantIDClaim: uuid.MustParse(tid), ReceiptID: id, CustomerLeadID: lead, OrderID: ord,
		Reason: "entered twice", ByMembershipID: by, CancelledByMembershipID: by, OccurredAtUTC: creditAt}, got)
	require.Equal(t, "orders.receipt_cancelled.v1", got.Topic())
	keys := wireKeys(t, got)
	for _, k := range []string{"order_choice", "order_state_seen", "cancelled_by_operator_person_id", "money", "refund", "money_seen_paise"} {
		require.NotContains(t, keys, k)
	}

	plain := e
	plain.OrderID = ""
	got, err = integrationevents.FromDomainEvent(plain)
	require.NoError(t, err)
	require.NotContains(t, wireKeys(t, got), "order_id")

	// an operator's cancel: the session membership moves the order, the person is the author
	person, session := newUUID(), newUUID()
	on := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	operator := e
	operator.By, operator.Actor = creditapplication.Author{OperatorPersonID: person}, memberid.ID(session)
	operator.ForOrder = receipt.ForOrder{Choice: receipt.OrderCancel, Money: order.MoneyRefund,
		Refund: &order.RefundInstruction{Method: "neft", Reference: "UTR-9", RefundedOn: on}, MoneySeenPaise: 5000, OrderStateSeen: order.StatePacked}
	got, err = integrationevents.FromDomainEvent(operator)
	require.NoError(t, err)
	require.Equal(t, integrationevents.ReceiptCancelledV1{TenantIDClaim: uuid.MustParse(tid), ReceiptID: id, CustomerLeadID: lead, OrderID: ord,
		OrderChoice: "cancel_order", Money: "refund", Refund: &integrationevents.RefundInstruction{Method: "neft", Reference: "UTR-9", RefundedOn: on},
		MoneySeenPaise: 5000, OrderStateSeen: "packed", Reason: "entered twice", ByMembershipID: session, CancelledByOperatorPersonID: person, OccurredAtUTC: creditAt}, got)
	require.NotContains(t, wireKeys(t, got), "cancelled_by_membership_id")

	noActor := operator
	noActor.Actor = ""
	_, err = integrationevents.FromDomainEvent(noActor)
	require.ErrorIs(t, err, integrationevents.ErrInvalidUUID, "by_membership_id is required")
}

// An order's cancel is orders.order_cancelled.v1 with the person's money choice and, for a refund, how it is paid back
// (the settlement moves the money by them); an operator's cancel names the operator person. All three are optional:
// a cancel with no money on the order carries none of them.
func TestFromDomainEvent_OrderCancelledCarriesTheMoneyChoice(t *testing.T) {
	t.Parallel()
	tid, oid, actor, person := newUUID(), newUUID(), newUUID(), newUUID()
	on := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	e := order.CancelledEvent{OrderID: order.ID(oid), TenantID: tenancy.ID(tid), PriorState: order.StateConfirmed, Reason: "customer withdrew",
		Money: order.MoneyRefund, Refund: &order.RefundInstruction{Method: "neft", Reference: "UTR-9", RefundedOn: on}, CancelledAt: creditAt,
		CancelledByMembership: memberid.ID(actor), CancelledByOperatorPersonID: person}
	got, err := integrationevents.FromDomainEvent(e)
	require.NoError(t, err)
	require.Equal(t, integrationevents.OrderCancelledV1{OrderID: oid, TenantIDClaim: uuid.MustParse(tid), PriorState: "confirmed",
		Reason: "customer withdrew", Money: "refund", Refund: &integrationevents.RefundInstruction{Method: "neft", Reference: "UTR-9", RefundedOn: on},
		CancelledAtUTC: creditAt, CancelledByMembership: actor, CancelledByOperatorPersonID: person}, got)

	plain := e
	plain.Money, plain.Refund, plain.CancelledByOperatorPersonID = "", nil, ""
	got, err = integrationevents.FromDomainEvent(plain)
	require.NoError(t, err)
	keys := wireKeys(t, got)
	for _, k := range []string{"money", "refund", "cancelled_by_operator_person_id"} {
		require.NotContains(t, keys, k)
	}

	bad := e
	bad.CancelledByOperatorPersonID = "staff"
	_, err = integrationevents.FromDomainEvent(bad)
	require.ErrorIs(t, err, integrationevents.ErrInvalidUUID)
}

// One write of applications is one orders.credit_applied.v1, its items in the order the write named them; a reversal is
// orders.credit_application_reversed.v1. Both name the customer.
func TestFromDomainEvent_CreditApplications(t *testing.T) {
	t.Parallel()
	tid, lead, src, a1, a2, t1, t2 := newUUID(), newUUID(), newUUID(), newUUID(), newUUID(), newUUID(), newUUID()
	got, err := integrationevents.FromDomainEvent(creditapplication.Applied{TenantID: tenancy.ID(tid), PartyID: lead, SourceKind: creditapplication.SourceReceipt,
		SourceID: src, Items: []creditapplication.AppliedItem{
			{ApplicationID: creditapplication.ID(a1), TargetKind: creditapplication.TargetInvoice, TargetID: t1, AmountPaise: 3000},
			{ApplicationID: creditapplication.ID(a2), TargetKind: creditapplication.TargetOpening, TargetID: t2, AmountPaise: 1000},
		}, At: creditAt})
	require.NoError(t, err)
	require.Equal(t, integrationevents.CreditAppliedV1{TenantIDClaim: uuid.MustParse(tid), CustomerLeadID: lead, SourceKind: "receipt", SourceID: src,
		Items: []integrationevents.CreditAppliedItem{
			{ApplicationID: a1, TargetKind: "invoice", TargetID: t1, AmountPaise: 3000},
			{ApplicationID: a2, TargetKind: "opening", TargetID: t2, AmountPaise: 1000},
		}, OccurredAtUTC: creditAt}, got)
	require.Equal(t, "orders.credit_applied.v1", got.Topic())

	rev := newUUID()
	got, err = integrationevents.FromDomainEvent(creditapplication.Reversed{TenantID: tenancy.ID(tid), ApplicationID: creditapplication.ID(a1),
		ReversalID: creditapplication.ID(rev), PartyID: lead, SourceKind: creditapplication.SourceOpening, SourceID: src,
		TargetKind: creditapplication.TargetInvoice, TargetID: t1, AmountPaise: 3000, Reason: "wrong bill", At: creditAt})
	require.NoError(t, err)
	require.Equal(t, integrationevents.CreditApplicationReversedV1{TenantIDClaim: uuid.MustParse(tid), CustomerLeadID: lead, ApplicationID: a1,
		ReversalID: rev, SourceKind: "opening", SourceID: src, TargetKind: "invoice", TargetID: t1, AmountPaise: 3000, Reason: "wrong bill",
		OccurredAtUTC: creditAt}, got)
	require.Equal(t, "orders.credit_application_reversed.v1", got.Topic())
}

// An advance refund is orders.advance_refunded.v1 (its date is refunded_on on the wire, the column paid_on); its
// reversal orders.advance_refund_reversed.v1 with the author pair.
func TestFromDomainEvent_AdvanceRefunds(t *testing.T) {
	t.Parallel()
	tid, id, lead, rct, order := newUUID(), newUUID(), newUUID(), newUUID(), newUUID()
	paidOn := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	got, err := integrationevents.FromDomainEvent(advancerefund.Refunded{RefundID: advancerefund.ID(id), TenantID: tenancy.ID(tid), Number: "RFD-0001",
		CustomerLeadID: lead, ReceiptID: receipt.ID(rct), OrderID: order, AmountPaise: 4000, Method: payment.MethodNEFT, PaidOn: paidOn, At: creditAt})
	require.NoError(t, err)
	require.Equal(t, integrationevents.AdvanceRefundedV1{TenantIDClaim: uuid.MustParse(tid), RefundID: id, Number: "RFD-0001", ReceiptID: rct,
		CustomerLeadID: lead, OrderID: order, AmountPaise: 4000, RefundedOn: paidOn, OccurredAtUTC: creditAt}, got)
	require.Equal(t, "orders.advance_refunded.v1", got.Topic())
	require.Equal(t, "2026-12-14T00:00:00Z", wireKeys(t, got)["refunded_on"])

	rev, person := newUUID(), newUUID()
	got, err = integrationevents.FromDomainEvent(advancerefund.Reversed{RefundID: advancerefund.ID(id), ReversalID: advancerefund.ID(rev),
		TenantID: tenancy.ID(tid), CustomerLeadID: lead, ReceiptID: receipt.ID(rct), AmountPaise: 4000, Reason: "wrong account",
		By: creditapplication.Author{OperatorPersonID: person}, At: creditAt})
	require.NoError(t, err)
	require.Equal(t, integrationevents.AdvanceRefundReversedV1{TenantIDClaim: uuid.MustParse(tid), ReversalID: rev, RefundID: id, ReceiptID: rct,
		CustomerLeadID: lead, AmountPaise: 4000, Reason: "wrong account", ReversedByOperatorPersonID: person, OccurredAtUTC: creditAt}, got)
	require.Equal(t, "orders.advance_refund_reversed.v1", got.Topic())
	require.NotContains(t, wireKeys(t, got), "reversed_by_membership_id")
}

// The token saga's receipt-side steps are facts of the order's events (orders.order_token_accepted.v1 and the
// refusal) and of the receipt's state: they publish nothing of their own.
func TestFromDomainEvent_ReceiptTokenStepsAreIntraModule(t *testing.T) {
	t.Parallel()
	for _, e := range []any{receipt.TokenApplicationRetried{}, receipt.TokenHeld{}, receipt.TokenReleased{}, receipt.TokenApplied{}} {
		got, err := integrationevents.FromDomainEvent(e)
		require.NoError(t, err)
		require.Nil(t, got, "%T", e)
	}
}
