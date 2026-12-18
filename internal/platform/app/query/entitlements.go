package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// EntitlementView is a company's entitlement as staff read it: what they set and what the company has used.
type EntitlementView struct {
	TenantID       string
	CompanyName    string
	NameKey        string // the stored byte-order key the name sort and its cursor walk
	Slug           string
	Mode           string
	AllowanceTotal *int
	AllowanceUsed  int
	EndsOn         *time.Time
	DailyCap       *int
	UsedToday      int // purchases of today (the IST business day)
	SetAt          *time.Time
	SetByPersonID  string
}

// AllowanceLeft is what the allowance still holds, nil when unlimited.
func (v EntitlementView) AllowanceLeft() *int {
	if v.AllowanceTotal == nil {
		return nil
	}
	left := max(*v.AllowanceTotal-v.AllowanceUsed, 0)
	return &left
}

// EntitlementFilter narrows the list: Modes (any of), Ended (end date passed as of today), Prefix (the lower-cased
// name key range [From, To)); the zero value is no filter.
type EntitlementFilter struct {
	Modes      []string
	Ended      bool
	PrefixFrom string
	PrefixTo   string
}

// EntitlementReader is the read side of the entitlement list, declared with its consumer. A reader answers up to
// limit rows of the sort after the cursor (a cursor of one segment of a nullable sort continues into the next).
type EntitlementReader interface {
	ListEntitlements(ctx context.Context, sort listquery.Sort, f EntitlementFilter, cursor pagination.Cursor, today time.Time, limit int) ([]EntitlementView, error)
}

// ListEntitlementsQuery is one page request.
type ListEntitlementsQuery struct {
	Sort     listquery.Sort
	Filter   EntitlementFilter
	Cursor   pagination.Cursor
	PageSize int
}

// ListEntitlementsHandler pages the companies' entitlements.
type ListEntitlementsHandler struct {
	reader EntitlementReader
	now    func() time.Time
}

// NewListEntitlementsHandler wires the handler.
func NewListEntitlementsHandler(reader EntitlementReader, now func() time.Time) ListEntitlementsHandler {
	if now == nil {
		panic("query: NewListEntitlementsHandler now required")
	}
	return ListEntitlementsHandler{reader: reader, now: now}
}

// Handle answers one page; the cursor of its last row is issued for the sort asked.
func (h ListEntitlementsHandler) Handle(ctx context.Context, q ListEntitlementsQuery) (pagination.Page[EntitlementView], error) {
	size := pagination.ClampPageSize(q.PageSize)
	rows, err := h.reader.ListEntitlements(ctx, q.Sort, q.Filter, q.Cursor, leadaccount.BusinessDay(h.now()), size+1)
	if err != nil {
		return pagination.Page[EntitlementView]{}, fmt.Errorf("list entitlements: %w", err)
	}
	return pagination.BuildPage(rows, size, func(v EntitlementView) pagination.Cursor { return entitlementCursor(q.Sort, v) })
}

// The sort keys of the entitlement list (its OpenAPI enum values are "<key>:<dir>").
const (
	SortAllowanceUsed = "allowance_used"
	SortEndsOn        = "ends_on"
	SortCompanyName   = "company_name"
)

// EntitlementsCursorBind is what the entitlements list's cursors are bound to besides the sort: the list's key (the list is the platform's, no
// tenant), so a cursor of another list is refused (invalid_cursor).
const EntitlementsCursorBind = "platform.lead_entitlements"

// entitlementCursor is the cursor standing on v under sort: the value the sort orders by, or the null segment.
func entitlementCursor(sort listquery.Sort, v EntitlementView) pagination.Cursor {
	c := pagination.Cursor{Key: sort.String(), ID: v.TenantID, Bind: EntitlementsCursorBind}
	switch sort.Key {
	case SortAllowanceUsed:
		n := int64(v.AllowanceUsed)
		c.Num = &n
	case SortEndsOn:
		if v.EndsOn == nil {
			c.Null = true
		} else {
			c.SortValue = *v.EndsOn
		}
	case SortCompanyName:
		k := v.NameKey
		c.Text = &k
	}
	return c
}

// GetEntitlementQuery names the company.
type GetEntitlementQuery struct{ TenantID leadaccount.TenantID }

// GetEntitlementHandler reads one company's entitlement; a company without an account is [leadaccount.ErrNotFound].
type GetEntitlementHandler struct {
	accounts LeadAccountLoader
	now      func() time.Time
}

// NewGetEntitlementHandler wires the handler.
func NewGetEntitlementHandler(accounts LeadAccountLoader, now func() time.Time) GetEntitlementHandler {
	if now == nil {
		panic("query: NewGetEntitlementHandler now required")
	}
	return GetEntitlementHandler{accounts: accounts, now: now}
}

// Handle answers the entitlement as of now.
func (h GetEntitlementHandler) Handle(ctx context.Context, q GetEntitlementQuery) (EntitlementView, error) {
	a, err := h.accounts.GetByTenant(ctx, q.TenantID)
	if err != nil {
		if errors.Is(err, leadaccount.ErrNotFound) {
			return EntitlementView{}, err
		}
		return EntitlementView{}, fmt.Errorf("get entitlement: %w", err)
	}
	e := a.Entitlement()
	return EntitlementView{
		TenantID: a.TenantID().String(), CompanyName: a.CompanyName(), Slug: a.CompanySlug(), Mode: string(e.Mode),
		AllowanceTotal: e.AllowanceTotal, AllowanceUsed: a.AllowanceUsed(), EndsOn: e.EndsOn, DailyCap: e.DailyCap,
		UsedToday: a.UsedTodayAt(h.now()), SetAt: a.EntitlementSetAt(), SetByPersonID: a.EntitlementSetBy(),
	}, nil
}
