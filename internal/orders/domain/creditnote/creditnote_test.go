package creditnote_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote/creditnotetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
)

func fixedNow() time.Time { return time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC) }

// credit is a one-line credit of amount paise of taxable value at the nil rate.
func credit(amount int64) creditnote.Credit {
	return creditnote.Credit{
		Lines:        []creditnote.Line{{Line: 0, ProductID: "p", HSN: "30049099", TaxablePaise: amount}},
		TaxablePaise: amount, AmountPaise: amount,
	}
}

func sampleCDN(t *testing.T, tID tenant.ID, invID invoice.ID, kind invoicenumber.Kind, seq int64) *creditnote.CreditNote {
	t.Helper()
	n := invoicenumbertest.Number(kind, "2026-27", seq)
	in := creditnote.NewInput{
		ID:                 creditnote.ID(ids.NewV7().String()),
		TenantID:           tID,
		InvoiceID:          invID,
		Number:             n,
		Kind:               kind,
		Reason:             "customer return",
		Credit:             credit(50000),
		IssuedAt:           fixedNow(),
		IssuedByMembership: membership.ID(ids.NewV7().String()),
	}
	c, err := creditnote.New(in)
	if err != nil {
		t.Fatalf("sample creditnote: %v", err)
	}
	return c
}

func TestCreditNote_New_HappyPath(t *testing.T) {
	t.Parallel()
	tID := tenant.ID(ids.NewV7().String())
	invID := invoice.ID(ids.NewV7().String())
	c := sampleCDN(t, tID, invID, invoicenumber.KindCreditNote, 1)
	if c.Kind() != invoicenumber.KindCreditNote {
		t.Errorf("kind=%s", c.Kind())
	}
	if c.Number().String() != "CDN/26-27/00001" {
		t.Errorf("number=%s", c.Number())
	}
}

