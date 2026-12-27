package query

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// WorkKind is a kind of work a member may be handed (ADR 0077).
type WorkKind string

// The kinds of work a leaver's hand-over moves.
const (
	// WorkLeads is working leads: crm.leads.manage.
	WorkLeads WorkKind = "leads"
	// WorkTasks is working tasks: tasks.work_items.manage.
	WorkTasks WorkKind = "tasks"
)

// WorkMember is a member of a company as the work rule needs them: whether they can act now
// ([membership.Membership.MayAct]) and the
// permission names they effectively hold (roles and overrides).
type WorkMember struct {
	Active      bool
	Permissions []string
}

// WorkMemberReader is the read model of one member's standing: [membership.ErrNotFound] when the
// company has no such member.
type WorkMemberReader interface {
	GetWorkMember(ctx context.Context, tenantID tenancy.ID, member memberid.ID) (WorkMember, error)
}

// MayWorkQuery asks whether Member may work Kind of work in TenantID now.
type MayWorkQuery struct {
	TenantID tenancy.ID
	Member   memberid.ID
	Kind     WorkKind
}

// MayWorkHandler answers, for a leaver's hand-over (ADR 0077), whether a member may work leads or
// tasks now: a member of the company who can act whose effective permissions include the one the kind
// needs ([permission.Holds]: tenant.admin implies what it implies). Identity owns both facts; CRM
// and Tasks ask through their own ports.
type MayWorkHandler struct{ members WorkMemberReader }

// NewMayWorkHandler wires the handler.
func NewMayWorkHandler(m WorkMemberReader) MayWorkHandler {
	if m == nil {
		panic("query: NewMayWorkHandler members required")
	}
	return MayWorkHandler{members: m}
}

// Handle answers whether the member may work the kind of work; a member the company does not have
// may not.
func (h MayWorkHandler) Handle(ctx context.Context, q MayWorkQuery) (bool, error) {
	if q.TenantID.IsZero() || q.Member.IsZero() {
		return false, errors.New("may_work: tenant id and member required")
	}
	var needed string
	switch q.Kind {
	case WorkLeads:
		needed = permission.IdentityPermissions.Crm.Leads.Manage
	case WorkTasks:
		needed = permission.IdentityPermissions.Tasks.WorkItems.Manage
	default:
		return false, fmt.Errorf("may_work: unknown kind %q", q.Kind)
	}
	m, err := h.members.GetWorkMember(ctx, q.TenantID, q.Member)
	if errors.Is(err, membership.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("may_work: %w", err)
	}
	return m.Active && permission.Holds(m.Permissions, needed), nil
}
