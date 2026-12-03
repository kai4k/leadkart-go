package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Email-change requests (ADR 0078): a member asks, with a reason, for their sign-in email
// to change; an admin of their company who outranks them approves or denies it, or
// LeadKart staff do when the requester is a company owner or a super-admin member, or
// belongs to another company too. Approving changes the email in the same transaction
// (uniqueness checked again, stamp rotated, every refresh family ended, the requester told
// in their inbox through the person's EmailChangedEvent in the outbox).

// ErrEmailChangeRequestNotFound means no such request the caller may see. 404.
var ErrEmailChangeRequestNotFound = errors.New("email_change_request: not found")

// ErrEmailChangePending means the person has a pending request in another company. 409
// email_change_pending.
var ErrEmailChangePending = errors.New("email_change_request: a pending request exists")

// EmailChangeRequests is the one handler of the workflow: every write and read of the
// requests, company and staff side.
type EmailChangeRequests struct {
	w        authorityWriter
	guard    PersonChangeGuard
	staff    staffScope
	store    credentialStore
	requests emailchange.Repository
}

// NewEmailChangeRequests wires the handler. `now` nil → time.Now.
func NewEmailChangeRequests(guard PersonChangeGuard, uow pg.UnitOfWork, lock AuthorityLocker, memberships membership.Repository,
	roles role.Repository, persons person.Repository, families refreshtoken.Repository, requests emailchange.Repository, now func() time.Time,
) EmailChangeRequests {
	if families == nil || requests == nil {
		panic("command: NewEmailChangeRequests families and requests required")
	}
	return EmailChangeRequests{
		w:     newAuthorityWriter("NewEmailChangeRequests", uow, lock, memberships, roles, persons, now),
		guard: guard, staff: staffScope{memberships: memberships, uow: uow},
		store:    credentialStore{persons: persons, families: families, requests: requests},
		requests: requests,
	}
}

// CreateEmailChangeRequestCommand is the caller's own request.
type CreateEmailChangeRequestCommand struct {
	TenantID     tenant.ID
	MembershipID membership.ID // the caller's, from the token
	NewEmail     email.Address
	Reason       string
	Actor        authority.Actor
}

// Create makes the caller's request and answers its id. A pending request of the caller in
// this company is superseded; one in another company answers [ErrEmailChangePending]. The
// address must be free ([ErrEmailTaken]) and not the current one (emailchange.ErrSameEmail).
func (h EmailChangeRequests) Create(ctx context.Context, cmd CreateEmailChangeRequestCommand) (emailchange.ID, error) {
	if cmd.Actor.IsImpersonation() {
		return "", authority.ErrImpersonationNotAllowed
	}
	if cmd.TenantID.IsZero() || cmd.MembershipID.IsZero() {
		return "", ErrUserNotFound
	}
	m, err := h.w.facts.memberships.GetByID(ctx, cmd.TenantID, cmd.MembershipID)
	if err != nil {
		return "", translateAuthorityWrite("create_email_change_request", err)
	}
	p, err := h.w.facts.persons.GetByID(ctx, m.PersonID())
	if err != nil {
		return "", fmt.Errorf("create_email_change_request: load person: %w", err)
	}
	if err := h.store.refuseTaken(ctx, p.ID(), cmd.NewEmail); err != nil {
		return "", err
	}
	spans, err := h.spansCompanies(ctx, m)
	if err != nil {
		return "", err
	}
	id := emailchange.ID(ids.NewV7().String())
	now := h.w.now()
	err = h.w.locked(ctx, cmd.TenantID, authority.Actor{}, now, func(ctx context.Context, _ authority.Actor) error {
		_, requester, err := h.w.facts.memberByID(ctx, cmd.TenantID, cmd.MembershipID, now)
		if err != nil {
			return err
		}
		if !requester.IsActive() {
			return ErrCredentialsMemberInactive
		}
		approver := emailchange.ApproverCompany
		if spans || authority.StaffDecidesCredentials(requester) {
			approver = emailchange.ApproverPlatform
		}
		req, err := emailchange.New(id, cmd.TenantID, cmd.MembershipID, p.ID(), p.Email(), cmd.NewEmail, cmd.Reason, approver, now)
		if err != nil {
			return err
		}
		if err := h.supersede(ctx, cmd.TenantID, p.ID(), cmd.MembershipID, now); err != nil {
			return err
		}
		return h.requests.Add(ctx, req)
	})
	if errors.Is(err, emailchange.ErrPendingExists) {
		return "", ErrEmailChangePending
	}
	if err != nil {
		return "", fmt.Errorf("create_email_change_request: %w", translateAuthorityWrite("create_email_change_request", err))
	}
	return id, nil
}

// spansCompanies reports whether m's person holds a membership of another company too,
// active or not (the rule of [PersonChangeGuard.RunCredentialChange]).
func (h EmailChangeRequests) spansCompanies(ctx context.Context, m *membership.Membership) (bool, error) {
	all, err := h.w.facts.memberships.ListAllForPerson(ctx, m.PersonID())
	if err != nil {
		return false, fmt.Errorf("email change request: list memberships: %w", err)
	}
	for _, o := range all {
		if o.TenantID() != m.TenantID() {
			return true, nil
		}
	}
	return false, nil
}

