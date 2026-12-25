package query

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/analytics/domain/activity"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// lapseDays is how long after a purchase a customer who has not bought again has lapsed.
const lapseDays = 90

// The growth metrics. Wire-stable.
const (
	GrowthSales              = "sales_paise"
	GrowthCredited           = "credited_paise"
	GrowthNet                = "net_paise"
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

// GetGrowthQuery asks for the company's months. Months and Compare are first days of months.
type GetGrowthQuery struct {
	TenantID tenancy.ID
	Months   []time.Time
	Compare  []time.Time
}

// GrowthRow is one month.
type GrowthRow struct {
	Month   time.Time
	Metrics map[string]int64
}

// Growth is the months, their totals and the last month against the one before and a year before,
// in basis points; a change against nothing is nil.
type Growth struct {
	Basis                 string
	Rows, Compare         []GrowthRow
	Totals, CompareTotals map[string]int64
	MoMBps, YoYBps        map[string]*int64
}

// GetGrowthHandler reads the dashboard.
type GetGrowthHandler struct{ r Reads }

// NewGetGrowthHandler wires the handler.
func NewGetGrowthHandler(r Reads) GetGrowthHandler { return GetGrowthHandler{r: r.check()} }

// Handle reads.
func (h GetGrowthHandler) Handle(ctx context.Context, q GetGrowthQuery) (Growth, error) {
	// policy-reads: targets.basis
	basis, err := h.r.Basis(ctx, q.TenantID)
	if err != nil {
		return Growth{}, fmt.Errorf("analytics growth: basis: %w", err)
	}
	offset, today, err := h.r.clock(ctx, q.TenantID)
	if err != nil {
		return Growth{}, err
	}
	people, err := h.r.People.Members(ctx, q.TenantID, nil, true)
	if err != nil {
		return Growth{}, fmt.Errorf("analytics growth: members: %w", err)
	}
	last := q.Months[len(q.Months)-1]
	begun := last
	if now := monthOf(today); begun.After(now) {
		begun = now
	}
	need := slices.Concat(q.Months, q.Compare, []time.Time{begun.AddDate(0, -1, 0), begun.AddDate(-1, 0, 0)})
	from := slices.MinFunc(need, time.Time.Compare).AddDate(0, 0, -lapseDays)
	to := today
	if from.After(to) {
		to = from
	}
	facts, err := h.r.window(ctx, q.TenantID, offset, from, to)
	if err != nil {
		return Growth{}, err
	}
	g := newGrowthFold(facts, basis, offset, from, today)
	rows := func(months []time.Time) []GrowthRow {
		out := make([]GrowthRow, len(months))
		for i, m := range months {
			out[i] = GrowthRow{Month: m, Metrics: g.month(m)}
			for _, p := range people {
				if memberAt(expiry.BusinessDay(p.JoinedAt, offset), p.LeftAt, offset, m, today) {
					out[i].Metrics[GrowthTeamSize]++
				}
			}
		}
		return out
	}
	out := Growth{Basis: basis, Rows: rows(q.Months), Compare: rows(q.Compare)}
	out.Totals = g.totals(out.Rows)
	if len(q.Compare) > 0 {
		out.CompareTotals = g.totals(out.Compare)
	}
	// the change is of the last month that has begun, never of an empty future one
	at := rows([]time.Time{begun, begun.AddDate(0, -1, 0), begun.AddDate(-1, 0, 0)})
	out.MoMBps, out.YoYBps = change(at[0].Metrics, at[1].Metrics), change(at[0].Metrics, at[2].Metrics)
	return out, nil
}

func change(now, was map[string]int64) map[string]*int64 {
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

func newGrowthFold(facts []activity.Fact, basis string, offset int, from, today time.Time) growthFold {
	g := growthFold{months: map[time.Time]map[string]int64{}, active: map[time.Time]map[string]bool{}}
	day := func(f activity.Fact) time.Time { return expiry.BusinessDay(f.At, offset) }
	for _, d := range activity.TallyCompany(facts, offset, from, today.AddDate(0, 0, 1), today) {
		sales := d.Counts.InvoicedPaise
		net := NetInvoicedPaise(d.Counts)
		if basis == commercepolicy.TargetsBooked {
			sales, net = d.Counts.OrdersPaise, d.Counts.OrdersPaise
		}
		g.add(d.Day, GrowthSales, sales)
		g.add(d.Day, GrowthCredited, d.Counts.CreditedPaise)
		g.add(d.Day, GrowthNet, net)
		g.add(d.Day, GrowthCollected, d.Counts.CollectionsPaise)
		g.add(d.Day, GrowthCustomersNew, d.Counts.NewCustomers)
	}
	converted := map[string]bool{}
	attached := map[string]string{}
	invoiced := map[string][]time.Time{}
	for _, f := range facts {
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
	for _, f := range facts {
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
	g.addInvoiced(invoiced, today)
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
	for _, k := range []string{
		GrowthSales, GrowthCredited, GrowthNet, GrowthCollected, GrowthRefunded, GrowthCustomersNew, GrowthCustomersLapsed,
		GrowthLeadsNew, GrowthLeadsConverted, GrowthPurchasedLeads, GrowthPurchasedConverted, GrowthTeamSize,
	} {
		out[k] = g.months[m][k]
	}
	out[GrowthCustomersActive] = int64(len(g.active[m]))
	out[GrowthConversionBps] = rateBps(out[GrowthLeadsConverted], out[GrowthLeadsNew])
	return out
}

// totals adds the months up; a customer active in two counts once, and the team is the last month's.
func (g growthFold) totals(rows []GrowthRow) map[string]int64 {
	out, active := map[string]int64{}, map[string]bool{}
	for _, r := range rows {
		for k, v := range r.Metrics {
			out[k] += v
		}
		for party := range g.active[r.Month] {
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
