package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/approval"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ErrApprovalNotFound is a request that does not exist or that the caller may not see (out of
// scope = not found).
var ErrApprovalNotFound = errors.New("orders query: approval request not found")

// MemberNameReader names members of the company (any status, a leaver's name still resolves), one
// call per page. Bound at the composition root to Identity's directory.
type MemberNameReader interface {
	MemberNames(ctx context.Context, tenantID tenancy.ID, membershipIDs []string) (map[string]string, error)
}

// The approval list's sorts (ADR 0089): the longest-waiting first is the default.
var (
	ApprovalSortOldest = listquery.Sort{Key: "created", Dir: listquery.Asc}
	ApprovalSortNewest = listquery.Sort{Key: "created", Dir: listquery.Desc}
)

// Boxes of the approvals list.
const (
	BoxToDecide = "to_decide"
	BoxMine     = "mine"
)

// ApprovalView is the read model of one request, with the caller's say on it.
type ApprovalView struct {
	Version        int64
	ID             string
	Kind           string
	State          string
	Ref            string // QT-0935 or SO-1042
	QuotationID    string
	RevisionNumber int64
	OrderID        string
	InvoiceID      string
	CustomerLeadID string
	CustomerName   string
	// RequestedValue and LimitAtRequest are bps (discount) or paise (write-off).
	RequestedValue int64
	LimitAtRequest int64
	RequesterID    string
	RequesterName  string
	Reason         string
	DecidedByID    string
	DecidedByName  string
	DecidedAt      *time.Time
	DecisionReason string
	WriteOffID     string
	CreatedAt      time.Time
	// CanDecide is whether the caller may approve or reject it now; CanWithdraw whether they may
	// take it back (the requester, while pending).
	CanDecide   bool
	CanWithdraw bool
}

// ApprovalReads is what every approval read shares: the requests, the decide rule, and the names of
// members and customers. Each read is its own handler over it.
type ApprovalReads struct {
	approvals ApprovalReadModel
	team      TeamReader
	policyRd  PolicyReader
	names     MemberNameReader
	customers customerNames
}

// NewApprovalReads wires the shared readers.
func NewApprovalReads(approvals ApprovalReadModel, team TeamReader, policy PolicyReader, names MemberNameReader, opts ...Option) ApprovalReads {
	if approvals == nil || team == nil || policy == nil || names == nil {
		panic("query: NewApprovalReads approvals, team, policy and names required")
	}
	return ApprovalReads{approvals: approvals, team: team, policyRd: policy, names: names, customers: customerNames{newSettings(opts).customers}}
}

// ListApprovalsHandler serves a box (GET /orders/approvals).
type ListApprovalsHandler struct{ reads ApprovalReads }

// NewListApprovalsHandler wires the handler.
func NewListApprovalsHandler(reads ApprovalReads) ListApprovalsHandler {
	return ListApprovalsHandler{reads: reads}
}

// Handle returns one page of the box.
func (h ListApprovalsHandler) Handle(ctx context.Context, q ListApprovalsQuery) (pagination.Page[ApprovalView], error) {
	return h.reads.list(ctx, q)
}

// GetApprovalHandler serves one request (GET /orders/approvals/{id}).
type GetApprovalHandler struct{ reads ApprovalReads }

// NewGetApprovalHandler wires the handler.
func NewGetApprovalHandler(reads ApprovalReads) GetApprovalHandler {
	return GetApprovalHandler{reads: reads}
}

// Handle returns the request or [ErrApprovalNotFound].
func (h GetApprovalHandler) Handle(ctx context.Context, q GetApprovalQuery) (*ApprovalView, error) {
	return h.reads.get(ctx, q)
}

// OldestDecidableQuery selects the Home window of the caller's decide boxes: Window rows of each
// kind are counted, and Rows of them (the longest-waiting across the kinds) are shown.
type OldestDecidableQuery struct {
	TenantID tenancy.ID
	Caller   approval.Caller
	Window   int
	Rows     int
}

