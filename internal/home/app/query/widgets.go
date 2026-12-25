package query

// The Home's widgets, in the wire shape of web contract A-1 (the read models of this query:
// the answer is composed from facts and sent as it is). A widget the caller may not see is
// a nil pointer, which the wire leaves out (omitzero): never null, never a placeholder. A
// list that has nothing in it is an empty list, never null.
//
// A deliberate exception to "ports own the DTO" (commit 1d98eeaa): these read models carry
// the json tags and ports.SummaryDto embeds them as they are, because a mirror set of port
// types for some forty shapes would only be copied field by field. The contract is pinned
// instead (review RG1-M7): internal/home/ports/dto_contract_test.go requires the JSON keys
// the answer can carry to be exactly the keys api/openapi.yaml's HomeSummary documents, so
// changing a tag here, or a key there, fails a test rather than the web.

// Widgets holds the widgets the caller may see for the kind; a nil one is absent.
type Widgets struct {
	Workday          *Workday          `json:"workday,omitzero"`
	Campus           *Campus           `json:"campus,omitzero"`
	Today            *Today            `json:"today,omitzero"`
	PaymentsAge      *PaymentsAge      `json:"payments_age,omitzero"`
	Approvals        *Approvals        `json:"approvals,omitzero"`
	TopProducts      *TopProducts      `json:"top_products,omitzero"`
	TeamPerformance  *TeamPerformance  `json:"team_performance,omitzero"`
	SalesTarget      *SalesTarget      `json:"sales_target,omitzero"`
	Target           *Target           `json:"target,omitzero"`
	OrdersMonth      *OrdersMonth      `json:"orders_month,omitzero"`
	RecentActivity   *RecentActivity   `json:"recent_activity,omitzero"`
	PackingProgress  *PackingProgress  `json:"packing_progress,omitzero"`
	StockAlerts      *StockAlerts      `json:"stock_alerts,omitzero"`
	OnTheRoad        *OnTheRoad        `json:"on_the_road,omitzero"`
	NextVisit        *NextVisit        `json:"next_visit,omitzero"`
	FollowUps        *FollowUps        `json:"follow_ups,omitzero"`
	MyOrders         *MyOrders         `json:"my_orders,omitzero"`
	Collections      *Collections      `json:"collections,omitzero"`
	InvoicesToRaise  *InvoicesToRaise  `json:"invoices_to_raise,omitzero"`
	PaymentReminders *PaymentReminders `json:"payment_reminders,omitzero"`
	Cheques          *Cheques          `json:"cheques,omitzero"`
	TeamFollowUps    *MemberFigures    `json:"team_follow_ups,omitzero"`
	LeadPool         *LeadPool         `json:"lead_pool,omitzero"`
	HotNotCalled     *HotNotCalled     `json:"hot_not_called,omitzero"`
	LeadLoad         *MemberFigures    `json:"lead_load,omitzero"`
	Pipeline         *Pipeline         `json:"pipeline,omitzero"`
	Leaderboard      *Leaderboard      `json:"leaderboard,omitzero"`
	TeamActivity     *TeamActivity     `json:"team_activity,omitzero"`
}

// Cheques is the cheque register at a glance (accounts, `orders.payments.read`): how many and how much
// is to deposit now, post-dated inside the next 7 days, at the bank, and bounced and still open.
type Cheques struct {
	ToDeposit   ChequeTotal `json:"to_deposit"`
	PostDated7d ChequeTotal `json:"post_dated_7d"`
	InClearing  ChequeTotal `json:"in_clearing"`
	BouncedOpen ChequeTotal `json:"bounced_open"`
}

// ChequeTotal is a count and the paise it adds up to.
type ChequeTotal struct {
	Count int64 `json:"count"`
	Paise int64 `json:"paise"`
}

