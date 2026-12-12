package query

import (
	"context"
	"fmt"
	"maps"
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
	// SupplierFactsByKeys answers the suppliers that carry one of keys as the key an import landed them under,
	// keyed by that key.
	SupplierFactsByKeys(ctx context.Context, tenantID tenant.ID, keys []string) (map[string]SupplierFact, error)
	SupplierFactsByIDs(ctx context.Context, tenantID tenant.ID, ids []string) ([]SupplierFact, error)
	SupplierFactsByNames(ctx context.Context, tenantID tenant.ID, names []string) (map[string][]SupplierFact, error)
}

// SupplierFactsQuery asks the facts of a company's suppliers by id, by exact name and by the source key an import
// landed them under.
type SupplierFactsQuery struct {
	TenantID tenant.ID
	IDs      []string
	Names    []string
	Keys     []string
}

// SupplierFactsResult is the suppliers found: ByID keyed by id, ByName keyed by the name as asked.
type SupplierFactsResult struct {
	ByID   map[string]SupplierFact
	ByName map[string]SupplierFact
	// ByKey is keyed by the source key as asked.
	ByKey map[string]SupplierFact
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
	out := SupplierFactsResult{ByID: map[string]SupplierFact{}, ByName: map[string]SupplierFact{}, ByKey: map[string]SupplierFact{}}
	if len(q.IDs) > 0 {
		got, err := h.r.SupplierFactsByIDs(ctx, q.TenantID, q.IDs)
		if err != nil {
			return SupplierFactsResult{}, fmt.Errorf("purchase query: supplier facts by id: %w", err)
		}
		for _, f := range got {
			out.ByID[f.ID] = f
		}
	}
	if len(q.Keys) > 0 {
		keys := slices.Clone(q.Keys)
		slices.Sort(keys)
		got, err := h.r.SupplierFactsByKeys(ctx, q.TenantID, slices.Compact(keys))
		if err != nil {
			return SupplierFactsResult{}, fmt.Errorf("purchase query: supplier facts by key: %w", err)
		}
		maps.Copy(out.ByKey, got)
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
