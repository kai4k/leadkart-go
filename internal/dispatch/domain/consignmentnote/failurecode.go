package consignmentnote

import (
	"fmt"
	"slices"
)

// FailureCode is why a dispatch attempt failed: the refusing module's wire code, from a closed list
// (design X4E §2). They are the codes the five order refusals carried as HTTP 409s before the dispatch
// became a saga; the note keeps one as its dispatch_failure.
type FailureCode string

// Closed catalogue, wire-stable (equal to Orders' dispatchrequest.Reason list; cmd/api proves it).
const (
	// FailureOrderNotInvoiced: the order has no tax invoice (or is unknown to the company).
	FailureOrderNotInvoiced FailureCode = "order_not_invoiced"
	// FailureOrderNotDispatchable: the order is in a state goods do not leave from (cancelled, already dispatched).
	FailureOrderNotDispatchable FailureCode = "order_not_dispatchable"
	// FailureOrderStockMismatch: the order's hold does not equal what it confirmed (or it confirmed nothing).
	FailureOrderStockMismatch FailureCode = "order_stock_mismatch"
	// FailureOrderStockNotHeld: the order holds no stock to ship.
	FailureOrderStockNotHeld FailureCode = "order_stock_not_held"
	// FailureOrderStockExpired: a held batch is past its printed expiry.
	FailureOrderStockExpired FailureCode = "order_stock_expired"
	// FailurePaymentGateNotMet: the company's dispatch rule asks money the order has not received yet.
	FailurePaymentGateNotMet FailureCode = "payment_gate_not_met"
)

// String returns the wire form.
func (c FailureCode) String() string { return string(c) }

// IsValid reports whether c is in the catalogue.
func (c FailureCode) IsValid() bool { return slices.Contains(failureCodes, c) }

var failureCodes = []FailureCode{
	FailureOrderNotInvoiced, FailureOrderNotDispatchable, FailureOrderStockMismatch,
	FailureOrderStockNotHeld, FailureOrderStockExpired, FailurePaymentGateNotMet,
}

// FailureCodes is the closed list (a copy), for the contract test that compares it with Orders' refusal reasons.
func FailureCodes() []FailureCode { return slices.Clone(failureCodes) }

// ParseFailureCode turns an untrusted wire string (Orders' refusal reason) into a [FailureCode], or
// [ErrInvalid].
func ParseFailureCode(raw string) (FailureCode, error) {
	c := FailureCode(raw)
	if !c.IsValid() {
		return "", fmt.Errorf("%w: failure code %q not in catalogue", ErrInvalid, raw)
	}
	return c, nil
}
