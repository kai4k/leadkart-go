package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// NumberSeriesReader is what Orders knows about the company's invoice and credit-note series in the
// current financial year. This module cannot read Orders' schema, so the composition root binds this
// interface to an Orders query (the schedule-usage bridge precedent).
type NumberSeriesReader interface {
	// SeriesThisYear is the last serial and every printed prefix of each series this financial year.
	SeriesThisYear(ctx context.Context, tenantID tenant.ID) (commercepolicy.IssuedSeries, error)
}

// changesDocPrefix reports whether the patch names a document prefix.
func changesDocPrefix(changes commercepolicy.Changes) bool {
	_, inv := changes["doc.invoice_prefix"]
	_, cdn := changes["doc.credit_note_prefix"]
	return inv || cdn
}