// OldestDecidableApprovalsHandler serves the Home's approvals window.
type OldestDecidableApprovalsHandler struct{ reads ApprovalReads }

// NewOldestDecidableApprovalsHandler wires the handler.
func NewOldestDecidableApprovalsHandler(reads ApprovalReads) OldestDecidableApprovalsHandler {
	return OldestDecidableApprovalsHandler{reads: reads}
}

// Handle returns the window.
func (h OldestDecidableApprovalsHandler) Handle(ctx context.Context, q OldestDecidableQuery) (Decidable, error) {
	return h.reads.oldestDecidable(ctx, q.TenantID, q.Caller, q.Window, q.Rows)
}

// QuotationDiscountQuery selects a revision's discount summary for the caller.
type QuotationDiscountQuery struct {
	TenantID    tenancy.ID
	QuotationID string
	Revision    int64
	Bps         int32
	Caller      approval.Caller
}

// QuotationDiscountHandler serves a quotation revision's discount summary.
type QuotationDiscountHandler struct{ reads ApprovalReads }

// NewQuotationDiscountHandler wires the handler.
func NewQuotationDiscountHandler(reads ApprovalReads) QuotationDiscountHandler {
	return QuotationDiscountHandler{reads: reads}
}

// Handle returns the summary.
func (h QuotationDiscountHandler) Handle(ctx context.Context, q QuotationDiscountQuery) (DiscountView, error) {
	return h.reads.discount(ctx, q.TenantID, q.QuotationID, q.Revision, q.Bps, q.Caller)
}

// ListApprovalsQuery selects one page of a box. Kind is required for to_decide (each kind has its
// own permission and limit) and optional for mine.
type ListApprovalsQuery struct {
	TenantID tenancy.ID
	Caller   approval.Caller
	Box      string
	Kind     approval.Kind
	Cursor   pagination.Cursor
	PageSize int
	// Sort is [ApprovalSortOldest] (the zero value too) or [ApprovalSortNewest].
	Sort listquery.Sort
	// Requesters keeps only the requests these members made; nil = whoever the box shows.
	Requesters []string
	// Created is the asked-on filter in business days.
	Created PlacedDays
}

// List returns one keyset page in the asked order. A to_decide box of a kind the caller may decide
// nothing of is an empty page. The caller's own box needs no walk of the reporting tree: every row
// is their own request.
func (h ApprovalReads) list(ctx context.Context, q ListApprovalsQuery) (pagination.Page[ApprovalView], error) {
	var (
		facts approval.DecisionFacts
		err   error
	)
	if q.Box == BoxToDecide {
		facts, err = h.facts(ctx, q.TenantID, q.Caller, true)
	} else {
		facts, err = h.facts(ctx, q.TenantID, q.Caller, false)
	}
	if err != nil {
		return pagination.Page[ApprovalView]{}, fmt.Errorf("orders list_approvals: %w", err)
	}
	f := approval.ListFilter{Kind: q.Kind, Mine: true, Caller: q.Caller.MembershipID}
	if q.Box == BoxToDecide {
		var ok bool
		if f, ok = facts.DecideBox(q.Kind); !ok {
			return pagination.Page[ApprovalView]{Items: []ApprovalView{}}, nil
		}
	}
	if !narrowRequesters(&f, q.Requesters) {
		return pagination.Page[ApprovalView]{Items: []ApprovalView{}}, nil
	}
	from, to, err := placedRange(ctx, h.policyRd, q.TenantID, q.Created)
	if err != nil {
		return pagination.Page[ApprovalView]{}, fmt.Errorf("orders list_approvals: %w", err)
	}
	sort := q.Sort
	if sort != ApprovalSortNewest {
		sort = ApprovalSortOldest
	}
	f.Ascending = sort == ApprovalSortOldest
	size := pagination.ClampPageSize(q.PageSize)
	f.Limit = size + 1
	f.CursorCreatedAt, f.CursorID = q.Cursor.SortValue, approval.ID(q.Cursor.ID)
	startAtDays(&f, from, to)
	rows, err := h.approvals.ListByFilter(ctx, q.TenantID, f)
	if err != nil {
		return pagination.Page[ApprovalView]{}, fmt.Errorf("orders list_approvals: %w", err)
	}
	rows = endAtDays(rows, f.Ascending, from, to)
	views, err := h.views(ctx, q.TenantID, facts, rows)
	if err != nil {
		return pagination.Page[ApprovalView]{}, fmt.Errorf("orders list_approvals: %w", err)
	}
	return pagination.BuildPage(views, size, pagination.BindTenant(ApprovalsList(q.Box), q.TenantID), func(v ApprovalView) pagination.Cursor {
		return pagination.Cursor{Key: sort.String(), SortValue: v.CreatedAt, ID: v.ID}
	})
}

