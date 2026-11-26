package membership

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ReportingChange is one row of the reporting-line history (ADR 0076 L12): who a member
// reported to before and after one change, who made it, why, and when. It is the people-side
// twin of crm.assignment_history: append-only, never edited, never deleted.
type ReportingChange struct {
	// ID is assigned by the store when the row is appended; the zero value is fine on input.
	ID           string
	TenantID     tenant.ID
	MembershipID ID
	// PreviousManagerID is zero when the member had no manager.
	PreviousManagerID ID
	// ManagerID is zero when the change cleared the manager.
	ManagerID ID
	// ChangedBy is the member of this company who made the change. Zero when platform staff made
	// it (an operator under the operator scope, or an impersonation session): the company sees
	// that support acted, never which operator ([ReportingChange.OperatorPersonID]).
	ChangedBy ID
	// OperatorPersonID is the platform person behind a change made by staff; zero otherwise.
	// It is stored for the platform's own trail and never put on a company-facing answer.
	OperatorPersonID person.ID
	// Reason is the free-text why; optional for a single change, required for the bulk transfer.
	Reason string
	// BatchID groups the rows one bulk call wrote; empty for a single change.
	BatchID   string
	ChangedAt time.Time
}

// ByPlatformStaff reports whether platform staff made the change.
func (c ReportingChange) ByPlatformStaff() bool { return c.ChangedBy.IsZero() }

// ReportingHistory is the append-only store of [ReportingChange] rows. Append joins the ambient
// unit of work (the same transaction as the manager change it records), so a change and its row
// commit or roll back together.
type ReportingHistory interface {
	// Append writes the rows, in order, in the caller's transaction.
	Append(ctx context.Context, changes ...ReportingChange) error

	// ListForMember returns the member's rows, newest first (changed_at DESC, id DESC), strictly
	// older than the keyset boundary (beforeAt, beforeID), at most limit rows (the caller asks for
	// page_size+1 and drops the extra). tenantID is explicit (ADR 0062).
	ListForMember(ctx context.Context, tenantID tenant.ID, id ID, beforeAt time.Time, beforeID string, limit int) ([]ReportingChange, error)
}
