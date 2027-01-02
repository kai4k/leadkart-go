package command

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// SKUReader finds products by their SKU; unknown SKUs are absent from the answer.
type SKUReader interface {
	ProductIDsBySKU(ctx context.Context, tenantID tenancy.ID, skus []string) (map[string]string, error)
}

// catalogChunk is the most products one catalogue read takes (Inventory's MaxPricedProducts).
const catalogChunk = 200

// CreatePriceListCommand makes a draft list, optionally with the items of CopyFrom. The caller checked
// that the customer of a party list is theirs to name.
type CreatePriceListCommand struct {
	TenantID tenancy.ID
	Terms    pricelist.Terms
	CopyFrom pricelist.ID
	By       memberid.ID
}

// CreatePriceListHandler creates the list.
type CreatePriceListHandler struct {
	lists pricelist.Repository
	now   func() time.Time
	newID func() pricelist.ID
}

// NewCreatePriceListHandler wires the handler.
func NewCreatePriceListHandler(lists pricelist.Repository, now func() time.Time, newID func() pricelist.ID) CreatePriceListHandler {
	if lists == nil || now == nil || newID == nil {
		panic("command: NewCreatePriceListHandler lists, clock and newID required")
	}
	return CreatePriceListHandler{lists: lists, now: now, newID: newID}
}

// Handle creates the list, returning its id.
func (h CreatePriceListHandler) Handle(ctx context.Context, cmd CreatePriceListCommand) (pricelist.ID, error) {
	var items []pricelist.Item
	if cmd.CopyFrom != "" {
		var err error
		if _, err = h.lists.GetByID(ctx, cmd.TenantID, cmd.CopyFrom); err == nil {
			items, err = h.lists.ListItems(ctx, cmd.TenantID, cmd.CopyFrom)
		}
		if err != nil {
			return "", fmt.Errorf("orders create_price_list: copy: %w", err)
		}
	}
	l, err := pricelist.New(h.newID(), cmd.TenantID, cmd.Terms, cmd.By, h.now().UTC())
	if err != nil {
		return "", fmt.Errorf("orders create_price_list: %w", err)
	}
	if err := h.lists.Add(ctx, l, items); err != nil {
		return "", fmt.Errorf("orders create_price_list: %w", err)
	}
	return l.ID(), nil
}

// companyDay is today where the company is.
func companyDay(ctx context.Context, policy PolicyReader, tid tenancy.ID, now time.Time) (time.Time, error) {
	p, err := policy.ReadPolicy(ctx, tid)
	if err != nil {
		return time.Time{}, fmt.Errorf("read policy: %w", err)
	}
	return expiry.BusinessDay(now, p.Policy.Expiry.BusinessDayUTCOffsetMinutes), nil
}

// UpdatePriceListCommand edits a list's name and dates.
type UpdatePriceListCommand struct {
	TenantID        tenancy.ID
	ID              pricelist.ID
	Change          pricelist.Change
	ExpectedVersion int64
	By              memberid.ID
}

// UpdatePriceListHandler edits the list.
type UpdatePriceListHandler struct {
	lists  pricelist.Repository
	policy PolicyReader
	now    func() time.Time
}

// NewUpdatePriceListHandler wires the handler.
func NewUpdatePriceListHandler(lists pricelist.Repository, policy PolicyReader, now func() time.Time) UpdatePriceListHandler {
	if lists == nil || policy == nil || now == nil {
		panic("command: NewUpdatePriceListHandler lists, policy and clock required")
	}
	return UpdatePriceListHandler{lists: lists, policy: policy, now: now}
}

// Handle edits the list.
func (h UpdatePriceListHandler) Handle(ctx context.Context, cmd UpdatePriceListCommand) error {
	now := h.now().UTC()
	today, err := companyDay(ctx, h.policy, cmd.TenantID, now)
	if err == nil {
		err = h.lists.UpdateByID(ctx, cmd.TenantID, cmd.ID, nil, func(l *pricelist.List) error {
			return l.Change(cmd.Change, cmd.ExpectedVersion, today, cmd.By, now)
		})
	}
	if err != nil {
		return fmt.Errorf("orders update_price_list: %w", err)
	}
	return nil
}

// SetPriceListActiveCommand puts a list in use or returns it to draft.
type SetPriceListActiveCommand struct {
	TenantID        tenancy.ID
	ID              pricelist.ID
	Active          bool
	ExpectedVersion int64
	By              memberid.ID
}

// SetPriceListActiveHandler activates and withdraws lists.
type SetPriceListActiveHandler struct {
	lists  pricelist.Repository
	policy PolicyReader
	now    func() time.Time
}

// NewSetPriceListActiveHandler wires the handler.
func NewSetPriceListActiveHandler(lists pricelist.Repository, policy PolicyReader, now func() time.Time) SetPriceListActiveHandler {
	if lists == nil || policy == nil || now == nil {
		panic("command: NewSetPriceListActiveHandler lists, policy and clock required")
	}
	return SetPriceListActiveHandler{lists: lists, policy: policy, now: now}
}

