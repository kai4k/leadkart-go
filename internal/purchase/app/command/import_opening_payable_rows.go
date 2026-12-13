package command

import (
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
)

// ImportOpeningPayableRow is one row of the Open bills sheet that is a supplier's (workbook v1), as the
// importer sends it: every value a string, parsed here (ruling 14). PartyKey is the source key of the
// supplier it is owed to.
type ImportOpeningPayableRow struct {
	Key        string `json:"source_key"`
	PartyKey   string `json:"party_key"`
	Entry      string `json:"entry"`
	BillNumber string `json:"bill_number"`
	BillDate   string `json:"bill_date"`
	DueDate    string `json:"due_date"`
	BillAmount string `json:"bill_amount"`
	OpenAmount string `json:"open_amount"`
}

// SourceKey is the row's source key, as sent (bulkimport.Keyed).
func (r ImportOpeningPayableRow) SourceKey() string { return r.Key }

// Label is the row's name for Triage, never empty: the sheet has no name cell every row needs, and the bill
// number is optional (a bill without one lands incomplete; owner 2026-12-14).
func (r ImportOpeningPayableRow) Label() string {
	if n := strings.TrimSpace(r.BillNumber); n != "" {
		return n
	}
	return "opening bill"
}

// The opening payable row's members a reason or a note names.
const (
	payableFieldPartyKey   = "party_key"
	payableFieldEntry      = "entry"
	payableFieldBillNumber = "bill_number"
	payableFieldBillDate   = "bill_date"
	payableFieldDueDate    = "due_date"
	payableFieldBillAmount = "bill_amount"
	payableFieldOpenAmount = "open_amount"
)

// payableRow is a row after the row rules: the entry it posts (the supplier not yet linked), the values
// it dropped (notes) and why it cannot land (reasons; then it is to fix).
type payableRow struct {
	partyKey        string
	kind            openingpayable.Kind
	number          string
	billDate, dueOn time.Time
	billAmountPaise *int64
	openPaise       int64
	notes           []completeness.Note
	reasons         []bulkimport.Reason
}

// readPayableRow applies the row rules to a row Triage left undecided. Every fault of a value the entry
// needs is a reason (party key, entry, bill date, due date, open amount: an entry is posted once and never
// changed, so Go never guesses one); the bill amount, information only, is dropped with a note. A bill
// without its number lands incomplete, its number a gap the company fills in later (MARG bills of invoice
// type I have none; owner 2026-12-14), never a made-up one. A cell holding U+0000 is invalid_characters, never quoted. A bill date after today (the company's
// business day) is invalid: the old books hold no bill from the future (final review M10). An on-account
// payment is a credit (its open amount below zero), its number optional; it has no due date or bill
// amount, so a value given is dropped with a note.
func readPayableRow(r ImportOpeningPayableRow, today time.Time) payableRow {
	var b payableRow
	b.partyKey = strings.TrimSpace(r.PartyKey)
	if b.partyKey == "" {
		b.reason(bulkimport.CodeRequired, payableFieldPartyKey)
	}
	if s, ok := b.cell(payableFieldEntry, r.Entry); ok {
		if k, known := payableEntryKind(s); known {
			b.kind = k
		} else {
			b.reason(bulkimport.CodeInvalid, payableFieldEntry)
		}
	}
	b.number = strings.TrimSpace(r.BillNumber)
	if reason, bad := bulkimport.TextReason(payableFieldBillNumber, b.number, openingpayable.MaxNumberChars); bad {
		b.reasons = append(b.reasons, reason) // none: a bill without its number lands incomplete (owner 2026-12-14)
	}
	b.billDate = b.date(payableFieldBillDate, r.BillDate, true)
	if b.billDate.After(today) {
		b.reason(bulkimport.CodeInvalid, payableFieldBillDate)
		b.billDate = time.Time{}
	}
	onAccount := b.kind == openingpayable.KindOnAccount
	if onAccount {
		b.notApplicable(payableFieldDueDate, r.DueDate)
	} else {
		b.dueOn = b.date(payableFieldDueDate, r.DueDate, false)
	}
	if !b.dueOn.IsZero() && !b.billDate.IsZero() && b.dueOn.Before(b.billDate) {
		b.reason(bulkimport.CodeInvalid, payableFieldDueDate)
	}
	if s, ok := b.cell(payableFieldOpenAmount, r.OpenAmount); ok {
		paise, money := bulkimport.ParseRupees(s)
		switch {
		case s == "":
			b.reason(bulkimport.CodeRequired, payableFieldOpenAmount)
		case !money || paise == 0, onAccount && paise > 0: // an on-account payment is a credit
			b.reason(bulkimport.CodeInvalid, payableFieldOpenAmount)
		default:
			b.openPaise = paise
		}
	}
	if onAccount {
		b.notApplicable(payableFieldBillAmount, r.BillAmount)
	} else {
		b.billAmount(r.BillAmount)
	}
	return b
}

