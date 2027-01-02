package ports

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/pricelist"
)

const (
	errCodePriceListNotFound = "price_list_not_found"
	errCodePriceListFrozen   = "price_list_started"
	errCodePriceListOverlap  = "price_list_overlap"
)

type createPriceListRequest struct {
	Name           string `json:"name"`
	Tier           string `json:"tier"`
	CustomerLeadID string `json:"customer_lead_id,omitzero"`
	ValidFrom      string `json:"valid_from"`
	ValidTo        string `json:"valid_to,omitzero"`
	// CopyFromID starts the list with another list's rates.
	CopyFromID string `json:"copy_from_id,omitzero"`
}

type updatePriceListRequest struct {
	Name      *string `json:"name"`
	ValidFrom *string `json:"valid_from"`
	// ValidTo "" removes the end.
	ValidTo         *string `json:"valid_to"`
	ExpectedVersion int64   `json:"expected_version"`
}

type priceListItemRequest struct {
	ProductID string `json:"product_id,omitzero"`
	SKU       string `json:"sku,omitzero"`
	// RatePaise 0 takes the product off the list.
	RatePaise int64 `json:"rate_paise"`
}

type setPriceListItemsRequest struct {
	Items           []priceListItemRequest `json:"items"`
	ExpectedVersion int64                  `json:"expected_version"`
}

type priceListVersionRequest struct {
	ExpectedVersion int64 `json:"expected_version"`
}

type priceListDto struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Tier           string `json:"tier"`
	CustomerLeadID string `json:"customer_lead_id,omitempty"`
	CustomerName   string `json:"customer_name,omitempty"`
	ValidFrom      string `json:"valid_from"`
	ValidTo        string `json:"valid_to,omitempty"`
	Status         string `json:"status"`
	// DisplayStatus adds upcoming and expired to the stored status.
	DisplayStatus string `json:"display_status"`
	// Started lists take a new end date only.
	Started   bool      `json:"started"`
	Version   int64     `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

type priceListListResponse struct {
	Items      []priceListDto `json:"items"`
	HasMore    bool           `json:"has_more"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

type priceListItemDto struct {
	ProductID   string `json:"product_id"`
	SKU         string `json:"sku"`
	ProductName string `json:"product_name"`
	RatePaise   int64  `json:"rate_paise"`
}

type priceListDetailDto struct {
	priceListDto
	Items []priceListItemDto `json:"items"`
}

func priceListToDto(v query.PriceListView) priceListDto {
	l := v.List
	t := l.Terms()
	return priceListDto{
		ID: l.ID().String(), Name: t.Name, Tier: t.Tier, CustomerLeadID: t.LeadID, CustomerName: v.CustomerName,
		ValidFrom: schemeDay(t.ValidFrom), ValidTo: schemeDay(t.ValidTo),
		Status: l.Status(), DisplayStatus: v.DisplayStatus, Started: v.Frozen,
		Version: l.Version(), CreatedAt: l.CreatedAt(), UpdatedAt: l.UpdatedAt(),
	}
}

func writePriceListError(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	var rows command.PriceListRowsError
	switch {
	case errors.As(err, &rows):
		fields := make(map[string][]string, len(rows))
		for _, row := range rows {
			fields[fmt.Sprintf("items[%d]", row.Row)] = []string{row.Message}
		}
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, fields)
	case errors.Is(err, pricelist.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodePriceListNotFound, "price list not found")
	case errors.Is(err, pricelist.ErrVersionConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeVersionConflict, "the price list was changed by someone else: reload it")
	case errors.Is(err, pricelist.ErrFrozen):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodePriceListFrozen, "the price list has started: end it and start a new one")
	case errors.Is(err, pricelist.ErrOverlap):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodePriceListOverlap, "another active list covers some of these days")
	case errors.Is(err, pricelist.ErrInvalid):
		_, detail, _ := strings.Cut(err.Error(), pricelist.ErrInvalid.Error()+": ")
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, detail)
	default:
		internal(w, log, r, op, err)
	}
}