// supersede cancels the person's pending request in the company, if any.
func (h EmailChangeRequests) supersede(ctx context.Context, tenantID tenant.ID, id person.ID, by membership.ID, now time.Time) error {
	old, err := h.requests.GetPendingForPerson(ctx, tenantID, id)
	if errors.Is(err, emailchange.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pending request: %w", err)
	}
	return h.requests.UpdateByID(ctx, tenantID, old.ID(), func(r *emailchange.Request) (bool, error) {
		return true, r.Cancel(emailchange.CancelSuperseded, by, now)
	})
}

// Cancel withdraws the caller's own pending request; anyone else's is
// [ErrEmailChangeRequestNotFound].
func (h EmailChangeRequests) Cancel(ctx context.Context, tenantID tenant.ID, id emailchange.ID, caller membership.ID) error {
	now := h.w.now()
	err := h.w.locked(ctx, tenantID, authority.Actor{}, now, func(ctx context.Context, _ authority.Actor) error {
		return h.requests.UpdateByID(ctx, tenantID, id, func(r *emailchange.Request) (bool, error) {
			if r.RequesterMembershipID() != caller {
				return false, ErrEmailChangeRequestNotFound
			}
			return true, r.Cancel(emailchange.CancelWithdrawn, caller, now)
		})
	})
	return translateRequestWrite("cancel_email_change_request", err)
}

// DecideEmailChangeRequestCommand approves (Approve) or denies (with DecisionReason) a
// request of TenantID, by Actor from inside the company.
type DecideEmailChangeRequestCommand struct {
	TenantID       tenant.ID
	RequestID      emailchange.ID
	Approve        bool
	DecisionReason string
	Actor          authority.Actor
}

// Decide is the company decision: the request must be the company's to decide
// (authority.ErrCredentialsStaffOnly otherwise) and the caller must be allowed to manage
// the requester's sign-in, with the person in no other company (the credential guard).
func (h EmailChangeRequests) Decide(ctx context.Context, cmd DecideEmailChangeRequestCommand) error {
	req, err := h.requests.GetByID(ctx, cmd.TenantID, cmd.RequestID)
	if err != nil {
		return translateRequestWrite("decide_email_change_request", err)
	}
	if req.State() != emailchange.StatePending {
		return translateRequestWrite("decide_email_change_request", emailchange.ErrNotPending)
	}
	if req.Approver() != emailchange.ApproverCompany {
		return authority.ErrCredentialsStaffOnly
	}
	now := h.w.now()
	err = h.guard.RunCredentialChange(ctx, cmd.TenantID, req.RequesterMembershipID(), cmd.Actor,
		func(ctx context.Context, actor authority.Actor, _ person.ID) error {
			by := emailchange.Decider{Membership: actor.MembershipID()}
			return h.apply(ctx, cmd.TenantID, cmd.RequestID, cmd.Approve, cmd.DecisionReason, by, actor.OperatorPersonID(), now)
		})
	return translateRequestWrite("decide_email_change_request", err)
}

// DecideAsStaffCommand approves or denies any company's request, by LeadKart staff.
type DecideAsStaffCommand struct {
	RequestID      emailchange.ID
	Approve        bool
	DecisionReason string
	Actor          authority.Actor
}

// DecideAsStaff is the staff decision, on any pending request.
func (h EmailChangeRequests) DecideAsStaff(ctx context.Context, cmd DecideAsStaffCommand) error {
	req, err := h.requests.GetByID(ctx, "", cmd.RequestID)
	if err != nil {
		return translateRequestWrite("decide_email_change_request", err)
	}
	if _, err := h.staff.decide(ctx, cmd.Actor, req.PersonID()); err != nil {
		return err
	}
	now := h.w.now()
	by := emailchange.Decider{Person: cmd.Actor.OperatorPersonID()}
	err = h.staff.tx(ctx, func(ctx context.Context) error {
		return h.apply(ctx, "", cmd.RequestID, cmd.Approve, cmd.DecisionReason, by, cmd.Actor.OperatorPersonID(), now)
	})
	return translateRequestWrite("decide_email_change_request", err)
}

// apply records the decision and, on approval, changes the email (in the caller's
// transaction). author is the person the email change is recorded as made by.
func (h EmailChangeRequests) apply(ctx context.Context, scope tenant.ID, id emailchange.ID, approve bool, reason string,
	by emailchange.Decider, author person.ID, now time.Time,
) error {
	var approved *emailchange.Request
	err := h.requests.UpdateByID(ctx, scope, id, func(r *emailchange.Request) (bool, error) {
		if !approve {
			return true, r.Deny(by, reason, now)
		}
		approved = r
		return true, r.Approve(by, now)
	})
	if err != nil || approved == nil {
		return err
	}
	return h.store.applyEmail(ctx, approved.PersonID(), approved.NewEmail(), person.EmailChange{
		By: author, RequestID: approved.ID().String(),
		NotifyTenantID: approved.TenantID().String(), NotifyMembershipID: approved.RequesterMembershipID().String(),
	}, now)
}

