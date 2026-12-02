package quotation

import (
	"errors"
	"fmt"
	"strings"
)

// Price integrity: every money figure on a quotation line comes from the company's product master,
// never from the caller. The caller says which product, how many, and how much discount off the list
// rate; [PriceLine] works out the rest. A request that carries its own price is refused at the port.

// ErrProductNotFound is a line whose product is not in the company's catalogue. Map to 422.
var ErrProductNotFound = errors.New("quotation: product not in the catalogue")

// ErrProductInactive is a line whose product the company has made inactive. Map to 422.
var ErrProductInactive = errors.New("quotation: product inactive")

// ErrProductUnpriced is a line whose product has neither a sale rate nor an MRP to price it from.
var ErrProductUnpriced = errors.New("quotation: product has no rate to quote")

// ErrProductHSNMissing is a line whose product has no HSN code: GSTR-1 needs one on every taxable sale,
// so it cannot be priced. Map to 422 product_hsn_missing on the line's product_id ([HSNMissingError]).
var ErrProductHSNMissing = errors.New("quotation: product has no HSN code")

// HSNMissingError is [ErrProductHSNMissing] on line Line (0-based) of a priced revision.
type HSNMissingError struct {
	Line      int
	ProductID string
}

func (e *HSNMissingError) Error() string {
	return fmt.Sprintf("item[%d]: %v: %s", e.Line, ErrProductHSNMissing, e.ProductID)
}

// Unwrap makes errors.Is(err, ErrProductHSNMissing) hold.
func (e *HSNMissingError) Unwrap() error { return ErrProductHSNMissing }

// ErrDiscountDisabled is a line below the list rate while the company has discounts off.
var ErrDiscountDisabled = errors.New("quotation: discounts are off for this company")

// ErrDiscountOverCap is a line discount above the company's cap, which no approval can lift.
var ErrDiscountOverCap = errors.New("quotation: discount above the company cap")

// ErrDiscountApprovalRequired is a conversion of a quotation whose discount is above the converting
// member's limit with no approved request on its current revision. Map to 409.
var ErrDiscountApprovalRequired = errors.New("quotation: discount above your limit needs an approval")

// MaxLineItems bounds a revision: the lines persist as one JSONB document and are priced in one
// catalogue read.
const MaxLineItems = 200

// FullDiscountBps is 100% in basis points.
const FullDiscountBps = 10000

// CatalogPrice is what the product master says about a product at quoting time.
type CatalogPrice struct {
	ProductID string
	SKU       string
	Name      string
	Active    bool
	// MrpPaise is the lowest printed MRP among the product's sellable batches (the batches stock can
	// be allocated from); 0 when it has none. Allocation re-checks each batch's MRP (DPCO).
	MrpPaise int64
	// DefaultSaleRatePaise is the product's list rate (PTR); 0 when the company has not set one.
	DefaultSaleRatePaise int64
	GstRateBps           int32
	// HSN is the product's HSN code: the line carries it to the invoice.
	HSN string
}

// ListRatePaise is the rate a discount is measured against: the sale rate, else the MRP.
func (p CatalogPrice) ListRatePaise() int64 {
	if p.DefaultSaleRatePaise > 0 {
		return p.DefaultSaleRatePaise
	}
	return p.MrpPaise
}

// ErrRateOverrideNotAllowed is a line carrying its own rate where the company does not allow a
// typed rate (pricing.rate_override off) or the caller may not type one
// (orders.quotations.override_rate). Map to 422 rate_override_not_allowed.
var ErrRateOverrideNotAllowed = errors.New("quotation: a typed rate is not allowed here")

// LineRequest is the caller's say on one line: the product, how many, and either a discount off its
// list rate or (where the company allows a typed rate and the caller may type one) the rate itself.
type LineRequest struct {
	ProductID   string
	Quantity    int32
	DiscountBps int32
	// RatePaise is a typed sale rate; 0 = none (the list rate less DiscountBps).
	RatePaise int64
}