// Subject is what a row is about; every key is optional.
type Subject struct {
	Name    string `json:"name,omitzero"`
	Ref     string `json:"ref,omitzero"`
	Place   string `json:"place,omitzero"`
	At      string `json:"at,omitzero"` // RFC 3339 with the company's offset
	Minutes *int64 `json:"minutes,omitzero"`
	Days    *int64 `json:"days,omitzero"`
	Product string `json:"product,omitzero"`
	Batch   string `json:"batch,omitzero"`
	Boxes   *int64 `json:"boxes,omitzero"`
	Carrier string `json:"carrier,omitzero"`
	Items   *int64 `json:"items,omitzero"`
	Stage   string `json:"stage,omitzero"`
}

// Row is one line of a list widget. Flag and AmountPaise are null when the row has none.
type Row struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	Flag        *string `json:"flag"`
	Subject     Subject `json:"subject"`
	AmountPaise *int64  `json:"amount_paise"`
	// DocumentKind is `opening` when ID is an opening receivable (the overdue row, preflight M4); absent
	// otherwise.
	DocumentKind string `json:"document_kind,omitzero"`
}

// Bar is one bar of a bar widget.
type Bar struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	ValuePaise int64  `json:"value_paise"`
	OfPaise    *int64 `json:"of_paise"`
}

// Campus is the overview: one station per app the caller may open, the vans on the road,
// today's orders and a peek card per station that has one.
type Campus struct {
	Stations      []Station `json:"stations"`
	Vans          []Van     `json:"vans,omitzero"`
	OrdersInToday *int64    `json:"orders_in_today,omitzero"`
	Peeks         Peeks     `json:"peeks,omitzero"`
}

// Station is one app on the campus.
type Station struct {
	Key         string       `json:"key"`
	Count       int64        `json:"count"`
	Attention   int64        `json:"attention"`
	AmountPaise *int64       `json:"amount_paise,omitzero"`
	Queue       StationQueue `json:"queue"`
}

// StationQueue is the parcels standing in front of a station: all, the amber ones, the red ones.
type StationQueue struct {
	Waiting int64 `json:"waiting"`
	Over24h int64 `json:"over_24h"`
	Late    int64 `json:"late"`
}

// Van is a consignment on the road.
type Van struct {
	ID       string `json:"id"`
	Ref      string `json:"ref,omitzero"` // the docket number, when the note has one
	City     string `json:"city"`
	LateDays int64  `json:"late_days"`
}

// Peeks are the cards of the stations that have one.
type Peeks struct {
	Payments *PaymentsPeek `json:"payments,omitzero"`
	Dispatch *DispatchPeek `json:"dispatch,omitzero"`
}

// PaymentsPeek is the payments card.
type PaymentsPeek struct {
	AmountPaise      int64     `json:"amount_paise"`
	OverduePaise     int64     `json:"overdue_paise"`
	OverdueCustomers int64     `json:"overdue_customers"`
	CameInTodayPaise int64     `json:"came_in_today_paise"`
	Rows             []PeekRow `json:"rows"`
}

// DispatchPeek is the dispatch card. PickupAt and Carrier are absent: Go has no pickup schedule.
type DispatchPeek struct {
	ToSend int64     `json:"to_send"`
	Late   int64     `json:"late"`
	Rows   []PeekRow `json:"rows"`
}

// PeekRow is one line of a peek card.
type PeekRow struct {
	ID string `json:"id"`
	// DocumentKind is `opening` when ID is an opening receivable (preflight M4); absent for an invoice
	// and on every other card.
	DocumentKind string `json:"document_kind,omitzero"`
	Name         string `json:"name"`
	Ref          string `json:"ref,omitzero"`
	Place        string `json:"place,omitzero"`
	Days         *int64 `json:"days,omitzero"`
	Items        *int64 `json:"items,omitzero"`
	AmountPaise  *int64 `json:"amount_paise,omitzero"`
}

// Today is what needs doing today.
type Today struct {
	Items []Row `json:"items"`
	Count int64 `json:"count"`
}

// PaymentsAge is what is owed, aged by the default credit terms.
type PaymentsAge struct {
	ToCollectPaise  int64    `json:"to_collect_paise"`
	OverduePaise    int64    `json:"overdue_paise"`
	Buckets         []Bucket `json:"buckets"`
	CustomersOver30 int64    `json:"customers_over_30"`
}

