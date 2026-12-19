package command

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// AdvanceRulesReader reads the company's advance mode and value, from the Orders replica of the commerce policy; the pg
// adapter joins the transaction on ctx.
type AdvanceRulesReader interface {
	AdvanceRules(ctx context.Context, tid tenant.ID) (commercepolicy.Payment, error)
}

// ConfirmRules are the company rules a confirm is judged by.
type ConfirmRules interface {
	CreditRulesReader
	AdvanceRulesReader
}

// ReceiptRules are the company rules a receipt is judged by.
type ReceiptRules interface {
	InvoiceTermsReader
	AdvanceRulesReader
}

// advancePaid is the advance the order holds: the live money on its token, 0 when it has none.
func advancePaid(ctx context.Context, tokens TokenLiveReader, o *order.Order) (int64, error) {
	ref, ok := o.TokenRef()
	if !ok {
		return 0, nil
	}
	paid, err := tokens.LiveTokenPaise(ctx, o.TenantID(), ref)
	if err != nil {
		return 0, fmt.Errorf("read the order's token money: %w", err)
	}
	return paid, nil
}

// requireAdvance refuses a token receipt of amountPaise below the advance its order owes (*receipt.BelowAdvanceError).
func requireAdvance(ctx context.Context, rules AdvanceRulesReader, o *order.Order, amountPaise int64) error {
	p, err := rules.AdvanceRules(ctx, o.TenantID())
	if err != nil {
		return fmt.Errorf("read the advance rules: %w", err)
	}
	if required := commercepolicy.AdvanceRequiredPaise(p, o.GrandTotalPaise()); amountPaise < required {
		return &receipt.BelowAdvanceError{RequiredPaise: required}
	}
	return nil
}