// Handle turns the list on or off.
func (h SetPriceListActiveHandler) Handle(ctx context.Context, cmd SetPriceListActiveCommand) error {
	now := h.now().UTC()
	today, err := companyDay(ctx, h.policy, cmd.TenantID, now)
	if err == nil {
		err = h.lists.UpdateByID(ctx, cmd.TenantID, cmd.ID, nil, func(l *pricelist.List) error {
			if cmd.Active {
				return l.Activate(cmd.ExpectedVersion, cmd.By, now)
			}
			return l.Withdraw(cmd.ExpectedVersion, today, cmd.By, now)
		})
	}
	if err != nil {
		return fmt.Errorf("orders set_price_list_active: %w", err)
	}
	return nil
}

// PriceListItemInput is one rate as the caller gives it: a product by id or by SKU; rate 0 removes it.
type PriceListItemInput struct {
	ProductID string
	SKU       string
	RatePaise int64
}

// PriceListRowError is the code of why one row (counted from 0) was refused.
type PriceListRowError struct {
	Row     int
	Message string
}

// PriceListRowsError refuses a write of items; nothing was written.
type PriceListRowsError []PriceListRowError

func (e PriceListRowsError) Error() string {
	return fmt.Sprintf("price list: %d rows refused", len(e))
}

// SetPriceListItemsCommand sets rates on a list that has not started, all or nothing.
type SetPriceListItemsCommand struct {
	TenantID        tenancy.ID
	ID              pricelist.ID
	Items           []PriceListItemInput
	ExpectedVersion int64
	By              memberid.ID
}

// SetPriceListItemsHandler writes a list's rates.
type SetPriceListItemsHandler struct {
	lists   pricelist.Repository
	catalog CatalogReader
	skus    SKUReader
	policy  PolicyReader
	now     func() time.Time
}

// NewSetPriceListItemsHandler wires the handler.
func NewSetPriceListItemsHandler(lists pricelist.Repository, catalog CatalogReader, skus SKUReader, policy PolicyReader, now func() time.Time) SetPriceListItemsHandler {
	if lists == nil || catalog == nil || skus == nil || policy == nil || now == nil {
		panic("command: NewSetPriceListItemsHandler lists, catalog, skus, policy and clock required")
	}
	return SetPriceListItemsHandler{lists: lists, catalog: catalog, skus: skus, policy: policy, now: now}
}

// Handle writes the rates.
func (h SetPriceListItemsHandler) Handle(ctx context.Context, cmd SetPriceListItemsCommand) error {
	if n := len(cmd.Items); n == 0 || n > pricelist.MaxItemsPerWrite {
		return fmt.Errorf("orders set_price_list_items: %w: 1..%d items", pricelist.ErrInvalid, pricelist.MaxItemsPerWrite)
	}
	items, err := h.resolve(ctx, cmd.TenantID, cmd.Items)
	if err != nil {
		return fmt.Errorf("orders set_price_list_items: %w", err)
	}
	now := h.now().UTC()
	today, err := companyDay(ctx, h.policy, cmd.TenantID, now)
	if err == nil {
		err = h.lists.UpdateByID(ctx, cmd.TenantID, cmd.ID, items, func(l *pricelist.List) error {
			return l.EditItems(cmd.ExpectedVersion, today, cmd.By, now)
		})
	}
	if err != nil {
		return fmt.Errorf("orders set_price_list_items: %w", err)
	}
	return nil
}

// resolve turns each row into an item named from the catalogue, or reports every row it cannot.
func (h SetPriceListItemsHandler) resolve(ctx context.Context, tid tenancy.ID, in []PriceListItemInput) ([]pricelist.Item, error) {
	var skus []string
	for _, row := range in {
		if row.ProductID == "" && row.SKU != "" {
			skus = append(skus, strings.TrimSpace(row.SKU))
		}
	}
	bySKU := map[string]string{}
	if len(skus) > 0 {
		var err error
		if bySKU, err = h.skus.ProductIDsBySKU(ctx, tid, skus); err != nil {
			return nil, fmt.Errorf("read skus: %w", err)
		}
	}
	ids := make([]string, len(in))
	var wanted []string
	for i, row := range in {
		if ids[i] = row.ProductID; ids[i] == "" {
			ids[i] = bySKU[strings.TrimSpace(row.SKU)]
		}
		if ids[i] != "" {
			wanted = append(wanted, ids[i])
		}
	}
	prices := map[string]quotation.CatalogPrice{}
	slices.Sort(wanted)
	for chunk := range slices.Chunk(slices.Compact(wanted), catalogChunk) {
		got, err := h.catalog.CatalogPrices(ctx, tid, chunk)
		if err != nil {
			return nil, fmt.Errorf("read products: %w", err)
		}
		for id, p := range got {
			prices[id] = p
		}
	}
	var refused PriceListRowsError
	seen := map[string]bool{}
	items := make([]pricelist.Item, 0, len(in))
	for i, row := range in {
		product, ok := prices[ids[i]]
		switch {
		case !ok:
			refused = append(refused, PriceListRowError{Row: i, Message: "product_not_found"})
			continue
		case seen[ids[i]]:
			refused = append(refused, PriceListRowError{Row: i, Message: "duplicate_product"})
			continue
		case row.RatePaise < 0:
			refused = append(refused, PriceListRowError{Row: i, Message: "invalid_rate"})
		}
		seen[ids[i]] = true
		items = append(items, pricelist.Item{ProductID: ids[i], SKU: product.SKU, ProductName: product.Name, RatePaise: row.RatePaise})
	}
	if len(refused) > 0 {
		return nil, refused
	}
	return items, nil
}
