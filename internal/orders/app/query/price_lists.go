package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
)

// PriceListReadModel reads price lists for display.
type PriceListReadModel interface {
	// GetByID returns the list, or [pricelist.ErrNotFound].
	GetByID(ctx context.Context, tenantID tenancy.ID, id pricelist.ID) (*pricelist.List, error)
	// ListItems returns the list's products and rates, by SKU.
	ListItems(ctx context.Context, tenantID tenancy.ID, id pricelist.ID) ([]pricelist.Item, error)
	// ListPriceLists returns one page, newest first after the cursor.
	ListPriceLists(ctx context.Context, tenantID tenancy.ID, filter PriceListFilter, after pagination.Cursor, limit int) ([]*pricelist.List, error)
}

// PriceListFilter narrows the list. An empty Tier means all; Restricted keeps the tier lists and the
// lists of LeadIDs.
type PriceListFilter struct {
	Tier       string
	Restricted bool
	LeadIDs    []string
}

// PriceListView is one list as shown; the items are filled by [GetPriceListHandler] only.
type PriceListView struct {
	List          *pricelist.List
	DisplayStatus string
	// Frozen lists take a new end date only.
	Frozen       bool
	CustomerName string
	Items        []pricelist.Item
}

// priceListViews dates the lists on the company's today and names the party lists' customers.
func priceListViews(ctx context.Context, policy PolicyReader, directory LeadDirectory, tid tenancy.ID, lists []*pricelist.List, now time.Time) ([]PriceListView, error) {
	today, _, err := businessDay(ctx, policy, tid, now)
	if err != nil {
		return nil, err
	}
	var leads []string
	for _, l := range lists {
		if id := l.Terms().LeadID; id != "" {
			leads = append(leads, id)
		}
	}
	names := map[string]string{}
	if len(leads) > 0 {
		contacts, err := directory.Contacts(ctx, tid, leads)
		if err != nil {
			return nil, fmt.Errorf("price list customer names: %w", err)
		}
		for id, c := range contacts {
			names[id] = c.Name
		}
	}
	out := make([]PriceListView, len(lists))
	for i, l := range lists {
		out[i] = PriceListView{List: l, DisplayStatus: l.DisplayStatus(today), Frozen: l.Frozen(today), CustomerName: names[l.Terms().LeadID]}
	}
	return out, nil
}

// ListPriceListsQuery asks for one page of lists.
type ListPriceListsQuery struct {
	TenantID tenancy.ID
	Scope    leadscope.Scope
	Tier     string
	After    pagination.Cursor
	PageSize int
}

// ListPriceListsHandler lists price lists.
type ListPriceListsHandler struct {
	reader    PriceListReadModel
	leads     LeadSource
	directory LeadDirectory
	policy    PolicyReader
	now       func() time.Time
}

// NewListPriceListsHandler wires the handler.
func NewListPriceListsHandler(reader PriceListReadModel, leads LeadSource, directory LeadDirectory, policy PolicyReader, now func() time.Time) ListPriceListsHandler {
	if reader == nil || leads == nil || directory == nil || policy == nil || now == nil {
		panic("query: NewListPriceListsHandler reader, leads, directory, policy and clock required")
	}
	return ListPriceListsHandler{reader: reader, leads: leads, directory: directory, policy: policy, now: now}
}

// Handle returns the page.
func (h ListPriceListsHandler) Handle(ctx context.Context, q ListPriceListsQuery) (pagination.Page[PriceListView], error) {
	var none pagination.Page[PriceListView]
	size := pagination.ClampPageSize(q.PageSize)
	inScope, restricted, err := leadIDsInScope(ctx, q.Scope, h.leads, q.TenantID)
	if err != nil {
		return none, err
	}
	rows, err := h.reader.ListPriceLists(ctx, q.TenantID, PriceListFilter{Tier: q.Tier, Restricted: restricted, LeadIDs: inScope}, q.After, size+1)
	if err != nil {
		return none, fmt.Errorf("list price lists: %w", err)
	}
	views, err := priceListViews(ctx, h.policy, h.directory, q.TenantID, rows, h.now())
	if err != nil {
		return none, err
	}
	return pagination.BuildPage(views, size, pagination.BindTenant(pagination.ListOrdersPriceLists, q.TenantID.String()), func(v PriceListView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.List.CreatedAt(), ID: v.List.ID().String()}
	})
}

// GetPriceListQuery asks for one list with its items.
type GetPriceListQuery struct {
	TenantID tenancy.ID
	Scope    leadscope.Scope
	ID       pricelist.ID
}

// GetPriceListHandler reads one list.
type GetPriceListHandler struct {
	reader    PriceListReadModel
	leads     LeadSource
	directory LeadDirectory
	policy    PolicyReader
	now       func() time.Time
}

// NewGetPriceListHandler wires the handler.
func NewGetPriceListHandler(reader PriceListReadModel, leads LeadSource, directory LeadDirectory, policy PolicyReader, now func() time.Time) GetPriceListHandler {
	if reader == nil || leads == nil || directory == nil || policy == nil || now == nil {
		panic("query: NewGetPriceListHandler reader, leads, directory, policy and clock required")
	}
	return GetPriceListHandler{reader: reader, leads: leads, directory: directory, policy: policy, now: now}
}

// Handle returns the list, or [pricelist.ErrNotFound] (also for another rep's customer).
func (h GetPriceListHandler) Handle(ctx context.Context, q GetPriceListQuery) (PriceListView, error) {
	l, err := h.reader.GetByID(ctx, q.TenantID, q.ID)
	if err != nil {
		return PriceListView{}, fmt.Errorf("get price list: %w", err)
	}
	if lead := l.Terms().LeadID; lead != "" {
		visible, err := leadVisible(ctx, q.Scope, h.leads, q.TenantID, lead)
		if err != nil {
			return PriceListView{}, err
		}
		if !visible {
			return PriceListView{}, pricelist.ErrNotFound
		}
	}
	views, err := priceListViews(ctx, h.policy, h.directory, q.TenantID, []*pricelist.List{l}, h.now())
	if err != nil {
		return PriceListView{}, err
	}
	if views[0].Items, err = h.reader.ListItems(ctx, q.TenantID, q.ID); err != nil {
		return PriceListView{}, fmt.Errorf("get price list: items: %w", err)
	}
	return views[0], nil
}
