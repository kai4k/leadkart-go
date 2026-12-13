package stockmovement

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// NewImported constructs the opening stock of a batch a workbook import created: one inbound
// ledger row, posted in the chunk's transaction with the batch it opens. Its author is exactly one
// of spec.ActorMembershipID (a member of the company imported it) and operator (LeadKart staff
// imported it inside operator scope, ADR 0080; [completeness.CheckAuthor]). It records no domain
// event: the import emits one integration event per committed chunk, never one per movement (as
// the batch and the product it lands with). Every other invariant is [New]'s. Returns [ErrInvalid]
// (wrapped) on violation.
func NewImported(id ID, spec Spec, operator uuid.UUID, now time.Time) (*Movement, error) {
	if err := completeness.CheckAuthor(spec.ActorMembershipID.String(), operator); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if spec.Type != batch.MovementInbound {
		return nil, fmt.Errorf("%w: an imported opening stock is an inbound movement (got %q)", ErrInvalid, spec.Type)
	}
	m, err := build(id, spec, now)
	if err != nil {
		return nil, err
	}
	m.operatorPersonID = operator
	return m, nil
}
