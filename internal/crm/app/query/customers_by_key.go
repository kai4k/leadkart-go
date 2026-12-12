package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CustomerKeyReader reads the leads that carry some source keys, joining the transaction in ctx when
// there is one: key to lead id, for the keys a lead of the company holds (only a customer an import landed
// carries a key).
type CustomerKeyReader interface {
	LeadIDsBySourceKeys(ctx context.Context, tenantID tenant.ID, keys []string) (map[string]string, error)
}

// CustomersByKeyQuery names the keys.
type CustomersByKeyQuery struct {
	TenantID tenant.ID
	Keys     []string
}

// CustomersByKeyHandler answers Orders' question (which customer is this workbook key): the lead id of each
// key an imported customer holds. The composition root binds Orders' CustomerKeyReader to it.
type CustomersByKeyHandler struct {
	reader CustomerKeyReader
}

// NewCustomersByKeyHandler wires the handler.
func NewCustomersByKeyHandler(reader CustomerKeyReader) CustomersByKeyHandler {
	if reader == nil {
		panic("query: NewCustomersByKeyHandler reader required")
	}
	return CustomersByKeyHandler{reader: reader}
}

// Handle answers key to lead id for the keys a customer of the company holds; a key none holds is absent,
// a blank key is never asked, and no key asked reads nothing.
func (h CustomersByKeyHandler) Handle(ctx context.Context, q CustomersByKeyQuery) (map[string]string, error) {
	if q.TenantID.IsZero() {
		return nil, errors.New("crm customers_by_key: tenant id required")
	}
	asked := make([]string, 0, len(q.Keys))
	asked = append(asked, bulkimport.StorableKeys(q.Keys)...)
	if len(asked) == 0 {
		return map[string]string{}, nil
	}
	got, err := h.reader.LeadIDsBySourceKeys(ctx, q.TenantID, asked)
	if err != nil {
		return nil, fmt.Errorf("crm customers_by_key: %w", err)
	}
	return got, nil
}