// Bucket is the paise owed in one age range.
type Bucket struct {
	ID    string `json:"id"`
	Paise int64  `json:"paise"`
}

// Approvals are the requests waiting for the caller's decision.
type Approvals struct {
	Count int64 `json:"count"`
	// CountCapped is true when more requests wait than the Home reads; the count is then "at least".
	CountCapped bool           `json:"count_capped,omitzero"`
	OldestAt    string         `json:"oldest_at,omitzero"`
	Items       []ApprovalItem `json:"items"`
}

// ApprovalItem is one request: a permission request, a discount override (its discount and the
// requester's limit, in percent), a write-off (its amount), the two with their document number,
// or a sign-in email change (ADR 0078).
type ApprovalItem struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	RequesterName string   `json:"requester_name"`
	Ref           string   `json:"ref,omitzero"`
	DetailPct     *float64 `json:"detail_pct,omitzero"`
	LimitPct      *float64 `json:"limit_pct,omitzero"`
	AmountPaise   *int64   `json:"amount_paise,omitzero"`
}

// TopProducts is the month's best sellers.
type TopProducts struct {
	Period string `json:"period"`
	Items  []Bar  `json:"items"`
	Drill  Drill  `json:"drill"`
}

// TeamPerformance is what each team member sold this month, against the member's target
// when one is set.
type TeamPerformance struct {
	Period string       `json:"period"`
	Items  []TeamMember `json:"items"`
	Drill  Drill        `json:"drill"`
}

// TeamMember is one team member's sales. TargetPaise is the member's target for the month,
// absent when none is set.
type TeamMember struct {
	PersonID    string `json:"person_id"`
	Name        string `json:"name"`
	SoldPaise   int64  `json:"sold_paise"`
	TargetPaise *int64 `json:"target_paise,omitzero"`
}

// SalesTarget is the owner's sales against the month's goal. GoalPaise is the sum of the
// targets set inside the caller's scope and is absent while none is set. Series is what had
// been sold at the end of each business day so far this month (cumulative, Day entries);
// PreviousPacePaise is what the month before had sold by the same day.
type SalesTarget struct {
	Period            string  `json:"period"`
	Day               int     `json:"day"`
	Days              int     `json:"days"`
	SoldPaise         int64   `json:"sold_paise"`
	GoalPaise         *int64  `json:"goal_paise,omitzero"`
	PreviousPacePaise int64   `json:"previous_pace_paise"`
	Series            []int64 `json:"series"`
	Drill             Drill   `json:"drill"`
}

// Target is a rep's own target for the month: present only when a target is set for them.
type Target struct {
	Period      string `json:"period"`
	SoldPaise   int64  `json:"sold_paise"`
	TargetPaise int64  `json:"target_paise"`
	DaysLeft    int    `json:"days_left"`
	Drill       Drill  `json:"drill"`
}

// OrdersMonth is how the month's orders stand, by state.
type OrdersMonth struct {
	Period                   string       `json:"period"`
	Total                    int64        `json:"total"`
	ByState                  []StateCount `json:"by_state"`
	Open                     int64        `json:"open"`
	WaitingOver24hForInvoice int64        `json:"waiting_over_24h_for_invoice"`
	Drill                    Drill        `json:"drill"`
}

// StateCount is the orders of one state in the month.
type StateCount struct {
	State string `json:"state"`
	Count int64  `json:"count"`
}

// RecentActivity is what happened lately.
type RecentActivity struct {
	Items []Activity `json:"items"`
}

// Activity is one event.
type Activity struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	At          string  `json:"at"`
	Subject     Subject `json:"subject"`
	AmountPaise *int64  `json:"amount_paise"`
}

// PackingProgress is how far the orders to pack have got; Go packs an order whole, so
// there is no per-order progress to list.
type PackingProgress struct {
	Packed int64          `json:"packed"`
	Total  int64          `json:"total"`
	Items  []PackingOrder `json:"items"`
}

