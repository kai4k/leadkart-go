package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// The sort keys of the marketplace browse (its OpenAPI enum values are "<key>:<dir>").
const (
	SortLastVerifiedAt = "last_verified_at"
	SortPrice          = "price"
	SortSlots          = "slots"
	SortOrderValue     = "order_value"
)

// MarketplaceFilter narrows the browse; the zero value is no filter. Every multi-value field is "any of"; the prefixes
// are the first digits of a pincode, no longer than the masked pincode shows. Q holds the lower-cased search tokens
// (each prefix-matched against the lead's tokens, all of them must match).
type MarketplaceFilter struct {
	States, Districts, Cities, PincodePrefixes                       []string
	BusinessTypes, MedicineSystems, OrderValues, BuyTimelines, Tiers []string
	ProductRanges, DosageForms                                       []string
	HasDrugLicence, HasGst, GstVerified, Exclusive                   *bool
	PriceMinPaisa, PriceMaxPaisa                                     *int64
	VerifiedWithinDays                                               *int
	VerifiedSince                                                    *time.Time // set from VerifiedWithinDays by the handler
	SlotsMin                                                         *int
	Q                                                                []string
}

// MarketplaceLead is one lead as a company that has not bought it sees it: the public facts only. The real name, the
// mobile, the email, the GSTIN, the PAN, the street and the full pincode are not in it, because the reader never selects
// them (the name and the pincode arrive already masked).
type MarketplaceLead struct {
	ID             string
	MaskedName     string
	MaskedPincode  string
	City           string
	District       string
	State          string
	BusinessType   string
	MedicineSystem string
	ProductRanges  []string
	DosageForms    []string
	OrderValue     string
	BuyTimeline    string
	HasDrugLicence bool
	HasGst         bool
	GstVerified    bool
	Tier           string
	SaleLimit      int
	PurchaseCount  int
	PriceNowPaisa  int64 // the price the next buyer is listed at
	OrderValueRank int
	LastVerifiedAt time.Time
	VerifiedVia    string
}

// SlotsLeft is how many more companies may buy it.
func (l MarketplaceLead) SlotsLeft() int { return max(l.SaleLimit-l.PurchaseCount, 0) }

// Exclusive is a lead sold to one company only.
func (l MarketplaceLead) Exclusive() bool { return l.SaleLimit == 1 }

// MarketplaceBrowser is the read side of the browse, declared with its consumer: up to limit rows of the sort after the
// cursor, that the company has not bought, under the company's own scope.
type MarketplaceBrowser interface {
	BrowseMarketplace(ctx context.Context, tenant platformlead.TenantID, sort listquery.Sort, f MarketplaceFilter, cursor pagination.Cursor, limit int) ([]MarketplaceLead, error)
}

// BrowseMarketplaceQuery is one page request of one company.
type BrowseMarketplaceQuery struct {
	TenantID platformlead.TenantID
	Sort     listquery.Sort
	Filter   MarketplaceFilter
	Cursor   pagination.Cursor
	PageSize int
}

// BrowseMarketplaceHandler pages the leads a company may still buy.
type BrowseMarketplaceHandler struct {
	browser MarketplaceBrowser
	now     func() time.Time
}

// NewBrowseMarketplaceHandler wires the handler.
func NewBrowseMarketplaceHandler(browser MarketplaceBrowser, now func() time.Time) BrowseMarketplaceHandler {
	if now == nil {
		panic("query: NewBrowseMarketplaceHandler now required")
	}
	return BrowseMarketplaceHandler{browser: browser, now: now}
}

// Handle answers one page; the cursor of its last row is issued for the sort asked.
func (h BrowseMarketplaceHandler) Handle(ctx context.Context, q BrowseMarketplaceQuery) (pagination.Page[MarketplaceLead], error) {
	size := pagination.ClampPageSize(q.PageSize)
	f := q.Filter
	if d := f.VerifiedWithinDays; d != nil {
		since := h.now().AddDate(0, 0, -*d)
		f.VerifiedSince = &since
	}
	rows, err := h.browser.BrowseMarketplace(ctx, q.TenantID, q.Sort, f, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[MarketplaceLead]{}, fmt.Errorf("browse marketplace: %w", err)
	}
	return pagination.BuildPage(rows, size, func(l MarketplaceLead) pagination.Cursor {
		return browseCursor(q.Sort, MarketplaceLeadsCursorBind(q.TenantID), l)
	})
}

// MarketplaceLeadsCursorBind is what the browse's cursors are bound to besides the sort: the list and the company, so a cursor of another list or
// company is refused (invalid_cursor).
func MarketplaceLeadsCursorBind(tenant platformlead.TenantID) string {
	return "platform.marketplace_leads|" + tenant.String()
}

// browseCursor is the cursor standing on l under sort: the value the sort orders by (a rank and a time for the order value).
func browseCursor(sort listquery.Sort, bind string, l MarketplaceLead) pagination.Cursor {
	c := pagination.Cursor{Key: sort.String(), ID: l.ID, Bind: bind}
	switch sort.Key {
	case SortLastVerifiedAt:
		c.SortValue = l.LastVerifiedAt
	case SortPrice:
		n := l.PriceNowPaisa
		c.Num = &n
	case SortSlots:
		n := int64(l.SlotsLeft())
		c.Num, c.SortValue = &n, l.LastVerifiedAt
	case SortOrderValue:
		n := int64(l.OrderValueRank)
		c.Num, c.SortValue = &n, l.LastVerifiedAt
	}
	return c
}

// Quote is what buying a lead costs the company asking: the company's own account decides the mode (design call 28). A
// complimentary company is quoted nothing to pay and the list price beside it, whether or not its account is blocked
// now; a paid one is quoted the list price.
type Quote struct {
	PricingMode    string
	AmountPaisa    int64
	ListPricePaisa int64
}

// QuoteFor prices a lead listed at listPaisa for an account in mode.
func QuoteFor(mode string, listPaisa int64) Quote {
	q := Quote{PricingMode: mode, AmountPaisa: listPaisa, ListPricePaisa: listPaisa}
	if mode == "complimentary" {
		q.AmountPaisa = 0
	}
	return q
}
