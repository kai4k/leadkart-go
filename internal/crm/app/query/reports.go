package query

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
)

// ReportLead is what the lead reports read of one lead; a moment that never happened is zero.
type ReportLead struct {
	AssigneeID, Source, Stage, Temperature, LostReason, LostBy string
	ConvertedFrom                                              string // the stage it was converted from here
	Created, LastContacted, Contacted, Interested              time.Time
	Negotiation, Converted, Lost                               time.Time
}

// ReportLeadFilter narrows the leads a report reads; merged leads are never among them. Assignees is
// the caller's lead scope, nil for the whole company; a blank filter and a zero time do not narrow.
type ReportLeadFilter struct {
	TenantID                              tenancy.ID
	Assignees, Reps                       []string
	Source, StateCode, Stage, Temperature string
	OpenOnly                              bool
	CreatedFrom, CreatedBefore            time.Time
	LostFrom, LostBefore                  time.Time
}

// CallFilter narrows the calls a report reads. Loggers is the caller's lead scope, nil for the
// whole company.
type CallFilter struct {
	TenantID      tenancy.ID
	From, Before  time.Time
	Loggers, Reps []string
	Outcomes      []string
	OffsetMinutes int
}

// CallSlot is the calls of one weekday (1 Monday) and hour with one outcome.
type CallSlot struct {
	Weekday, Hour int
	Outcome       string
	Calls         int64
}

// CompanyCall is one call of the company's call list.
type CompanyCall struct {
	ID, LeadID, LeadName, Outcome, Notes, LoggedBy, LoggedByName string
	LoggedAt                                                     time.Time
}

// ReportReader reads what the CRM reports are made of.
type ReportReader interface {
	ReportLeads(ctx context.Context, f ReportLeadFilter) ([]ReportLead, error)
	CallSlots(ctx context.Context, f CallFilter) ([]CallSlot, error)
	CompanyCalls(ctx context.Context, q ListCallsQuery) (pagination.Page[CompanyCall], error)
}

// Reports answers the CRM reports.
type Reports struct {
	reader   ReportReader
	members  MemberNameReader
	business BusinessDayReader
}

// NewReports wires the reports.
func NewReports(reader ReportReader, members MemberNameReader, business BusinessDayReader) Reports {
	if reader == nil || members == nil || business == nil {
		panic("query: NewReports reader, member names and business day required")
	}
	return Reports{reader: reader, members: members, business: business}
}

// civilDay numbers the company's civil date holding t.
func civilDay(t time.Time, offsetMinutes int) int64 {
	return (t.Unix() + int64(offsetMinutes)*60) / 86400
}

// median of days, the two middle ones of an even count averaged and rounded; ok is false for none.
func median(days []int64) (int64, bool) {
	if len(days) == 0 {
		return 0, false
	}
	slices.Sort(days)
	mid := len(days) / 2
	if len(days)%2 == 1 {
		return days[mid], true
	}
	return (days[mid-1] + days[mid] + 1) / 2, true
}

func (h Reports) names(ctx context.Context, tid tenancy.ID, ids []string) (map[string]string, error) {
	ids = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(ids))), func(id string) bool { return id == "" })
	names, err := h.members.MemberNames(ctx, tid, ids)
	if err != nil {
		return nil, fmt.Errorf("member names: %w", err)
	}
	return names, nil
}

// FunnelQuery asks for the funnel of the leads created in the period.
type FunnelQuery struct {
	Period reportperiod.Period
	Filter ReportLeadFilter
}

// FunnelRow is one stage of the funnel. ToNextBps and MedianDays are nil where there is no next
// stage or nothing to measure.
type FunnelRow struct {
	Stage            string
	Reached          int64
	ToNextBps        *int64
	MedianDaysToNext *int64
	LostHere         int64
}

// funnelStages are the stages in order; a stage's place is its rank.
var funnelStages = []string{"new", "contacted", "interested", "negotiation", "converted"}

// reachedAt are the moments a lead reached each stage.
func (l ReportLead) reachedAt() [5]time.Time {
	return [5]time.Time{l.Created, l.Contacted, l.Interested, l.Negotiation, l.Converted}
}

// Funnel answers the stages the period's new leads reached.
func (h Reports) Funnel(ctx context.Context, q FunnelQuery) ([]FunnelRow, error) {
	offset, err := h.business.OffsetMinutes(ctx, q.Filter.TenantID)
	if err != nil {
		return nil, fmt.Errorf("funnel: %w", err)
	}
	q.Filter.CreatedFrom, q.Filter.CreatedBefore = q.Period.Instants(offset)
	leads, err := h.reader.ReportLeads(ctx, q.Filter)
	if err != nil {
		return nil, fmt.Errorf("funnel: %w", err)
	}
	return funnel(leads, offset), nil
}

