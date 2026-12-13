package bulkimport

import "strings"

// OpeningEntry is what an Open bills row's Entry cell names (workbook v1 §Open bills), read once for both
// of the sheet's kinds: Orders' opening receivables (a customer's row) and Purchase's opening payables (a
// supplier's). Each kind maps the entries its party may carry to its own kinds; an on-account receipt is a
// customer's, an on-account payment a supplier's (owner 2026-12-14).
type OpeningEntry string

// The Entry choices.
const (
	// EntryBill is an open bill of the old books (the default: an empty cell).
	EntryBill OpeningEntry = "bill"
	// EntryDifference is the party's ledger total less its open bills and on-account entries.
	EntryDifference OpeningEntry = "difference"
	// EntryOnAccountReceipt is money a customer paid that the old books never set against a bill.
	EntryOnAccountReceipt OpeningEntry = "on_account_receipt"
	// EntryOnAccountPayment is money the company paid a supplier that the old books never set against a bill.
	EntryOnAccountPayment OpeningEntry = "on_account_payment"
)

// openingEntries are the Entry choices by their [ChoiceKey].
var openingEntries = map[string]OpeningEntry{
	"": EntryBill, "bill": EntryBill, "openingdifference": EntryDifference,
	"onaccountreceipt": EntryOnAccountReceipt, "onaccountpayment": EntryOnAccountPayment,
}

// OpeningEntryOf reads an Entry cell, compared as [ChoiceKey] reads it (an empty cell is a bill); false
// when it names no choice.
func OpeningEntryOf(cell string) (OpeningEntry, bool) {
	e, ok := openingEntries[ChoiceKey(cell)]
	return e, ok
}

// openingEntryNames name an Open bills row without a number in Triage, by what its Entry cell posts.
var openingEntryNames = map[OpeningEntry]string{
	EntryBill: "opening bill", EntryDifference: "opening difference",
	EntryOnAccountReceipt: "on-account receipt", EntryOnAccountPayment: "on-account payment",
}

// OpeningRowLabel is an Open bills row's Triage name, never empty: its number, else what its Entry cell
// posts (an Entry naming no choice is read as a bill; lane OA review M-3).
func OpeningRowLabel(number, entry string) string {
	if n := strings.TrimSpace(number); n != "" {
		return n
	}
	e, _ := OpeningEntryOf(entry)
	if name, ok := openingEntryNames[e]; ok {
		return name
	}
	return openingEntryNames[EntryBill]
}
