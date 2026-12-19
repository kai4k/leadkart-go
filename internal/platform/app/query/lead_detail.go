package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// VerificationCall is one entry of a lead's verification history as a company sees it: when, and how it ended. There is
// no note and no staff member in it (design call 10).
type VerificationCall struct {
	At      time.Time
	Outcome string
}

// MarketplaceLeadDetail is a lead as one company sees it in full: the card, the note staff wrote for buyers, whether the
// contact's consent is recorded, the verification history, the price build-up and, when the company holds it, the purchase.
type MarketplaceLeadDetail struct {
	Lead            MarketplaceLead
	PublicNote      string
	ConsentRecorded bool
	BasePaisa       int64  // the price override, else the tier's base price
	PurchaseID      string // the company's live purchase of the lead, "" when it holds none
	Calls           []VerificationCall
}

// VolumeDiscountBps is the discount the buyers already on the lead have earned the next buyer, in basis points of the base.
func (d MarketplaceLeadDetail) VolumeDiscountBps() int {
	if d.BasePaisa <= 0 || d.Lead.PriceNowPaisa >= d.BasePaisa {
		return 0
	}
	return int((d.BasePaisa - d.Lead.PriceNowPaisa) * 10000 / d.BasePaisa)
}

// MarketplaceLeadGetter reads one lead for one company: the company's own scope decides whether it may see it, and a lead
// it may not see is [platformlead.ErrNotFound].
type MarketplaceLeadGetter interface {
	GetMarketplaceLead(ctx context.Context, tenant platformlead.TenantID, id platformlead.ID) (MarketplaceLeadDetail, error)
}

// GetMarketplaceLeadQuery names the lead and the company reading it.
type GetMarketplaceLeadQuery struct {
	TenantID platformlead.TenantID
	LeadID   platformlead.ID
}

// GetMarketplaceLeadHandler answers one lead's detail.
type GetMarketplaceLeadHandler struct{ leads MarketplaceLeadGetter }

// NewGetMarketplaceLeadHandler wires the handler.
func NewGetMarketplaceLeadHandler(leads MarketplaceLeadGetter) GetMarketplaceLeadHandler {
	return GetMarketplaceLeadHandler{leads: leads}
}

// Handle reads the lead; one that is unlisted or sold out and not the company's is [platformlead.ErrNotFound].
func (h GetMarketplaceLeadHandler) Handle(ctx context.Context, q GetMarketplaceLeadQuery) (MarketplaceLeadDetail, error) {
	d, err := h.leads.GetMarketplaceLead(ctx, q.TenantID, q.LeadID)
	if err != nil {
		if errors.Is(err, platformlead.ErrNotFound) {
			return MarketplaceLeadDetail{}, err
		}
		return MarketplaceLeadDetail{}, fmt.Errorf("get marketplace lead: %w", err)
	}
	return d, nil
}

// MarketplaceLeadProber answers whether a company may see a lead at all: one existence read under the company's own scope, none of the
// lead's columns.
type MarketplaceLeadProber interface {
	MarketplaceLeadVisible(ctx context.Context, tenant platformlead.TenantID, id platformlead.ID) (bool, error)
}

// LeadVisibleQuery names the lead and the company asking.
type LeadVisibleQuery struct {
	TenantID platformlead.TenantID
	LeadID   platformlead.ID
}

// LeadVisibleHandler tells whether a company may see a lead (the purchase's way to choose 404 over another refusal).
type LeadVisibleHandler struct{ leads MarketplaceLeadProber }

// NewLeadVisibleHandler wires the handler.
func NewLeadVisibleHandler(leads MarketplaceLeadProber) LeadVisibleHandler {
	return LeadVisibleHandler{leads: leads}
}

// Handle answers whether the lead is visible to the company.
func (h LeadVisibleHandler) Handle(ctx context.Context, q LeadVisibleQuery) (bool, error) {
	ok, err := h.leads.MarketplaceLeadVisible(ctx, q.TenantID, q.LeadID)
	if err != nil {
		return false, fmt.Errorf("lead visible: %w", err)
	}
	return ok, nil
}
