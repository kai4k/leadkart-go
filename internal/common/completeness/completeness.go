// Package completeness is the shared kernel of incomplete records (workbook importer, owner
// 2026-12-09: "import incomplete, and block only the action that needs the field").
//
// A record imported without an optional field is created, incomplete: each module's domain
// computes its record's gaps ([Gap]) from its own state, never stores them. [GapOf] is the one
// table of what each missing field blocks; a field it does not list blocks nothing. An action
// that stops for a missing field answers [*MissingError], which every HTTP port writes as the
// one problem, 422 missing_field (completenesshttp.WriteProblem). A fill sets a missing field
// once ([*AlreadySetError]); an import has one author ([CheckAuthor]). The counts a company reads
// of its gaps ([Counter], GET /data-completeness) are each module's. Stdlib, errs, uuid and tenancy only:
// the HTTP side lives in completenesshttp, so a domain may import this package.
package completeness

import (
	"errors"
	"slices"
	"strings"
)

// Kind is the kind of record a gap belongs to.
type Kind string

// The kinds of record that carry gaps.
const (
	KindProduct  Kind = "product"
	KindBatch    Kind = "batch"
	KindSupplier Kind = "supplier"
	KindCustomer Kind = "customer"
	KindCompany  Kind = "company"
	// KindOpeningReceivable is an opening bill a customer owed at the cut-over (orders.opening_receivables)
	// and KindOpeningPayable one owed to a supplier (purchase.opening_payables): a bill's number may be
	// missing (a MARG bill without one) and blocks nothing. Two kinds, one per module and list: a kind's
	// counts are the rows its list's ?missing= filter opens (GET /orders/receivables, /purchase/payables).
	KindOpeningReceivable Kind = "opening_receivable"
	KindOpeningPayable    Kind = "opening_payable"
)

// Action is an action a missing field blocks.
type Action string

// The actions a missing field may block.
const (
	ActionQuoting   Action = "quoting"
	ActionInvoicing Action = "invoicing"
	ActionSelling   Action = "selling"
	ActionCalling   Action = "calling"
	ActionDispatch  Action = "dispatch"
	// ActionPurchasing is a purchase line (bill, receipt, debit note): it taxes with the
	// product's GST rate (owner 2026-12-09, preflight H2: never a silent 0% input tax).
	ActionPurchasing Action = "purchasing"
	// ActionReceivingGoods is a goods receipt of a medicine: the supplier holds the licences its kind
	// needs to sell it (controller ruling c2).
	ActionReceivingGoods Action = "receiving_goods"
)

// Gap is one missing field of a record and the actions it blocks (none: it is only shown). It is
// also the wire shape of a record DTO's missing_fields member ([GapsOf]).
type Gap struct {
	Field  string   `json:"field"`
	Blocks []Action `json:"blocks"`
}

// gapTable is the one table of what each missing field blocks, per kind. A field of the kind
// that is not listed here blocks nothing.
//
//nolint:gochecknoglobals // the one read-only table; GapOf hands out copies
var gapTable = map[Kind]map[string][]Action{
	KindProduct: {
		"hsn_code": {ActionQuoting, ActionInvoicing},
		// A purchase line taxes with the rate; a missing HSN alone does not stop it (owner, H2).
		"gst_rate": {ActionQuoting, ActionInvoicing, ActionPurchasing},
	},
	KindBatch: {
		// The number is printed on every pharma invoice: a batch without it is never reserved or sold.
		"batch_number": {ActionSelling, ActionInvoicing},
		"expiry_date":  {ActionSelling},
		"mrp":          {ActionQuoting, ActionInvoicing},
	},
	KindSupplier: {
		"drug_licence": {ActionReceivingGoods},
		"mfg_licence":  {ActionReceivingGoods},
		// A bill, a debit note and a job-work challan take the place of supply from it (owner 2026-12-14).
		"state": {ActionPurchasing},
	},
	KindCustomer: {
		"phone":      {ActionCalling},
		"pincode":    {ActionDispatch},
		"address":    {ActionDispatch},
		"state_code": {ActionQuoting, ActionInvoicing},
	},
	KindCompany: {
		// A quote is taxed from the GSTIN's state and an unregistered person may not collect GST (CGST Act
		// s.32(1)); a purchase document takes its tax heads from the same state (preflight M5).
		"gstin": {ActionQuoting, ActionInvoicing, ActionPurchasing},
		"state": {ActionInvoicing},
		// A sale of medicines needs the seller's drug licence on the invoice (Drugs Rules r.65): a company with no
		// licence in force has this gap.
		"drug_licence": {ActionInvoicing},
	},
}

