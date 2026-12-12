// home_approvals.go — the bridge that gives the Home summary the
// caller's own approver queue (review RG1-I2): one queue over three approval machines, Identity's
// permission requests, Orders' discount and write-off requests (approvals design 2026-11-29) and
// Identity's sign-in email-change requests (ADR 0078, review ACR-I4, GET
// /email-change-requests?role=approver).
// The approvals widget must count exactly what the two queues list for the caller:
// GET /permission-requests?role=approver (a decider below the Admin tier only the requests of
// members who report to them, ADR 0076 W10; only requests they may deny; never their own) and
// GET /orders/approvals?box=to_decide (the same rule, extended with the rank tier's limit). Those
// rules live in the two modules' handlers, which the Home may not import, so the bridge lives
// here and reads each module's bounded window (review FG-I1): a fixed number of reads however
// long the queues are. count is the sum, count_capped the OR, the rows the oldest across both.
package bridges

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	identitycommand "github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	ordersdecide "github.com/leadkart/leadkart-go/internal/orders/app/decide"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// ordersApprovalWindow is how many of each kind's oldest pending requests the Home reads: the
// same window as Identity's queue (100), beyond which the count is a floor.
const ordersApprovalWindow = 100

// HomeApprovals binds each Home request to its caller's approver queue.
type HomeApprovals struct {
	Queue        identitycommand.OldestDecidablePermissionRequestsHandler
	Orders       ordersquery.OldestDecidableApprovalsHandler
	EmailChanges identitycommand.ListDecidableEmailChangeRequestsHandler
	Names        homequery.IdentityReader
}

// For satisfies [homeports.ApprovalsFor]: the caller's authority, read from the verified token the
// request carries (the same actor the approver queue routes build).
func (a HomeApprovals) For(r *http.Request) homequery.ApprovalQueue {
	return approverQueue{
		queue: a.Queue, orders: a.Orders, emailChanges: a.EmailChanges, names: a.Names,
		// the caller as Orders' decide rule reads it: the orders port's one reading of the token
		actor: authn.AuthorityFrom(r.Context()), caller: ordersports.CallerOf(r),
	}
}

var _ homeports.ApprovalsFor = HomeApprovals{}.For

// approverQueue is one caller's queue.
type approverQueue struct {
	queue        identitycommand.OldestDecidablePermissionRequestsHandler
	orders       ordersquery.OldestDecidableApprovalsHandler
	emailChanges identitycommand.ListDecidableEmailChangeRequestsHandler
	names        homequery.IdentityReader
	actor        authority.Actor
	caller       ordersdecide.Caller
}

func (q approverQueue) decidesPermissions() bool {
	return q.actor.Valid() && q.actor.MayDecideAny(q.actor.TenantID())
}

// decidesEmailChanges is the email-change queue's own pre-check on the token (ADR 0078): the
// Administrator tier holding identity.users.update, acting as a member of the company.
func (q approverQueue) decidesEmailChanges() bool {
	return q.actor.Valid() && q.actor.MayManageCredentialsIn(q.actor.TenantID()) == nil
}

func (q approverQueue) decidesOrders() bool {
	c := q.caller
	return c.MembershipID != "" && !c.Impersonating && c.Rank != nil &&
		(c.Permitted(approval.KindDiscount) || c.Permitted(approval.KindWriteOff))
}

// Decides satisfies [homequery.ApprovalQueue]: any queue's own pre-check on the token.
func (q approverQueue) Decides() bool {
	return q.decidesPermissions() || q.decidesOrders() || q.decidesEmailChanges()
}

// emailChangeApprovals is the caller's email-change queue as Home rows: one window of the
// company's pending requests (the GET /email-change-requests?role=approver rule), its count a
// floor when more wait.
func (q approverQueue) emailChangeApprovals(ctx context.Context, tenantID tenancy.ID) (homefacts.KindApprovals, []homefacts.PendingRequest, []string, error) {
	res, err := q.emailChanges.Handle(ctx, identitycommand.ListDecidableEmailChangeRequestsQuery{
		TenantID: tenant.ID(tenantID), Actor: q.actor, PageSize: ordersApprovalWindow,
	})
	if err != nil {
		return homefacts.KindApprovals{}, nil, nil, fmt.Errorf("home approvals: email changes: %w", err)
	}
	var rows []homefacts.PendingRequest
	var requesters []string
	for _, r := range res.Page.Items {
		rows = append(rows, homefacts.PendingRequest{ID: r.ID().String(), Kind: homefacts.ApprovalKindEmailChange, CreatedAt: r.CreatedAt()})
		requesters = append(requesters, r.RequesterMembershipID().String())
	}
	k := homefacts.KindApprovals{Count: int64(len(rows)), Capped: res.Page.HasMore}
	if len(rows) > 0 {
		k.Oldest = rows[0]
	}
	return k, rows, requesters, nil
}

// approvalsDraft gathers the queues' answers before the rows are cut and named.
type approvalsDraft struct {
	out    homefacts.Approvals
	oldest []homefacts.PendingRequest
	ids    []string
	// requesterOf is each Identity request's requester, named once the rows are cut.
	requesterOf map[string]string
}

func (d *approvalsDraft) kind(name string, k homefacts.KindApprovals) {
	if d.out.ByKind == nil {
		d.out.ByKind = map[string]homefacts.KindApprovals{}
	}
	d.out.ByKind[name] = k
}

