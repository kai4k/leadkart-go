package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Email-change requests (ADR 0078): a member asks, with a reason, for their sign-in email
// to change; an administrator of their company who outranks them approves or denies it,
// or LeadKart staff do when the requester is a company owner or a super-admin member (staff
// may decide any request). Approving moves the requester's membership in that company to the
// person with the new address in the same transaction (ADR 0079 amendment, goal 5: their other
// companies keep the old address; the login's stamp rotated, the old person's sessions in the
// company ended, the requester told in their inbox through the membership's
// MovedToPersonEvent in the outbox). One handler per use case; they share emailChangeCore.

// ErrEmailChangeRequestNotFound means no such request the caller may see. 404.
var ErrEmailChangeRequestNotFound = errors.New("email_change_request: not found")

// ErrEmailChangePending means the person has a pending request in another company. 409
// email_change_pending.
var ErrEmailChangePending = errors.New("email_change_request: a pending request exists")

// emailChangeCore is what the email-change request handlers share.
type emailChangeCore struct {
	w        authorityWriter
	guard    PersonChangeGuard
	staff    staffScope
	store    credentialStore
	requests emailchange.Repository
}

// EmailChangeRequestHandlers are the email-change request use cases, wired once over the
// same repositories: the composition root registers each on its own.
//
// The caller's own request is not in the bundle: it spends an attempt budget, so it is built by
// [EmailChangeRequestHandlers.NewCreate], which cannot be given none (re-review 4 R4); a
// composition that only reads or decides (Home's approver queue) has no budget to give.
type EmailChangeRequestHandlers struct {
	newID         func() emailchange.ID
	c             emailChangeCore
	Cancel        CancelEmailChangeRequestHandler
	Decide        DecideEmailChangeRequestHandler
	DecideAsStaff StaffDecideEmailChangeRequestHandler
	ListDecidable ListDecidableEmailChangeRequestsHandler
	Authorize     AuthorizeEmailChangeRequestViewHandler
	Leavers       EmailChangeLeavers
	Rerouter      EmailChangeRerouter
}

// NewEmailChangeRequestHandlers wires the handlers. `now` nil → time.Now; newID mints a
// request id.
//
// newPersonID mints the person an approved request moves the membership to when the new address
// has none.
func NewEmailChangeRequestHandlers(guard PersonChangeGuard, uow pg.UnitOfWork, lock AuthorityLocker, memberships membership.Repository,
	roles role.Repository, persons person.Repository, logins login.Repository, families refreshtoken.Repository, requests emailchange.Repository,
	now func() time.Time, newID func() emailchange.ID, newPersonID func() person.ID,
) EmailChangeRequestHandlers {
	if logins == nil || families == nil || requests == nil || newID == nil || newPersonID == nil {
		panic("command: NewEmailChangeRequestHandlers logins, families, requests, newID and newPersonID required")
	}
	w := newAuthorityWriter("NewEmailChangeRequestHandlers", uow, lock, memberships, roles, persons, now)
	c := emailChangeCore{
		w: w, guard: guard, staff: staffScope{memberships: memberships, guard: guard},
		store:    newCredentialStore(persons, logins, families, requests).moving(w, newPersonID),
		requests: requests,
	}
	return EmailChangeRequestHandlers{
		newID: newID, c: c, Cancel: CancelEmailChangeRequestHandler{c: c},
		Decide: DecideEmailChangeRequestHandler{c: c}, DecideAsStaff: StaffDecideEmailChangeRequestHandler{c: c},
		ListDecidable: ListDecidableEmailChangeRequestsHandler{c: c}, Authorize: AuthorizeEmailChangeRequestViewHandler{c: c},
		Leavers: EmailChangeLeavers{c: c}, Rerouter: EmailChangeRerouter{c: c},
	}
}

// approverFor is who decides member's request: LeadKart staff for an owner or a super-admin
// member, their company otherwise.
func approverFor(member authority.Member) emailchange.Approver {
	if authority.StaffDecidesCredentials(member) {
		return emailchange.ApproverPlatform
	}
	return emailchange.ApproverCompany
}

