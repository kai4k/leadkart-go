package sources

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// DebitNoteReader reads one debit note ([query.ErrFactsNotFound]).
type DebitNoteReader interface {
	DebitNote(ctx context.Context, tenantID tenant.ID, id string) (query.DebitNoteFacts, error)
}

// DebitNoteData is what the debit note template reads.
type DebitNoteData struct {
	printdoc.Sheet

	Supplier   printdoc.Party
	BillNumber string
	BillDate   string
	Reason     string
	Lines      []query.DebitNoteLineFacts
	Totals     printdoc.Totals
}

// DebitNote loads debit notes.
type DebitNote struct {
	Notes       DebitNoteReader
	Letterheads Letterheads
}

// Load reads one note; one whose stock has not left is not printed.
func (s DebitNote) Load(ctx context.Context, q printdoc.LoadQuery) (printdoc.Document, error) {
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
	data := &DebitNoteData{
		Sheet: printdoc.Sheet{Letterhead: head, Meta: printdoc.Meta{
			Kind: kind.DebitNote, Title: "Debit note", Number: note.Number,
			Date: note.Date.Format(dateLayout), SourceVersion: note.Version,
		}},
		Supplier:   supplierParty("To", note.Supplier),
		BillNumber: note.BillNumber, BillDate: dateText(note.BillDate), Reason: note.Reason, Lines: note.Lines,
		Totals: printdoc.Totals{
			SubtotalPaise: note.TaxablePaise, CGSTPaise: note.CGSTPaise, SGSTPaise: note.SGSTPaise,
			IGSTPaise: note.IGSTPaise, GrandTotalPaise: note.AmountPaise,
		},
	}
	return document{meta: data.Meta, data: data}, nil
}
