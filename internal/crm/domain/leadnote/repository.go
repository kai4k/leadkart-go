package leadnote

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Repository persists notes. A note is added and read, never changed.
//
// arch-test:append-only table=crm.lead_notes — a note is written once and never edited or removed (ADR 0071).
type Repository interface {
	// Add stores a note and drains its event into the outbox in the same transaction. A note that
	// carries an import and a source key already stored is not stored again and raises no event
	// (the same workbook row replayed is the same note); it reports false.
	Add(ctx context.Context, n *LeadNote) (added bool, err error)

	// ListPageByLead is one keyset page of a lead's notes, newest first on (created_at, id).
	ListPageByLead(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*LeadNote], error)
}
