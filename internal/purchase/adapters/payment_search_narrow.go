package adapters

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/purchase/adapters/db"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// countSearch counts what the typed text matches among the payments the read asks for, and says whether the search is too broad to read: more
// matches than a read may hold, or a key range that filled the scan cap (the count is then incomplete).
func countSearch(ctx context.Context, q *db.Queries, a paymentsListArgs) (matches int, tooBroad bool, err error) {
	got, err := q.CountPaymentSearchKeys(ctx, db.CountPaymentSearchKeysParams{TenantID: a.tenant, NumberPrefix: a.numberPrefix,
		ReferencePrefix: a.referencePrefix, SupplierID: a.supplier, Methods: a.methods, Statuses: a.statuses, PaidFrom: a.from, PaidTo: a.to, ExactOnly: a.exactOnly,
		ProbeLimit: int32(query.MaxSearchKeys) + 1, //nolint:gosec // a small constant
		ScanCap:    query.MaxSearchScan})
	if err != nil {
		return 0, false, fmt.Errorf("count the text's matches: %w", err)
	}
	return int(got.Matches), int(got.Matches) > query.MaxSearchKeys || got.Capped, nil
}

// narrowSearch refuses a text that is too broad ([query.ErrSearchTooBroad]) unless it is the complete number or reference of a payment the read
// asks for: that key is probed only once the range count is broad (the exact key sorts first in its range, so the probe is one index row) and then answers alone, so a complete number is always findable however many numbers
// start with it. The suppliers whose name matched are left out of that answer: the text was read as the key it is.
func narrowSearch(ctx context.Context, q *db.Queries, a *paymentsListArgs) error {
	_, broad, err := countSearch(ctx, q, *a)
	if err != nil || !broad {
		return err
	}
	exact := *a
	exact.exactOnly, exact.searchSuppliers = true, nil
	matches, broadStill, err := countSearch(ctx, q, exact)
	if err != nil {
		return err
	}
	if matches == 0 || broadStill {
		return query.ErrSearchTooBroad
	}
	*a = exact
	return nil
}
