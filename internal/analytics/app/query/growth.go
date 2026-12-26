package query

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// lapseDays is how long after a purchase a customer who has not bought again has lapsed.
const lapseDays = 90

// The growth metrics. Wire-stable.
const (
	GrowthSales              = "sales_paise"
	GrowthCredited           = "credited_paise"
	GrowthCollected          = "collected_paise"
	GrowthRefunded           = "refunded_paise"
	GrowthCustomersNew       = "customers_new"
	GrowthCustomersActive    = "customers_active"
	GrowthCustomersLapsed    = "customers_lapsed"
	GrowthLeadsNew           = "leads_new"
	GrowthLeadsConverted     = "leads_converted"
	GrowthConversionBps      = "conversion_bps"
	GrowthPurchasedLeads     = "purchased_leads"
	GrowthPurchasedConverted = "purchased_converted"
	GrowthTeamSize           = "team_size"
)

// GrowthMetrics is every growth metric; each month, total and change carries all of them.
var GrowthMetrics = []string{
	GrowthSales, GrowthCredited, GrowthCollected, GrowthRefunded, GrowthCustomersNew, GrowthCustomersActive,
	GrowthCustomersLapsed, GrowthLeadsNew, GrowthLeadsConverted, GrowthConversionBps, GrowthPurchasedLeads,
	GrowthPurchasedConverted, GrowthTeamSize,
}

// GetGrowthQuery asks for the company's months. Months and Compare are first days of months.
type GetGrowthQuery struct {
	TenantID tenancy.ID
	Months   []time.Time
	Compare  []time.Time
}

// GrowthRow is one month.
type GrowthRow struct {
	Month time.Time
	// Through is the last day counted when the row counts less than the whole month, else zero.
	Through time.Time
	Metrics map[string]int64
	// active is the parties invoiced in the month.
	active map[string]bool
}

// Compared names the two spans a change is between.
type Compared struct {
	Current, Against reportperiod.Period
	// MonthToDate says the current month has not ended, so both spans stop at the same day.
	MonthToDate bool
}

// Growth is the months, their totals and the last month against the one before and a year before,
// in basis points; a change against nothing is nil. A month still running is set against the same days
// of the other, never against the whole of it.
type Growth struct {
	Basis                 string
	Rows, Compare         []GrowthRow
	Totals, CompareTotals map[string]int64
	// Period and ComparePeriod are the days the totals count; zero when no month asked for has begun.
	Period, ComparePeriod    reportperiod.Period
	MoMBps, YoYBps           map[string]*int64
	MoMCompared, YoYCompared Compared
	// FinancialYears are those with anything to show, oldest first, up to today's.
	FinancialYears []string
}

// GetGrowthHandler reads the dashboard.
type GetGrowthHandler struct{ r Reads }

// NewGetGrowthHandler wires the handler.
func NewGetGrowthHandler(r Reads) GetGrowthHandler { return GetGrowthHandler{r: r.check()} }

