// Package query holds CRM query handlers per TDL canon. Read-side
// only — no state mutation. Mirrors the [command] facade.
//
// Per ADR 0047 boundary discipline: this package may NOT import
// internal/crm/adapters/db, pgx, pgxpool, pgtype, or
// internal/crm/adapters (concrete). Handlers depend on domain
// repository interfaces only.
package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// ErrLeadNotFound surfaces when the lead ID does not exist in the
// caller's tenant scope (RLS-filtered). Mirrors the command-side
// sentinel — HTTP handler maps both to 404.
var ErrLeadNotFound = errors.New("crm query: lead not found")

// LeadView is the flat read model for a single CRM lead. Per STRICT
// CQRS (ADR 0041 + TDL canon) query handlers project the write
// aggregate into this read DTO; the [crmlead.CrmLead] aggregate NEVER
// leaks past the app layer into ports/. The port serializes this View
// into the wire LeadDto (1:1).
type LeadView struct {
	ID             string
	TenantID       string
	Stage          string
	Temperature    string
	ContactName    string
	PhoneE164      string
	City           string
	District       string
	StateCode      string // the GST state code; "" when not recorded
	State          string // its name, from the one list (common/gststate)
	Pincode        string
	BusinessType   string
	MedicineSystem string
	OrderValue     string
	BuyTimeline    string
	HasDrugLicence bool
	HasGst         bool
	GstVerified    bool
	ProductRanges  []string
	DosageForms    []string
	// GSTIN, AddressLine1, AddressLine2, DrugLicenceNumbers and ContactPerson are the customer-profile
	// columns (Ruling 11); "" when not recorded.
	GSTIN, AddressLine1, AddressLine2, DrugLicenceNumbers, ContactPerson string
	Tags                                                                 []string
	CustomFields                                                         map[string]string
	ExtraProfile                                                         map[string]any
	AssigneeMembershipID                                                 string
	AssignedAt                                                           time.Time
	Source                                                               string
	SourcePurchaseID                                                     string
	SourcePlatformLeadID                                                 string
	ConvertedAt                                                          time.Time
	ConvertedByMembershipID                                              string
	LostAt                                                               time.Time
	LostByMembershipID                                                   string
	LostReason                                                           string
	LostReasonCode                                                       string
	// Channel and Campaign say where the lead came from. MergedIntoID is the lead a merged duplicate went
	// into; ConversionUndo is "pending" while Orders is asked, and the failed reason why it last refused.
	Channel, Campaign, MergedIntoID, ConversionUndo, ConversionUndoFailedReason string
	// NextStages is where the stage may be moved by hand (never nil); ConversionUndoUntil the last company
	// day an undo may be asked for (YYYY-MM-DD, "" when none may).
	NextStages            []string
	ConversionUndoUntil   string
	CreatedAt             time.Time
	CreatedByMembershipID string
	// ImportID is the workbook import that created the lead (source imported); "" otherwise.
	ImportID string
	// MissingFields is the lead's gaps at any stage (completeness field codes: crmlead), in order;
	// never nil.
	MissingFields []string

	// LastContactedAt is when the lead was last called, NextFollowUpAt the earliest due time of its pending
	// reminders; the zero time means never / none (the wire carries null).
	LastContactedAt, NextFollowUpAt time.Time

	ProfileUpdatedAt             time.Time
	ProfileUpdatedByMembershipID string
}

// stateName is the name of a lead's state code in the one list; "" when none is recorded.
func stateName(code string) string {
	s, err := gststate.CurrentByCode(code)
	if err != nil {
		return ""
	}
	return s.Name
}

func nextStagesOf(l *crmlead.CrmLead) []string {
	next := []string{}
	for _, s := range l.Stage().Next() {
		next = append(next, s.String())
	}
	return next
}

func undoUntilOf(l *crmlead.CrmLead) string {
	if d := l.ConversionUndoUntil(); !d.IsZero() {
		return d.Format(time.DateOnly)
	}
	return ""
}

