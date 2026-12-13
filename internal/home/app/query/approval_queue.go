package query

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The approvals widget counts exactly what the approver queues list for the caller: Identity's
// permission requests, Orders' discount and write-off requests (approvals design 2026-11-29) and
// Identity's sign-in email-change requests (ADR 0078). Each module's own rule decides what the caller
// may decide; the Home reads each queue's bounded window (review FG-I1): a fixed number of reads
// however long the queues are. The count is the sum, the capped flag the OR, the rows the oldest
// across the queues.

// approvalWindow is how many of each kind's oldest pending requests the Home reads: the same window
// as Identity's queue (100), beyond which the count is a floor.
const approvalWindow = 100

// Caller is who asks the Home, as the token states it: the port reads it from the request. The
// Decides… flags are the queues' own pre-checks on the token (an impersonation session or a member
// with no deciding authority decides nothing), so the handler asks a queue only when it can answer.
type Caller struct {
	MembershipID string
	// Rank is the token's rank claim (nil = none).
	Rank          *int
	Impersonating bool
	// DecidesPermissions: the caller may decide any permission request in their company.
	DecidesPermissions bool
	// DecidesEmailChanges: the Administrator tier holding identity.users.update, acting as a member.
	DecidesEmailChanges bool
	// MayApproveDiscount and MayApproveWriteOff are the approving permissions of Orders' two kinds.
	MayApproveDiscount, MayApproveWriteOff bool
}

// DecidesOrders is Orders' pre-check: a ranked member, not impersonating, who may approve a kind.
func (c Caller) DecidesOrders() bool {
	return c.MembershipID != "" && !c.Impersonating && c.Rank != nil && (c.MayApproveDiscount || c.MayApproveWriteOff)
}

// PendingRow is one Identity request waiting for a decision.
type PendingRow struct {
	ID                    string
	RequesterMembershipID string
	CreatedAt             time.Time
}

// PermissionRequests is the oldest window of the permission requests the caller may decide.
type PermissionRequests struct {
	// Count of the requests the caller may decide, a floor when Capped.
	Count  int64
	Capped bool
	// Oldest are the longest-waiting rows, oldest first, at most the rows asked.
	Oldest []PendingRow
}

// EmailChangeRequests is one window of the email-change requests the caller may decide.
type EmailChangeRequests struct {
	// Rows are the window's requests, oldest first.
	Rows []PendingRow
	// HasMore: more wait beyond the window.
	HasMore bool
}

// OrderApprovals is the Orders queue the caller may decide, already worded as Home rows.
type OrderApprovals struct {
	Count  int64
	Capped bool
	// Oldest are the longest-waiting rows across both kinds, oldest first, at most the rows asked.
	Oldest []homefacts.PendingRequest
	// PerKind is each kind's count and its own oldest, for "Today".
	PerKind []homefacts.KindApprovals
}

// PermissionRequestLister is Identity's permission-request approver queue for the caller of ctx.
// The request context carries the caller; a context without one reads as a caller who decides nothing.
type PermissionRequestLister interface {
	OldestDecidable(ctx context.Context, tenantID tenancy.ID, rows int) (PermissionRequests, error)
}

// OrderApprovalLister is Orders' approver queue for the caller.
type OrderApprovalLister interface {
	OldestDecidable(ctx context.Context, tenantID tenancy.ID, c Caller, window, rows int) (OrderApprovals, error)
}

// EmailChangeLister is Identity's email-change approver queue for the caller of ctx.
// The request context carries the caller, as for [PermissionRequestLister].
type EmailChangeLister interface {
	Decidable(ctx context.Context, tenantID tenancy.ID, window int) (EmailChangeRequests, error)
}

// MemberNamer names members of the company (Identity answers it; the IdentityReader of the Home is one).
type MemberNamer interface {
	MemberNames(ctx context.Context, tenantID tenancy.ID, membershipIDs []string) (map[string]homefacts.MemberName, error)
}

// ApprovalQueueHandler composes the caller's approver queue over the three queues. The zero
// value decides nothing.
type ApprovalQueueHandler struct {
	permissions  PermissionRequestLister
	orders       OrderApprovalLister
	emailChanges EmailChangeLister
	names        MemberNamer
}

// NewApprovalQueueHandler wires the handler: every queue and the names are required (the zero
// [ApprovalQueueHandler] is the one "nothing wired" form).
func NewApprovalQueueHandler(permissions PermissionRequestLister, orders OrderApprovalLister, emailChanges EmailChangeLister, names MemberNamer) ApprovalQueueHandler {
	if permissions == nil || orders == nil || emailChanges == nil || names == nil {
		panic("query: NewApprovalQueueHandler permissions, orders, email changes and names required")
	}
	return ApprovalQueueHandler{permissions: permissions, orders: orders, emailChanges: emailChanges, names: names}
}

