package query

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// OpeningPayableKeysReader reads the company's opening payables by natural key, through the caller's
// transaction when ctx carries one (the opening payable repository is one).
type OpeningPayableKeysReader interface {
	ListIDsByKey(ctx context.Context, tenantID tenant.ID, keys []openingpayable.Key) (map[openingpayable.Key]openingpayable.ID, error)
}

// OpeningPayableIDsQuery asks which of Keys a company's opening payables already hold.
type OpeningPayableIDsQuery struct {
	TenantID tenant.ID
	Keys     []openingpayable.Key
}

// OpeningPayableIDsHandler answers the opening payables holding a natural key: what an opening_bills
// import judges a supplier's bill against, so a bill posted under another source key is answered as a
// clash and never posted twice (final review I1).
//
// Deleted by Task X3: its one caller is Orders' opening_bills bridge; the opening_payables kind reads the
// entries' natural keys from its own repository.
type OpeningPayableIDsHandler struct {
	r OpeningPayableKeysReader
}

// NewOpeningPayableIDsHandler wires the handler.
func NewOpeningPayableIDsHandler(r OpeningPayableKeysReader) OpeningPayableIDsHandler {
	if r == nil {
		panic("purchase query: NewOpeningPayableIDsHandler reader required")
	}
	return OpeningPayableIDsHandler{r: r}
}

// Handle answers key → the opening payable holding it; a key none holds is absent.
func (h OpeningPayableIDsHandler) Handle(ctx context.Context, q OpeningPayableIDsQuery) (map[openingpayable.Key]openingpayable.ID, error) {
	if len(q.Keys) == 0 {
		return map[openingpayable.Key]openingpayable.ID{}, nil
	}
	got, err := h.r.ListIDsByKey(ctx, q.TenantID, q.Keys)
	if err != nil {
		return nil, fmt.Errorf("purchase query: opening payable ids: %w", err)
	}
	return got, nil
}