// projectLead maps the write aggregate to the flat read View. This is
// the single source of truth for lead read projection — the port maps
// LeadView → LeadDto trivially (1:1).
func projectLead(l *crmlead.CrmLead) LeadView {
	p := l.Profile()
	// extra_profile as a generic map keeps the wire shape forward-
	// compatible: the JSONB column can grow new keys without forcing a
	// wire-DTO field bump.
	extra := map[string]any{}
	if p.Extra.PanNumber != "" {
		extra["pan_number"] = p.Extra.PanNumber
	}
	if p.Extra.HasPan {
		extra["has_pan"] = true
	}
	if p.Extra.Email != "" {
		extra["email"] = p.Extra.Email
	}
	if p.Extra.Notes != "" {
		extra["notes"] = p.Extra.Notes
	}
	return LeadView{
		ID:                         l.ID().String(),
		TenantID:                   l.TenantID().String(),
		Stage:                      l.Stage().String(),
		Temperature:                l.Temperature().String(),
		ContactName:                p.ContactName,
		PhoneE164:                  p.PhoneE164,
		City:                       p.City,
		District:                   p.District,
		StateCode:                  p.StateCode,
		State:                      stateName(p.StateCode),
		Pincode:                    p.Pincode,
		BusinessType:               p.BusinessType.String(),
		MedicineSystem:             p.MedicineSystem.String(),
		OrderValue:                 p.OrderValue.String(),
		BuyTimeline:                p.BuyTimeline.String(),
		HasDrugLicence:             p.HasDrugLicence,
		HasGst:                     p.HasGst,
		GstVerified:                p.GstVerified,
		ProductRanges:              p.ProductRanges,
		DosageForms:                p.DosageForms,
		GSTIN:                      p.GSTIN,
		AddressLine1:               p.AddressLine1,
		AddressLine2:               p.AddressLine2,
		DrugLicenceNumbers:         p.DrugLicenceNumbers,
		ContactPerson:              p.ContactPerson,
		Tags:                       p.Tags,
		CustomFields:               p.CustomFields,
		ExtraProfile:               extra,
		AssigneeMembershipID:       l.AssigneeMembershipID(),
		AssignedAt:                 l.AssignedAt(),
		Source:                     l.Source().String(),
		SourcePurchaseID:           l.SourcePurchaseID(),
		SourcePlatformLeadID:       l.SourcePlatformLeadID(),
		ConvertedAt:                l.ConvertedAt(),
		ConvertedByMembershipID:    l.ConvertedByMembershipID(),
		LostAt:                     l.LostAt(),
		LostByMembershipID:         l.LostByMembershipID(),
		LostReason:                 l.LostReason(),
		LostReasonCode:             l.LostReasonCode().String(),
		Channel:                    p.Channel,
		Campaign:                   p.Campaign,
		MergedIntoID:               l.MergedInto().String(),
		ConversionUndo:             conversionUndoOf(l),
		ConversionUndoFailedReason: l.ConversionUndoFailedReason(),
		NextStages:                 nextStagesOf(l),
		ConversionUndoUntil:        undoUntilOf(l),
		CreatedAt:                  l.CreatedAt(),
		CreatedByMembershipID:      l.CreatedByMembershipID(),
		ImportID:                   l.ImportID(),
		MissingFields:              completeness.Fields(l.MissingFields()),

		ProfileUpdatedAt:             l.ProfileUpdatedAt(),
		ProfileUpdatedByMembershipID: l.ProfileUpdatedByMembershipID(),
	}
}

// ----- GetLead --------------------------------------------------------------

// GetLeadQuery selects a single lead by ID under the supplied tenant
// scope. TenantID is the explicit tenant scope per ADR 0062 (TDL canon).
type GetLeadQuery struct {
	TenantID tenancy.ID
	LeadID   crmlead.ID
}

// GetLeadHandler runs the single-lead read.
type GetLeadHandler struct {
	leads LeadLoader
}

// NewGetLeadHandler wires the handler.
func NewGetLeadHandler(leads LeadLoader) GetLeadHandler {
	if leads == nil {
		panic("query: NewGetLeadHandler leads read model required")
	}
	return GetLeadHandler{leads: leads}
}

// Handle returns the lead View or [ErrLeadNotFound].
func (h GetLeadHandler) Handle(ctx context.Context, q GetLeadQuery) (LeadView, error) {
	if q.TenantID.IsZero() {
		return LeadView{}, errors.New("crm get_lead: tenant id required")
	}
	if q.LeadID.IsZero() {
		return LeadView{}, errors.New("crm get_lead: lead id required")
	}
	l, err := h.leads.GetListed(ctx, q.TenantID, q.LeadID)
	if err != nil {
		if errors.Is(err, crmlead.ErrNotFound) {
			return LeadView{}, ErrLeadNotFound
		}
		return LeadView{}, fmt.Errorf("crm get_lead: %w", err)
	}
	return projectListed(l), nil
}

