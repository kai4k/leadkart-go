package query

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// SourcePurchased is the lead source of a marketplace purchase.
const SourcePurchased = "purchased"

// leadFacts is what the return reports know of each lead.
type leadFacts struct {
	offset    int
	converted map[string]bool
	// holder is who holds the lead now.
	holder map[string]string
	// revenue is what the lead has been invoiced less what was credited back, up to today.
	revenue map[string]int64
}

func (r Reads) leadFacts(ctx context.Context, tenantID tenancy.ID, p reportperiod.Period) ([]activity.Fact, leadFacts, error) {
	offset, today, err := r.clock(ctx, tenantID)
	if err != nil {
		return nil, leadFacts{}, err
	}
	// to today: what a period's leads went on to do counts too
	to := today
	if p.To.After(to) {
		to = p.To
	}
	facts, err := r.window(ctx, tenantID, offset, p.From, to)
	if err != nil {
		return nil, leadFacts{}, err
	}
	out := leadFacts{offset: offset, converted: map[string]bool{}, holder: map[string]string{}, revenue: map[string]int64{}}
	latest := map[string]time.Time{}
	for _, f := range facts {
		switch f.Kind {
		case activity.KindConverted:
			out.converted[f.RefID] = true
		case activity.KindAssigned:
			if !f.At.Before(latest[f.PartyID]) {
				latest[f.PartyID], out.holder[f.PartyID] = f.At, f.MemberID
			}
		case activity.KindInvoice:
			out.revenue[f.PartyID] += f.Amount
		case activity.KindCreditNote:
			out.revenue[f.PartyID] -= f.Amount
		}
	}
	return facts, out, nil
}

// in reports whether the fact is in the period.
func (l leadFacts) in(f activity.Fact, p reportperiod.Period) bool {
	d := expiry.BusinessDay(f.At, l.offset)
	return !d.Before(p.From) && !d.After(p.To)
}

// visible reports whether the scope shows the lead, narrowed to one member when named. A purchase
// with no lead yet is shown only to the whole company.
func (l leadFacts) visible(scope leadscope.Scope, member, lead string) bool {
	holder := l.holder[lead]
	if member != "" {
		return holder == member && scope.Allows(member)
	}
	return scope.Unrestricted() || (holder != "" && scope.Allows(holder))
}

// ROIFigures are what a group of leads cost and brought in.
type ROIFigures struct {
	Leads        int64
	Converted    int64
	RevenuePaise int64
	SpendPaise   int64
}

func (r *ROIFigures) count(l leadFacts, lead string) {
	r.Leads++
	if l.converted[lead] {
		r.Converted++
	}
	r.RevenuePaise += l.revenue[lead]
}

// LeadSourceRow is one lead source.
type LeadSourceRow struct {
	Source string
	ROIFigures
}

// GetLeadSourceROIQuery asks what the leads registered in the period brought, per source.
type GetLeadSourceROIQuery struct {
	TenantID tenancy.ID
	Scope    leadscope.Scope
	Member   string
	Period   reportperiod.Period
}

// GetLeadSourceROIHandler reads the report.
type GetLeadSourceROIHandler struct{ r Reads }

// NewGetLeadSourceROIHandler wires the handler.
func NewGetLeadSourceROIHandler(r Reads) GetLeadSourceROIHandler {
	return GetLeadSourceROIHandler{r: r.check()}
}

// Handle reads.
func (h GetLeadSourceROIHandler) Handle(ctx context.Context, q GetLeadSourceROIQuery) ([]LeadSourceRow, error) {
	facts, l, err := h.r.leadFacts(ctx, q.TenantID, q.Period)
	if err != nil {
		return nil, err
	}
	rows := map[string]*LeadSourceRow{}
	row := func(source string) *LeadSourceRow {
		if rows[source] == nil {
			rows[source] = &LeadSourceRow{Source: source}
		}
		return rows[source]
	}
	attached := map[string]string{}
	for _, f := range facts {
		if f.Kind == activity.KindPurchaseAttached {
			attached[f.RefID] = f.PartyID
		}
	}
	for _, f := range facts {
		if !l.in(f, q.Period) {
			continue
		}
		switch f.Kind {
		case activity.KindRegistered:
			if l.visible(q.Scope, q.Member, f.RefID) {
				row(f.Detail).count(l, f.RefID)
			}
		case activity.KindLeadPurchased:
			if l.visible(q.Scope, q.Member, attached[f.RefID]) {
				row(SourcePurchased).SpendPaise += f.Amount
			}
		}
	}
	out := make([]LeadSourceRow, 0, len(rows))
	for _, v := range rows {
		out = append(out, *v)
	}
	slices.SortFunc(out, func(a, b LeadSourceRow) int { return strings.Compare(a.Source, b.Source) })
	return out, nil
}

// MarketplaceRow is the purchases of one month and tier.
type MarketplaceRow struct {
	Month time.Time
	Tier  string
	ROIFigures
}

// GetMarketplaceROIQuery asks what the leads bought in the period brought. Leads counts purchases.
type GetMarketplaceROIQuery struct {
	TenantID tenancy.ID
	Scope    leadscope.Scope
	Tier     string
	Period   reportperiod.Period
}

// GetMarketplaceROIHandler reads the report.
type GetMarketplaceROIHandler struct{ r Reads }

// NewGetMarketplaceROIHandler wires the handler.
func NewGetMarketplaceROIHandler(r Reads) GetMarketplaceROIHandler {
	return GetMarketplaceROIHandler{r: r.check()}
}

// Handle reads.
func (h GetMarketplaceROIHandler) Handle(ctx context.Context, q GetMarketplaceROIQuery) ([]MarketplaceRow, error) {
	facts, l, err := h.r.leadFacts(ctx, q.TenantID, q.Period)
	if err != nil {
		return nil, err
	}
	attached := map[string]string{}
	for _, f := range facts {
		if f.Kind == activity.KindPurchaseAttached {
			attached[f.RefID] = f.PartyID
		}
	}
	type key struct {
		month time.Time
		tier  string
	}
	rows := map[key]*MarketplaceRow{}
	for _, f := range facts {
		if f.Kind != activity.KindLeadPurchased || !l.in(f, q.Period) || (q.Tier != "" && f.Detail != q.Tier) {
			continue
		}
		lead := attached[f.RefID]
		if !l.visible(q.Scope, "", lead) {
			continue
		}
		k := key{monthOf(expiry.BusinessDay(f.At, l.offset)), f.Detail}
		if rows[k] == nil {
			rows[k] = &MarketplaceRow{Month: k.month, Tier: k.tier}
		}
		rows[k].count(l, lead)
		rows[k].SpendPaise += f.Amount
	}
	out := make([]MarketplaceRow, 0, len(rows))
	for _, v := range rows {
		out = append(out, *v)
	}
	slices.SortFunc(out, func(a, b MarketplaceRow) int {
		return cmp.Or(a.Month.Compare(b.Month), strings.Compare(a.Tier, b.Tier))
	})
	return out, nil
}
