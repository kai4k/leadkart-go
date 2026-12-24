package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
)

// Why a line's scheme is refused.
var (
	ErrSchemesOff          = errors.New("quotation: schemes are off")
	ErrSchemeNotApplicable = errors.New("quotation: scheme does not apply to this line")
)

// SchemeLineError names the line (0-based) whose scheme is refused.
type SchemeLineError struct {
	Line int
	Err  error
}

func (e *SchemeLineError) Error() string { return fmt.Sprintf("line %d: %s", e.Line+1, e.Err) }

// Unwrap returns the reason.
func (e *SchemeLineError) Unwrap() error { return e.Err }

// SchemeReader reads the schemes the lines picked.
type SchemeReader interface {
	ListByIDs(ctx context.Context, tenantID tenancy.ID, ids []scheme.ID) (map[scheme.ID]*scheme.Scheme, error)
}

// WithSchemes lets quoted lines pick a free-quantity scheme.
func (h CreateQuotationHandler) WithSchemes(s SchemeReader) CreateQuotationHandler {
	h.schemes = s
	return h
}

// WithSchemes lets quoted lines pick a free-quantity scheme.
func (h ReviseQuotationHandler) WithSchemes(s SchemeReader) ReviseQuotationHandler {
	h.schemes = s
	return h
}

// applySchemes puts each picked scheme's free units on its line. A scheme is checked against the
// customer, the product and today each time a revision is priced; the line then keeps what it was given.
func applySchemes(
	ctx context.Context, schemes SchemeReader, p commercepolicy.Versioned, tenantID tenancy.ID, leadID string,
	lines []QuotationLine, items []quotation.LineItem, now time.Time,
) error {
	var ids []scheme.ID
	for i, l := range lines {
		if l.SchemeID == "" {
			continue
		}
		// policy-reads: pricing.scheme_enabled pricing.scheme_valuation
		if !p.Policy.Pricing.SchemeEnabled || schemes == nil {
			return &SchemeLineError{Line: i, Err: ErrSchemesOff}
		}
		ids = append(ids, scheme.ID(l.SchemeID))
	}
	if len(ids) == 0 {
		return nil
	}
	found, err := schemes.ListByIDs(ctx, tenantID, ids)
	if err != nil {
		return fmt.Errorf("read schemes: %w", err)
	}
	today := expiry.BusinessDay(now, p.Policy.Expiry.BusinessDayUTCOffsetMinutes)
	for i, l := range lines {
		if l.SchemeID == "" {
			continue
		}
		s, ok := found[scheme.ID(l.SchemeID)]
		if !ok || s.Terms().ProductID != items[i].ProductID || !s.AppliesOn(leadID, today) || s.FreeFor(items[i].Quantity) == 0 {
			return &SchemeLineError{Line: i, Err: ErrSchemeNotApplicable}
		}
		items[i].SchemeID = l.SchemeID
		items[i].FreeQuantity = s.FreeFor(items[i].Quantity)
		items[i].SchemeValuation = p.Policy.Pricing.SchemeValuation
	}
	return nil
}