// mayDecide reports whether actor may decide req from inside the company: a company
// request whose requester actor may manage ([authority.Actor.MayManageCredentials] on
// the token's actor; the command re-decides under the lock).
func (c emailChangeCore) mayDecide(ctx context.Context, tenantID tenant.ID, req *emailchange.Request, actor authority.Actor) bool {
	if req.Approver() != emailchange.ApproverCompany || actor.MayManageCredentialsIn(tenantID) != nil {
		return false
	}
	_, member, err := c.w.facts.memberByID(ctx, tenantID, req.RequesterMembershipID(), c.w.now())
	return err == nil && actor.MayManageCredentials(member) == nil
}

// apply records the decision and, on approval, moves the requester's membership to the new
// address (in the caller's transaction, [credentialStore.moveEmail]). author is the person the
// email change is recorded as made by; staff is LeadKart's own tenant.
func (c emailChangeCore) apply(ctx context.Context, scope tenant.ID, id emailchange.ID, approve bool, reason string,
	by emailchange.Decider, author person.ID, staff tenant.ID, now time.Time,
) error {
	var approved *emailchange.Request
	err := c.requests.UpdateByID(ctx, scope, id, func(r *emailchange.Request) (bool, error) {
		if !approve {
			return true, r.Deny(by, reason, now)
		}
		approved = r
		return true, r.Approve(by, now)
	})
	if err != nil || approved == nil {
		return err
	}
	m, err := c.w.facts.memberships.GetByID(ctx, approved.TenantID(), approved.RequesterMembershipID())
	if err != nil {
		return fmt.Errorf("read the requester: %w", err)
	}
	if m.PersonID() != approved.PersonID() {
		return ErrPersonMembershipsChanging // moved since the request was made
	}
	return c.store.moveEmail(ctx, m, approved.NewEmail(), membership.EmailMove{By: author, RequestID: approved.ID().String()}, staff, now)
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

// ----- Create ----------------------------------------------------------------------

// CreateEmailChangeRequestCommand is the caller's own request.
type CreateEmailChangeRequestCommand struct {
	TenantID     tenant.ID
	MembershipID membership.ID // the caller's, from the token
	NewEmail     email.Address
	Reason       string
	Actor        authority.Actor
}

// CreateEmailChangeRequestHandler makes the caller's request.
type CreateEmailChangeRequestHandler struct {
	c        emailChangeCore
	newID    func() emailchange.ID
	attempts AttemptLimiter
}

// NewCreate builds the handler making the caller's request, bounded per acting person by
// attempts (config email_change): the answer email_taken says an address is someone's sign-in,
// so it is never an unlimited oracle (review ACR-I1). attempts is required: without a budget the
// handler is never built, so a dropped limiter is a start-up panic, not an open oracle
// (re-review 4 R4).
func (h EmailChangeRequestHandlers) NewCreate(attempts AttemptLimiter) CreateEmailChangeRequestHandler {
	if attempts == nil {
		panic("command: EmailChangeRequestHandlers.NewCreate the attempt budget required")
	}
	return CreateEmailChangeRequestHandler{c: h.c, newID: h.newID, attempts: attempts}
}

// Handle makes the caller's request and answers its id. An attempt is spent first; the
// whole request is validated (reason, same address) before the address is looked up, so
// a probe of the address always costs an attempt and needs a valid request. A pending
// request of the caller in this company is superseded; one in another company answers
// [ErrEmailChangePending]. The address must not be a member of this company already, nor a
// person current in another company ([ErrEmailTaken]; owner (b), fix round 2: refused at creation
// as at approval; a person who only left their companies is no clash).
func (h CreateEmailChangeRequestHandler) Handle(ctx context.Context, cmd CreateEmailChangeRequestCommand) (emailchange.ID, error) {
	c := h.c
	if cmd.Actor.IsImpersonation() {
		return "", authority.ErrImpersonationNotAllowed
	}
	if cmd.TenantID.IsZero() || cmd.MembershipID.IsZero() {
		return "", ErrUserNotFound
	}
	if err := spendAttempt(h.attempts, actingKey(cmd.Actor)); err != nil {
		return "", err
	}
	now := c.w.now()
	m, requester, err := c.w.facts.memberByID(ctx, cmd.TenantID, cmd.MembershipID, now)
	if err != nil {
		return "", translateAuthorityWrite("create_email_change_request", err)
	}
	if !requester.IsActive() {
		return "", ErrCredentialsMemberInactive
	}
	p, err := c.w.facts.persons.GetByID(ctx, m.PersonID())
	if err != nil {
		return "", fmt.Errorf("create_email_change_request: load person: %w", err)
	}
	id := h.newID()
	if _, err := emailchange.New(id, cmd.TenantID, cmd.MembershipID, p.ID(), p.Email(), cmd.NewEmail, cmd.Reason,
		approverFor(requester), requester.Rank().Int(), now); err != nil {
		return "", err
	}
	if err := c.store.refuseMemberOf(ctx, cmd.TenantID, p.ID(), cmd.NewEmail); err != nil {
		return "", err
	}
	// Refused early (fix round 2, owner (b)): its approval could only be refused, so a request for
	// an address whose person is current in another company is never made. The approval checks again.
	if err := c.store.precheckMove(ctx, cmd.TenantID, p.ID(), cmd.NewEmail, staffTenantOf(cmd.Actor)); err != nil {
		return "", err
	}
	err = c.w.locked(ctx, cmd.TenantID, authority.Actor{}, now, func(ctx context.Context, _ authority.Actor) error {
		_, requester, err := c.w.facts.memberByID(ctx, cmd.TenantID, cmd.MembershipID, now)
		if err != nil {
			return err
		}
		if !requester.IsActive() {
			return ErrCredentialsMemberInactive
		}
		req, err := emailchange.New(id, cmd.TenantID, cmd.MembershipID, p.ID(), p.Email(), cmd.NewEmail, cmd.Reason,
			approverFor(requester), requester.Rank().Int(), now)
		if err != nil {
			return err
		}
		if err := h.supersede(ctx, cmd.TenantID, p.ID(), cmd.MembershipID, now); err != nil {
			return err
		}
		return c.requests.Add(ctx, req)
	})
	if errors.Is(err, emailchange.ErrPendingExists) {
		return "", ErrEmailChangePending
	}
	if err != nil {
		return "", fmt.Errorf("create_email_change_request: %w", translateAuthorityWrite("create_email_change_request", err))
	}
	return id, nil
}

// supersede cancels the person's pending request in the company, if any.
func (h CreateEmailChangeRequestHandler) supersede(ctx context.Context, tenantID tenant.ID, id person.ID, by membership.ID, now time.Time) error {
	old, err := h.c.requests.GetPendingForPerson(ctx, tenantID, id)
	if errors.Is(err, emailchange.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pending request: %w", err)
	}
	return h.c.requests.UpdateByID(ctx, tenantID, old.ID(), func(r *emailchange.Request) (bool, error) {
		return true, r.Cancel(emailchange.CancelSuperseded, by, now)
	})
}

// ----- Cancel ----------------------------------------------------------------------

// CancelEmailChangeRequestCommand withdraws Caller's own request RequestID of TenantID.
type CancelEmailChangeRequestCommand struct {
	TenantID  tenant.ID
	RequestID emailchange.ID
	Caller    membership.ID // from the token
}

// CancelEmailChangeRequestHandler withdraws the caller's own pending request.
type CancelEmailChangeRequestHandler struct{ c emailChangeCore }

// Handle withdraws the request; anyone else's is [ErrEmailChangeRequestNotFound].
func (h CancelEmailChangeRequestHandler) Handle(ctx context.Context, cmd CancelEmailChangeRequestCommand) error {
	now := h.c.w.now()
	err := h.c.w.locked(ctx, cmd.TenantID, authority.Actor{}, now, func(ctx context.Context, _ authority.Actor) error {
		return h.c.requests.UpdateByID(ctx, cmd.TenantID, cmd.RequestID, func(r *emailchange.Request) (bool, error) {
			if r.RequesterMembershipID() != cmd.Caller {
				return false, ErrEmailChangeRequestNotFound
			}
			return true, r.Cancel(emailchange.CancelWithdrawn, cmd.Caller, now)
		})
	})
	return translateRequestWrite("cancel_email_change_request", err)
}

// ----- Decide (company) --------------------------------------------------------------

// DecideEmailChangeRequestCommand approves (Approve) or denies (with DecisionReason) a
// request of TenantID, by Actor from inside the company.
type DecideEmailChangeRequestCommand struct {
	TenantID       tenant.ID
	RequestID      emailchange.ID
	Approve        bool
	DecisionReason string
	Actor          authority.Actor
}

// DecideEmailChangeRequestHandler is the company decision.
type DecideEmailChangeRequestHandler struct{ c emailChangeCore }

// Handle decides the request in the order of the permission requests (review ACR-M2):
// the request exists in the company; its requester deciding their own is
// [emailchange.ErrSelfDecision]; a caller who may not decide it at all (a staff request,
// a requester they do not manage) is answered [ErrEmailChangeRequestNotFound], whatever
// its state; only then is a decided request [emailchange.ErrNotPending]. The change runs
// through the credential guard, which decides again under the lock.
func (h DecideEmailChangeRequestHandler) Handle(ctx context.Context, cmd DecideEmailChangeRequestCommand) error {
	c := h.c
	req, err := c.requests.GetByID(ctx, cmd.TenantID, cmd.RequestID)
	if err != nil {
		return translateRequestWrite("decide_email_change_request", err)
	}
	if cmd.Actor.ActsAsMemberOf(cmd.TenantID) && req.RequesterMembershipID() == cmd.Actor.MembershipID() {
		return emailchange.ErrSelfDecision
	}
	if !c.mayDecide(ctx, cmd.TenantID, req, cmd.Actor) {
		return ErrEmailChangeRequestNotFound
	}
	if req.State() != emailchange.StatePending {
		return translateRequestWrite("decide_email_change_request", emailchange.ErrNotPending)
	}
	if cmd.Approve {
		if err := c.store.precheckMove(ctx, cmd.TenantID, req.PersonID(), req.NewEmail(), staffTenantOf(cmd.Actor)); err != nil {
			return translateRequestWrite("decide_email_change_request", err)
		}
	}
	now := c.w.now()
	err = c.guard.RunCredentialChange(ctx, cmd.TenantID, req.RequesterMembershipID(), cmd.Actor,
		func(ctx context.Context, actor authority.Actor, _ *membership.Membership) error {
			by := emailchange.Decider{Membership: actor.MembershipID()}
			return c.apply(ctx, cmd.TenantID, cmd.RequestID, cmd.Approve, cmd.DecisionReason, by, actor.OperatorPersonID(), staffTenantOf(actor), now)
		})
	return translateRequestWrite("decide_email_change_request", err)
}

// ----- Decide (staff) ----------------------------------------------------------------

// DecideAsStaffCommand approves or denies any company's request, by LeadKart staff.
type DecideAsStaffCommand struct {
	RequestID      emailchange.ID
	Approve        bool
	DecisionReason string
	Actor          authority.Actor
}

// StaffDecideEmailChangeRequestHandler is the staff decision, on any pending request.
type StaffDecideEmailChangeRequestHandler struct{ c emailChangeCore }

// Handle decides the request. The person row is locked before the request row, the one
// lock order of every credential change (the company path and the edits take the person
// first too), so a staff and a company action on one person cannot deadlock (review
// ACR-M5); under that lock the staff rule is decided again (re-review OOS-2).
func (h StaffDecideEmailChangeRequestHandler) Handle(ctx context.Context, cmd DecideAsStaffCommand) error {
	c := h.c
	req, err := c.requests.GetByID(ctx, "", cmd.RequestID)
	if err != nil {
		return translateRequestWrite("decide_email_change_request", err)
	}
	if _, err := c.staff.decide(ctx, cmd.Actor, req.PersonID()); err != nil {
		return err
	}
	if cmd.Approve {
		if err := c.store.precheckMove(ctx, req.TenantID(), req.PersonID(), req.NewEmail(), staffTenantOf(cmd.Actor)); err != nil {
			return translateRequestWrite("decide_email_change_request", err)
		}
	}
	now := c.w.now()
	by := emailchange.Decider{Person: cmd.Actor.OperatorPersonID()}
	err = c.staff.run(ctx, cmd.Actor, req.PersonID(), func(ctx context.Context) error {
		return c.apply(ctx, "", cmd.RequestID, cmd.Approve, cmd.DecisionReason, by, cmd.Actor.OperatorPersonID(), staffTenantOf(cmd.Actor), now)
	})
	return translateRequestWrite("decide_email_change_request", err)
}

// ----- Leavers -----------------------------------------------------------------------

// EmailChangeLeavers cancels the pending request of a member being deactivated.
type EmailChangeLeavers struct{ c emailChangeCore }

// NewEmailChangeLeavers builds the leavers over the request store alone (the deactivation
// handler needs no more); the workflow bundle's Leavers is the same type.
func NewEmailChangeLeavers(requests emailchange.Repository) EmailChangeLeavers {
	if requests == nil {
		panic("command: NewEmailChangeLeavers requests required")
	}
	return EmailChangeLeavers{c: emailChangeCore{requests: requests}}
}

// CancelForLeaver cancels the leaver's pending request (requester_left), inside the
// deactivation's transaction. by is the admin who deactivated them (zero: staff).
func (h EmailChangeLeavers) CancelForLeaver(ctx context.Context, tenantID tenant.ID, personID person.ID, by membership.ID, now time.Time) error {
	old, err := h.c.requests.GetPendingForPerson(ctx, tenantID, personID)
	if errors.Is(err, emailchange.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pending email change request: %w", err)
	}
	return h.c.requests.UpdateByID(ctx, tenantID, old.ID(), func(r *emailchange.Request) (bool, error) {
		return true, r.Cancel(emailchange.CancelRequesterLeft, by, now)
	})
}

// ----- Rerouter ----------------------------------------------------------------------

// EmailChangeRerouter moves a pending company request to LeadKart staff when its requester
// comes to hold a rank only staff decide (re-review 2 RR2-M5).
type EmailChangeRerouter struct{ c emailChangeCore }

// NewEmailChangeRerouter builds the rerouter over the request store alone: it only reads and
// moves the pending request, so a handler that makes owners (NewAssignUserRoleHandler) need not
// take the whole workflow. The workflow bundle's Rerouter is the same type.
func NewEmailChangeRerouter(requests emailchange.Repository) EmailChangeRerouter {
	if requests == nil {
		panic("command: NewEmailChangeRerouter requests required")
	}
	return EmailChangeRerouter{c: emailChangeCore{requests: requests}}
}

// RouteToStaff moves the person's pending company request in tenantID to staff, inside the
// rank change's transaction; the request's event tells staff it waits. No pending request, or
// one already staff's, changes nothing.
func (h EmailChangeRerouter) RouteToStaff(ctx context.Context, tenantID tenant.ID, personID person.ID, now time.Time) error {
	pending, err := h.c.requests.GetPendingForPerson(ctx, tenantID, personID)
	if errors.Is(err, emailchange.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pending email change request: %w", err)
	}
	return h.c.requests.UpdateByID(ctx, tenantID, pending.ID(), func(r *emailchange.Request) (bool, error) {
		return r.RouteToStaff(now), nil
	})
}

// ----- Reads decided by authority ------------------------------------------------------

// ListDecidableEmailChangeRequestsQuery is one page of the company's approver queue.
type ListDecidableEmailChangeRequestsQuery struct {
	TenantID tenant.ID
	Actor    authority.Actor
	PageSize int
	Cursor   pagination.Cursor
}

// ListDecidableEmailChangeRequestsResult is the page: only requests the caller may decide.
type ListDecidableEmailChangeRequestsResult struct {
	Page pagination.Page[*emailchange.Request]
}

// ListDecidableEmailChangeRequestsHandler is the company's approver queue.
type ListDecidableEmailChangeRequestsHandler struct{ c emailChangeCore }

// Handle is one page of the company's pending queue, oldest first, kept to the requests
// the caller may decide ([authority.Actor.MayManageCredentials] on the fresh actor, in ONE
// read transaction: one list, one batch of requesters). A caller who may change no
// sign-in in the company reads nothing. A page may hold fewer items than pageSize while
// has_more is true.
func (h ListDecidableEmailChangeRequestsHandler) Handle(ctx context.Context, q ListDecidableEmailChangeRequestsQuery) (ListDecidableEmailChangeRequestsResult, error) {
	page, err := h.list(ctx, q.TenantID, q.Actor, q.PageSize, q.Cursor)
	return ListDecidableEmailChangeRequestsResult{Page: page}, err
}

func (h ListDecidableEmailChangeRequestsHandler) list(ctx context.Context, tenantID tenant.ID, actor authority.Actor, pageSize int, cursor pagination.Cursor) (pagination.Page[*emailchange.Request], error) {
	c := h.c
	out := pagination.Page[*emailchange.Request]{Items: []*emailchange.Request{}}
	if actor.MayManageCredentialsIn(tenantID) != nil {
		return out, nil
	}
	now := c.w.now()
	err := c.w.uow.WithinTx(tenancy.WithID(ctx, tenancy.ID(tenantID.String())), pg.TxScopeTenant, func(ctx context.Context) error {
		fresh, err := c.w.facts.freshActor(ctx, tenantID, actor, now)
		if err != nil {
			return err
		}
		page, err := c.requests.ListPending(ctx, tenantID, emailchange.ApproverCompany, pagination.ClampPageSize(pageSize), cursor)
		if err != nil {
			return fmt.Errorf("list pending: %w", err)
		}
		out.HasMore, out.NextCursor = page.HasMore, page.NextCursor
		ids := make([]membership.ID, 0, len(page.Items))
		for _, r := range page.Items {
			ids = append(ids, r.RequesterMembershipID())
		}
		loaded, err := c.w.facts.memberships.GetByIDs(ctx, tenantID, ids)
		if err != nil {
			return fmt.Errorf("load requesters: %w", err)
		}
		results, err := c.w.facts.projectBatch(ctx, tenantID, loaded, now)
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

// AuthorizeEmailChangeRequestViewCommand asks whether Actor may read request RequestID of
// TenantID on the company surface.
type AuthorizeEmailChangeRequestViewCommand struct {
	TenantID  tenant.ID
	RequestID emailchange.ID
	Actor     authority.Actor
}

// AuthorizeEmailChangeRequestViewHandler decides the single read of the company surface.
type AuthorizeEmailChangeRequestViewHandler struct{ c emailChangeCore }

// Handle returns nil for the request's requester and for a member who may decide it;
// anyone else, and a missing id, get [ErrEmailChangeRequestNotFound] (ADR 0044).
func (h AuthorizeEmailChangeRequestViewHandler) Handle(ctx context.Context, cmd AuthorizeEmailChangeRequestViewCommand) error {
	req, err := h.c.requests.GetByID(ctx, cmd.TenantID, cmd.RequestID)
	if err != nil {
		return translateRequestWrite("authorize_email_change_request_view", err)
	}
	if cmd.Actor.ActsAsMemberOf(cmd.TenantID) && req.RequesterMembershipID() == cmd.Actor.MembershipID() {
		return nil
	}
	if !h.c.mayDecide(ctx, cmd.TenantID, req, cmd.Actor) {
		return ErrEmailChangeRequestNotFound
	}
	return nil
}
