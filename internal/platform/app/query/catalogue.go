package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// The sort keys of the staff's catalogue (its OpenAPI enum values are "<key>:<dir>"; SortLastVerifiedAt is the browse's key too).
const (
	SortPurchaseCount = "purchase_count"
	SortSlotsLeft     = "slots"
)

// CatalogueFilter narrows the catalogue; the zero value is no filter. Open is true for leads with a slot left and false for sold out
// ones; Mobile is an exact number (E.164); Q holds the lower-cased search tokens of the lead's place and products.
type CatalogueFilter struct {
	ListingStates []string
	Open          *bool
	Tiers         []string
	VerifiedVias  []string
	GstVerified   *bool
	From, To      *time.Time // last verified in [From, To)
	Mobile        string
	Q             []string
}

// CatalogueLead is one lead as staff see it: every fact, the contact's own details included.
type CatalogueLead struct {
	ID              string
	SourceContactID string
	ContactName     string
	MobileE164      string
	Email           string
	Pincode         string
	City            string
	District        string
	State           string
	BusinessType    string
	MedicineSystem  string
	ProductRanges   []string
	OrderValue      string
	BuyTimeline     string
	HasDrugLicence  bool
	HasGst          bool
	GstVerified     bool
	Tier            string
	SaleLimit       int
	PurchaseCount   int
	BasePricePaisa  int64
	// PriceOverridePaisa is the price staff set for this lead against the tier's base, nil when none.
	PriceOverridePaisa *int64
	CurrentPricePaisa  int64
	ListingState       string
	UnlistedReason     string
	LastVerifiedAt     time.Time
	VerifiedVia        string
	ConsentRecorded    bool
	PublicNote         string
	DoNotContact       bool
}

// SlotsLeft is the sale limit less the slots held.
func (l CatalogueLead) SlotsLeft() int { return max(l.SaleLimit-l.PurchaseCount, 0) }

// LeadBuyer is a company that bought a lead.
type LeadBuyer struct {
	TenantID       string
	CompanyName    string
	PurchasedAt    time.Time
	State          string
	PricingMode    string
	AmountPaisa    *int64
	ListPricePaisa *int64
}

// CatalogueLeadDetail is one lead with the street and dosage forms and the companies that bought it.
type CatalogueLeadDetail struct {
	CatalogueLead
	Street      string
	DosageForms []string
	Buyers      []LeadBuyer
}

// CatalogueReader is the read side of the catalogue, declared with its consumer. ListCatalogue answers up to limit rows of the sort
// after the cursor; GetCatalogueLead is [platformlead.ErrNotFound] for an unknown lead.
type CatalogueReader interface {
	ListCatalogue(ctx context.Context, sort listquery.Sort, f CatalogueFilter, cursor pagination.Cursor, limit int) ([]CatalogueLead, error)
	GetCatalogueLead(ctx context.Context, id platformlead.ID) (CatalogueLeadDetail, error)
}

// ListCatalogueQuery is one page request.
type ListCatalogueQuery struct {
	Sort     listquery.Sort
	Filter   CatalogueFilter
	Cursor   pagination.Cursor
	PageSize int
}

// ListCatalogueHandler pages the catalogue.
type ListCatalogueHandler struct{ reader CatalogueReader }

// NewListCatalogueHandler wires the handler.
func NewListCatalogueHandler(reader CatalogueReader) ListCatalogueHandler {
	return ListCatalogueHandler{reader: reader}
}

// Handle answers one page; the cursor of its last row is issued for the sort asked.
func (h ListCatalogueHandler) Handle(ctx context.Context, q ListCatalogueQuery) (pagination.Page[CatalogueLead], error) {
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.reader.ListCatalogue(ctx, q.Sort, q.Filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[CatalogueLead]{}, fmt.Errorf("list catalogue: %w", err)
	}
	return pagination.BuildPage(rows, size, pagination.BindPlatform(pagination.ListPlatformCatalogueLeads), func(l CatalogueLead) pagination.Cursor { return catalogueCursor(q.Sort, l) })
}