// PackingOrder is one order's packing progress (never sent today: Go has none).
type PackingOrder struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Packed int64  `json:"packed"`
	Of     int64  `json:"of"`
}

// StockAlerts are the batches and products that need attention.
type StockAlerts struct {
	Items []Row `json:"items"`
}

// OnTheRoad are the consignments dispatched and not yet delivered.
type OnTheRoad struct {
	Items []RoadItem `json:"items"`
}

// RoadItem is one consignment on the road.
type RoadItem struct {
	ID       string `json:"id"`
	Ref      string `json:"ref,omitzero"` // the docket number, when the note has one
	Name     string `json:"name"`
	City     string `json:"city"`
	LateDays int64  `json:"late_days"`
	ETA      string `json:"eta,omitzero"` // YYYY-MM-DD
}

// NextVisit is the caller's next reminder today; absent when nothing is left.
type NextVisit struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Area   string `json:"area,omitzero"`
	City   string `json:"city,omitzero"`
	At     string `json:"at"`
	Note   string `json:"note,omitzero"`
	LeadID string `json:"lead_id"`
}

// FollowUps are the caller's reminders still to do.
type FollowUps struct {
	Count int64          `json:"count"`
	Items []FollowUpItem `json:"items"`
}

// FollowUpItem is one reminder.
type FollowUpItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	At          string `json:"at"`
	Stage       string `json:"stage"`
	Temperature string `json:"temperature"`
}

// MyOrders is the caller's newest orders.
type MyOrders struct {
	Items []OrderLine `json:"items"`
}

// OrderLine is one order of MyOrders.
type OrderLine struct {
	ID         string `json:"id"`
	Ref        string `json:"ref"` // the order's human number, SO-0412
	Name       string `json:"name"`
	TotalPaise int64  `json:"total_paise"`
	State      string `json:"state"`
}

// Collections is what came in this week, per day.
type Collections struct {
	TodayPaise int64        `json:"today_paise"`
	WeekPaise  int64        `json:"week_paise"`
	Days       []Collection `json:"days"`
	Drill      Drill        `json:"drill"`
}

// Collection is what came in on one day (YYYY-MM-DD).
type Collection struct {
	Date  string `json:"date"`
	Paise int64  `json:"paise"`
}

// InvoicesToRaise is the queue of packed orders that wait for an invoice.
type InvoicesToRaise struct {
	Count int64            `json:"count"`
	Items []InvoiceToRaise `json:"items"`
}

// InvoiceToRaise is one packed order waiting for its invoice, oldest first.
type InvoiceToRaise struct {
	ID  string `json:"id"`
	Ref string `json:"ref"` // the order's human number, SO-0412

	Name        string  `json:"name"`
	Place       string  `json:"place"`
	Items       int64   `json:"items"`
	Flag        *string `json:"flag"`
	AmountPaise int64   `json:"amount_paise"`
}

// PaymentReminders are the invoices past the default terms, oldest first.
type PaymentReminders struct {
	Count int64             `json:"count"`
	Items []PaymentReminder `json:"items"`
}

// PaymentReminder is one overdue invoice.
type PaymentReminder struct {
	ID          string `json:"id"`
	Ref         string `json:"ref"`
	Name        string `json:"name"`
	Due         string `json:"due"` // YYYY-MM-DD: issued plus the default terms
	Days        int64  `json:"days"`
	AmountPaise int64  `json:"amount_paise"`
}

// Workday is "Your day": the caller's attendance and daily report today (`people.attendance.record`).
type Workday struct {
	State         string `json:"state"`
	StartedAt     string `json:"started_at,omitzero"`
	EndedAt       string `json:"ended_at,omitzero"`
	WorkedMinutes int    `json:"worked_minutes"`
	Late          bool   `json:"late"`
	ReportState   string `json:"report_state,omitzero"`
	ReportMode    string `json:"report_mode"`
}
