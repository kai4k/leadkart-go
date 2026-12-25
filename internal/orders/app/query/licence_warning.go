package query

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customerlicence"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// LicenceReader answers a customer's drug licences as Orders last learned them.
type LicenceReader interface {
	Licences(ctx context.Context, tenantID tenancy.ID, leadID string) ([]customerlicence.Licence, error)
}

// ProductReader reads the product master as it is now (the drug schedule).
type ProductReader interface {
	CatalogPrices(ctx context.Context, tenantID tenancy.ID, productIDs []string) (map[string]quotation.CatalogPrice, error)
}

type licenceWarner struct {
	products ProductReader
	licences LicenceReader
	policy   PolicyReader
	now      func() time.Time
}

// WithLicenceWarning makes the single quotation read warn when it carries Schedule H, H1 or X goods the
// customer's licences do not cover. It warns only; the order confirm is what refuses.
func WithLicenceWarning(licences LicenceReader, policy PolicyReader, products ProductReader, now func() time.Time) Option {
	return func(s *settings) {
		s.warner = licenceWarner{licences: licences, policy: policy, products: products, now: now}
	}
}

func (w licenceWarner) warning(ctx context.Context, tid tenancy.ID, q *quotation.Quotation) (string, error) {
	if w.licences == nil {
		return "", nil
	}
	items := q.CurrentRevision().Items
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.ProductID
	}
	slices.Sort(ids)
	current, err := w.products.CatalogPrices(ctx, tid, slices.Compact(ids))
	if err != nil {
		return "", fmt.Errorf("licence warning products: %w", err)
	}
	if !customerlicence.RequiredFor(items, current) {
		return "", nil
	}
	p, err := w.policy.ReadPolicy(ctx, tid)
	if err != nil {
		return "", fmt.Errorf("licence warning policy: %w", err)
	}
	ls, err := w.licences.Licences(ctx, tid, q.CustomerLeadID().String())
	if err != nil {
		return "", fmt.Errorf("licence warning: %w", err)
	}
	return string(customerlicence.Judge(ls, expiry.BusinessDay(w.now(), p.Policy.Expiry.BusinessDayUTCOffsetMinutes))), nil
}
