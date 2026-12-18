package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// SortPurchasedAt is the sort key of My purchases (its OpenAPI enum values are "purchased_at:desc" and "purchased_at:asc").
const SortPurchasedAt = "purchased_at"

// PurchaseFilter narrows My purchases; the zero value is no filter. From and To are instants, [From, To): the handler's
// caller turns the dates of the request into the IST business days they name. Q holds lower-cased search tokens, each
// prefix-matched against the lead's, all of which must match; a purchase whose lead is released (a failed one) has none.
// A tier or a search leaves such a purchase out.
type PurchaseFilter struct {
	States, PricingModes, Tiers []string
	From, To                    *time.Time
	Q                           []string
}

// PurchaseLister is the read side of My purchases, declared with its consumer: up to limit of the company's purchases in
// the sort after the cursor, under the company's own scope. OnlyMember limits it to what that member requested.
type PurchaseLister interface {
	ListPurchases(ctx context.Context, tenant platformlead.TenantID, only *unverifiedcontact.MembershipID, sort listquery.Sort, f PurchaseFilter, cursor pagination.Cursor, limit int) ([]PurchaseRecord, error)
}

// ListPurchasesQuery is one page request of one company.
type ListPurchasesQuery struct {
	TenantID   platformlead.TenantID
	OnlyMember *unverifiedcontact.MembershipID
	Sort       listquery.Sort
	Filter     PurchaseFilter
	Cursor     pagination.Cursor
	PageSize   int
}

// ListPurchasesHandler pages a company's purchases.
type ListPurchasesHandler struct {
	lister PurchaseLister
	now    func() time.Time
}

// NewListPurchasesHandler wires the handler.
func NewListPurchasesHandler(lister PurchaseLister, now func() time.Time) ListPurchasesHandler {
	if now == nil {
		panic("query: NewListPurchasesHandler now required")
	}
	return ListPurchasesHandler{lister: lister, now: now}
}

// Handle answers one page; the cursor of its last row stands on the time it was purchased at.
func (h ListPurchasesHandler) Handle(ctx context.Context, q ListPurchasesQuery) (pagination.Page[PurchaseView], error) {
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.lister.ListPurchases(ctx, q.TenantID, q.OnlyMember, q.Sort, q.Filter, q.Cursor, size+1)
	if err != nil {
		return pagination.Page[PurchaseView]{}, fmt.Errorf("list purchases: %w", err)
	}
	now := h.now()
	views := make([]PurchaseView, len(rows))
	for i, r := range rows {
		views[i] = purchaseViewOf(r, now)
	}
	return pagination.BuildPage(views, size, func(v PurchaseView) pagination.Cursor {
		return pagination.Cursor{Key: q.Sort.String(), SortValue: v.PurchasedAt, ID: v.ID, Bind: PurchasesCursorBind(q.TenantID, q.OnlyMember)}
	})
}

// PurchasesCursorBind is what My purchases' cursors are bound to besides the sort: the list, the company and, for a caller who sees only their own
// purchases, that member, so a cursor of another list, company or view is refused (invalid_cursor).
func PurchasesCursorBind(tenant platformlead.TenantID, only *unverifiedcontact.MembershipID) string {
	bind := "platform.marketplace_purchases|" + tenant.String()
	if only != nil {
		bind += "|" + only.String()
	}
	return bind
}
