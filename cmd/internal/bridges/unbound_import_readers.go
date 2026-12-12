package bridges

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrImportReaderUnbound is what a reader of an Orders workbook kind answers until the composition root
// binds it to its provider's query (conformance Task X1): a request that reaches one is a 500, never a
// wrong answer.
var ErrImportReaderUnbound = errors.New("orders import: the reader is not bound by the composition root yet")

// UnboundCustomerKeys stands for CRM's customers-by-key query (orders command.CustomerKeyReader).
type UnboundCustomerKeys struct{}

// CustomersByKey answers [ErrImportReaderUnbound].
func (UnboundCustomerKeys) CustomersByKey(context.Context, tenant.ID, []string) (map[string]string, error) {
	return nil, ErrImportReaderUnbound
}

// UnboundHeldRows stands for the Import inbox's held-row query (orders command.HeldRowReader).
type UnboundHeldRows struct{}

// HeldRow answers [ErrImportReaderUnbound].
func (UnboundHeldRows) HeldRow(context.Context, tenant.ID, uuid.UUID) (bulkimport.HeldRowView, error) {
	return bulkimport.HeldRowView{}, ErrImportReaderUnbound
}
