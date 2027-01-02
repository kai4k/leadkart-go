package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// PriceListReader reads the rates a customer's price lists give on a day.
type PriceListReader interface {
	RatesInForce(ctx context.Context, tenantID tenancy.ID, leadID string, productIDs []string, on time.Time) (pricelist.InForce, error)
}

// WithPriceLists prices quoted lines from the customer's price lists.
func (h CreateQuotationHandler) WithPriceLists(l PriceListReader) CreateQuotationHandler {
	h.priceLists = l
	return h
}

// WithPriceLists prices quoted lines from the customer's price lists.
func (h ReviseQuotationHandler) WithPriceLists(l PriceListReader) ReviseQuotationHandler {
	h.priceLists = l
	return h
}

// applyPriceLists puts today's list rates on the catalogue entries; a product no list names keeps
// the product master's rate.
func applyPriceLists(
	ctx context.Context, lists PriceListReader, p commercepolicy.Versioned, tenantID tenancy.ID, leadID string,
	productIDs []string, catalogue map[string]quotation.CatalogPrice, now time.Time,
) error {
	if lists == nil || len(productIDs) == 0 {
		return nil
	}
	today := expiry.BusinessDay(now, p.Policy.Expiry.BusinessDayUTCOffsetMinutes)
	inForce, err := lists.RatesInForce(ctx, tenantID, leadID, productIDs, today)
	if err != nil {
		return fmt.Errorf("read price lists: %w", err)
	}
	for id, price := range catalogue {
		if r, ok := inForce.Rates[id]; ok {
			price.PriceListRatePaise, price.PriceListID = r.RatePaise, string(r.ListID)
		} else {
			price.PTSRateMissing = inForce.Tier == pricelist.TierPTS
		}
		catalogue[id] = price
	}
	return nil
}