// GapOf is the gap of a missing field of a record of kind: the field and what it blocks, from
// the one table. A field the table does not list blocks nothing: Blocks is empty, never nil, so
// every gap answers "blocks": [] on the wire (the contract's required array). The Blocks slice is
// the caller's own.
func GapOf(kind Kind, field string) Gap {
	blocks := slices.Clone(gapTable[kind][field])
	if blocks == nil {
		blocks = []Action{}
	}
	return Gap{Field: field, Blocks: blocks}
}

// GapsOf is the gaps of a record's missing fields, in their order, each naming what it blocks:
// the missing_fields member of a record DTO. Never nil.
func GapsOf(kind Kind, fields []string) []Gap {
	out := make([]Gap, 0, len(fields))
	for _, f := range fields {
		out = append(out, GapOf(kind, f))
	}
	return out
}

// Note is a value an import dropped and why: the field, a code (invalid, too_long, ...) and the
// value as the file had it. The record is created without the field (it is then a gap); the note
// tells the importer what was dropped. One type for every kind (preflight m3); an empty value dropped
// has no original.
type Note struct {
	Field    string `json:"field"`
	Code     string `json:"code"`
	Original string `json:"original,omitzero"`
	// Ref and RecordID name who kept the value when the note says another row or record did
	// (phone_shared_blanked): the workbook row where there is one, else the record.
	Ref      *NoteRef `json:"ref,omitzero"`
	RecordID string   `json:"record_id,omitzero"`
}

// NoteRef is a workbook row a note names: its kind and source key (the wire shape of an import ref).
type NoteRef struct {
	Kind      string `json:"kind"`
	SourceKey string `json:"source_key"`
}

// Fields is the field codes of gaps, in their order; never nil.
func Fields(gaps []Gap) []string {
	out := make([]string, 0, len(gaps))
	for _, g := range gaps {
		out = append(out, g.Field)
	}
	return out
}

// ErrMissingField is matched (errors.Is) by every [*MissingError].
var ErrMissingField = errors.New("completeness: a field the action needs is missing")

// MissingError is an action stopped because a record misses a field the action needs. It names
// the record (so the message can link to it) and the field to add.
type MissingError struct {
	Kind       Kind
	RecordID   string
	RecordName string
	Field      string
	Action     Action
	// Path is the request field it concerns ("items[2].product_id"); "" for none.
	Path string
}

// Error is the log text: the record, the field it misses and the action that needs it.
func (e *MissingError) Error() string {
	return "completeness: " + string(e.Kind) + " " + quoted(e.RecordName) + " (" + e.RecordID + ") has no " +
		e.Field + ", needed for " + string(e.Action)
}

// Is makes errors.Is(err, ErrMissingField) match.
func (e *MissingError) Is(target error) bool { return target == ErrMissingField }

func quoted(s string) string { return "\"" + s + "\"" }

// DroppedNote is the note on a value an import left empty, with its code and the value as the file had
// it; every kind notes its dropped values through it. A value holding U+0000 is invalid_characters and
// never quoted, whatever else was wrong with it: no Postgres text holds the character, and the wire
// contract says such a note has no original.
func DroppedNote(field, code, original string) Note {
	if strings.ContainsRune(original, 0) {
		return Note{Field: field, Code: NoteInvalidCharacters}
	}
	return Note{Field: field, Code: code, Original: original}
}