// catalogueCursor is the cursor standing on l under sort.
func catalogueCursor(sort listquery.Sort, l CatalogueLead) pagination.Cursor {
	c := pagination.Cursor{Key: sort.String(), ID: l.ID}
	switch sort.Key {
	case SortLastVerifiedAt:
		c.SortValue = l.LastVerifiedAt
	case SortPurchaseCount:
		n := int64(l.PurchaseCount)
		c.Num = &n
	case SortSlotsLeft:
		n := int64(l.SlotsLeft())
		c.Num = &n
	}
	return c
}

// GetCatalogueLeadQuery names the lead.
type GetCatalogueLeadQuery struct{ LeadID platformlead.ID }

// GetCatalogueLeadHandler reads one lead as staff see it.
type GetCatalogueLeadHandler struct{ reader CatalogueReader }

// NewGetCatalogueLeadHandler wires the handler.
func NewGetCatalogueLeadHandler(reader CatalogueReader) GetCatalogueLeadHandler {
	return GetCatalogueLeadHandler{reader: reader}
}

// Handle answers the lead, or [platformlead.ErrNotFound].
func (h GetCatalogueLeadHandler) Handle(ctx context.Context, q GetCatalogueLeadQuery) (CatalogueLeadDetail, error) {
	d, err := h.reader.GetCatalogueLead(ctx, q.LeadID)
	if err != nil {
		if errors.Is(err, platformlead.ErrNotFound) {
			return CatalogueLeadDetail{}, err
		}
		return CatalogueLeadDetail{}, fmt.Errorf("get catalogue lead: %w", err)
	}
	return d, nil
}

// TierView is a tier's defaults as staff read and set them.
type TierView struct {
	Code             string
	DefaultSaleLimit int
	BasePricePaisa   int64
	UpdatedAt        time.Time
	UpdatedBy        string
}

// TierLister is the read side of the tiers.
type TierLister interface {
	ListTiers(ctx context.Context) ([]TierView, error)
}

// TiersQuery asks for every tier.
type TiersQuery struct{}

// GetTiersHandler answers the tiers' defaults.
type GetTiersHandler struct{ tiers TierLister }

// NewGetTiersHandler wires the handler.
func NewGetTiersHandler(tiers TierLister) GetTiersHandler { return GetTiersHandler{tiers: tiers} }

// Handle answers every tier, cheapest first.
func (h GetTiersHandler) Handle(ctx context.Context, _ TiersQuery) ([]TierView, error) {
	out, err := h.tiers.ListTiers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list tiers: %w", err)
	}
	return out, nil
}

// DiscountRuleView is the volume discount rule and who last changed it.
type DiscountRuleView struct {
	PerShareBps int
	CapBps      int
	UpdatedAt   time.Time
	UpdatedBy   string
}

// DiscountRuleReader is the read side of the discount rule.
type DiscountRuleReader interface {
	DiscountRule(ctx context.Context) (DiscountRuleView, error)
}

// DiscountRuleQuery asks for the rule.
type DiscountRuleQuery struct{}

// GetDiscountRuleHandler answers the volume discount rule.
type GetDiscountRuleHandler struct{ rules DiscountRuleReader }

// NewGetDiscountRuleHandler wires the handler.
func NewGetDiscountRuleHandler(rules DiscountRuleReader) GetDiscountRuleHandler {
	return GetDiscountRuleHandler{rules: rules}
}

// Handle answers the rule.
func (h GetDiscountRuleHandler) Handle(ctx context.Context, _ DiscountRuleQuery) (DiscountRuleView, error) {
	out, err := h.rules.DiscountRule(ctx)
	if err != nil {
		return DiscountRuleView{}, fmt.Errorf("discount rule: %w", err)
	}
	return out, nil
}