// For binds the queue to one caller: the [ApprovalQueue] of the summary. The zero handler decides nothing.
func (h ApprovalQueueHandler) For(c Caller) ApprovalQueue { return callerQueue{h: h, c: c} }

type callerQueue struct {
	h ApprovalQueueHandler
	c Caller
}

func (q callerQueue) decidesPermissions() bool {
	return q.h.permissions != nil && q.c.DecidesPermissions
}
func (q callerQueue) decidesOrders() bool { return q.h.orders != nil && q.c.DecidesOrders() }
func (q callerQueue) decidesEmailChanges() bool {
	return q.h.emailChanges != nil && q.c.DecidesEmailChanges
}

// Decides satisfies [ApprovalQueue]: any queue's own pre-check on the token.
func (q callerQueue) Decides() bool {
	return q.decidesPermissions() || q.decidesOrders() || q.decidesEmailChanges()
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

func (q callerQueue) addPermissions(ctx context.Context, tenantID tenancy.ID, rows int, d *approvalsDraft) error {
	res, err := q.h.permissions.OldestDecidable(ctx, tenantID, rows)
	if err != nil {
		return fmt.Errorf("home approvals: queue: %w", err)
	}
	d.out.Count, d.out.CountCapped = res.Count, res.Capped
	for _, r := range res.Oldest {
		d.identityRow(homefacts.PendingRequest{ID: r.ID, CreatedAt: r.CreatedAt}, r.RequesterMembershipID)
	}
	if res.Count > 0 && len(d.oldest) > 0 {
		d.kind("", homefacts.KindApprovals{Count: res.Count, Capped: res.Capped, Oldest: d.oldest[0]})
	}
	return nil
}

func (q callerQueue) addOrders(ctx context.Context, tenantID tenancy.ID, rows int, d *approvalsDraft) error {
	res, err := q.h.orders.OldestDecidable(ctx, tenantID, q.c, approvalWindow, rows)
	if err != nil {
		return fmt.Errorf("home approvals: orders queue: %w", err)
	}
	d.out.Count += res.Count
	d.out.CountCapped = d.out.CountCapped || res.Capped
	d.oldest = append(d.oldest, res.Oldest...) // oldest first across both kinds, at most rows
	for _, k := range res.PerKind {
		d.kind(k.Oldest.Kind, k)
	}
	return nil
}

func (q callerQueue) addEmailChanges(ctx context.Context, tenantID tenancy.ID, rows int, d *approvalsDraft) error {
	res, err := q.h.emailChanges.Decidable(ctx, tenantID, approvalWindow)
	if err != nil {
		return fmt.Errorf("home approvals: email changes: %w", err)
	}
	if len(res.Rows) == 0 {
		return nil
	}
	pending := make([]homefacts.PendingRequest, len(res.Rows))
	for i, r := range res.Rows {
		pending[i] = homefacts.PendingRequest{ID: r.ID, Kind: homefacts.ApprovalKindEmailChange, CreatedAt: r.CreatedAt}
	}
	k := homefacts.KindApprovals{Count: int64(len(pending)), Capped: res.HasMore, Oldest: pending[0]}
	d.out.Count += k.Count
	d.out.CountCapped = d.out.CountCapped || k.Capped
	for i, r := range pending[:min(len(pending), rows)] { // oldest first: only these can be shown
		d.identityRow(r, res.Rows[i].RequesterMembershipID)
	}
	d.kind(homefacts.ApprovalKindEmailChange, k)
	return nil
}

// nameRequesters names the Identity requests' requesters among the rows left, in one call.
func (q callerQueue) nameRequesters(ctx context.Context, tenantID tenancy.ID, d *approvalsDraft) error {
	if len(d.ids) == 0 {
		return nil
	}
	names, err := q.h.names.MemberNames(ctx, tenantID, d.ids)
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

// ApprovalQueueQuery asks the caller's approver queue: the longest-waiting Rows requests.
type ApprovalQueueQuery struct {
	TenantID tenancy.ID
	Caller   Caller
	Rows     int
}

// Handle counts the requests the caller may decide and returns the longest-waiting few: one bounded
// read of each queue the caller decides in, the rows across them named in one call.
func (h ApprovalQueueHandler) Handle(ctx context.Context, aq ApprovalQueueQuery) (homefacts.Approvals, error) {
	q, tenantID, rows := callerQueue{h: h, c: aq.Caller}, aq.TenantID, aq.Rows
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

// Decidable satisfies [ApprovalQueue]: the handler's answer for this caller.
func (q callerQueue) Decidable(ctx context.Context, tenantID tenancy.ID, rows int) (homefacts.Approvals, error) {
	return q.h.Handle(ctx, ApprovalQueueQuery{TenantID: tenantID, Caller: q.c, Rows: rows})
}
