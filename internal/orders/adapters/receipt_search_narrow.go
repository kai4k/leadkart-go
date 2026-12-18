package adapters

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/orders/adapters/db"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// countSearch counts what the typed text matches among the receipts the caller may see and ask for, and says whether the search is too broad to
// read: more matches than a read may hold, or a key range that filled the scan cap (the count is then incomplete).
func countSearch(ctx context.Context, q *db.Queries, a receiptsListArgs) (matches int, tooBroad bool, err error) {
	got, err := q.CountReceiptSearchKeys(ctx, db.CountReceiptSearchKeysParams{TenantID: a.tenant, NumberPrefix: a.numberPrefix,
		ReferencePrefix: a.referencePrefix, CustomerLeadID: a.customer, OrderID: a.order, RestrictLeads: a.restrict, LeadIds: a.leads, ExactOnly: a.exactOnly,
		Methods: a.methods, Statuses: a.statuses, ReceivedFrom: a.from, ReceivedTo: a.to,
		ProbeLimit: int32(query.MaxReceiptSearchKeys) + 1, //nolint:gosec // a small constant
		ScanCap:    query.MaxReceiptSearchScan})
	if err != nil {
		return 0, false, fmt.Errorf("orders receipts: count the text's matches: %w", err)
	}
	return int(got.Matches), int(got.Matches) > query.MaxReceiptSearchKeys || got.Capped, nil
}

// narrowSearch refuses a text that is too broad ([query.ErrReceiptSearchTooBroad]) unless it is the complete number or reference of a receipt the
// caller may see: that key is probed only once the range count is broad (the exact key sorts first in its range, so the probe is one index row) and then answers alone, so a complete number is always findable however many
// numbers start with it (RCT-1000 starts RCT-10000 and every number after it). The customers whose name matched are left out of that answer: the
// text was read as the key it is.
func narrowSearch(ctx context.Context, q *db.Queries, a *receiptsListArgs) error {
	_, broad, err := countSearch(ctx, q, *a)
	if err != nil || !broad {
		return err
	}
	exact := *a
	exact.exactOnly, exact.searchLeads = true, nil
	matches, broadStill, err := countSearch(ctx, q, exact)
	if err != nil {
		return err
	}
	if matches == 0 || broadStill {
		return query.ErrReceiptSearchTooBroad
	}
	*a = exact
	return nil
}