// PriceLine prices one line from the catalogue. One rounding rule for both ways of pricing a line:
// the customer never gets more off than the discount the limits and the approvals see. A discount
// line's sale rate is the list rate less the discount AMOUNT rounded DOWN to the paisa (the sale rate
// rounds up), so the sale rate never implies more than the stated discount_bps (199 paise at 5% sells
// at 190, 4.52% off, never 189, 5.03%). A typed rate (RatePaise) is the sale rate itself, at most the
// list rate; its discount is measured against the list rate, rounded UP to the basis point, so a
// typed rate never reads as a smaller discount than it is.
func PriceLine(req LineRequest, price CatalogPrice) (LineItem, error) {
	if !price.Active {
		return LineItem{}, fmt.Errorf("%w: %s", ErrProductInactive, req.ProductID)
	}
	list := price.ListRatePaise()
	if list <= 0 {
		return LineItem{}, fmt.Errorf("%w: %s", ErrProductUnpriced, req.ProductID)
	}
	if strings.TrimSpace(price.HSN) == "" {
		return LineItem{}, fmt.Errorf("%w: %s", ErrProductHSNMissing, req.ProductID)
	}
	if req.DiscountBps < 0 || req.DiscountBps >= FullDiscountBps {
		return LineItem{}, fmt.Errorf("%w: line.discount_bps must be 0..%d (got %d)", ErrInvalid, FullDiscountBps-1, req.DiscountBps)
	}
	bps, sale := req.DiscountBps, list-list*int64(req.DiscountBps)/FullDiscountBps
	if req.RatePaise != 0 {
		if req.DiscountBps != 0 {
			return LineItem{}, fmt.Errorf("%w: a line carries a discount or a typed rate, not both", ErrInvalid)
		}
		if req.RatePaise < 0 || req.RatePaise > list {
			return LineItem{}, fmt.Errorf("%w: line.unit_rate_paise must be 1..%d, the list rate (got %d)", ErrInvalid, list, req.RatePaise)
		}
		off := (list - req.RatePaise) * FullDiscountBps
		bps, sale = int32((off+list-1)/list), req.RatePaise //nolint:gosec // below FullDiscountBps: the rate is positive and at most the list
		if bps >= FullDiscountBps {
			return LineItem{}, fmt.Errorf("%w: line.unit_rate_paise %d is a whole discount off %d", ErrInvalid, req.RatePaise, list)
		}
	}
	li := LineItem{
		ProductID:      req.ProductID,
		SKU:            price.SKU,
		Description:    price.Name,
		Quantity:       req.Quantity,
		UnitMrpPaise:   price.MrpPaise,
		ListRatePaise:  list,
		DiscountBps:    bps,
		UnitSalePaise:  sale,
		GstRateBps:     price.GstRateBps,
		HSN:            price.HSN,
		RateOverridden: req.RatePaise != 0,
	}
	if price.MrpPaise > 0 && list > price.MrpPaise {
		return LineItem{}, fmt.Errorf("%w: the list rate of %s (%d) exceeds its MRP (%d)", ErrInvalid, price.SKU, list, price.MrpPaise)
	}
	if err := li.Validate(); err != nil {
		return LineItem{}, err
	}
	return li, nil
}

// PriceLines prices every line against prices (product id to its catalogue entry). A product missing
// from prices is not in the company's catalogue.
func PriceLines(reqs []LineRequest, prices map[string]CatalogPrice) ([]LineItem, error) {
	if len(reqs) > MaxLineItems {
		return nil, fmt.Errorf("%w: at most %d lines (got %d)", ErrInvalid, MaxLineItems, len(reqs))
	}
	out := make([]LineItem, 0, len(reqs))
	for i, req := range reqs {
		if req.ProductID == "" {
			return nil, fmt.Errorf("%w: item[%d]: line.product_id required", ErrInvalid, i)
		}
		price, ok := prices[req.ProductID]
		if !ok {
			return nil, fmt.Errorf("%w: item[%d]: %s", ErrProductNotFound, i, req.ProductID)
		}
		li, err := PriceLine(req, price)
		if errors.Is(err, ErrProductHSNMissing) {
			return nil, &HSNMissingError{Line: i, ProductID: req.ProductID}
		}
		if err != nil {
			return nil, fmt.Errorf("item[%d]: %w", i, err)
		}
		out = append(out, li)
	}
	return out, nil
}

// CheckRateOverride refuses a typed rate unless the company allows one (pricing.rate_override) and
// the caller may type one: otherwise every line is priced at the master rate less its discount.
func CheckRateOverride(reqs []LineRequest, allowed, mayOverride bool) error {
	for i, r := range reqs {
		if r.RatePaise == 0 {
			continue
		}
		if !allowed {
			return fmt.Errorf("%w: item[%d]: the company prices every line from the product master (pricing.rate_override is off)", ErrRateOverrideNotAllowed, i)
		}
		if !mayOverride {
			return fmt.Errorf("%w: item[%d]: typing a rate needs orders.quotations.override_rate", ErrRateOverrideNotAllowed, i)
		}
	}
	return nil
}

// MaxDiscountBps is a revision's discount: its largest line discount.
func MaxDiscountBps(items []LineItem) int32 {
	var most int32
	for _, it := range items {
		most = max(most, it.DiscountBps)
	}
	return most
}

// CheckDiscountPolicy applies the company's discount switch and cap, which bind everyone: with
// discounts off no line may sit below its list rate, and no line may go above the cap.
func CheckDiscountPolicy(items []LineItem, enabled bool, capBps int) error {
	most := MaxDiscountBps(items)
	if most == 0 {
		return nil
	}
	if !enabled {
		return ErrDiscountDisabled
	}
	if int(most) > capBps {
		return fmt.Errorf("%w: %d bps is above the cap of %d bps", ErrDiscountOverCap, most, capBps)
	}
	return nil
}
