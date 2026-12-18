package bulkimport

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// MaxSourceKeyRunes is the longest source key, in runes (the spec: an opaque string up to 200
// characters, kept stable by the exporter). Go compares keys exactly.
const MaxSourceKeyRunes = 200

// SourceKeyCode is the reason code of a source key no ledger can hold, or "" for one it can: blank
// ([CodeRequired]), over [MaxSourceKeyRunes] runes ([CodeTooLong]), or holding U+0000, which no
// Postgres text value holds ([CodeInvalidCharacters]). [Triage] refuses such a key as the row's own
// problem, [Parents.Link] such a parent key as the link cell's; the ledger never reads or stores one.
func SourceKeyCode(key string) string {
	switch {
	case strings.TrimSpace(key) == "":
		return CodeRequired
	case utf8.RuneCountInString(key) > MaxSourceKeyRunes:
		return CodeTooLong
	case textlimit.NoNUL(FieldSourceKey, key) != nil:
		return CodeInvalidCharacters
	}
	return ""
}

// MaxAssumeKeys is the most keys one request's assume_keys carries, all kinds together: a full
// chunk's worst case, a Batches chunk naming a parent in each of its two link columns on every row
// (product, manufacturer) and repeating a key of its own sheet on every row.
const MaxAssumeKeys = 3 * MaxRows

// LandsPerRow reports whether k lands row by row (ADR 0081): the workbook kinds. users keeps the
// all-or-nothing contract.
func (k Kind) LandsPerRow() bool {
	switch k {
	case KindSuppliers, KindProducts, KindBatches, KindCustomers, KindLeads, KindLeadFollowUps, KindCustomerAccounts, KindOpeningReceivables, KindOpeningPayables:
		return true
	}
	return false
}

// State is where a row of a per-row kind landed.
type State string

// The four states every row ends in (the spec's "How rows land").
const (
	// StateCreated: a real record, complete.
	StateCreated State = "created"
	// StateIncomplete: a real record with missing fields listed on it.
	StateIncomplete State = "incomplete"
	// StateAlreadyThere: its source key was imported before; skipped.
	StateAlreadyThere State = "already_there"
	// StateToFix: it could not be placed; a commit holds it in the Import inbox.
	StateToFix State = "to_fix"
)

// Reason codes of a to-fix row, beside [CodeRequired], [CodeTooLong] and [CodeInvalid] (a field's
// value) and the kind's own.
const (
	// CodeDuplicateInWorkbook: the source key is on an earlier row of this import (this chunk, an
	// earlier chunk claimed it, or the dry run assumes it): the first row wins.
	CodeDuplicateInWorkbook = "duplicate_in_workbook"
	// CodeClashesWith: a uniqueness clash with a record of another source key (same SKU, GSTIN,
	// batch number under the product); the reason names the field and the record.
	CodeClashesWith = "clashes_with"
	// CodeWaitingFor: the parent the row links to is missing or to fix; the reason names it.
	CodeWaitingFor = "waiting_for"
	// CodeParentDismissed: the parent the row waited for was dismissed from the inbox.
	CodeParentDismissed = "parent_dismissed"
	// CodeNotWhole: a whole number (opening stock) with a fraction; never rounded. A note since 2026-12-14
	// (the batch lands with no stock), no longer a reason to hold the row.
	CodeNotWhole = "not_whole"
)

// Ref names a row of a kind by its source key: a parent link, or the row a duplicate repeats.
type Ref struct {
	Kind      Kind   `json:"kind"`
	SourceKey string `json:"source_key"`
}

// Reason is why a row is to fix.
type Reason struct {
	Code string `json:"code"`
	// Field is the row member at fault, when one is.
	Field string `json:"field,omitzero"`
	// Ref is the row the reason links to (waiting_for, duplicate_in_workbook).
	Ref *Ref `json:"ref,omitzero"`
	// RecordID is the record the row clashes with (clashes_with).
	RecordID string `json:"record_id,omitzero"`
}

