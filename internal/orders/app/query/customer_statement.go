package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

const (
	// maxStatementDays is a financial year, a leap day included.
	maxStatementDays    = 366
	maxStatementEntries = 5000
	maxStatementBills   = 500
)

var (
	// ErrStatementFromAfterTo refuses a range that ends before it starts.
	ErrStatementFromAfterTo = errors.New("orders statement: from is after to")
	// ErrStatementRangeTooLong refuses a range of more than a year.
	ErrStatementRangeTooLong = errors.New("orders statement: the range is longer than a year")
	// ErrStatementTooManyBills refuses a customer with more unpaid bills than one statement lists.
	ErrStatementTooManyBills = errors.New("orders statement: too many unpaid bills")
	// ErrStatementTooLong refuses a range with more entries than one statement holds: a partial statement would not add up.
	ErrStatementTooLong = errors.New("orders statement: too many entries in the range")
)

// StatementEntry is one line of a statement. DocumentKind and DocumentID are what the line opens. Number is the line's
// own number, maybe empty. An application moves credit between the customer's documents: AppliedPaise, no debit or credit.
type StatementEntry struct {
	Date                                  time.Time
	Kind, DocumentKind, DocumentID        string
	Number, Narration                     string
	DebitPaise, CreditPaise, AppliedPaise int64
	BalancePaise                          int64
}

// StatementLine is one line as the reader returns it: the number parts unformatted.
type StatementLine struct {
	Day                                   time.Time
	Kind, DocumentKind, DocumentID        string
	Number, Reference                     string
	NumberSeq                             int64
	DebitPaise, CreditPaise, AppliedPaise int64
}

// StatementBill is one unpaid bill at the time of the read.
type StatementBill struct {
	DocumentKind, DocumentID, Number string
	IssuedAt, Date, DueOn            time.Time
	AmountPaise, OutstandingPaise    int64
	DaysOverdue                      int
}

// CustomerStatement is what a customer owes and why, over [From, To]. A positive balance is owed by the customer.
type CustomerStatement struct {
	CustomerLeadID, CustomerName, CustomerPhoneE164 string
	From, To, AsOf                                  time.Time
	OpeningBalancePaise, ClosingBalancePaise        int64
	TotalDebitPaise, TotalCreditPaise               int64
	Entries                                         []StatementEntry
	OpenBills                                       []StatementBill
}

// StatementFacts are the rows behind a statement: the balance brought forward to From, the range's lines in order (at
// most limit) and the unpaid bills, oldest due first.
type StatementFacts struct {
	BroughtForwardPaise int64
	Lines               []StatementLine
	OpenBills           []StatementBill
}

// StatementWindow is what the reader reads: business days at the company's offset.
type StatementWindow struct {
	From, To           time.Time
	OffsetMinutes      int
	MaxLines, MaxBills int
}

// CustomerStatementReader is the read port behind a statement.
type CustomerStatementReader interface {
	CustomerStatement(ctx context.Context, tenantID tenancy.ID, customerLeadID string, w StatementWindow) (StatementFacts, error)
}

// GetCustomerStatementQuery is the input of GET /orders/customers/{customerLeadId}/statements. A zero To is today; a
// zero From is the start of To's financial year (1 April).
type GetCustomerStatementQuery struct {
	TenantID       tenancy.ID
	CustomerLeadID string
	Scope          leadscope.Scope
	From, To       time.Time
}

// GetCustomerStatementHandler builds a customer's statement.
type GetCustomerStatementHandler struct {
	r         CustomerStatementReader
	leads     LeadSource
	customers customerNames
	policy    PolicyReader
	now       func() time.Time
}

// NewGetCustomerStatementHandler wires the handler (WithPolicy required: a day is the company's business day).
func NewGetCustomerStatementHandler(r CustomerStatementReader, leads LeadSource, opts ...Option) GetCustomerStatementHandler {
	if r == nil || leads == nil {
		panic("query: NewGetCustomerStatementHandler needs the statement and the leads")
	}
	st := newSettings(opts)
	if st.policy == nil {
		panic("query: NewGetCustomerStatementHandler needs WithPolicy")
	}
	return GetCustomerStatementHandler{r: r, leads: leads, customers: customerNames{st.customers}, policy: st.policy, now: st.now}
}

