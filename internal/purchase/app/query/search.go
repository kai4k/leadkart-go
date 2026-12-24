package query

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/validate"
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

// ErrSearchTooBroad — the typed text starts more supplier names or document numbers than a list filters
// by: type more of it (400 search_too_broad).
var ErrSearchTooBroad = errors.New("purchase query: the search matches too many records")

// MaxSearchDocuments bounds the documents one search by the supplier's own number may name.
const MaxSearchDocuments = 200

// Search is a list's search resolved: Number > 0 keeps the one document with that number; DocumentIDs
// keeps those documents; Restricted keeps the documents of SupplierIDs (none named = an empty page). The
// zero value is no search.
type Search struct {
	Number      int64
	Restricted  bool
	SupplierIDs []string
	DocumentIDs []string
}

// SupplierSearcher finds the suppliers whose name starts with prefix, at most limit of them.
type SupplierSearcher interface {
	SupplierIDsByName(ctx context.Context, tenantID tenancy.ID, prefix string, limit int) ([]string, error)
}

// resolveSearch reads p.Q for a list of documents of kind (kind "" = the supplier list, which has no
// number) and returns p with its Search set.
func resolveSearch(ctx context.Context, s SupplierSearcher, tenantID tenancy.ID, p Page, kind docnumber.Kind) (Page, error) {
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

// RefSearcher finds a list's documents whose supplier's number (the invoice of a bill, the challan of a
// receipt) starts with refKey ([validate.DocKey]) or, number > 0, whose own number it is; at most limit.
type RefSearcher interface {
	SupplierIDsByName(ctx context.Context, tenantID tenancy.ID, prefix string, limit int) ([]string, error)
	DocumentIDsByRef(ctx context.Context, tenantID tenancy.ID, refKey string, number int64, limit int) ([]string, error)
}

// resolveRefSearch is [resolveSearch] for the lists that hold the supplier's own number: q with a digit in
// it is first the start of that number (or the document's own); what matches none, and a prefixed document
// number (PB-0042), is searched as every list searches.
func resolveRefSearch(ctx context.Context, s RefSearcher, tenantID tenancy.ID, p Page, kind docnumber.Kind) (Page, error) {
	key := validate.DocKey(p.Q)
	number, isNumber := docnumber.Parse(kind, p.Q)
	_, notBare := strconv.ParseInt(p.Q, 10, 64)
	if len(key) < 2 || !strings.ContainsAny(key, "0123456789") || (isNumber && notBare != nil) {
		return resolveSearch(ctx, s, tenantID, p, kind)
	}
	ids, err := s.DocumentIDsByRef(ctx, tenantID, key, number, MaxSearchDocuments+1)
	switch {
	case err != nil:
		return p, fmt.Errorf("purchase search: %w", err)
	case len(ids) > MaxSearchDocuments && !isNumber:
		return p, ErrSearchTooBroad
	case len(ids) == 0 || len(ids) > MaxSearchDocuments:
		return resolveSearch(ctx, s, tenantID, p, kind)
	}
	p.Search = Search{DocumentIDs: ids}
	return p, nil
}
