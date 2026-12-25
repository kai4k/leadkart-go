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

type licenceWarner struct {
	licences LicenceReader
	policy   PolicyReader
	now      func() time.Time
}

// WithLicenceWarning makes the single quotation read warn when it carries Schedule H/H1 goods the
// customer's licences do not cover. It warns only; the order confirm is what refuses.
func WithLicenceWarning(licences LicenceReader, policy PolicyReader, now func() time.Time) Option {
	return func(s *settings) { s.warner = licenceWarner{licences: licences, policy: policy, now: now} }
}

func (w licenceWarner) warning(ctx context.Context, tid tenancy.ID, q *quotation.Quotation) (string, error) {
	if w.licences == nil || !slices.ContainsFunc(q.CurrentRevision().Items, func(it quotation.LineItem) bool { return customerlicence.Required(it.Schedule) }) {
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
