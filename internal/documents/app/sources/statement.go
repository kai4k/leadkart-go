package sources

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

// StatementReader reads a customer's statement as far as the query's lead scope reaches. A zero day takes the
// statement's default; a range it does not print is [query.ErrFactsNotReady].
type StatementReader interface {
	Statement(ctx context.Context, q query.SalesQuery, from, to time.Time) (query.StatementFacts, error)
}

// Balance is an unsigned amount with the side it is on: "Dr" is owed by the customer, "Cr" to them.
type Balance struct {
	Paise int64
	Side  string
}

func balanceOf(paise int64) Balance {
	switch {
	case paise < 0:
		return Balance{Paise: -paise, Side: "Cr"}
	case paise > 0:
		return Balance{Paise: paise, Side: "Dr"}
	}
	return Balance{}
}

// StatementRow is one line with its running balance.
type StatementRow struct {
	query.StatementEntryFacts

	On      string
	Running Balance
}

// StatementBillRow is one unpaid bill.
type StatementBillRow struct {
	query.StatementBillFacts

	On, Due string
}

// CustomerStatementData is what the statement template reads.
type CustomerStatementData struct {
	printdoc.Sheet

	Customer                          printdoc.Party
	From, To                          string
	Opening, Closing                  Balance
	TotalDebitPaise, TotalCreditPaise int64
	Rows                              []StatementRow
	Bills                             []StatementBillRow
}

// NewCustomerStatementData lays the facts out for the page.
func NewCustomerStatementData(sheet printdoc.Sheet, f query.StatementFacts) *CustomerStatementData {
	customer := printdoc.Party(f.Customer)
	customer.Title = "Customer"
	data := &CustomerStatementData{
		Sheet: sheet, Customer: customer, From: f.From.Format(dateLayout), To: f.To.Format(dateLayout),
		Opening: balanceOf(f.OpeningPaise), Closing: balanceOf(f.ClosingPaise),
		TotalDebitPaise: f.TotalDebitPaise, TotalCreditPaise: f.TotalCreditPaise,
	}
	for _, e := range f.Entries {
		data.Rows = append(data.Rows, StatementRow{StatementEntryFacts: e, On: e.Date.Format(dateLayout), Running: balanceOf(e.BalancePaise)})
	}
	for _, b := range f.OpenBills {
		data.Bills = append(data.Bills, StatementBillRow{StatementBillFacts: b, On: b.Date.Format(dateLayout), Due: b.DueOn.Format(dateLayout)})
	}
	return data
}

// CustomerStatement loads statements of account; the source is the customer's lead.
type CustomerStatement struct {
	Statements  StatementReader
	Letterheads Letterheads
}

// Load reads one customer's statement for the query's period.
func (s CustomerStatement) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
	// The ports refused a day that does not parse; an empty one stays zero.
	from, _ := time.Parse(dateLayout, q.Params.From)
	to, _ := time.Parse(dateLayout, q.Params.To)
	f, err := loadScoped(ctx, q, func(ctx context.Context, sq query.SalesQuery) (query.StatementFacts, error) {
		return s.Statements.Statement(ctx, sq, from, to)
	})
	if err != nil {
		return nil, err
	}
	head, err := s.Letterheads.Letterhead(ctx, q.TenantID, f.To)
	if err != nil {
		return nil, fmt.Errorf("letterhead: %w", err)
	}
	version, err := contentVersion(f)
	if err != nil {
		return nil, err
	}
	// The period defaults move with the day, so the key is the period printed, not the one asked for.
	period := printdoc.Params{From: f.From.Format(dateLayout), To: f.To.Format(dateLayout)}
	meta := printdoc.Meta{
		Kind: kind.CustomerStatement, Title: "Statement of account", Number: "SOA-" + strings.ReplaceAll(f.To.Format(time.DateOnly), "-", ""),
		Date: period.To, SourceVersion: version, ParamsKey: period.Key(),
	}
	return document{meta: meta, data: NewCustomerStatementData(printdoc.Sheet{Meta: meta, Letterhead: head}, f)}, nil
}
