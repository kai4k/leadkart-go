package quotation

import (
	"errors"
	"fmt"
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
	// MrpPaise is the printed MRP the product sells under (its newest batch); 0 when no batch exists.
	MrpPaise int64
	// DefaultSaleRatePaise is the product's list rate (PTR); 0 when the company has not set one.
	DefaultSaleRatePaise int64
	GstRateBps           int32
}

// ListRatePaise is the rate a discount is measured against: the sale rate, else the MRP.
func (p CatalogPrice) ListRatePaise() int64 {
	if p.DefaultSaleRatePaise > 0 {
		return p.DefaultSaleRatePaise
	}
	return p.MrpPaise
}

// LineRequest is the caller's say on one line.
type LineRequest struct {
	ProductID   string
	Quantity    int32
	DiscountBps int32
}

// PriceLine prices one line from the catalogue. The sale rate is the list rate less the discount,
// rounded half up to the paisa.
func PriceLine(req LineRequest, price CatalogPrice) (LineItem, error) {
	if !price.Active {
		return LineItem{}, fmt.Errorf("%w: %s", ErrProductInactive, req.ProductID)
	}
	list := price.ListRatePaise()
	if list <= 0 {
		return LineItem{}, fmt.Errorf("%w: %s", ErrProductUnpriced, req.ProductID)
	}
	if req.DiscountBps < 0 || req.DiscountBps >= FullDiscountBps {
		return LineItem{}, fmt.Errorf("%w: line.discount_bps must be 0..%d (got %d)", ErrInvalid, FullDiscountBps-1, req.DiscountBps)
	}
	off := (list*int64(req.DiscountBps) + FullDiscountBps/2) / FullDiscountBps
	li := LineItem{
		ProductID:     req.ProductID,
		SKU:           price.SKU,
		Description:   price.Name,
		Quantity:      req.Quantity,
		UnitMrpPaise:  price.MrpPaise,
		ListRatePaise: list,
		DiscountBps:   req.DiscountBps,
		UnitSalePaise: list - off,
		GstRateBps:    price.GstRateBps,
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
		if err != nil {
			return nil, fmt.Errorf("item[%d]: %w", i, err)
		}
		out = append(out, li)
	}
	return out, nil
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