// ----- ListLeads ------------------------------------------------------------

// TeamReader answers who reports to a member (a `team` filter names the subtree under one): the same read
// of Identity's reporting tree a lead scope uses.
type TeamReader interface {
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// ListLeadsQuery carries the cursor-pagination, sort and filter inputs per ADR 0038 + BRD §6.3.
//
// TenantID is the explicit tenant scope per ADR 0062 (TDL canon). Scope is the caller's lead scope
// (ADR 0075, resolved by the port); Owners is the `owner` / `team` filter, which the handler narrows by
// the scope: an owner outside it, or the pool for a caller who cannot see it, is an empty page. Left, when
// non-nil, is the handover queue (the members who have left and whose leads the caller may see).
type ListLeadsQuery struct {
	TenantID tenancy.ID
	Cursor   pagination.Cursor
	PageSize int
	Sort     listquery.Sort
	Filter   crmlead.ListFilter
	Scope    leadscope.Scope
	Owners   listquery.OwnerQuery
	Left     []string
	// Days are the civil dates, resolved on the company's business day.
	Days LeadDays
}

// ListLeadsHandler runs the cursor-paginated list query.
type ListLeadsHandler struct {
	leads    LeadPager
	team     TeamReader
	business BusinessDayReader
	now      func() time.Time
}

// NewListLeadsHandler wires the handler. team may be nil only when no list asks for a `team` filter.
func NewListLeadsHandler(leads LeadPager, team TeamReader, business BusinessDayReader, now func() time.Time) ListLeadsHandler {
	if leads == nil || business == nil || now == nil {
		panic("query: NewListLeadsHandler leads read model, business day and clock required")
	}
	return ListLeadsHandler{leads: leads, team: team, business: business, now: now}
}

// Handle returns the sorted, paginated lead list.
func (h ListLeadsHandler) Handle(ctx context.Context, q ListLeadsQuery) (pagination.Page[LeadView], error) {
	filter, empty, err := h.filterOf(ctx, q)
	if err != nil {
		return pagination.Page[LeadView]{}, err
	}
	if empty {
		return pagination.Page[LeadView]{Items: []LeadView{}}, nil
	}
	page, err := h.leads.ListSorted(ctx, q.TenantID, filter, q.Sort, q.Cursor, pagination.ClampPageSize(q.PageSize))
	if err != nil {
		return pagination.Page[LeadView]{}, fmt.Errorf("crm list_leads: %w", err)
	}
	views := make([]LeadView, 0, len(page.Items))
	for _, l := range page.Items {
		views = append(views, projectListed(l))
	}
	return pagination.Page[LeadView]{Items: views, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}

// Count counts what the list would show over all its pages, reading at most limit of them.
func (h ListLeadsHandler) Count(ctx context.Context, q ListLeadsQuery, limit int) (int, error) {
	filter, empty, err := h.filterOf(ctx, q)
	if err != nil || empty {
		return 0, err
	}
	n, err := h.leads.CountCapped(ctx, q.TenantID, filter, limit)
	if err != nil {
		return 0, fmt.Errorf("crm list_leads: count: %w", err)
	}
	return n, nil
}

// CompanyOffsetMinutes is the company's clock, for the export's dates.
func (h ListLeadsHandler) CompanyOffsetMinutes(ctx context.Context, tenantID tenancy.ID) (int, error) {
	return h.business.OffsetMinutes(ctx, tenantID)
}

// filterOf is the query as the store reads it; empty says it can hold nothing. The owner filter is the
// union of `owner` and the `team` subtree, narrowed by the scope (Scope.Narrow); nothing asked is the
// scope's own leads, plus the unassigned pool for a scope that sees it.
func (h ListLeadsHandler) filterOf(ctx context.Context, q ListLeadsQuery) (filter crmlead.ListFilter, empty bool, err error) {
	if q.TenantID.IsZero() {
		return filter, false, errors.New("crm list_leads: tenant id required")
	}
	requested := slices.Clone(q.Owners.Owners)
	if q.Owners.Team != "" {
		if h.team == nil {
			return filter, false, errors.New("crm list_leads: a team filter needs a team reader")
		}
		nodes, err := h.team.Subtree(ctx, tenancy.ID(q.TenantID), q.Owners.Team)
		if err != nil {
			return filter, false, fmt.Errorf("crm list_leads: team: %w", err)
		}
		for _, n := range nodes {
			requested = append(requested, n.ID)
		}
	}
	if q.Owners.Team != "" && len(requested) == 0 && !q.Owners.Unassigned {
		return filter, true, nil // a team of nobody asks for nobody: an empty page, never the whole scope
	}
	members, pool, restricted := q.Scope.Narrow(requested, q.Owners.Unassigned)
	if len(requested) == 0 && !q.Owners.Unassigned {
		pool = restricted && q.Scope.SeesUnassigned()
	}
	filter = q.Filter
	if q.Days.any() {
		offset, err := h.business.OffsetMinutes(ctx, q.TenantID)
		if err != nil {
			return filter, false, fmt.Errorf("crm list_leads: business day: %w", err)
		}
		q.Days.apply(&filter, offset, h.now())
	}
	filter.Owner = crmlead.OwnerFilter{Restricted: restricted, Members: members, Pool: pool}
	if q.Left != nil {
		filter.Owner = filter.Owner.Intersect(crmlead.OwnerFilter{Restricted: true, Members: q.Left})
	}
	if filter.Owner.Restricted && len(filter.Owner.Members) == 0 && !filter.Owner.Pool {
		return filter, true, nil
	}
	return filter, false, nil
}

// projectListed is [projectLead] plus the two projections the list sorts by.
func projectListed(l crmlead.Listed) LeadView {
	v := projectLead(l.Lead)
	v.LastContactedAt, v.NextFollowUpAt = l.LastContactedAt, l.NextFollowUpAt
	return v
}

// LeadDays are the date inputs of the lead list, civil dates read on the company's business day: the
// date ranges (inclusive), the not-contacted-since date, and the follow-up bucket
// ([FollowUpOverdue], [FollowUpToday], [FollowUpWeek], [FollowUpNone]; "" = off).
type LeadDays struct {
	Created, Converted, LastContacted listquery.DateRange
	NotContactedSince                 *time.Time
	FollowUp                          string
}

// The follow-up buckets of the leads list.
const (
	FollowUpOverdue = "overdue"
	FollowUpToday   = "today"
	FollowUpWeek    = "week"
	FollowUpNone    = "none"
)

// FollowUpBuckets is the offered `follow_up` values.
func FollowUpBuckets() []string {
	return []string{FollowUpOverdue, FollowUpToday, FollowUpWeek, FollowUpNone}
}

func (d LeadDays) any() bool {
	r := func(x listquery.DateRange) bool { return x.From != nil || x.To != nil }
	return r(d.Created) || r(d.Converted) || r(d.LastContacted) || d.NotContactedSince != nil || d.FollowUp != ""
}

// apply turns the civil dates into the filter's instants on the business day at offset (the days
// [from, to] are inclusive, so the range ends at the start of the day after to).
func (d LeadDays) apply(f *crmlead.ListFilter, offset int, now time.Time) {
	span := func(r listquery.DateRange) crmlead.TimeRange {
		var out crmlead.TimeRange
		if r.From != nil {
			v := expiry.DayStart(*r.From, offset)
			out.From = &v
		}
		if r.To != nil {
			v := expiry.DayStart(r.To.AddDate(0, 0, 1), offset)
			out.To = &v
		}
		return out
	}
	f.Created, f.Converted, f.LastContacted = span(d.Created), span(d.Converted), span(d.LastContacted)
	if d.NotContactedSince != nil {
		v := expiry.DayStart(*d.NotContactedSince, offset)
		f.NotContactedSince = &v
	}
	today := expiry.DayStart(expiry.BusinessDay(now, offset), offset)
	tomorrow, nextWeek := today.AddDate(0, 0, 1), today.AddDate(0, 0, 7)
	switch d.FollowUp {
	case FollowUpOverdue:
		f.FollowUp = crmlead.TimeRange{To: &today}
	case FollowUpToday:
		f.FollowUp = crmlead.TimeRange{From: &today, To: &tomorrow}
	case FollowUpWeek:
		f.FollowUp = crmlead.TimeRange{From: &today, To: &nextWeek}
	case FollowUpNone:
		f.NoFollowUp = true
	}
}

func conversionUndoOf(l *crmlead.CrmLead) string {
	if l.ConversionUndoRequestedAt().IsZero() {
		return ""
	}
	return "pending"
}