func TestCreditNote_New_RejectsInvalid(t *testing.T) {
	t.Parallel()
	base := creditnote.NewInput{
		ID:                 creditnote.ID(ids.NewV7().String()),
		TenantID:           tenant.ID(ids.NewV7().String()),
		InvoiceID:          invoice.ID(ids.NewV7().String()),
		Number:             invoicenumbertest.Number(invoicenumber.KindCreditNote, "2026-27", 1),
		Kind:               invoicenumber.KindCreditNote,
		Reason:             "test",
		Credit:             credit(100),
		IssuedAt:           fixedNow(),
		IssuedByMembership: membership.ID(ids.NewV7().String()),
	}
	cases := []struct {
		name string
		mod  func(*creditnote.NewInput)
	}{
		{"zero id", func(in *creditnote.NewInput) { in.ID = "" }},
		{"zero tenant", func(in *creditnote.NewInput) { in.TenantID = "" }},
		{"zero invoice", func(in *creditnote.NewInput) { in.InvoiceID = "" }},
		{"zero number", func(in *creditnote.NewInput) { in.Number = invoicenumber.Number{} }},
		{"invalid kind invoice", func(in *creditnote.NewInput) { in.Kind = invoicenumber.KindInvoice }},
		{"number kind mismatch", func(in *creditnote.NewInput) {
			in.Kind = invoicenumber.KindCancellationNote
			// in.Number remains KindCreditNote
		}},
		{"empty reason", func(in *creditnote.NewInput) { in.Reason = "   " }},
		{"zero amount", func(in *creditnote.NewInput) { in.Credit = credit(0) }},
		{"negative amount", func(in *creditnote.NewInput) { in.Credit = credit(-1) }},
		{"no lines", func(in *creditnote.NewInput) { in.Credit.Lines = nil }},
		{"totals not the lines'", func(in *creditnote.NewInput) { in.Credit.TaxablePaise, in.Credit.AmountPaise = 99, 99 }},
		{"amount not taxable + tax + round-off", func(in *creditnote.NewInput) { in.Credit.AmountPaise = 101 }},
		{"a line without an HSN", func(in *creditnote.NewInput) {
			c := credit(100)
			c.Lines[0].HSN = " "
			in.Credit = c
		}},
		{"round-off past a rupee's", func(in *creditnote.NewInput) {
			c := credit(100)
			c.RoundOffPaise, c.AmountPaise = 51, 151
			in.Credit = c
		}},
		{"zero issued at", func(in *creditnote.NewInput) { in.IssuedAt = time.Time{} }},
		{"zero issuer", func(in *creditnote.NewInput) { in.IssuedByMembership = "" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := base
			c.mod(&in)
			if _, err := creditnote.New(in); !errors.Is(err, creditnote.ErrInvalid) {
				t.Errorf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestFakeRepository_CancellationUniquenessPerInvoice(t *testing.T) {
	t.Parallel()
	repo := creditnotetest.NewFakeRepository()
	tID := tenant.ID(ids.NewV7().String())
	invID := invoice.ID(ids.NewV7().String())

	// First CancellationNote → ok.
	first := sampleCDN(t, tID, invID, invoicenumber.KindCancellationNote, 1)
	if err := repo.Add(t.Context(), first); err != nil {
		t.Fatalf("first CN: %v", err)
	}

	// Second CancellationNote for the SAME invoice → ErrCancellationAlreadyExists.
	second := sampleCDN(t, tID, invID, invoicenumber.KindCancellationNote, 2)
	if err := repo.Add(t.Context(), second); !errors.Is(err, creditnote.ErrCancellationAlreadyExists) {
		t.Errorf("second CN: got %v want ErrCancellationAlreadyExists", err)
	}

	// CreditNote (post-delivery return) for the SAME invoice → ok (partial returns stack).
	cdn := sampleCDN(t, tID, invID, invoicenumber.KindCreditNote, 1)
	if err := repo.Add(t.Context(), cdn); err != nil {
		t.Errorf("CDN with existing CN: %v", err)
	}

	// Another CreditNote → ok (partial returns stack).
	cdn2 := sampleCDN(t, tID, invID, invoicenumber.KindCreditNote, 2)
	if err := repo.Add(t.Context(), cdn2); err != nil {
		t.Errorf("second CDN: %v", err)
	}

	// ListByInvoice returns all 3 (CN + 2 CDNs).
	list, err := repo.ListByInvoice(t.Context(), tID, invID)
	if err != nil {
		t.Fatalf("ListByInvoice: %v", err)
	}
	if len(list) != 3 {
		t.Errorf("ListByInvoice len=%d want 3", len(list))
	}
}

// RG2-M11: an invoice carries at most MaxCreditNotesPerInvoice credit notes, a real bound on the rows
// of its list (the money cap alone bounds the sum, not the count).
func TestCheckCreditNoteCount(t *testing.T) {
	t.Parallel()
	inv := invoice.ID(ids.NewV7().String())
	notes := make([]*creditnote.CreditNote, 0, creditnote.MaxCreditNotesPerInvoice)
	for i := range creditnote.MaxCreditNotesPerInvoice {
		notes = append(notes, sampleCDN(t, tenant.ID(ids.NewV7().String()), inv, invoicenumber.KindCreditNote, int64(i+1)))
	}
	if err := creditnote.CheckCreditNoteCount(notes[:creditnote.MaxCreditNotesPerInvoice-1]); err != nil {
		t.Fatalf("one below the cap: %v", err)
	}
	if err := creditnote.CheckCreditNoteCount(notes); !errors.Is(err, creditnote.ErrTooManyCreditNotes) {
		t.Fatalf("at the cap: %v, want ErrTooManyCreditNotes", err)
	}
	cancel := sampleCDN(t, tenant.ID(ids.NewV7().String()), inv, invoicenumber.KindCancellationNote, 99)
	if err := creditnote.CheckCreditNoteCount(append(notes[:creditnote.MaxCreditNotesPerInvoice-1:creditnote.MaxCreditNotesPerInvoice-1], cancel)); err != nil {
		t.Fatalf("the cancellation note does not count toward the credit-note cap: %v", err)
	}
}

// C12: the notes on one invoice never add up to more than its total.
func TestCheckWithinInvoice(t *testing.T) {
	t.Parallel()
	mk := func(amount int64) *creditnote.CreditNote {
		c := sampleCDN(t, tenant.ID(ids.NewV7().String()), invoice.ID(ids.NewV7().String()), invoicenumber.KindCreditNote, 1)
		// rebuild with the wanted amount
		n, err := creditnote.New(creditnote.NewInput{
			ID: c.ID(), TenantID: c.TenantID(), InvoiceID: c.InvoiceID(), Number: c.Number(), Kind: c.Kind(),
			Reason: "r", Credit: credit(amount), IssuedAt: fixedNow(), IssuedByMembership: c.IssuedByMembership(),
		})
		if err != nil {
			t.Fatalf("mk: %v", err)
		}
		return n
	}
	const total = 100000
	cases := []struct {
		name     string
		existing []*creditnote.CreditNote
		amount   int64
		ok       bool
		left     int64
	}{
		{"first note within total", nil, 40000, true, total},
		{"exactly the total", nil, total, true, total},
		{"one over the total", nil, total + 1, false, total},
		{"second note fits the rest", []*creditnote.CreditNote{mk(60000)}, 40000, true, 40000},
		{"second note one over the rest", []*creditnote.CreditNote{mk(60000)}, 40001, false, 40000},
		{"nothing left", []*creditnote.CreditNote{mk(60000), mk(40000)}, 1, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := creditnote.CheckWithinInvoice(total, tc.existing, tc.amount)
			if tc.ok != (err == nil) {
				t.Fatalf("CheckWithinInvoice err = %v, want ok=%v", err, tc.ok)
			}
			if !tc.ok && !errors.Is(err, creditnote.ErrExceedsInvoice) {
				t.Fatalf("err = %v, want ErrExceedsInvoice", err)
			}
			if got := creditnote.RemainingPaise(total, tc.existing); got != tc.left {
				t.Fatalf("RemainingPaise = %d, want %d", got, tc.left)
			}
		})
	}
}

// I6: the credit-note reason has a DB limit (1000 characters).
func TestCreditNote_New_ReasonTooLong(t *testing.T) {
	t.Parallel()
	base := sampleCDN(t, tenant.ID(ids.NewV7().String()), invoice.ID(ids.NewV7().String()), invoicenumber.KindCreditNote, 1)
	build := func(reason string) error {
		_, err := creditnote.New(creditnote.NewInput{
			ID: creditnote.ID(ids.NewV7().String()), TenantID: base.TenantID(), InvoiceID: base.InvoiceID(),
			Number: base.Number(), Kind: base.Kind(), Reason: reason, Credit: credit(1), IssuedAt: fixedNow(),
			IssuedByMembership: base.IssuedByMembership(),
		})
		return err
	}
	if err := build(strings.Repeat("é", 1000)); err != nil {
		t.Fatalf("1000 characters must be accepted: %v", err)
	}
	err := build(strings.Repeat("é", 1001))
	te, ok := textlimit.Of(err)
	if !errors.Is(err, creditnote.ErrInvalid) || !ok || te.Code() != "reason_too_long" {
		t.Fatalf("want ErrInvalid + reason_too_long, got %v", err)
	}
}
