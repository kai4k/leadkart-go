package query

import (
	"testing"

	"context"
	"github.com/leadkart/leadkart-go/internal/common/drugschedule"
	"github.com/leadkart/leadkart-go/internal/common/leadcontact"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

func TestBatchRows(t *testing.T) {
	t.Parallel()
	items := []quotation.LineItem{{ProductID: "p", Batches: []quotation.LineBatch{{BatchID: "a", Quantity: 6}, {BatchID: "b", Quantity: 4}}}}
	kind := string(invoicenumber.KindInvoice)
	docs := []*ReportSaleDoc{
		{Kind: kind, Items: items},
		{Kind: kind, Cancelled: true, Items: items},
		{Kind: "credit_note", Items: items, Credits: []creditnote.Line{
			{Line: 0, Returns: []creditnote.Return{{BatchID: "b", Qty: 3}}},
			{Line: 9, Returns: []creditnote.Return{{BatchID: "a", Qty: 1}}},
		}},
	}
	rows := batchRows(docs, 0)
	if len(rows) != 3 || rows[0].Quantity != 6 || rows[1].Quantity != 4 || rows[2].BatchID != "b" || rows[2].Returned != 3 {
		t.Fatalf("batch rows = %+v", rows)
	}
}

type registerReader struct{ StandardReportReader }

func (registerReader) ReportInvoices(context.Context, tenancy.ID, StandardReportFilter) ([]ReportSaleDoc, error) {
	line := func(id string, s drugschedule.Schedule) quotation.LineItem {
		return quotation.LineItem{ProductID: id, Schedule: s, Batches: []quotation.LineBatch{{BatchID: id, Quantity: 1}}}
	}
	return []ReportSaleDoc{{Kind: string(invoicenumber.KindInvoice), Items: []quotation.LineItem{
		line("h1", drugschedule.ScheduleH1), line("none", ""),
	}}}, nil
}

func (registerReader) SchemeNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

type noLeads struct{ LeadSource }
type noNames struct{ MemberNameReader }

func (noNames) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

type noDirectory struct{ LeadDirectory }

func (noDirectory) Contacts(context.Context, tenancy.ID, []string) (map[string]leadcontact.Contact, error) {
	return map[string]leadcontact.Contact{}, nil
}

// The register follows the schedule the line was sold under, whatever the product says today.
func TestScheduledDrugSalesUsesTheLinesSchedule(t *testing.T) {
	t.Parallel()
	h := NewStandardReports(registerReader{}, noLeads{}, noNames{}, noDirectory{})
	rows, err := h.ScheduledDrugSales(t.Context(), StandardReportQuery{Scope: leadscope.All()}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ProductID != "h1" || rows[0].DrugSchedule != "H1" {
		t.Fatalf("register = %+v", rows)
	}
}
