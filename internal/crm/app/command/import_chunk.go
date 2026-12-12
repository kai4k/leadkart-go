package command

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// readHeld binds the held-row reader to the kernel's chunk steps.
func (h ImportCustomersHandler) readHeld(ctx context.Context, tid string, rowID uuid.UUID) (bulkimport.HeldRowView, error) {
	return h.held.HeldRow(ctx, tenant.ID(tid), rowID)
}

// keyTaken is what two commits racing for one key or phone raise in CRM: the bulk contract's conflict.
func keyTaken(err error) bool {
	return errors.Is(err, crmlead.ErrSourceKeyTaken) || errors.Is(err, crmlead.ErrPhoneTaken)
}
