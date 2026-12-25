package query

import (
	"context"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/drugschedule"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// MaxPricedProducts bounds one price read (a quotation's distinct products).
const MaxPricedProducts = 200

// ProductPrice is what the product master says one product sells for.
type ProductPrice struct {
	ProductID string
	SKU       string
	Name      string
	Active    bool
	// MrpPaise is the lowest printed MRP among the product's sellable batches (free units, an
	// expiry the company may still sell): the batches FEFO may allocate, so a rate at most this
	// MRP is at most the MRP of any pack that can ship (DPCO). 0 when the product has none, or none
	// of them carries an MRP.
	MrpPaise int64
	// MRPMissing: the product has sellable batches and none of them carries an MRP (an imported
	// batch): Orders does not quote it (Ruling 9).
	MRPMissing bool
	// MRPMissingBatch is, when MRPMissing, a sellable batch to fill (the oldest: its lowest id).
	MRPMissingBatch      BatchRef
	DefaultSaleRatePaise int64
	GstRateBps           int32
	// GSTRateSet is false for a product imported without a rate (GstRateBps is then 0, not a
	// 0% rate): its gst_rate is missing (completeness).
	GSTRateSet bool
	// HSN is the product's HSN code: the sales line carries it to the invoice (PUR-I26); "" when
	// an import left it missing.
	HSN string
	// ScheduleClassID is the company's drug schedule class of the product; Schedule is what it restricts.
	ScheduleClassID string
	Schedule        drugschedule.Schedule
}

// ProductPriceReader reads the prices of a set of products in one statement; minSellable is the
// one expiry bound (a batch is sellable exactly when its expiry is on or after it). The ids are
// distinct: the read answers one row per id it is given, so a repeated id would answer twice.
type ProductPriceReader interface {
	ProductPrices(ctx context.Context, tenantID tenancy.ID, ids []string, minSellable time.Time) ([]ProductPrice, error)
}

// ProductPricesHandler answers Orders' pricing question: the composition root binds Orders'
// catalogue port to it, so every price on a quotation line comes from the product master.
type ProductPricesHandler struct {
	reader ProductPriceReader
	policy PolicyReader
	now    func() time.Time
}

// NewProductPricesHandler wires the handler. window resolves the company's expiry bound, the same
// one FEFO allocation applies.
func NewProductPricesHandler(reader ProductPriceReader, policy PolicyReader, now func() time.Time) ProductPricesHandler {
	if reader == nil {
		panic("query: NewProductPricesHandler reader required")
	}
	requireWindow("NewProductPricesHandler", policy, now)
	return ProductPricesHandler{reader: reader, policy: policy, now: now}
}

// ProductPricesQuery names the products to price.
type ProductPricesQuery struct {
	TenantID   tenancy.ID
	ProductIDs []string
}

// Handle returns the price of each product the company has; an unknown id is absent.
func (h ProductPricesHandler) Handle(ctx context.Context, q ProductPricesQuery) (map[string]ProductPrice, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("product prices: tenant id required")
	}
	if len(q.ProductIDs) > MaxPricedProducts {
		return nil, fmt.Errorf("product prices: at most %d products (got %d)", MaxPricedProducts, len(q.ProductIDs))
	}
	out := make(map[string]ProductPrice, len(q.ProductIDs))
	if len(q.ProductIDs) == 0 {
		return out, nil
	}
	w, err := saleWindow(ctx, h.policy, q.TenantID, h.now())
	if err != nil {
		return nil, fmt.Errorf("product prices: %w", err)
	}
	rows, err := h.reader.ProductPrices(ctx, q.TenantID, q.ProductIDs, w.MinSellable)
	if err != nil {
		return nil, fmt.Errorf("product prices: %w", err)
	}
	for _, p := range rows {
		if c, ok := w.Policy.DrugSchedule.ScheduleClassByID(p.ScheduleClassID); ok {
			p.Schedule = commercepolicy.PrescriptionSchedule(c)
		}
		out[p.ProductID] = p
	}
	return out, nil
}
