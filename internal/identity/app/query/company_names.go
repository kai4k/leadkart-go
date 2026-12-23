package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// CompanyRef is a company as a platform row names it (RW3-1).
type CompanyRef struct {
	ID          tenancy.ID
	Slug        string
	DisplayName string
}

// CompanyNamer is the consumer-side port that names the companies a page of platform rows
// points at, one batched read per page. Any status resolves.
type CompanyNamer interface {
	Companies(ctx context.Context, ids []tenancy.ID) ([]CompanyRef, error)
}

// WithCompanies makes a platform read name the company on each of its rows.
func WithCompanies(d CompanyNamer) AuditOption { return func(w *auditWiring) { w.companies = d } }

// companiesByID names the distinct companies of ids with one lookup; nil directory or no ids is no lookup.
func companiesByID(ctx context.Context, d CompanyNamer, ids []tenancy.ID) (map[tenancy.ID]CompanyRef, error) {
	none := map[tenancy.ID]CompanyRef{}
	if d == nil {
		return none, nil
	}
	seen := make(map[tenancy.ID]struct{}, len(ids))
	distinct := make([]tenancy.ID, 0, len(ids))
	for _, id := range ids {
		if id.IsZero() {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		distinct = append(distinct, id)
	}
	if len(distinct) == 0 {
		return none, nil
	}
	refs, err := d.Companies(ctx, distinct)
	if err != nil {
		return nil, fmt.Errorf("name companies: %w", err)
	}
	out := make(map[tenancy.ID]CompanyRef, len(refs))
	for _, r := range refs {
		out[r.ID] = r
	}
	return out, nil
}