// CancelForLeaver cancels the pending request of a member being deactivated
// (requester_left), inside the deactivation's transaction. by is the admin (zero: staff).
func (h EmailChangeRequests) CancelForLeaver(ctx context.Context, tenantID tenant.ID, personID person.ID, by membership.ID, now time.Time) error {
	old, err := h.requests.GetPendingForPerson(ctx, tenantID, personID)
	if errors.Is(err, emailchange.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pending email change request: %w", err)
	}
	return h.requests.UpdateByID(ctx, tenantID, old.ID(), func(r *emailchange.Request) (bool, error) {
		return true, r.Cancel(emailchange.CancelRequesterLeft, by, now)
	})
}

// translateRequestWrite maps the request sentinels to the command's.
func translateRequestWrite(op string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, emailchange.ErrNotFound), errors.Is(err, ErrEmailChangeRequestNotFound):
		return ErrEmailChangeRequestNotFound
	}
	return fmt.Errorf("%s: %w", op, err)
}

// ----- Reads ---------------------------------------------------------------------

// ListMine is the caller's own requests, newest first.
func (h EmailChangeRequests) ListMine(ctx context.Context, tenantID tenant.ID, caller membership.ID, pageSize int, cursor pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
	return h.requests.ListByRequester(ctx, tenantID, caller, pagination.ClampPageSize(pageSize), cursor)
}

// ListDecidable is one page of the company's pending queue, oldest first, kept to the
// requests the caller may decide ([authority.Actor.MayManageCredentials] on the fresh
// actor, in ONE read transaction: one list, one batch of requesters). A page may hold
// fewer items than pageSize while has_more is true.
func (h EmailChangeRequests) ListDecidable(ctx context.Context, tenantID tenant.ID, actor authority.Actor, pageSize int, cursor pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
	out := pagination.Page[*emailchange.Request]{Items: []*emailchange.Request{}}
	if !actor.Valid() || actor.IsImpersonation() {
		return out, nil
	}
	now := h.w.now()
	err := h.w.uow.WithinTx(tenancy.WithID(ctx, tenancy.ID(tenantID.String())), pg.TxScopeTenant, func(ctx context.Context) error {
		fresh, err := h.w.facts.freshActor(ctx, tenantID, actor, now)
		if err != nil {
			return err
		}
		page, err := h.requests.ListPending(ctx, tenantID, emailchange.ApproverCompany, pagination.ClampPageSize(pageSize), cursor)
		if err != nil {
			return fmt.Errorf("list pending: %w", err)
		}
		out.HasMore, out.NextCursor = page.HasMore, page.NextCursor
		ids := make([]membership.ID, 0, len(page.Items))
		for _, r := range page.Items {
			ids = append(ids, r.RequesterMembershipID())
		}
		loaded, err := h.w.facts.memberships.GetByIDs(ctx, tenantID, ids)
		if err != nil {
			return fmt.Errorf("load requesters: %w", err)
		}
		results, err := h.w.facts.projectBatch(ctx, tenantID, loaded, now)
		if err != nil {
			return err
		}
		may := make(map[membership.ID]bool, len(results))
		for i, r := range results {
			may[loaded[i].ID()] = r.err == nil && fresh.MayManageCredentials(r.member) == nil
		}
		for _, r := range page.Items {
			if may[r.RequesterMembershipID()] {
				out.Items = append(out.Items, r)
			}
		}
		return nil
	})
	if errors.Is(err, authority.ErrNoAuthority) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("list_decidable_email_change_requests: %w", err)
	}
	return out, nil
}

// ListForStaff is the platform queue: every company's pending requests that LeadKart
// staff decide, oldest first.
func (h EmailChangeRequests) ListForStaff(ctx context.Context, pageSize int, cursor pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
	return h.requests.ListPending(ctx, "", emailchange.ApproverPlatform, pagination.ClampPageSize(pageSize), cursor)
}

// GetForStaff answers any company's request to LeadKart staff (the route holds the
// platform permission).
func (h EmailChangeRequests) GetForStaff(ctx context.Context, id emailchange.ID) (*emailchange.Request, error) {
	req, err := h.requests.GetByID(ctx, "", id)
	if err != nil {
		return nil, translateRequestWrite("get_email_change_request", err)
	}
	return req, nil
}

// Get answers one request of the company to its requester, or to a member who may decide
// it; anyone else gets [ErrEmailChangeRequestNotFound] (ADR 0044).
func (h EmailChangeRequests) Get(ctx context.Context, tenantID tenant.ID, id emailchange.ID, actor authority.Actor) (*emailchange.Request, error) {
	req, err := h.requests.GetByID(ctx, tenantID, id)
	if err != nil {
		return nil, translateRequestWrite("get_email_change_request", err)
	}
	if req.RequesterMembershipID() == actor.MembershipID() {
		return req, nil
	}
	now := h.w.now()
	_, member, err := h.w.facts.memberByID(ctx, tenantID, req.RequesterMembershipID(), now)
	if err != nil || actor.MayManageCredentials(member) != nil {
		return nil, ErrEmailChangeRequestNotFound
	}
	return req, nil
}