// readPriceList is the GET resource; another rep's party list is not found.
func readPriceList(ctx context.Context, a app.Application, tenantID tenancy.ID, id pricelist.ID) (priceListDetailDto, error) {
	scope, err := quotationScope(ctx, a)
	if err != nil {
		return priceListDetailDto{}, err
	}
	v, err := a.Queries.GetPriceList.Handle(ctx, query.GetPriceListQuery{TenantID: tenantID, Scope: scope, ID: id})
	if err != nil {
		return priceListDetailDto{}, err
	}
	out := priceListDetailDto{priceListDto: priceListToDto(v), Items: make([]priceListItemDto, 0, len(v.Items))}
	for _, it := range v.Items {
		out.Items = append(out.Items, priceListItemDto{ProductID: it.ProductID, SKU: it.SKU, ProductName: it.ProductName, RatePaise: it.RatePaise})
	}
	return out, nil
}

func writePriceList(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tenantID tenancy.ID, id pricelist.ID, status int) {
	out, err := readPriceList(r.Context(), a, tenantID, id)
	if err != nil {
		writePriceListError(w, log, r, "get price list", err)
		return
	}
	httpanswer.WriteJSON(w, status, out)
}

func pathPriceListID(w http.ResponseWriter, r *http.Request) (pricelist.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("priceListId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodePriceListNotFound, "price list not found")
	}
	return pricelist.ID(id), ok
}

// visiblePriceList checks, before a write, that the caller may see the list they name.
func visiblePriceList(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tenantID tenancy.ID, id pricelist.ID) bool {
	if _, err := readPriceList(r.Context(), a, tenantID, id); err != nil {
		writePriceListError(w, log, r, "price list: read", err)
		return false
	}
	return true
}

func handleCreatePriceList(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		var req createPriceListRequest
		if !decode(w, r, &req) {
			return
		}
		from, ok := parseSchemeDay(w, "valid_from", req.ValidFrom)
		if !ok {
			return
		}
		to, ok := parseSchemeDay(w, "valid_to", req.ValidTo)
		if !ok {
			return
		}
		lead := req.CustomerLeadID
		if lead != "" {
			if lead, ok = canonicalBodyID(w, "customer_lead_id", lead); !ok {
				return
			}
			scope, err := quotationScope(r.Context(), a)
			if err != nil {
				internal(w, log, r, "create price list: resolve scope", err)
				return
			}
			unknown, err := a.Queries.UnknownSchemeCustomers.Handle(r.Context(), query.UnknownSchemeCustomersQuery{TenantID: tenantID, Scope: scope, LeadIDs: []string{lead}})
			if err != nil {
				internal(w, log, r, "create price list: check customer", err)
				return
			}
			if len(unknown) > 0 {
				httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{"customer_lead_id": {"not_found"}})
				return
			}
		}
		var copyFrom pricelist.ID
		if req.CopyFromID != "" {
			id, ok := canonicalBodyID(w, "copy_from_id", req.CopyFromID)
			if !ok || !visiblePriceList(w, log, r, a, tenantID, pricelist.ID(id)) {
				return
			}
			copyFrom = pricelist.ID(id)
		}
		id, err := a.Commands.CreatePriceList.Handle(r.Context(), command.CreatePriceListCommand{
			TenantID: tenantID, By: actor, CopyFrom: copyFrom,
			Terms: pricelist.Terms{Name: req.Name, Tier: req.Tier, LeadID: lead, ValidFrom: from, ValidTo: to},
		})
		if err != nil {
			writePriceListError(w, log, r, "create price list", err)
			return
		}
		writePriceList(w, log, r, a, tenantID, id, http.StatusCreated)
	})
}