// notApplicable drops a value the row's kind has no use for (an on-account payment's due date or bill
// amount) with a note; the row still lands.
func (b *payableRow) notApplicable(field, raw string) {
	if s := strings.TrimSpace(raw); s != "" {
		b.notes = append(b.notes, completeness.DroppedNote(field, completeness.NoteNotApplicable, s))
	}
}

// payableEntries are the Entry choices a supplier's row may carry ([bulkimport.OpeningEntryOf]): an
// on-account receipt is a customer's, so on a supplier's row it names no kind.
var payableEntries = map[bulkimport.OpeningEntry]openingpayable.Kind{
	bulkimport.EntryBill: openingpayable.KindBill, bulkimport.EntryDifference: openingpayable.KindDifference,
	bulkimport.EntryOnAccountPayment: openingpayable.KindOnAccount,
}

// payableEntryKind reads the Entry cell (Bill, Opening difference, On-account payment; empty is Bill);
// false when it names none of a supplier's entries.
func payableEntryKind(cell string) (openingpayable.Kind, bool) {
	e, _ := bulkimport.OpeningEntryOf(cell)
	k, ok := payableEntries[e]
	return k, ok
}

// reason records why the row cannot land.
func (b *payableRow) reason(code, field string) {
	b.reasons = append(b.reasons, bulkimport.Reason{Code: code, Field: field})
}

// cell is the trimmed cell, or false with an invalid_characters reason when it holds U+0000.
func (b *payableRow) cell(field, raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if textlimit.NoNUL(field, s) != nil {
		b.reason(bulkimport.CodeInvalidCharacters, field)
		return "", false
	}
	return s, true
}

// date is a YYYY-MM-DD cell; a blank cell is the zero time, a reason when required.
func (b *payableRow) date(field, raw string, required bool) time.Time {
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

// billAmount keeps the bill's full amount (any sign: a supplier's is signed as its open amount), or drops
// a cell that is not money with a note (completeness.DroppedNote: one holding U+0000 is never quoted).
func (b *payableRow) billAmount(raw string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return
	}
	paise, ok := bulkimport.ParseRupees(s)
	if !ok {
		b.notes = append(b.notes, completeness.DroppedNote(payableFieldBillAmount, completeness.NoteInvalid, s))
		return
	}
	b.billAmountPaise = &paise
}

// key is the entry's natural key in the chunk (final review I1): the party (by its source key, which a dry
// run may only assume), the entry, and for a bill or an on-account payment its number and date.
func (b payableRow) key() payableKey {
	k := payableKey{party: b.partyKey, kind: b.kind}
	if b.kind != openingpayable.KindDifference {
		k.number, k.billDate = b.number, b.billDate
	}
	return k
}

// unique reports whether the row's entry has a natural key: a bill or an on-account payment without a
// number has none, so only its source key protects it (it takes no value and clashes with nothing).
func (b payableRow) unique() bool {
	return openingpayable.KeyOf(b.partyKey, b.kind, b.number, b.billDate).Unique()
}

// payableKey is a row's natural key as the chunk compares its rows.
type payableKey struct {
	party, number string
	kind          openingpayable.Kind
	billDate      time.Time
}

// clashField is the row member a clash names: a bill's (or an on-account payment's) number, a
// difference's entry.
func (b payableRow) clashField() string {
	if b.kind == openingpayable.KindDifference {
		return payableFieldEntry
	}
	return payableFieldBillNumber
}

// taken is the value a row of this natural key takes when it lands (rule 4): the field its clash names
// (field) and the key, the supplier by its source key.
func (k payableKey) taken(field string) string {
	if k.kind == openingpayable.KindDifference {
		return bulkimport.TakenValue(field, k.party, string(k.kind))
	}
	return bulkimport.TakenValue(field, k.party, string(k.kind), k.number, k.billDate.Format(time.DateOnly))
}
