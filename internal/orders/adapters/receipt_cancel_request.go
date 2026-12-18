// receipt_cancel_request.go — a cancelled receipt's word to its order, kept as one JSON column beside the cancel
// (migration 20261227010007): what "Try again" of the order's step sends again.

package adapters

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// cancelRequestJSON is the stored shape of [receipt.CancelRequest]'s word (the requested-at moment has its own column).
type cancelRequestJSON struct {
	Actor          string      `json:"actor"`
	Choice         string      `json:"order_choice,omitempty"`
	StateSeen      string      `json:"order_state_seen,omitempty"`
	Money          string      `json:"money,omitempty"`
	Refund         *refundJSON `json:"refund,omitzero"`
	MoneySeenPaise int64       `json:"money_seen_paise,omitempty"`
}

type refundJSON struct {
	Method     string `json:"method"`
	Reference  string `json:"reference,omitempty"`
	RefundedOn string `json:"refunded_on"`
}

// marshalCancelRequest is the column's value; nil (NULL) for a receipt that was not cancelled.
func marshalCancelRequest(rc *receipt.Receipt) ([]byte, *time.Time, error) {
	req, ok := rc.CancelRequest()
	if !ok {
		return nil, nil, nil
	}
	j := cancelRequestJSON{Actor: req.Actor.String(), Choice: string(req.ForOrder.Choice), StateSeen: string(req.ForOrder.OrderStateSeen),
		Money: string(req.ForOrder.Money), MoneySeenPaise: req.ForOrder.MoneySeenPaise}
	if f := req.ForOrder.Refund; f != nil {
		j.Refund = &refundJSON{Method: f.Method, Reference: f.Reference, RefundedOn: f.RefundedOn.Format(time.DateOnly)}
	}
	raw, err := json.Marshal(j)
	if err != nil {
		return nil, nil, fmt.Errorf("orders receipt: encode the cancel request: %w", err)
	}
	at := req.RequestedAt
	return raw, &at, nil
}

// unmarshalCancelRequest rebuilds the request from its column and moment; nil for a receipt that was not cancelled.
func unmarshalCancelRequest(raw []byte, at *time.Time) (*receipt.CancelRequest, error) {
	if raw == nil || at == nil {
		return nil, nil //nolint:nilnil // a receipt that was not cancelled has no request
	}
	var j cancelRequestJSON
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, fmt.Errorf("orders receipt: decode the cancel request: %w", err)
	}
	f := receipt.ForOrder{Choice: receipt.OrderChoice(j.Choice), OrderStateSeen: order.State(j.StateSeen), Money: order.MoneyChoice(j.Money), MoneySeenPaise: j.MoneySeenPaise}
	if j.Refund != nil {
		on, err := time.Parse(time.DateOnly, j.Refund.RefundedOn)
		if err != nil {
			return nil, fmt.Errorf("orders receipt: decode the refund day: %w", err)
		}
		f.Refund = &order.RefundInstruction{Method: j.Refund.Method, Reference: j.Refund.Reference, RefundedOn: on}
	}
	return &receipt.CancelRequest{Actor: membership.ID(j.Actor), ForOrder: f, RequestedAt: at.UTC()}, nil
}
