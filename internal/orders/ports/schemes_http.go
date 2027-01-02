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
	"github.com/leadkart/leadkart-go/internal/orders/domain/scheme"
)

const (
	errCodeSchemeNotFound      = "scheme_not_found"
	errCodeSchemesOff          = "schemes_off"
	errCodeSchemeNotApplicable = "scheme_not_applicable"
	maxApplicableProducts      = 100
)

type createSchemeRequest struct {
	Name            string   `json:"name"`
	ProductID       string   `json:"product_id"`
	BuyQuantity     int32    `json:"buy_quantity"`
	FreeQuantity    int32    `json:"free_quantity"`
	AppliesTo       string   `json:"applies_to"`
	CustomerLeadIDs []string `json:"customer_lead_ids"`
	ValidFrom       string   `json:"valid_from"`
	ValidTo         string   `json:"valid_to"`
}

type updateSchemeRequest struct {
	Name            *string  `json:"name"`
	ValidTo         *string  `json:"valid_to"`
	AppliesTo       *string  `json:"applies_to"`
	CustomerLeadIDs []string `json:"customer_lead_ids"`
	ExpectedVersion int64    `json:"expected_version"`
}

type schemeDto struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	ProductID    string `json:"product_id"`
	SKU          string `json:"sku"`
	ProductName  string `json:"product_name"`
	BuyQuantity  int32  `json:"buy_quantity"`
	FreeQuantity int32  `json:"free_quantity"`
	AppliesTo    string `json:"applies_to"`
	ValidFrom    string `json:"valid_from"`
	ValidTo      string `json:"valid_to,omitempty"`
	Status       string `json:"status"`
	// DisplayStatus adds upcoming and expired to the stored status.
	DisplayStatus string    `json:"display_status"`
	Version       int64     `json:"version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at,omitzero"`
}

type schemeListItemDto struct {
	schemeDto
	CustomerCount int `json:"customer_count"`
}

type schemeListResponse struct {
	Items      []schemeListItemDto `json:"items"`
	HasMore    bool                `json:"has_more"`
	NextCursor string              `json:"next_cursor,omitempty"`
}

type schemeCustomerDto struct {
	LeadID string `json:"lead_id"`
	Name   string `json:"name"`
}

type schemeDetailDto struct {
	schemeDto
	Customers []schemeCustomerDto `json:"customers"`
	// CustomersHidden counts the named customers outside the caller's lead scope.
	CustomersHidden int `json:"customers_hidden"`
}

type applicableSchemeDto struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	BuyQuantity  int32  `json:"buy_quantity"`
	FreeQuantity int32  `json:"free_quantity"`
	AppliesTo    string `json:"applies_to"`
	ValidFrom    string `json:"valid_from"`
	ValidTo      string `json:"valid_to,omitempty"`
}

type applicableProductDto struct {
	ProductID string                `json:"product_id"`
	Schemes   []applicableSchemeDto `json:"schemes"`
}

type applicableSchemesResponse struct {
	Items []applicableProductDto `json:"items"`
}

type applicableRateDto struct {
	ProductID string `json:"product_id"`
	RatePaise int64  `json:"rate_paise"`
}

type applicableRatesResponse struct {
	Items []applicableRateDto `json:"items"`
}

func schemeDay(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
}

// parseSchemeDay reads a YYYY-MM-DD day; "" is the zero day (the domain refuses it where one is required).
func parseSchemeDay(w http.ResponseWriter, field, raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, errCodeValidation, field+" must be a date (YYYY-MM-DD)", nil)
		return time.Time{}, false
	}
	return t, true
}

func schemeToDto(s *scheme.Scheme, display string) schemeDto {
	t := s.Terms()
	return schemeDto{
		ID: string(s.ID()), Name: t.Name, ProductID: t.ProductID, SKU: t.SKU, ProductName: t.ProductName,
		BuyQuantity: t.BuyQuantity, FreeQuantity: t.FreeQuantity, AppliesTo: t.AppliesTo,
		ValidFrom: schemeDay(t.ValidFrom), ValidTo: schemeDay(t.ValidTo),
		Status: s.Status(), DisplayStatus: display,
		Version: s.Version(), CreatedAt: s.CreatedAt(), UpdatedAt: s.UpdatedAt(),
	}
}