// Landed is one row's outcome, as the answer carries it.
type Landed struct {
	// Index is the row's place in the chunk's rows, from 0.
	Index     int    `json:"index"`
	SourceKey string `json:"source_key"`
	State     State  `json:"state"`
	// ID is the record's id: the one created (a commit), or the one already there.
	ID string `json:"id,omitzero"`
	// AssigneeMembershipID is the member a customer row was given to (lane OW: the member its Owner email or
	// Owner mobile names), on a dry run as on the commit; empty for none and for every other kind.
	AssigneeMembershipID string `json:"assignee_membership_id,omitzero"`
	// MissingFields are the record's gaps and what each blocks (incomplete rows): the record DTOs'
	// missing_fields shape (completeness.GapsOf).
	MissingFields []completeness.Gap `json:"missing_fields,omitzero"`
	// Reasons say why a row is to fix.
	Reasons []Reason `json:"reasons,omitzero"`
	// Notes say what Go did to values it could not keep (an invalid optional field left empty).
	Notes []completeness.Note `json:"notes,omitzero"`
	// Takes are the unique values a created or incomplete row takes ([TakenValue]): a later chunk of the
	// import sends each back in assume_taken, with this row's source key, unless an earlier row took it.
	Takes []string `json:"takes,omitzero"`
}

// Names reports whether the row's reasons or notes name field: a kind adds a note only for a field
// nothing names yet.
func (l Landed) Names(field string) bool {
	return slices.ContainsFunc(l.Reasons, func(r Reason) bool { return r.Field == field }) ||
		slices.ContainsFunc(l.Notes, func(n completeness.Note) bool { return n.Field == field })
}

// Actor is who lands rows: a member of the company, or a LeadKart operator importing through an
// impersonation session (ADR 0076; the operator has no membership in the company, so the person id
// is recorded instead, ADR 0080 precedent). Exactly one is set.
type Actor struct {
	MembershipID     uuid.UUID `json:"membership_id,omitzero"`
	OperatorPersonID uuid.UUID `json:"operator_person_id,omitzero"`
}

// LandingRequest is one chunk of a per-row kind. R is the kind's row struct; bulkimporthttp.DecodeLanding reads
// it strictly (an unknown member anywhere is a 400).
type LandingRequest[R any] struct { // arch-test:bare-any-generic — R is the kind's row DTO; it is only decoded.
	// DryRun asks for each row's state only: nothing is written.
	DryRun bool `json:"dry_run"`
	// ImportID is Go's: minted on the sheet's first dry run (sent without one) and sent on every
	// later chunk of the sheet. A commit must send it.
	ImportID uuid.UUID `json:"import_id,omitzero"`
	// FileName is the name of the file the rows came from, trimmed.
	FileName string `json:"file_name"`
	// LastChunk marks the import's final chunk.
	LastChunk bool `json:"last_chunk"`
	// AssumeKeys (dry runs only) are the keys this run is taken to have landed, per kind: rows of
	// earlier sheets (a link to one counts as resolved) and of earlier chunks of this sheet (a repeat
	// is duplicate_in_workbook). At most [MaxAssumeKeys] in all.
	AssumeKeys map[Kind][]string `json:"assume_keys,omitzero"`
	// AssumeTaken (dry runs and commits) are the unique values earlier chunks of this import took, each
	// with the source key of the row that took it first, as their answers' takes named them ([Taken]): a
	// row of this chunk that takes one again clashes with that row (clashes_with, ref). At most
	// [MaxAssumeTaken].
	AssumeTaken map[string]string `json:"assume_taken,omitzero"`
	// Rows are the chunk's rows, 1 to [MaxRows]; a row's index in the answer is its place here.
	Rows []R `json:"rows"`
}

// LandingResult is a chunk's answer: the import and every row's outcome, in row order. Skipped is the
// released rows a cascade retry left in the inbox (closed, edited or no longer a row since the release):
// never on the wire, it is for the subscriber that owns the log, one Warn per row.
type LandingResult struct {
	ImportID uuid.UUID
	Rows     []Landed
	Skipped  []SkippedRow
}