// Handle returns the statement; [ErrCustomerNotFound] for a customer lead that is not there or is outside the caller's
// lead scope.
func (h GetCustomerStatementHandler) Handle(ctx context.Context, q GetCustomerStatementQuery) (CustomerStatement, error) {
	var none CustomerStatement
	if q.TenantID.IsZero() || q.CustomerLeadID == "" {
		return none, errors.New("orders get_customer_statement: tenant and customer lead id required")
	}
	found, visible, err := LeadAccess(ctx, q.Scope, h.leads, tenancy.ID(q.TenantID), q.CustomerLeadID)
	if err != nil {
		return none, fmt.Errorf("orders get_customer_statement: scope: %w", err)
	}
	if !found || !visible {
		return none, ErrCustomerNotFound
	}
	p, err := h.policy.ReadPolicy(ctx, q.TenantID)
	if err != nil {
		return none, fmt.Errorf("orders get_customer_statement: policy: %w", err)
	}
	offset := p.Policy.Expiry.BusinessDayUTCOffsetMinutes
	asOf := h.now().UTC()
	today := expiry.BusinessDay(asOf, offset)
	from, to := q.From, q.To
	if to.IsZero() {
		to = today
	}
	if from.IsZero() {
		year := to.Year()
		if to.Month() < time.April {
			year--
		}
		from = time.Date(year, time.April, 1, 0, 0, 0, 0, time.UTC)
	}
	if from.After(to) {
		return none, ErrStatementFromAfterTo
	}
	if to.Sub(from) >= maxStatementDays*24*time.Hour {
		return none, ErrStatementRangeTooLong
	}
	facts, err := h.r.CustomerStatement(ctx, q.TenantID, q.CustomerLeadID,
		StatementWindow{From: from, To: to, OffsetMinutes: offset, MaxLines: maxStatementEntries + 1, MaxBills: maxStatementBills + 1})
	if err != nil {
		return none, fmt.Errorf("orders get_customer_statement: %w", err)
	}
	if len(facts.Lines) > maxStatementEntries {
		return none, ErrStatementTooLong
	}
	if len(facts.OpenBills) > maxStatementBills {
		return none, ErrStatementTooManyBills
	}
	names, err := h.customers.contacts(ctx, q.TenantID, []string{q.CustomerLeadID})
	if err != nil {
		return none, fmt.Errorf("orders get_customer_statement: customer: %w", err)
	}
	out := CustomerStatement{
		CustomerLeadID: q.CustomerLeadID,
		CustomerName:   names[q.CustomerLeadID].Name, CustomerPhoneE164: names[q.CustomerLeadID].PhoneE164,
		From: from, To: to, AsOf: asOf,
		OpeningBalancePaise: facts.BroughtForwardPaise, ClosingBalancePaise: facts.BroughtForwardPaise,
		Entries: make([]StatementEntry, 0, len(facts.Lines)), OpenBills: facts.OpenBills,
	}
	for _, l := range facts.Lines {
		out.TotalDebitPaise += l.DebitPaise
		out.TotalCreditPaise += l.CreditPaise
		out.ClosingBalancePaise += l.DebitPaise - l.CreditPaise
		number, narration := describeStatementLine(l)
		out.Entries = append(out.Entries, StatementEntry{
			Date: l.Day, Kind: l.Kind, DocumentKind: l.DocumentKind, DocumentID: l.DocumentID,
			Number: number, Narration: narration,
			DebitPaise: l.DebitPaise, CreditPaise: l.CreditPaise, AppliedPaise: l.AppliedPaise,
			BalancePaise: out.ClosingBalancePaise,
		})
	}
	for i, b := range out.OpenBills {
		b.Date = expiry.BusinessDay(b.IssuedAt, offset)
		b.DaysOverdue = max(0, int(today.Sub(b.DueOn)/(24*time.Hour)))
		out.OpenBills[i] = b
	}
	return out, nil
}

// describeStatementLine is the line's number as people know it and what happened, in words.
func describeStatementLine(l StatementLine) (number, narration string) {
	on := func(what, ref string) string {
		if ref == "" {
			return what
		}
		return what + " " + ref
	}
	receipt := func() string { return documentnumber.Format(documentnumber.KindReceipt, l.NumberSeq) }
	switch l.Kind {
	case "invoice":
		return l.Number, "Invoice"
	case "opening":
		return l.Number, "Opening balance"
	case "credit_note":
		return l.Number, on("Credit note on", l.Reference)
	case "cancellation_note":
		return l.Number, on("Cancellation note on", l.Reference)
	case "debit_note":
		return l.Number, on("Debit note on", l.Reference)
	case "cheque_payment":
		return l.Number, on("Cheque received for", l.Reference)
	case "refund":
		return l.Number, on("Refund on", l.Reference)
	case "cheque_return":
		return l.Number, on("Cheque returned on", l.Reference)
	case "refund_reversal":
		return l.Number, on("Refund reversed on", l.Reference)
	case "cheque_clearing_undone":
		return l.Number, on("Cheque clearing undone on", l.Reference)
	case "bounce_charge":
		return l.Number, on("Bounce charge on", l.Reference)
	case "write_off":
		return documentnumber.Format(documentnumber.KindWriteOff, l.NumberSeq), on("Written off", l.Reference)
	case "write_off_reversed":
		return documentnumber.Format(documentnumber.KindWriteOff, l.NumberSeq), on("Write-off reversed", l.Reference)
	case "receipt":
		return receipt(), on("Payment received", l.Reference)
	case "advance_refund":
		return receipt(), "Advance refunded"
	case "advance_refund_reversed":
		return receipt(), "Advance refund reversed"
	}
	// an application or its reversal
	number = l.Number
	if l.DocumentKind == "receipt" {
		number = receipt()
	}
	what := "Credit applied to"
	if l.Kind == "application_reversed" {
		what = "Credit application reversed from"
	}
	return number, on(what, l.Reference)
}