func canonicalCustomerIDs(w http.ResponseWriter, field string, raw []string) ([]string, bool) {
	if raw == nil {
		return nil, true
	}
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		id, ok := canonicalBodyID(w, field, r)
		if !ok {
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

func writeSchemeError(w http.ResponseWriter, log *slog.Logger, r *http.Request, op string, err error) {
	switch {
	case errors.Is(err, scheme.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeSchemeNotFound, "scheme not found")
	case errors.Is(err, scheme.ErrVersionConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, errCodeVersionConflict, "the scheme was changed by someone else: reload it")
	case errors.Is(err, command.ErrSchemeProductUnknown):
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{"product_id": {"not_found"}})
	case errors.Is(err, scheme.ErrInvalid):
		_, detail, _ := strings.Cut(err.Error(), scheme.ErrInvalid.Error()+": ")
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, errCodeValidation, detail)
	default:
		internal(w, log, r, op, err)
	}
}

// refuseUnknownCustomers answers 422 for a customer the caller cannot name (no such lead, or outside their scope).
func refuseUnknownCustomers(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tenantID tenancy.ID, ids []string) bool {
	scope, err := quotationScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "scheme: resolve scope", err)
		return true
	}
	unknown, err := a.Queries.UnknownSchemeCustomers.Handle(r.Context(), query.UnknownSchemeCustomersQuery{TenantID: tenantID, Scope: scope, LeadIDs: ids})
	if err != nil {
		internal(w, log, r, "scheme: check customers", err)
		return true
	}
	if len(unknown) > 0 {
		httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, errCodeValidation, map[string][]string{"customer_lead_ids": {"not_found"}})
		return true
	}
	return false
}

func handleCreateScheme(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		var req createSchemeRequest
		if !decode(w, r, &req) {
			return
		}
		productID, ok := canonicalBodyID(w, "product_id", req.ProductID)
		if !ok {
			return
		}
		customers, ok := canonicalCustomerIDs(w, "customer_lead_ids", req.CustomerLeadIDs)
		if !ok {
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
		if len(customers) > 0 && refuseUnknownCustomers(w, log, r, a, tenantID, customers) {
			return
		}
		id, err := a.Commands.CreateScheme.Handle(r.Context(), command.CreateSchemeCommand{
			TenantID: tenantID, By: actor,
			Terms: scheme.Terms{
				Name: req.Name, ProductID: productID, BuyQuantity: req.BuyQuantity, FreeQuantity: req.FreeQuantity,
				AppliesTo: req.AppliesTo, CustomerIDs: customers, ValidFrom: from, ValidTo: to,
			},
		})
		if err != nil {
			writeSchemeError(w, log, r, "create scheme", err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusCreated, map[string]string{"id": string(id)})
	})
}

