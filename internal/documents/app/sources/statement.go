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
	Paise int64  `json:"paise"`
	Side  string `json:"side"`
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

	On      string  `json:"on"`
	Running Balance `json:"running"`
}

// StatementBillRow is one unpaid bill.
type StatementBillRow struct {
	query.StatementBillFacts

	On  string `json:"on"`
	Due string `json:"due"`
}

// CustomerStatementData is what the statement page shows.
type CustomerStatementData struct {
	printdoc.Sheet

	Customer         printdoc.Party     `json:"customer"`
	From             string             `json:"from"`
	To               string             `json:"to"`
	Opening          Balance            `json:"opening"`
	Closing          Balance            `json:"closing"`
	TotalDebitPaise  int64              `json:"total_debit_paise"`
	TotalCreditPaise int64              `json:"total_credit_paise"`
	Rows             []StatementRow     `json:"rows,omitzero"`
	Bills            []StatementBillRow `json:"bills,omitzero"`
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

// Period is the range the statement covers, open ends filled in.
func (d *CustomerStatementData) Period() printdoc.Params {
	return printdoc.Params{From: d.From, To: d.To}
}

// CustomerStatement loads statements of account; the source is the customer's lead.
type CustomerStatement struct {
	Statements  StatementReader
	Letterheads Letterheads
}

// Load reads one customer's statement for the query's period.
func (s CustomerStatement) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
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
	meta := printdoc.Meta{
		Kind: kind.CustomerStatement, Title: "Statement of account", Number: "SOA-" + strings.ReplaceAll(f.To.Format(time.DateOnly), "-", ""),
		Date: f.To.Format(dateLayout),
	}
	return NewCustomerStatementData(printdoc.Sheet{Meta: meta, Letterhead: head}, f), nil
}