func funnel(leads []ReportLead, offset int) []FunnelRow {
	rows := make([]FunnelRow, len(funnelStages))
	for i, s := range funnelStages {
		rows[i].Stage = s
	}
	days := make([][]int64, len(funnelStages))
	for _, l := range leads {
		// a customer a workbook brought (converted, but from no stage here) was never a lead to work
		if l.Source == "imported" && !l.Converted.IsZero() && l.ConvertedFrom == "" {
			continue
		}
		at := l.reachedAt()
		// a lead moved before the moments were recorded still shows where it stands
		rank := max(slices.Index(funnelStages, l.Stage), 0)
		for i := 1; i < len(at); i++ {
			if !at[i].IsZero() {
				rank = max(rank, i)
			}
		}
		for i := range rank + 1 {
			rows[i].Reached++
			if i < rank && !at[i].IsZero() && !at[i+1].IsZero() { //nolint:gosec // rank indexes at, so i+1 does too
				days[i] = append(days[i], civilDay(at[i+1], offset)-civilDay(at[i], offset)) //nolint:gosec // as above
			}
		}
		if l.Stage == "lost" {
			rows[rank].LostHere++
		}
	}
	for i := range rows[:len(rows)-1] {
		if rows[i].Reached > 0 {
			bps := rows[i+1].Reached * 10_000 / rows[i].Reached
			rows[i].ToNextBps = &bps
		}
		if m, ok := median(days[i]); ok {
			rows[i].MedianDaysToNext = &m
		}
	}
	return rows
}

// LostReasonsQuery asks for the leads lost in the period, by reason, or by the Group "rep" or "source".
type LostReasonsQuery struct {
	Period reportperiod.Period
	Filter ReportLeadFilter
	Group  string
}

// LostReasonRow is one reason, rep or source; only the fields of the asked grouping are set.
type LostReasonRow struct {
	Reason, RepID, Rep, Source string
	Leads, ShareBps            int64
	MedianDaysToLose           *int64
}

// LostReasons answers why the period's lost leads were lost.
func (h Reports) LostReasons(ctx context.Context, q LostReasonsQuery) ([]LostReasonRow, error) {
	offset, err := h.business.OffsetMinutes(ctx, q.Filter.TenantID)
	if err != nil {
		return nil, fmt.Errorf("lost reasons: %w", err)
	}
	q.Filter.LostFrom, q.Filter.LostBefore = q.Period.Instants(offset)
	leads, err := h.reader.ReportLeads(ctx, q.Filter)
	if err != nil {
		return nil, fmt.Errorf("lost reasons: %w", err)
	}
	var out []LostReasonRow
	var days [][]int64
	at := map[string]int{}
	total := int64(0)
	for _, l := range leads {
		if l.Stage != "lost" {
			continue
		}
		key, row := l.LostReason, LostReasonRow{Reason: l.LostReason}
		switch q.Group {
		case "rep":
			key, row = l.LostBy, LostReasonRow{RepID: l.LostBy}
		case "source":
			key, row = l.Source, LostReasonRow{Source: l.Source}
		}
		i, seen := at[key]
		if !seen {
			i = len(out)
			at[key] = i
			out, days = append(out, row), append(days, nil)
		}
		out[i].Leads++
		total++
		days[i] = append(days[i], civilDay(l.Lost, offset)-civilDay(l.Created, offset))
	}
	var reps []string
	for i := range out {
		out[i].ShareBps = out[i].Leads * 10_000 / total
		if m, ok := median(days[i]); ok {
			out[i].MedianDaysToLose = &m
		}
		reps = append(reps, out[i].RepID)
	}
	if q.Group == "rep" {
		names, err := h.names(ctx, q.Filter.TenantID, reps)
		if err != nil {
			return nil, fmt.Errorf("lost reasons: %w", err)
		}
		for i := range out {
			out[i].Rep = names[out[i].RepID]
		}
	}
	slices.SortFunc(out, func(a, b LostReasonRow) int {
		return cmp.Or(cmp.Compare(b.Leads, a.Leads), cmp.Compare(a.Reason, b.Reason))
	})
	return out, nil
}

// AgeingBuckets are the age bands of an open lead, youngest first.
var AgeingBuckets = []string{"0-7 days", "8-30 days", "31-90 days", "Over 90 days"}

// LeadAgeingQuery asks for the open leads created by the end of AsOf, aged today from their creation,
// or from their last contact when ByLastContact. Group is "", "rep" or "stage".
type LeadAgeingQuery struct {
	AsOf          time.Time
	Now           time.Time
	ByLastContact bool
	Filter        ReportLeadFilter
	Group         string
}

// LeadAgeingRow is one age band, rep or stage; only the fields of the asked grouping are set.
type LeadAgeingRow struct {
	Bucket, RepID, Rep, Stage string
	Open, Hot, NeverCalled    int64
}