func handleListPriceLists(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		tier := q.Get("tier")
		if tier != "" && !slices.Contains([]string{pricelist.TierPTR, pricelist.TierPTS, pricelist.TierParty}, tier) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeValidation, "tier must be ptr, pts or party")
			return
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		after, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListOrdersPriceLists, tenantID.String()))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, "cursor is not valid")
			return
		}
		scope, err := quotationScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "list price lists: resolve scope", err)
			return
		}
		page, err := a.Queries.ListPriceLists.Handle(r.Context(), query.ListPriceListsQuery{TenantID: tenantID, Scope: scope, Tier: tier, After: after, PageSize: size})
		if err != nil {
			internal(w, log, r, "list price lists", err)
			return
		}
		out := priceListListResponse{Items: make([]priceListDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Items = append(out.Items, priceListToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// onPriceList is the shape of the routes on one list: read the ids and body, check visibility, run
// the write and answer with the list.
func onPriceList[T any](log *slog.Logger, a app.Application, op string,
	write func(w http.ResponseWriter, r *http.Request, tenantID tenancy.ID, id pricelist.ID, req T) (bool, error),
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := pathPriceListID(w, r)
		if !ok {
			return
		}
		var req T
		if !decode(w, r, &req) || !visiblePriceList(w, log, r, a, tenantID, id) {
			return
		}
		ok, err := write(w, r, tenantID, id, req)
		if !ok {
			return
		}
		if err != nil {
			writePriceListError(w, log, r, op, err)
			return
		}
		writePriceList(w, log, r, a, tenantID, id, http.StatusOK)
	})
}

func handleGetPriceList(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		if id, ok := pathPriceListID(w, r); ok {
			writePriceList(w, log, r, a, tenantID, id, http.StatusOK)
		}
	})
}

func handleUpdatePriceList(log *slog.Logger, a app.Application) http.Handler {
	return onPriceList(log, a, "update price list", func(w http.ResponseWriter, r *http.Request, tenantID tenancy.ID, id pricelist.ID, req updatePriceListRequest) (bool, error) {
		actor, _, ok := actorTenant(w, r)
		if !ok {
			return false, nil
		}
		change := pricelist.Change{Name: req.Name}
		for _, day := range []struct {
			field string
			raw   *string
			set   **time.Time
		}{{"valid_from", req.ValidFrom, &change.ValidFrom}, {"valid_to", req.ValidTo, &change.ValidTo}} {
			if day.raw == nil {
				continue
			}
			t, ok := parseSchemeDay(w, day.field, *day.raw)
			if !ok {
				return false, nil
			}
			*day.set = &t
		}
		return true, a.Commands.UpdatePriceList.Handle(r.Context(), command.UpdatePriceListCommand{
			TenantID: tenantID, ID: id, Change: change, ExpectedVersion: req.ExpectedVersion, By: actor,
		})
	})
}

func handleSetPriceListItems(log *slog.Logger, a app.Application) http.Handler {
	return onPriceList(log, a, "set price list items", func(w http.ResponseWriter, r *http.Request, tenantID tenancy.ID, id pricelist.ID, req setPriceListItemsRequest) (bool, error) {
		actor, _, ok := actorTenant(w, r)
		if !ok {
			return false, nil
		}
		items := make([]command.PriceListItemInput, len(req.Items))
		for i, it := range req.Items {
			if it.ProductID != "" {
				if it.ProductID, ok = canonicalBodyID(w, fmt.Sprintf("items[%d].product_id", i), it.ProductID); !ok {
					return false, nil
				}
			}
			items[i] = command.PriceListItemInput{ProductID: it.ProductID, SKU: it.SKU, RatePaise: it.RatePaise}
		}
		return true, a.Commands.SetPriceListItems.Handle(r.Context(), command.SetPriceListItemsCommand{
			TenantID: tenantID, ID: id, Items: items, ExpectedVersion: req.ExpectedVersion, By: actor,
		})
	})
}

func handleSetPriceListActive(log *slog.Logger, a app.Application, active bool) http.Handler {
	return onPriceList(log, a, "set price list active", func(w http.ResponseWriter, r *http.Request, tenantID tenancy.ID, id pricelist.ID, req priceListVersionRequest) (bool, error) {
		actor, _, ok := actorTenant(w, r)
		if !ok {
			return false, nil
		}
		return true, a.Commands.SetPriceListActive.Handle(r.Context(), command.SetPriceListActiveCommand{
			TenantID: tenantID, ID: id, Active: active, ExpectedVersion: req.ExpectedVersion, By: actor,
		})
	})
}
