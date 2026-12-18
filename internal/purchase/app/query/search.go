package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
)

// The purchase lists' search box (`q`, PUR-I24): the text is a document number of the list's kind
// (PO-0012, po12, 12) or the start of a supplier's name (the CRM lead search's rule, LB-10: starts
// with, any case). The name is matched first against the company's suppliers (an index range, at most
// MaxSearchSuppliers of them); the list then walks each of those suppliers' (tenant, supplier) index to
// the page and merges the pages (lane PL). A page's cost is therefore bounded by a page of each of at
// most MaxSearchSuppliers suppliers, not by their history or the company's (GOR-M9: the bound
// was 500 suppliers, which a two-letter prefix could reach and turn into most of the history; at 50 a
// broad prefix is refused early and the plan gates run at the cap).

// MaxSearchSuppliers bounds the suppliers one search may name; a broader one is [ErrSearchTooBroad].
const MaxSearchSuppliers = 50

// MaxSearchKeys bounds the payments whose number or reference one typed text may start; a text that starts more is [ErrSearchTooBroad] as well.
const MaxSearchKeys = 1000

// MaxSearchScan is the most index rows of a key range (the number's, the reference's) a payments search reads; the supplier, status, method and date filters
// apply to those rows outside that read. A range that fills it is [ErrSearchTooBroad] (422 search_too_broad), never a partial answer.
const MaxSearchScan = 5000

// ErrSearchTooBroad — the typed text starts more supplier names than a list filters by, or more payment numbers or references than a read holds: type more of
// it (400 search_too_broad).
var ErrSearchTooBroad = errors.New("purchase query: the search matches too many suppliers")

// Search is a list's search resolved: Number > 0 keeps the one document with that number;
// Restricted keeps the documents of SupplierIDs (none named = an empty page). The zero value is no search.
type Search struct {
	Number      int64
	Restricted  bool
	SupplierIDs []string
}

// SupplierSearcher finds the suppliers whose name starts with prefix, at most limit of them.
type SupplierSearcher interface {
	SupplierIDsByName(ctx context.Context, tenantID tenant.ID, prefix string, limit int) ([]string, error)
}

// resolveSearch reads p.Q for a list of documents of kind (kind "" = the supplier list, which has no
// number) and returns p with its Search set.
func resolveSearch(ctx context.Context, s SupplierSearcher, tenantID tenant.ID, p Page, kind docnumber.Kind) (Page, error) {
	if p.Q == "" {
		return p, nil
	}
	if kind != "" {
		if n, ok := docnumber.Parse(kind, p.Q); ok {
			p.Search = Search{Number: n}
			return p, nil
		}
	}
	ids, err := s.SupplierIDsByName(ctx, tenantID, p.Q, MaxSearchSuppliers+1)
	if err != nil {
		return p, fmt.Errorf("purchase search: %w", err)
	}
	if len(ids) > MaxSearchSuppliers {
		return p, ErrSearchTooBroad
	}
	p.Search = Search{Restricted: true, SupplierIDs: ids}
	return p, nil
}
