package bridges

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
)

// ReorderRecipients binds the Notifications port of who is told of a reorder follow-up to CRM's owner of the lead and
// Identity's reporting tree and lead distributors.
type ReorderRecipients struct {
	Owners interface {
		OwnerOf(ctx context.Context, tenantID tenancy.ID, leadID string) (memberid.ID, bool, error)
	}
	Managers interface {
		EffectiveManager(ctx context.Context, tenantID tenancy.ID, memberID string) (string, error)
	}
	Distributors interface {
		LeadAssigners(ctx context.Context, tenantID tenancy.ID) ([]memberid.ID, error)
	}
}

var _ notificationscommand.ReorderRecipientResolver = ReorderRecipients{}

// ReorderRecipients satisfies the Notifications port: the stand-in alone while the assignee has left, else the
// assignee and their effective manager; the lead distributors for a customer nobody holds.
func (r ReorderRecipients) ReorderRecipients(ctx context.Context, tenantID tenancy.ID, leadID string, assignee, standIn memberid.ID) ([]memberid.ID, error) {
	if standIn != "" {
		return []memberid.ID{standIn}, nil
	}
	_, owned, err := r.Owners.OwnerOf(ctx, tenantID, leadID)
	if err != nil {
		return nil, fmt.Errorf("reorder recipients: lead owner: %w", err)
	}
	if !owned {
		return r.Distributors.LeadAssigners(ctx, tenantID)
	}
	manager, err := r.Managers.EffectiveManager(ctx, tenantID, assignee.String())
	if err != nil {
		return nil, fmt.Errorf("reorder recipients: manager: %w", err)
	}
	if manager == "" || manager == assignee.String() {
		return []memberid.ID{assignee}, nil
	}
	return []memberid.ID{assignee, memberid.ID(manager)}, nil
}