// narrowRequesters applies the requester filter to the box: the caller's own box holds only their requests, the decide
// box narrows its subtree bound. False = nothing can match.
func narrowRequesters(f *approval.ListFilter, asked []string) bool {
	if len(asked) == 0 {
		return true
	}
	if f.Mine {
		return slices.Contains(asked, f.Caller.String())
	}
	bounded := f.Requesters != nil
	keep := []memberid.ID{}
	for _, raw := range asked {
		if id := memberid.ID(raw); !bounded || slices.Contains(f.Requesters, id) {
			keep = append(keep, id)
		}
	}
	f.Requesters = keep
	return len(keep) > 0
}

// startAtDays moves the keyset to the near end of the asked days, so the index seek starts there.
func startAtDays(f *approval.ListFilter, from, to *time.Time) {
	first := f.CursorID == ""
	switch {
	case f.Ascending && from != nil && (first || f.CursorCreatedAt.Before(*from)):
		f.CursorCreatedAt, f.CursorID = *from, approval.ID(uuid.Nil.String())
	case !f.Ascending && to != nil && (first || !f.CursorCreatedAt.Before(*to)):
		f.CursorCreatedAt, f.CursorID = *to, approval.ID(uuid.Nil.String())
	}
}

// endAtDays cuts the page at the far end of the asked days: the rows are in created order, so every later one is out too.
func endAtDays(rows []*approval.Request, ascending bool, from, to *time.Time) []*approval.Request {
	for i, r := range rows {
		if (ascending && to != nil && !r.CreatedAt().Before(*to)) || (!ascending && from != nil && r.CreatedAt().Before(*from)) {
			return rows[:i]
		}
	}
	return rows
}

// GetApprovalQuery selects one request.
type GetApprovalQuery struct {
	TenantID tenancy.ID
	ID       approval.ID
	Caller   approval.Caller
}

// Get returns the request, or [ErrApprovalNotFound] when it does not exist or the caller may not
// see it (the requester, or a member above them who holds the kind's permission).
func (h ApprovalReads) get(ctx context.Context, q GetApprovalQuery) (*ApprovalView, error) {
	r, err := h.approvals.GetByID(ctx, q.TenantID, q.ID)
	if errors.Is(err, approval.ErrNotFound) {
		return nil, ErrApprovalNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("orders get_approval: %w", err)
	}
	facts, err := h.facts(ctx, q.TenantID, q.Caller, approval.SubtreeNeeded(q.Caller, r))
	if err != nil {
		return nil, fmt.Errorf("orders get_approval: %w", err)
	}
	if !r.MayView(facts.Decider(r)) {
		return nil, ErrApprovalNotFound
	}
	views, err := h.views(ctx, q.TenantID, facts, []*approval.Request{r})
	if err != nil {
		return nil, fmt.Errorf("orders get_approval: %w", err)
	}
	return &views[0], nil
}