// Handle reads.
func (h GetGrowthHandler) Handle(ctx context.Context, q GetGrowthQuery) (Growth, error) {
	basis, err := h.r.basis(ctx, q.TenantID)
	if err != nil {
		return Growth{}, err
	}
	offset, today, err := h.r.clock(ctx, q.TenantID)
	if err != nil {
		return Growth{}, err
	}
	people, err := h.r.People.Members(ctx, q.TenantID, nil, true)
	if err != nil {
		return Growth{}, fmt.Errorf("analytics growth: members: %w", err)
	}
	years, err := h.financialYears(ctx, q.TenantID, offset, today)
	if err != nil {
		return Growth{}, err
	}
	now := monthOf(today)
	begun := slices.MinFunc([]time.Time{q.Months[len(q.Months)-1], now}, time.Time.Compare)
	need := slices.Concat(q.Months, q.Compare, []time.Time{begun.AddDate(0, -1, 0), begun.AddDate(-1, 0, 0)})
	from := slices.MinFunc(need, time.Time.Compare).AddDate(0, 0, -lapseDays)
	facts, err := h.r.window(ctx, q.TenantID, offset, from, slices.MaxFunc([]time.Time{today, from}, time.Time.Compare))
	if err != nil {
		return Growth{}, err
	}
	folds := map[time.Time]growthFold{}
	// rows counts each month as things stood on asOf
	rows := func(months []time.Time, asOf time.Time) []GrowthRow {
		out := make([]GrowthRow, len(months))
		for i, m := range months {
			g, ok := folds[asOf]
			if !ok {
				g = newGrowthFold(facts, basis, offset, from, asOf)
				folds[asOf] = g
			}
			out[i] = GrowthRow{Month: m, Metrics: g.month(m), active: g.active[m]}
			if m.Equal(monthOf(asOf)) && asOf.Before(endOfMonth(m)) {
				out[i].Through = asOf
			}
			for _, p := range people {
				if memberAt(expiry.BusinessDay(p.JoinedAt, offset), p.LeftAt, offset, m, asOf) {
					out[i].Metrics[GrowthTeamSize]++
				}
			}
		}
		return out
	}
	// a month not begun has no figures, so neither it nor the month set against it is reported
	began := 0
	for began < len(q.Months) && !q.Months[began].After(now) {
		began++
	}
	out := Growth{Basis: basis, FinancialYears: years, Rows: rows(q.Months[:began], today)}
	out.Totals = totals(out.Rows)
	if began > 0 {
		out.Period = span(q.Months[0], q.Months[began-1], today)
	}
	if len(q.Compare) > 0 {
		// the compare months stop where the same day of theirs falls
		asOf := today
		if current := monthsPeriod(q.Months); current.To.After(today) {
			asOf = likeForLike(current, monthsPeriod(q.Compare), today).To
		}
		out.Compare = rows(q.Compare[:began], asOf)
		out.CompareTotals = totals(out.Compare)
		if began > 0 {
			out.ComparePeriod = span(q.Compare[0], q.Compare[began-1], asOf)
		}
	}
	// the change is of the last month that has begun, never of an empty future one
	against := func(back int) (map[string]*int64, Compared) {
		cut := today
		if begun.Equal(now) {
			month := []time.Time{begun}
			cut = likeForLike(monthsPeriod(month), monthsPeriod([]time.Time{begun.AddDate(0, -back, 0)}), today).To
		}
		was := rows([]time.Time{begun.AddDate(0, -back, 0)}, cut)[0]
		is := rows([]time.Time{begun}, today)[0]
		return Change(is.Metrics, was.Metrics), Compared{
			Current: span(begun, begun, today), Against: span(was.Month, was.Month, cut), MonthToDate: begun.Equal(now),
		}
	}
	out.MoMBps, out.MoMCompared = against(1)
	out.YoYBps, out.YoYCompared = against(12)
	return out, nil
}

// financialYears are those from the oldest fact's to today's.
func (h GetGrowthHandler) financialYears(ctx context.Context, tenantID tenancy.ID, offset int, today time.Time) ([]string, error) {
	first, err := h.r.Facts.GetEarliestAt(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("analytics growth: earliest: %w", err)
	}
	day := today
	if !first.IsZero() && expiry.BusinessDay(first, offset).Before(today) {
		day = expiry.BusinessDay(first, offset)
	}
	var out []string
	for !day.After(today) {
		_, end, label := reportperiod.FinancialYearOf(day)
		out = append(out, label)
		day = end.AddDate(0, 0, 1)
	}
	return out, nil
}

func endOfMonth(month time.Time) time.Time { return month.AddDate(0, 1, -1) }

// monthsPeriod is every day of the months, which run in order.
func monthsPeriod(months []time.Time) reportperiod.Period {
	return reportperiod.Period{From: months[0], To: endOfMonth(months[len(months)-1])}
}

// span is the days from the first month's start to the last month's end, stopped at asOf.
func span(first, last, asOf time.Time) reportperiod.Period {
	to := endOfMonth(last)
	if asOf.Before(to) {
		to = asOf
	}
	return reportperiod.Period{From: first, To: to}
}

// sameDay is today's day in the month back months earlier: that month's end when it is shorter, or
// when today ends its own month.
func sameDay(today time.Time, back int) time.Time {
	first := monthOf(today).AddDate(0, -back, 0)
	if end := endOfMonth(first); today.AddDate(0, 0, 1).Day() == 1 || today.Day() >= end.Day() {
		return end
	}
	return first.AddDate(0, 0, today.Day()-1)
}

// Change is each metric of now against was in basis points; against nothing it is nil.
func Change(now, was map[string]int64) map[string]*int64 {
	out := make(map[string]*int64, len(now))
	for k, v := range now {
		out[k] = nil
		if base := was[k]; base != 0 {
			bps := (v - base) * 10_000 / max(base, -base)
			out[k] = &bps
		}
	}
	return out
}

// memberAt reports whether the member belonged to the company at the month's end, or today for the
// month that has not ended. A future month has no team yet.
func memberAt(joined, leftAt time.Time, offset int, month, today time.Time) bool {
	if month.After(today) {
		return false
	}
	end := month.AddDate(0, 1, -1)
	if end.After(today) {
		end = today
	}
	return !joined.After(end) && (leftAt.IsZero() || expiry.BusinessDay(leftAt, offset).After(end))
}

