package query

import (
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// SupplierFact is what another module may read of a supplier for the workbook importer (a batch's
// printed maker, a product's contract manufacturer): its id, its name and its manufacturing
// licence ("" when it has none).
type SupplierFact struct {
	ID, Name, MfgLicence string
}

// SupplierFactsReader reads supplier facts by id, and by name as the supplier list compares names
// (trimmed, case ignored): ByNames answers every supplier matching each name, keyed by the name as
// asked.
type SupplierFactsReader interface {
	SupplierFactsByIDs(ctx context.Context, tenantID tenant.ID, ids []string) ([]SupplierFact, error)
	SupplierFactsByNames(ctx context.Context, tenantID tenant.ID, names []string) (map[string][]SupplierFact, error)
}

// SupplierFactsQuery asks the facts of a company's suppliers by id and by exact name.
type SupplierFactsQuery struct {
	TenantID tenant.ID
	IDs      []string
	Names    []string
}

// SupplierFactsResult is the suppliers found: ByID keyed by id, ByName keyed by the name as asked.
type SupplierFactsResult struct {
	ByID   map[string]SupplierFact
	ByName map[string]SupplierFact
}

// SupplierFactsHandler answers [SupplierFactsQuery]. A name resolves only when exactly one supplier
// of the company carries it: a name two suppliers share is no match (the importer keeps the text).
// It reads through the caller's transaction when ctx carries one.
type SupplierFactsHandler struct {
	r SupplierFactsReader
}

// NewSupplierFactsHandler wires the handler.
func NewSupplierFactsHandler(r SupplierFactsReader) SupplierFactsHandler {
	if r == nil {
		panic("purchase query: NewSupplierFactsHandler reader required")
	}
	return SupplierFactsHandler{r: r}
}

// Handle answers the facts of the suppliers asked.
func (h SupplierFactsHandler) Handle(ctx context.Context, q SupplierFactsQuery) (SupplierFactsResult, error) {
	out := SupplierFactsResult{ByID: map[string]SupplierFact{}, ByName: map[string]SupplierFact{}}
	if len(q.IDs) > 0 {
		got, err := h.r.SupplierFactsByIDs(ctx, q.TenantID, q.IDs)
		if err != nil {
			return SupplierFactsResult{}, fmt.Errorf("purchase query: supplier facts by id: %w", err)
		}
		for _, f := range got {
			out.ByID[f.ID] = f
		}
	}
	if len(q.Names) > 0 {
		names := slices.Clone(q.Names)
		slices.Sort(names)
		got, err := h.r.SupplierFactsByNames(ctx, q.TenantID, slices.Compact(names))
		if err != nil {
			return SupplierFactsResult{}, fmt.Errorf("purchase query: supplier facts by name: %w", err)
		}
		for name, fs := range got {
			if len(fs) == 1 {
				out.ByName[name] = fs[0]
			}
		}
	}
	return out, nil
}