// Decidable is the Home's window of the caller's decide boxes, every kind: Count is the number read
// (at most the window of each kind; a floor when Capped), Oldest the longest-waiting rows across the
// kinds, at most the rows asked for.
type Decidable struct {
	Count  int64
	Capped bool
	Oldest []ApprovalView
	// PerKind is each kind's share of Count and its own longest-waiting row (a kind the caller may
	// decide nothing of is absent).
	PerKind map[approval.Kind]KindCount
}

// KindCount is one kind's count in the Home window (exact below the window, a floor at it) and its
// longest-waiting row.
type KindCount struct {
	Count  int64
	Capped bool
	Oldest ApprovalView
}

// OldestDecidable reads the Home window: each kind's box, oldest first, at most window rows each,
// counted; read models are built only for the rows the Home shows (the rows longest-waiting across
// the kinds, and each kind's own oldest), so the member-name and customer reads cover at most
// rows + one per kind, never the whole window (APR-I6).
func (h ApprovalReads) oldestDecidable(ctx context.Context, tid tenancy.ID, c approval.Caller, window, rows int) (Decidable, error) {
	facts, err := h.facts(ctx, tid, c, true)
	if err != nil {
		return Decidable{}, fmt.Errorf("orders oldest_decidable: %w", err)
	}
	var (
		out     Decidable
		all     []*approval.Request
		firstOf = map[approval.Kind]*approval.Request{}
	)
	for _, kind := range []approval.Kind{approval.KindDiscount, approval.KindWriteOff} {
		f, ok := facts.DecideBox(kind)
		if !ok {
			continue
		}
		f.OldestFirst, f.Limit = true, window
		got, err := h.approvals.ListByFilter(ctx, tid, f)
		if err != nil {
			return Decidable{}, fmt.Errorf("orders oldest_decidable: %w", err)
		}
		out.Count += int64(len(got))
		out.Capped = out.Capped || len(got) >= window
		if len(got) > 0 {
			if out.PerKind == nil {
				out.PerKind = map[approval.Kind]KindCount{}
			}
			out.PerKind[kind] = KindCount{Count: int64(len(got)), Capped: len(got) >= window}
			firstOf[kind] = got[0]
		}
		all = append(all, got...)
	}
	slices.SortStableFunc(all, func(a, b *approval.Request) int { return a.CreatedAt().Compare(b.CreatedAt()) })
	shown := all[:min(max(rows, 0), len(all))]
	named := slices.Clone(shown)
	for _, r := range firstOf {
		if !slices.Contains(named, r) {
			named = append(named, r)
		}
	}
	views, err := h.views(ctx, tid, facts, named)
	if err != nil {
		return Decidable{}, fmt.Errorf("orders oldest_decidable: %w", err)
	}
	out.Oldest = views[:len(shown)]
	for kind, r := range firstOf {
		k := out.PerKind[kind]
		k.Oldest = views[slices.Index(named, r)]
		out.PerKind[kind] = k
	}
	return out, nil
}

// views maps requests to read models with ONE member-name read and ONE customer read per page.
func (h ApprovalReads) views(ctx context.Context, tid tenancy.ID, facts approval.DecisionFacts, rows []*approval.Request) ([]ApprovalView, error) {
	out := make([]ApprovalView, 0, len(rows))
	members, leads := []string{}, []string{}
	for _, r := range rows {
		members = append(members, r.Requester().String())
		if r.DecidedBy() != nil {
			members = append(members, r.DecidedBy().String())
		}
		leads = append(leads, r.Subject().CustomerLeadID)
	}
	names := map[string]string{}
	if len(members) > 0 {
		slices.Sort(members)
		var err error
		if names, err = h.names.MemberNames(ctx, tenancy.ID(tid), slices.Compact(members)); err != nil {
			return nil, fmt.Errorf("member names: %w", err)
		}
	}
	contacts, err := h.customers.contacts(ctx, tid, leads)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, approvalView(r, facts, names, contacts))
	}
	return out, nil
}