func handleListSchemes(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		filter := query.SchemeFilter{Status: q.Get("status"), Search: strings.TrimSpace(q.Get("q"))}
		if filter.Status != "" && !slices.Contains([]string{scheme.StatusActive, scheme.StatusInactive, scheme.StatusUpcoming, scheme.StatusExpired}, filter.Status) {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeValidation, "status must be active, inactive, upcoming or expired")
			return
		}
		for name, dst := range map[string]*string{"product_id": &filter.ProductID, "customer_lead_id": &filter.CustomerID} {
			if raw := q.Get(name); raw != "" {
				id, ok := authn.CanonicalID(raw)
				if !ok {
					httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeValidation, name+" must be a UUID")
					return
				}
				*dst = id
			}
		}
		size, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		after, err := pagination.Decode(q.Get("cursor"), pagination.BindTenant(pagination.ListOrdersSchemes, tenantID.String()))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCursor, "cursor is not valid")
			return
		}
		scope, err := quotationScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "list schemes: resolve scope", err)
			return
		}
		page, err := a.Queries.ListSchemes.Handle(r.Context(), query.ListSchemesQuery{TenantID: tenantID, Scope: scope, Filter: filter, After: after, PageSize: size})
		if err != nil {
			internal(w, log, r, "list schemes", err)
			return
		}
		out := schemeListResponse{Items: make([]schemeListItemDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, s := range page.Items {
			out.Items = append(out.Items, schemeListItemDto{schemeDto: schemeToDto(s.Scheme, s.DisplayStatus), CustomerCount: s.CustomerCount})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// readScheme is the GET resource; the writes that answer with the scheme use it too.
func readScheme(ctx context.Context, a app.Application, tenantID tenancy.ID, id scheme.ID) (schemeDetailDto, error) {
	scope, err := quotationScope(ctx, a)
	if err != nil {
		return schemeDetailDto{}, err
	}
	v, err := a.Queries.GetScheme.Handle(ctx, query.GetSchemeQuery{TenantID: tenantID, Scope: scope, ID: id})
	if err != nil {
		return schemeDetailDto{}, err
	}
	out := schemeDetailDto{schemeDto: schemeToDto(v.Scheme, v.DisplayStatus), Customers: make([]schemeCustomerDto, 0, len(v.Customers)), CustomersHidden: len(v.Hidden)}
	for _, c := range v.Customers {
		out.Customers = append(out.Customers, schemeCustomerDto{LeadID: c.LeadID, Name: c.Name})
	}
	return out, nil
}

func pathSchemeID(w http.ResponseWriter, r *http.Request) (scheme.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("schemeId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusNotFound, errCodeSchemeNotFound, "scheme not found")
	}
	return scheme.ID(id), ok
}

func writeScheme(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tenantID tenancy.ID, id scheme.ID) {
	out, err := readScheme(r.Context(), a, tenantID, id)
	if err != nil {
		writeSchemeError(w, log, r, "get scheme", err)
		return
	}
	httpanswer.WriteJSON(w, http.StatusOK, out)
}

func handleGetScheme(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := pathSchemeID(w, r)
		if !ok {
			return
		}
		writeScheme(w, log, r, a, tenantID, id)
	})
}

func handleUpdateScheme(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := pathSchemeID(w, r)
		if !ok {
			return
		}
		var req updateSchemeRequest
		if !decode(w, r, &req) {
			return
		}
		change := scheme.Change{Name: req.Name, AppliesTo: req.AppliesTo}
		if req.ValidTo != nil {
			to, ok := parseSchemeDay(w, "valid_to", *req.ValidTo)
			if !ok {
				return
			}
			change.ValidTo = &to
		}
		if change.CustomerIDs, ok = canonicalCustomerIDs(w, "customer_lead_ids", req.CustomerLeadIDs); !ok {
			return
		}
		if change.CustomerIDs != nil {
			if change.CustomerIDs, ok = keepHiddenCustomers(w, log, r, a, tenantID, id, change); !ok {
				return
			}
		}
		if err := a.Commands.UpdateScheme.Handle(r.Context(), command.UpdateSchemeCommand{
			TenantID: tenantID, SchemeID: id, Change: change, ExpectedVersion: req.ExpectedVersion, By: actor,
		}); err != nil {
			writeSchemeError(w, log, r, "update scheme", err)
			return
		}
		writeScheme(w, log, r, a, tenantID, id)
	})
}

// keepHiddenCustomers checks the caller's new customer list and adds back the named customers they
// cannot see, so a scoped member's edit never drops another's customer.
func keepHiddenCustomers(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tenantID tenancy.ID, id scheme.ID, change scheme.Change) ([]string, bool) {
	scope, err := quotationScope(r.Context(), a)
	if err != nil {
		internal(w, log, r, "update scheme: resolve scope", err)
		return nil, false
	}
	view, err := a.Queries.GetScheme.Handle(r.Context(), query.GetSchemeQuery{TenantID: tenantID, Scope: scope, ID: id})
	if err != nil {
		writeSchemeError(w, log, r, "update scheme: read", err)
		return nil, false
	}
	if len(change.CustomerIDs) > 0 && refuseUnknownCustomers(w, log, r, a, tenantID, change.CustomerIDs) {
		return nil, false
	}
	appliesTo := view.Scheme.Terms().AppliesTo
	if change.AppliesTo != nil {
		appliesTo = *change.AppliesTo
	}
	if appliesTo != scheme.AppliesCustomers {
		return change.CustomerIDs, true
	}
	return append(change.CustomerIDs, view.Hidden...), true
}

