package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

var (
	// ErrCompanyNotGSTRegistered is a return for a company with no GSTIN and no invoice naming one.
	ErrCompanyNotGSTRegistered = errors.New("orders: company has no GSTIN")
	// ErrGSTSourceTooLarge is a period with more than [reportperiod.MaxGSTSourceRows] source lines.
	ErrGSTSourceTooLarge = errors.New("orders: too many lines for one return")
)

// GSTINMismatchError is a period whose invoices were issued under more than one GSTIN.
type GSTINMismatchError struct{ GSTINs []string }

// Error implements error.
func (e *GSTINMismatchError) Error() string {
	return "orders: the period's invoices name more than one GSTIN: " + strings.Join(e.GSTINs, ", ")
}

// Gstr1Source is what a return is built from. Its Day fields are the instants of issue.
type Gstr1Source struct {
	Invoices []GSTInvoiceLine
	Notes    []GSTNoteLine
	Series   []DocSeries
}

// Gstr1Reader reads a period's issued documents, [start, end).
type Gstr1Reader interface {
	// GSTSellerGSTINs is the distinct GSTINs the period's invoices were issued under.
	GSTSellerGSTINs(ctx context.Context, tid tenancy.ID, start, end time.Time) ([]string, error)
	// Gstr1Source reads at most limit invoice lines and limit note lines, with the document series.
	Gstr1Source(ctx context.Context, tid tenancy.ID, start, end time.Time, limit int) (Gstr1Source, error)
}

// Gstr1Query asks for the company's return of a month or a quarter.
type Gstr1Query struct {
	TenantID tenancy.ID
	Period   ReportPeriod
}

// Gstr1View is the return and what heads it.
type Gstr1View struct {
	GSTIN, FP string
	Return    Gstr1
}

// Gstr1Handler serves GSTR-1, company wide.
type Gstr1Handler struct {
	reader  Gstr1Reader
	company CompanyGSTINReader
}

// NewGstr1Handler wires the handler.
func NewGstr1Handler(reader Gstr1Reader, company CompanyGSTINReader) Gstr1Handler {
	if reader == nil || company == nil {
		panic("query: NewGstr1Handler dependencies required")
	}
	return Gstr1Handler{reader: reader, company: company}
}

// Handle builds the return.
func (h Gstr1Handler) Handle(ctx context.Context, q Gstr1Query) (Gstr1View, error) {
	fp, periodErr := reportperiod.ReturnPeriod(q.Period.Period)
	if periodErr != nil {
		return Gstr1View{}, periodErr
	}
	gstin, err := h.gstin(ctx, q)
	if err != nil {
		return Gstr1View{}, fmt.Errorf("gstr1: %w", err)
	}
	src, err := h.reader.Gstr1Source(ctx, q.TenantID, q.Period.Start, q.Period.End, reportperiod.MaxGSTSourceRows+1)
	if err != nil {
		return Gstr1View{}, fmt.Errorf("gstr1: source: %w", err)
	}
	if len(src.Invoices)+len(src.Notes) > reportperiod.MaxGSTSourceRows {
		return Gstr1View{}, ErrGSTSourceTooLarge
	}
	off := q.Period.OffsetMinutes
	for i := range src.Invoices {
		src.Invoices[i].Day = expiry.BusinessDay(src.Invoices[i].Day, off)
	}
	for i := range src.Notes {
		src.Notes[i].Day = expiry.BusinessDay(src.Notes[i].Day, off)
		src.Notes[i].InvoiceDay = expiry.BusinessDay(src.Notes[i].InvoiceDay, off)
	}
	return Gstr1View{GSTIN: gstin, FP: fp, Return: buildGstr1(src.Invoices, src.Notes, src.Series)}, nil
}

// gstin is the one the period's invoices were issued under; a period with none takes the company's own.
func (h Gstr1Handler) gstin(ctx context.Context, q Gstr1Query) (string, error) {
	issued, err := h.reader.GSTSellerGSTINs(ctx, q.TenantID, q.Period.Start, q.Period.End)
	if err != nil {
		return "", fmt.Errorf("seller GSTINs: %w", err)
	}
	issued = slices.DeleteFunc(issued, func(g string) bool { return g == "" })
	switch len(issued) {
	case 1:
		return issued[0], nil
	case 0:
		own, err := h.company.CompanyGSTIN(ctx, q.TenantID)
		if err != nil {
			return "", fmt.Errorf("company GSTIN: %w", err)
		}
		if own == "" {
			return "", ErrCompanyNotGSTRegistered
		}
		return own, nil
	}
	return "", &GSTINMismatchError{GSTINs: issued}
}