func approvalView(r *approval.Request, facts approval.DecisionFacts, names map[string]string, contacts map[string]leadcontact.Contact) ApprovalView {
	s := r.Subject()
	v := ApprovalView{
		ID: r.ID().String(), Kind: string(r.Kind()), State: string(r.State()), Ref: s.Ref,
		QuotationID: s.QuotationID, RevisionNumber: s.RevisionNumber, OrderID: s.OrderID, InvoiceID: s.InvoiceID,
		CustomerLeadID: s.CustomerLeadID, CustomerName: contacts[s.CustomerLeadID].Name,
		RequestedValue: r.RequestedValue(), LimitAtRequest: r.LimitAtRequest(),
		RequesterID: r.Requester().String(), RequesterName: names[r.Requester().String()],
		Reason: r.Reason(), DecidedAt: r.DecidedAt(), DecisionReason: r.DecisionReason(),
		WriteOffID: r.WriteOffID(), CreatedAt: r.CreatedAt(), Version: r.Version(),
		CanDecide:   r.CheckDecidable(facts.Decider(r)) == nil,
		CanWithdraw: r.State() == approval.StatePending && r.Requester() == facts.Caller.MembershipID,
	}
	if r.DecidedBy() != nil {
		v.DecidedByID = r.DecidedBy().String()
		v.DecidedByName = names[v.DecidedByID]
	}
	return v
}

// ----- the quotation's discount ----------------------------------------------------

// DiscountView is a quotation revision's discount against the caller's limit, and the approval on it.
type DiscountView struct {
	Bps      int32
	LimitBps int32
	// Approval is the newest request on the revision, nil when none was raised.
	Approval *DiscountApprovalView
}

// DiscountApprovalView is the state of the revision's newest request.
type DiscountApprovalView struct {
	RequestID      string
	State          string
	DecisionReason string
}

// Discount reads the summary for a revision whose largest line discount is bps.
func (h ApprovalReads) discount(ctx context.Context, tid tenancy.ID, quotationID string, revision int64, bps int32, c approval.Caller) (DiscountView, error) {
	p, err := h.policy(ctx, tid)
	if err != nil {
		return DiscountView{}, fmt.Errorf("orders quotation_discount: %w", err)
	}
	// policy-reads: approvals.discount_limit_bps.default approvals.discount_limit_bps.team_lead approvals.discount_limit_bps.manager approvals.discount_limit_bps.senior_manager
	limit := int32(min(p.DiscountLimitBps(c.Rank), 10000)) //nolint:gosec // bounded by the registry
	v := DiscountView{Bps: bps, LimitBps: limit}
	r, err := h.approvals.GetLatestForRevision(ctx, tid, quotationID, revision)
	if err != nil {
		return DiscountView{}, fmt.Errorf("orders quotation_discount: %w", err)
	}
	if r != nil {
		v.Approval = &DiscountApprovalView{RequestID: r.ID().String(), State: string(r.State()), DecisionReason: r.DecisionReason()}
	}
	return v, nil
}

// ----- write-offs of an order --------------------------------------------------------

// WriteOffView is one write-off of an order.
type WriteOffView struct {
	ID                string
	OrderID           string
	InvoiceID         string
	NumberDisplay     string
	AmountPaise       int64
	Reason            string
	ApprovalRequestID string
	IssuedByID        string
	IssuedAt          time.Time
	ReversesID        string
	ReversedByID      string
}

// ListWriteOffsByOrderHandler reads an order's write-offs under the order's lead scope.
type ListWriteOffsByOrderHandler struct {
	orders    OrderLoader
	writeOffs WriteOffLoader
	leads     LeadSource
}

// NewListWriteOffsByOrderHandler wires the handler.
func NewListWriteOffsByOrderHandler(orders OrderLoader, writeOffs WriteOffLoader, leads LeadSource) ListWriteOffsByOrderHandler {
	if orders == nil || writeOffs == nil || leads == nil {
		panic("query: NewListWriteOffsByOrderHandler orders, writeOffs and leads required")
	}
	return ListWriteOffsByOrderHandler{orders: orders, writeOffs: writeOffs, leads: leads}
}

