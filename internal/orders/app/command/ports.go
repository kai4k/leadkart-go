package command

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CustomerKeyReader answers which CRM customer a source key names: the parent of a customer_accounts row
// (kind customers, the same key). Read-only; the composition root binds it to CRM's query, which runs
// on its own connection under the company's tenant scope. A key no customer carries is absent.
type CustomerKeyReader interface {
	// CustomersByKey answers key → the customer's lead id.
	CustomersByKey(ctx context.Context, tenantID tenant.ID, keys []string) (map[string]string, error)
}

// HeldRowReader reads a row the Import inbox holds, for the owning module's retry (design 2026-12-12
// §4.2.3): its import, kind, key, payload (the row as sent, or as last edited), version and whether it
// is still open. The composition root binds it to Imports' query. A row the inbox does not hold is
// [bulkimport.ErrHeldRowNotFound] (and only for such a row: any other failure, an unbound reader
// included, is another error).
type HeldRowReader interface {
	HeldRow(ctx context.Context, tenantID tenant.ID, rowID uuid.UUID) (bulkimport.HeldRowView, error)
}

// TeamReader answers who is under a member in the reporting tree. The composition root binds it to
// Identity's reporting tree.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}