func handleSetSchemeActive(log *slog.Logger, a app.Application, active bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		id, ok := pathSchemeID(w, r)
		if !ok {
			return
		}
		if err := a.Commands.SetSchemeActive.Handle(r.Context(), command.SetSchemeActiveCommand{
			TenantID: tenantID, SchemeID: id, Active: active, By: actor,
		}); err != nil {
			writeSchemeError(w, log, r, "set scheme active", err)
			return
		}
		writeScheme(w, log, r, a, tenantID, id)
	})
}

func handleApplicableSchemes(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		customerID, ok := authn.CanonicalID(q.Get("customer_lead_id"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCustomerLead, "customer_lead_id must be a UUID")
			return
		}
		productIDs, ok := parseProductIDs(w, q.Get("product_ids"))
		if !ok {
			return
		}
		on, ok := parseSchemeDay(w, "on", q.Get("on"))
		if !ok {
			return
		}
		scope, err := quotationScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "applicable schemes: resolve scope", err)
			return
		}
		found, err := a.Queries.ApplicableSchemes.Handle(r.Context(), query.ApplicableSchemesQuery{TenantID: tenantID, Scope: scope, CustomerLeadID: customerID, ProductIDs: productIDs, On: on})
		if err != nil {
			internal(w, log, r, "applicable schemes", err)
			return
		}
		out := applicableSchemesResponse{Items: []applicableProductDto{}}
		for _, productID := range productIDs {
			list := found[productID]
			if len(list) == 0 {
				continue
			}
			item := applicableProductDto{ProductID: productID}
			for _, s := range list {
				t := s.Terms()
				item.Schemes = append(item.Schemes, applicableSchemeDto{
					ID: string(s.ID()), Name: t.Name, BuyQuantity: t.BuyQuantity, FreeQuantity: t.FreeQuantity,
					AppliesTo: t.AppliesTo, ValidFrom: schemeDay(t.ValidFrom), ValidTo: schemeDay(t.ValidTo),
				})
			}
			out.Items = append(out.Items, item)
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

func handleApplicableRates(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, tenantID, ok := actorTenant(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		customerID, ok := authn.CanonicalID(q.Get("customer_lead_id"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeInvalidCustomerLead, "customer_lead_id must be a UUID")
			return
		}
		productIDs, ok := parseProductIDs(w, q.Get("product_ids"))
		if !ok {
			return
		}
		scope, err := quotationScope(r.Context(), a)
		if err != nil {
			internal(w, log, r, "applicable rates: resolve scope", err)
			return
		}
		rates, err := a.Queries.ApplicableRates.Handle(r.Context(), query.ApplicableRatesQuery{TenantID: tenantID, Scope: scope, CustomerLeadID: customerID, ProductIDs: productIDs})
		if err != nil {
			internal(w, log, r, "applicable rates", err)
			return
		}
		out := applicableRatesResponse{Items: []applicableRateDto{}}
		for _, productID := range productIDs {
			if rate, ok := rates[productID]; ok {
				out.Items = append(out.Items, applicableRateDto{ProductID: productID, RatePaise: rate})
			}
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// parseProductIDs reads the comma-separated product_ids parameter, answering the 400 itself.
func parseProductIDs(w http.ResponseWriter, list string) ([]string, bool) {
	var out []string
	for raw := range strings.SplitSeq(list, ",") {
		id, ok := authn.CanonicalID(raw)
		if !ok || len(out) == maxApplicableProducts {
			httpanswer.WriteProblem(w, http.StatusBadRequest, errCodeValidation, "product_ids must be 1 to 100 comma-separated UUIDs")
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

// writeSchemeRefusal answers a quotation line's refused scheme on its own field.
func writeSchemeRefusal(w http.ResponseWriter, err error) bool {
	var line *command.SchemeLineError
	if !errors.As(err, &line) {
		return false
	}
	code := errCodeSchemeNotApplicable
	if errors.Is(err, command.ErrSchemesOff) {
		code = errCodeSchemesOff
	}
	httpanswer.WriteFieldErrors(w, http.StatusUnprocessableEntity, code,
		map[string][]string{fmt.Sprintf("items[%d].scheme_id", line.Line): {code}})
	return true
}