// LeadAgeing answers how old the open leads are.
func (h Reports) LeadAgeing(ctx context.Context, q LeadAgeingQuery) ([]LeadAgeingRow, error) {
	offset, err := h.business.OffsetMinutes(ctx, q.Filter.TenantID)
	if err != nil {
		return nil, fmt.Errorf("lead ageing: %w", err)
	}
	q.Filter.OpenOnly = true
	_, q.Filter.CreatedBefore = reportperiod.Period{From: q.AsOf, To: q.AsOf}.Instants(offset)
	leads, err := h.reader.ReportLeads(ctx, q.Filter)
	if err != nil {
		return nil, fmt.Errorf("lead ageing: %w", err)
	}
	var out []LeadAgeingRow
	if q.Group == "" {
		for _, b := range AgeingBuckets {
			out = append(out, LeadAgeingRow{Bucket: b})
		}
	}
	at := map[string]int{}
	for _, l := range leads {
		var i int
		if q.Group == "" {
			since := l.Created
			if q.ByLastContact && !l.LastContacted.IsZero() {
				since = l.LastContacted
			}
			i = ageBand(civilDay(q.Now, offset) - civilDay(since, offset))
		} else {
			key, row := l.AssigneeID, LeadAgeingRow{RepID: l.AssigneeID}
			if q.Group == "stage" {
				key, row = l.Stage, LeadAgeingRow{Stage: l.Stage}
			}
			var seen bool
			if i, seen = at[key]; !seen {
				i = len(out)
				at[key] = i
				out = append(out, row)
			}
		}
		out[i].Open++
		if l.Temperature == "hot" {
			out[i].Hot++
		}
		if l.LastContacted.IsZero() {
			out[i].NeverCalled++
		}
	}
	if q.Group == "rep" {
		var reps []string
		for _, r := range out {
			reps = append(reps, r.RepID)
		}
		names, err := h.names(ctx, q.Filter.TenantID, reps)
		if err != nil {
			return nil, fmt.Errorf("lead ageing: %w", err)
		}
		for i := range out {
			out[i].Rep = names[out[i].RepID]
		}
	}
	return out, nil
}

func ageBand(days int64) int {
	switch {
	case days <= 7:
		return 0
	case days <= 30:
		return 1
	case days <= 90:
		return 2
	}
	return 3
}

// CallsByHourQuery asks for the period's calls by weekday and hour.
type CallsByHourQuery struct {
	Period reportperiod.Period
	Filter CallFilter
}

// CallHourRow is one weekday (1 Monday) and hour of the company's clock.
type CallHourRow struct {
	Weekday, Hour                  int
	Calls, Connected, ConnectedBps int64
}

// CallsByHour answers when calls were made and how often they connected.
func (h Reports) CallsByHour(ctx context.Context, q CallsByHourQuery) ([]CallHourRow, error) {
	offset, err := h.business.OffsetMinutes(ctx, q.Filter.TenantID)
	if err != nil {
		return nil, fmt.Errorf("calls by hour: %w", err)
	}
	q.Filter.From, q.Filter.Before = q.Period.Instants(offset)
	q.Filter.OffsetMinutes = offset
	slots, err := h.reader.CallSlots(ctx, q.Filter)
	if err != nil {
		return nil, fmt.Errorf("calls by hour: %w", err)
	}
	return callHours(slots), nil
}

// callHours folds the outcomes of each slot; slots come ordered by weekday and hour.
func callHours(slots []CallSlot) []CallHourRow {
	var out []CallHourRow
	for _, s := range slots {
		if n := len(out); n == 0 || out[n-1].Weekday != s.Weekday || out[n-1].Hour != s.Hour {
			out = append(out, CallHourRow{Weekday: s.Weekday, Hour: s.Hour})
		}
		row := &out[len(out)-1]
		row.Calls += s.Calls
		if calllog.Outcome(s.Outcome).Connected() {
			row.Connected += s.Calls
		}
		row.ConnectedBps = row.Connected * 10_000 / row.Calls
	}
	return out
}

// ListCallsQuery asks for one page of the company's calls made on the days From to To. Loggers is
// the caller's lead scope, nil for the whole company.
type ListCallsQuery struct {
	TenantID tenancy.ID
	From, To time.Time
	Loggers  []string
	// LeadScope is the assignees whose leads the caller may read, nil for every lead; a call on
	// another lead is answered without the lead and its note.
	LeadScope       []string
	Outcome, LeadID string
	OldestFirst     bool
	Cursor          pagination.Cursor
	PageSize        int
	// Since and Before are From and To as instants; Calls sets them.
	Since, Before time.Time
}

// Calls answers one page of the company's calls, naming who logged each.
func (h Reports) Calls(ctx context.Context, q ListCallsQuery) (pagination.Page[CompanyCall], error) {
	var none pagination.Page[CompanyCall]
	offset, err := h.business.OffsetMinutes(ctx, q.TenantID)
	if err != nil {
		return none, fmt.Errorf("list calls: %w", err)
	}
	q.Since, q.Before = reportperiod.Period{From: q.From, To: q.To}.Instants(offset)
	page, err := h.reader.CompanyCalls(ctx, q)
	if err != nil {
		return none, fmt.Errorf("list calls: %w", err)
	}
	loggers := make([]string, len(page.Items))
	for i, c := range page.Items {
		loggers[i] = c.LoggedBy
	}
	names, err := h.names(ctx, q.TenantID, loggers)
	if err != nil {
		return none, fmt.Errorf("list calls: %w", err)
	}
	for i := range page.Items {
		page.Items[i].LoggedByName = names[page.Items[i].LoggedBy]
	}
	return page, nil
}
