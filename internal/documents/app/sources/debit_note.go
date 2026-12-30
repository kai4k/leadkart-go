package sources

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/amountwords"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

// DebitNoteReader reads one debit note ([query.ErrFactsNotFound]).
type DebitNoteReader interface {
	DebitNote(ctx context.Context, tenantID tenancy.ID, id string) (query.DebitNoteFacts, error)
}

// DebitNoteData is what the debit note page shows.
type DebitNoteData struct {
	printdoc.Sheet

	Supplier   printdoc.Party             `json:"supplier"`
	BillNumber string                     `json:"bill_number"`
	BillDate   string                     `json:"bill_date"`
	Reason     string                     `json:"reason"`
	Lines      []query.DebitNoteLineFacts `json:"lines,omitzero"`
	Totals     printdoc.Totals            `json:"totals"`
}

// DebitNote loads debit notes.
type DebitNote struct {
	Notes       DebitNoteReader
	Letterheads Letterheads
}

// Load reads one note; one whose stock has not left is not printed.
func (s DebitNote) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Header, error) {
	note, err := load(ctx, q, s.Notes.DebitNote)
	if err != nil {
		return nil, err
	}
	if !note.Confirmed {
		return nil, printdoc.ErrSourceNotReady
	}
	head, err := s.Letterheads.Letterhead(ctx, q.TenantID, note.Date)
	if err != nil {
		return nil, err
	}
	words, err := amountwords.Rupees(note.AmountPaise)
	if err != nil {
		return nil, fmt.Errorf("amount in words: %w", err)
	}
	data := &DebitNoteData{
		Sheet: printdoc.Sheet{Letterhead: head, Meta: printdoc.Meta{
			Kind: kind.DebitNote, Title: "Debit note", Number: note.Number,
			Date: note.Date.Format(dateLayout),
		}, AmountInWords: words},
		Supplier:   supplierParty("To", note.Supplier),
		BillNumber: note.BillNumber, BillDate: dateText(note.BillDate), Reason: note.Reason, Lines: note.Lines,
		Totals: printdoc.Totals{
			SubtotalPaise: note.TaxablePaise, CGSTPaise: note.CGSTPaise, SGSTPaise: note.SGSTPaise,
			IGSTPaise: note.IGSTPaise, GrandTotalPaise: note.AmountPaise,
		},
	}
	return data, nil
}
