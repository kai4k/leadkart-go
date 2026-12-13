package command

import (
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
)

// ImportOpeningReceivableRow is one row of an opening_receivables chunk (workbook v1, a customer's row of
// the Open bills sheet), as the browser sends it: every value a string, parsed here (ruling 14). PartyKey
// names the customer by the source key its customer_accounts row landed under; the sheet's party kind
// is not Orders' to read (a supplier's rows are Purchase's kind).
type ImportOpeningReceivableRow struct {
	Key        string `json:"source_key"`
	PartyKey   string `json:"party_key"`
	Entry      string `json:"entry"`
	BillNumber string `json:"bill_number"`
	BillDate   string `json:"bill_date"`
	DueDate    string `json:"due_date"`
	BillAmount string `json:"bill_amount"`
	OpenAmount string `json:"open_amount"`
}

// SourceKey is the row's source key, as sent.
func (r ImportOpeningReceivableRow) SourceKey() string { return r.Key }

// Label is the row's name for Triage, never empty: the Open bills sheet has no name cell every row
// needs. Bill number is required only on a bill (ruling), a rule normaliseBill judges with the row's
// other faults, so an entry typo or a missing date is answered with it (T10 review m1).
func (r ImportOpeningReceivableRow) Label() string {
	if n := strings.TrimSpace(r.BillNumber); n != "" {
		return n
	}
	return "opening bill"
}

// The opening bill row's members a reason or a note names.
const (
	fieldPartyKey   = "party_key"
	fieldEntry      = "entry"
	fieldBillNumber = "bill_number"
	fieldBillDate   = "bill_date"
	fieldDueDate    = "due_date"
	fieldBillAmount = "bill_amount"
	fieldOpenAmount = "open_amount"
)

// receivableEntries are the Entry choices a customer's row may carry ([bulkimport.OpeningEntryOf]): an
// on-account payment is a supplier's, so on a customer's row it names no kind.
var receivableEntries = map[bulkimport.OpeningEntry]openingreceivable.Kind{
	bulkimport.EntryBill: openingreceivable.KindBill, bulkimport.EntryDifference: openingreceivable.KindDifference,
	bulkimport.EntryOnAccountReceipt: openingreceivable.KindOnAccount,
}

// entryKind reads the Entry cell (Bill, Opening difference, On-account receipt; empty is Bill); false
// when it names none of a customer's entries.
func entryKind(cell string) (openingreceivable.Kind, bool) {
	e, _ := bulkimport.OpeningEntryOf(cell)
	k, ok := receivableEntries[e]
	return k, ok
}

// billRow is a row after the row rules: the entry it posts (the party not yet linked), the values it
// dropped (notes) and why it cannot land (reasons; then it is to fix).
type billRow struct {
	partyKey string
	// partyID is the customer's lead, once linked; "" while a dry run assumes it.
	partyID         string
	kind            openingreceivable.Kind
	number          string
	billDate, dueOn time.Time
	billAmountPaise *int64
	openPaise       int64
	notes           []completeness.Note
	reasons         []bulkimport.Reason
}

// normaliseBill applies the kind's row rules to a row Triage left undecided. Every fault of a value
// the entry needs is a reason (party key, entry, bill number, bill date, due date, open
// amount: an entry is posted once and never changed, so Go never guesses one); the bill amount,
// information only, is dropped with a note. A cell holding U+0000 is invalid_characters, never quoted.
// A bill date after today (the company's business day) is invalid: the old books hold no bill from
// the future (final review M10). An on-account receipt is a credit (its open amount below zero), its
// number optional; it has no due date or bill amount, so a value given is dropped with a note.
func normaliseBill(r ImportOpeningReceivableRow, today time.Time) billRow {
	var b billRow
	b.partyKey = strings.TrimSpace(r.PartyKey)
	if b.partyKey == "" {
		b.reason(bulkimport.CodeRequired, fieldPartyKey)
	}
	if s, ok := b.cell(fieldEntry, r.Entry); ok {
		if k, known := entryKind(s); known {
			b.kind = k
		} else {
			b.reason(bulkimport.CodeInvalid, fieldEntry)
		}
	}
	b.number = strings.TrimSpace(r.BillNumber)
	if reason, bad := bulkimport.TextReason(fieldBillNumber, b.number, openingreceivable.MaxNumberChars); bad {
		b.reasons = append(b.reasons, reason)
	} else if b.number == "" && b.kind == openingreceivable.KindBill {
		b.reason(bulkimport.CodeRequired, fieldBillNumber) // a difference has none; an unknown entry is its own fault
	}
	b.billDate = b.date(fieldBillDate, r.BillDate, true)
	if b.billDate.After(today) {
		b.reason(bulkimport.CodeInvalid, fieldBillDate)
		b.billDate = time.Time{}
	}
	onAccount := b.kind == openingreceivable.KindOnAccount
	if onAccount {
		b.notApplicable(fieldDueDate, r.DueDate)
	} else {
		b.dueOn = b.date(fieldDueDate, r.DueDate, false)
	}
	if !b.dueOn.IsZero() && !b.billDate.IsZero() && b.dueOn.Before(b.billDate) {
		b.reason(bulkimport.CodeInvalid, fieldDueDate)
	}
	if s, ok := b.cell(fieldOpenAmount, r.OpenAmount); ok {
		paise, money := bulkimport.ParseRupees(s)
		switch {
		case s == "":
			b.reason(bulkimport.CodeRequired, fieldOpenAmount)
		case !money || paise == 0, onAccount && paise > 0: // an on-account receipt is a credit
			b.reason(bulkimport.CodeInvalid, fieldOpenAmount)
		default:
			b.openPaise = paise
		}
	}
	if onAccount {
		b.notApplicable(fieldBillAmount, r.BillAmount)
	} else {
		b.billAmount(r.BillAmount)
	}
	return b
}

// notApplicable drops a value the row's kind has no use for (an on-account receipt's due date or bill
// amount) with a note; the row still lands.
func (b *billRow) notApplicable(field, raw string) {
	if s := strings.TrimSpace(raw); s != "" {
		b.notes = append(b.notes, completeness.DroppedNote(field, completeness.NoteNotApplicable, s))
	}
}

// reason records why the row cannot land.
func (b *billRow) reason(code, field string) {
	b.reasons = append(b.reasons, bulkimport.Reason{Code: code, Field: field})
}

// cell is the trimmed cell, or false with an invalid_characters reason when it holds U+0000.
func (b *billRow) cell(field, raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if textlimit.NoNUL(field, s) != nil {
		b.reason(bulkimport.CodeInvalidCharacters, field)
		return "", false
	}
	return s, true
}

// date is a YYYY-MM-DD cell; a blank cell is the zero time, a reason when required.
func (b *billRow) date(field, raw string, required bool) time.Time {
	s, ok := b.cell(field, raw)
	switch {
	case !ok:
	case s == "":
		if required {
			b.reason(bulkimport.CodeRequired, field)
		}
	default:
		d, valid := bulkimport.ParseDate(s)
		if valid {
			return d
		}
		b.reason(bulkimport.CodeInvalid, field)
	}
	return time.Time{}
}

// billAmount keeps the bill's full amount (any sign: a supplier's is signed as its open amount), or
// drops a cell that is not money with a note (completeness.DroppedNote: one holding U+0000 is never
// quoted).
func (b *billRow) billAmount(raw string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return
	}
	paise, ok := bulkimport.ParseRupees(s)
	if !ok {
		b.notes = append(b.notes, completeness.DroppedNote(fieldBillAmount, completeness.NoteInvalid, s))
		return
	}
	b.billAmountPaise = &paise
}