type growthFold struct {
	months map[time.Time]map[string]int64
	// active is the parties invoiced in each month.
	active map[time.Time]map[string]bool
}

func monthOf(day time.Time) time.Time {
	return time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func (g growthFold) add(day time.Time, metric string, v int64) {
	m := monthOf(day)
	if g.months[m] == nil {
		g.months[m] = map[string]int64{}
	}
	g.months[m][metric] += v
}

// newGrowthFold counts the facts up to and including asOf; a correction made later still applies.
func newGrowthFold(facts []activity.Fact, basis string, offset int, from, asOf time.Time) growthFold {
	g := growthFold{months: map[time.Time]map[string]int64{}, active: map[time.Time]map[string]bool{}}
	day := func(f activity.Fact) time.Time { return expiry.BusinessDay(f.At, offset) }
	for _, d := range activity.TallyCompany(facts, offset, from, asOf.AddDate(0, 0, 1), asOf) {
		g.add(d.Day, GrowthSales, SalesPaise(basis, d.Counts))
		g.add(d.Day, GrowthCredited, d.Counts.CreditedPaise)
		g.add(d.Day, GrowthCollected, d.Counts.CollectionsPaise)
		g.add(d.Day, GrowthCustomersNew, d.Counts.NewCustomers)
	}
	converted := map[string]bool{}
	attached := map[string]string{}
	invoiced := map[string][]time.Time{}
	upTo := slices.DeleteFunc(slices.Clone(facts), func(f activity.Fact) bool { return day(f).After(asOf) })
	for _, f := range upTo {
		switch f.Kind {
		case activity.KindConverted:
			converted[f.RefID] = true
		case activity.KindPurchaseAttached:
			attached[f.RefID] = f.PartyID
		case activity.KindInvoice:
			if f.PartyID != "" {
				invoiced[f.PartyID] = append(invoiced[f.PartyID], day(f))
			}
		}
	}
	for _, f := range upTo {
		switch f.Kind {
		case activity.KindAdvanceRefunded:
			g.add(day(f), GrowthRefunded, f.Amount)
		case activity.KindAdvanceRefundReversed:
			g.add(day(f), GrowthRefunded, -f.Amount)
		case activity.KindRegistered:
			g.add(day(f), GrowthLeadsNew, 1)
			if converted[f.RefID] {
				g.add(day(f), GrowthLeadsConverted, 1)
			}
		case activity.KindLeadPurchased:
			g.add(day(f), GrowthPurchasedLeads, 1)
			if converted[attached[f.RefID]] {
				g.add(day(f), GrowthPurchasedConverted, 1)
			}
		}
	}
	g.addInvoiced(invoiced, asOf)
	return g
}

// addInvoiced counts who bought in each month and who lapsed in it.
func (g growthFold) addInvoiced(invoiced map[string][]time.Time, today time.Time) {
	for party, days := range invoiced {
		slices.SortFunc(days, time.Time.Compare)
		for i, d := range days {
			m := monthOf(d)
			if g.active[m] == nil {
				g.active[m] = map[string]bool{}
			}
			g.active[m][party] = true
			lapsed := d.AddDate(0, 0, lapseDays)
			if !lapsed.After(today) && (i == len(days)-1 || days[i+1].After(lapsed)) {
				g.add(lapsed, GrowthCustomersLapsed, 1)
			}
		}
	}
}

// month is the month's metrics, every one present.
func (g growthFold) month(m time.Time) map[string]int64 {
	out := map[string]int64{}
	for _, k := range GrowthMetrics {
		out[k] = g.months[m][k]
	}
	out[GrowthCustomersActive] = int64(len(g.active[m]))
	out[GrowthConversionBps] = rateBps(out[GrowthLeadsConverted], out[GrowthLeadsNew])
	return out
}

// totals adds the months up; a customer active in two counts once, and the team is the last month's.
func totals(rows []GrowthRow) map[string]int64 {
	out, active := map[string]int64{}, map[string]bool{}
	for _, k := range GrowthMetrics {
		out[k] = 0
	}
	for _, r := range rows {
		for k, v := range r.Metrics {
			out[k] += v
		}
		for party := range r.active {
			active[party] = true
		}
	}
	out[GrowthCustomersActive] = int64(len(active))
	out[GrowthConversionBps] = rateBps(out[GrowthLeadsConverted], out[GrowthLeadsNew])
	// a month not begun has no team
	out[GrowthTeamSize] = 0
	for _, r := range rows {
		if n := r.Metrics[GrowthTeamSize]; n > 0 {
			out[GrowthTeamSize] = n
		}
	}
	return out
}

func rateBps(part, whole int64) int64 {
	if whole == 0 {
		return 0
	}
	return part * 10_000 / whole
}