// identityRow adds an Identity request's row, its requester named later.
func (d *approvalsDraft) identityRow(r homefacts.PendingRequest, requester string) {
	d.ids = append(d.ids, requester)
	d.requesterOf[r.ID] = requester
	d.oldest = append(d.oldest, r)
}

func (q approverQueue) addPermissions(ctx context.Context, tenantID tenancy.ID, rows int, d *approvalsDraft) error {
	res, err := q.queue.Handle(ctx, identitycommand.OldestDecidablePermissionRequestsQuery{
		TenantID: tenant.ID(tenantID), Rows: rows, Actor: q.actor,
	})
	if err != nil {
		return fmt.Errorf("home approvals: queue: %w", err)
	}
	d.out.Count, d.out.CountCapped = res.Count, res.Capped
	for _, r := range res.Oldest {
		d.identityRow(homefacts.PendingRequest{ID: r.ID().String(), CreatedAt: r.CreatedAt()}, r.RequesterMembershipID().String())
	}
	if res.Count > 0 && len(d.oldest) > 0 {
		d.kind("", homefacts.KindApprovals{Count: res.Count, Capped: res.Capped, Oldest: d.oldest[0]})
	}
	return nil
}

func (q approverQueue) addOrders(ctx context.Context, tenantID tenancy.ID, rows int, d *approvalsDraft) error {
	res, err := q.orders.Handle(ctx, ordersquery.OldestDecidableQuery{
		TenantID: tenant.ID(tenantID), Caller: q.caller, Window: ordersApprovalWindow, Rows: rows,
	})
	if err != nil {
		return fmt.Errorf("home approvals: orders queue: %w", err)
	}
	d.out.Count += res.Count
	d.out.CountCapped = d.out.CountCapped || res.Capped
	for _, v := range res.Oldest { // oldest first across both kinds, at most rows
		d.oldest = append(d.oldest, ordersPending(v))
	}
	for _, c := range res.PerKind { // each kind's count and its own oldest, for "Today"
		p := ordersPending(c.Oldest)
		d.kind(p.Kind, homefacts.KindApprovals{Count: c.Count, Capped: c.Capped, Oldest: p})
	}
	return nil
}

func (q approverQueue) addEmailChanges(ctx context.Context, tenantID tenancy.ID, rows int, d *approvalsDraft) error {
	k, emailRows, requesters, err := q.emailChangeApprovals(ctx, tenantID)
	if err != nil || k.Count == 0 {
		return err
	}
	d.out.Count += k.Count
	d.out.CountCapped = d.out.CountCapped || k.Capped
	for i, r := range emailRows[:min(len(emailRows), rows)] { // oldest first: only these can be shown
		d.identityRow(r, requesters[i])
	}
	d.kind(homefacts.ApprovalKindEmailChange, k)
	return nil
}

// nameRequesters names the Identity requests' requesters among the rows left, in one call.
func (q approverQueue) nameRequesters(ctx context.Context, tenantID tenancy.ID, d *approvalsDraft) error {
	if len(d.ids) == 0 {
		return nil
	}
	names, err := q.names.MemberNames(ctx, tenantID, d.ids)
	if err != nil {
		return fmt.Errorf("home approvals: requester names: %w", err)
	}
	for i := range d.oldest {
		if m, ok := d.requesterOf[d.oldest[i].ID]; ok {
			d.oldest[i].RequesterName = names[m].Name
		}
	}
	for _, kind := range []string{"", homefacts.ApprovalKindEmailChange} {
		if k, ok := d.out.ByKind[kind]; ok {
			k.Oldest.RequesterName = names[d.requesterOf[k.Oldest.ID]].Name
			d.out.ByKind[kind] = k
		}
	}
	return nil
}

// Decidable satisfies [homequery.ApprovalQueue]: one bounded read of each queue; the
// longest-waiting rows across them are named in one call.
func (q approverQueue) Decidable(ctx context.Context, tenantID tenancy.ID, rows int) (homefacts.Approvals, error) {
	d := approvalsDraft{requesterOf: map[string]string{}}
	for _, add := range []struct {
		decides bool
		add     func(context.Context, tenancy.ID, int, *approvalsDraft) error
	}{
		{q.decidesPermissions(), q.addPermissions},
		{q.decidesOrders(), q.addOrders},
		{q.decidesEmailChanges(), q.addEmailChanges},
	} {
		if !add.decides {
			continue
		}
		if err := add.add(ctx, tenantID, rows, &d); err != nil {
			return homefacts.Approvals{}, err
		}
	}
	slices.SortStableFunc(d.oldest, func(a, b homefacts.PendingRequest) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if len(d.oldest) > rows {
		d.oldest = d.oldest[:rows]
	}
	if err := q.nameRequesters(ctx, tenantID, &d); err != nil {
		return homefacts.Approvals{}, err
	}
	d.out.Oldest = d.oldest
	return d.out, nil
}

// ordersPending is one Orders request as a Home row: a discount override (its discount against the
// requester's limit) or a write-off (its amount), with the document number.
func ordersPending(v ordersquery.ApprovalView) homefacts.PendingRequest {
	p := homefacts.PendingRequest{ID: v.ID, RequesterName: v.RequesterName, CreatedAt: v.CreatedAt, Ref: v.Ref}
	if v.Kind == string(approval.KindDiscount) {
		p.Kind = homefacts.ApprovalKindDiscountOverride
		p.DetailBps, p.LimitBps = v.RequestedValue, v.LimitAtRequest
		return p
	}
	p.Kind = homefacts.ApprovalKindWriteOff
	p.AmountPaise = v.RequestedValue
	return p
}