// ListWriteOffsByOrderQuery selects one page of an order's write-offs.
type ListWriteOffsByOrderQuery struct {
	TenantID tenancy.ID
	OrderID  order.ID
	Scope    leadscope.Scope
	Cursor   pagination.Cursor
	PageSize int
}

// Handle returns one keyset page of the write-offs, oldest first, or [ErrOrderNotFound] outside the
// scope.
func (h ListWriteOffsByOrderHandler) Handle(ctx context.Context, q ListWriteOffsByOrderQuery) (pagination.Page[WriteOffView], error) {
	if err := orderVisible(ctx, h.orders, h.leads, q.TenantID, q.OrderID, q.Scope); err != nil {
		return pagination.Page[WriteOffView]{}, err
	}
	size := pagination.ClampPageSize(q.PageSize)
	ws, err := h.writeOffs.ListByOrder(ctx, q.TenantID, q.OrderID.String(), q.Cursor, size+1)
	if err != nil {
		return pagination.Page[WriteOffView]{}, fmt.Errorf("orders list_write_offs: %w", err)
	}
	out := make([]WriteOffView, 0, len(ws))
	for _, w := range ws {
		out = append(out, WriteOffView{
			ID: w.ID().String(), OrderID: w.OrderID(), InvoiceID: w.InvoiceID(),
			NumberDisplay: documentnumber.Format(documentnumber.KindWriteOff, w.NumberSeq()),
			AmountPaise:   w.AmountPaise(), Reason: w.Reason(), ApprovalRequestID: w.ApprovalRequestID(),
			IssuedByID: w.IssuedBy().String(), IssuedAt: w.IssuedAt(),
			ReversesID: w.ReversesID().String(), ReversedByID: w.ReversedByID().String(),
		})
	}
	return pagination.BuildPage(out, size, pagination.BindTenant(pagination.ListOrdersWriteOffs, q.TenantID), func(v WriteOffView) pagination.Cursor {
		return pagination.Cursor{SortValue: v.IssuedAt, ID: v.ID}
	})
}

// policy reads the company's commerce policy from Orders' replica.
func (h ApprovalReads) policy(ctx context.Context, tid tenancy.ID) (commercepolicy.Policy, error) {
	p, err := h.policyRd.ReadPolicy(ctx, tid)
	if err != nil {
		return commercepolicy.Policy{}, fmt.Errorf("read policy: %w", err)
	}
	return p.Policy, nil
}

// facts reads the caller's decide facts: the policy always, and the reporting tree below the caller
// when withTree and the caller is not above everyone (the decide box and the Home window bound their
// pages by it; the caller's own requests need no walk).
func (h ApprovalReads) facts(ctx context.Context, tid tenancy.ID, c approval.Caller, withTree bool) (approval.DecisionFacts, error) {
	p, err := h.policy(ctx, tid)
	if err != nil {
		return approval.DecisionFacts{}, err
	}
	var below []memberid.ID
	if withTree && approval.SubtreeNeededForBox(c) {
		nodes, err := h.team.Subtree(ctx, tenancy.ID(tid), c.MembershipID.String())
		if err != nil {
			return approval.DecisionFacts{}, fmt.Errorf("subtree: %w", err)
		}
		below = approval.Below(c.MembershipID, hierarchy.IDs(nodes))
	}
	return approval.NewDecisionFacts(p, c, below), nil
}

// ApprovalsList is the list a box of the approvals endpoint is to a cursor: the decide box and the caller's own are two lists, so a cursor of one
// does not open the other.
func ApprovalsList(box string) string {
	if box == BoxToDecide {
		return pagination.ListOrdersApprovalsToDecide
	}
	return pagination.ListOrdersApprovalsMine
}
