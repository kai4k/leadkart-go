package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// ActiveMemberChecker is whether a member is Active in the company: a person who left or an inactive member is
// told nothing. Notifications cannot read the identity schema, so the composition root binds it to Identity.
type ActiveMemberChecker interface {
	IsActive(ctx context.Context, tenantID tenancy.ID, member memberid.ID) (bool, error)
}

// LeadConvertedRecipientResolver names who is told that a lead converted: the lead's owner when they are not the one
// who converted it, and the owner's direct manager (the nearest Active member above them), never the converter and
// never twice. Notifications cannot read the identity or CRM schemas, so the composition root binds it to CRM's
// lead-owner read and Identity's reporting tree.
type LeadConvertedRecipientResolver interface {
	LeadConvertedRecipients(ctx context.Context, tenantID tenancy.ID, leadID string, convertedBy memberid.ID) ([]memberid.ID, error)
}

// ReorderRecipientResolver answers who is told a customer is due a reorder follow-up: the assignee and their
// effective manager, the stand-in alone while the assignee has left, and everyone who distributes leads when the
// customer has no owner.
type ReorderRecipientResolver interface {
	ReorderRecipients(ctx context.Context, tenantID tenancy.ID, leadID string, assignee, standIn memberid.ID) ([]memberid.ID, error)
}

// CompanyOffsetReader answers the company's civil-time offset from UTC in minutes (its business day), so a notice
// names a time as the company's people read it. Notifications keeps no policy of its own; the composition root binds
// it to the replica Orders keeps.
type CompanyOffsetReader interface {
	OffsetMinutes(ctx context.Context, tenantID tenancy.ID) (int, error)
}
