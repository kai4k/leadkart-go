// Package bulkimport is the contract behind every bulk import endpoint (suppliers, products,
// batches, team members, leads, customer accounts, opening bills): the client parses the file,
// then sends it in chunks of at most [MaxRows] rows, each under the chain's 1 MiB body limit
// (httpmw.DefaultMaxBodyBytes), first as a dry run, then for real.
//
// Two landing modes share it. The workbook kinds (suppliers, products, batches, customer
// accounts, opening bills; ADR 0081) land per row: a commit writes the chunk's created and
// incomplete rows and holds its to-fix rows in the imports module's inbox, in one transaction
// ([DecodeLanding], [Triage], [Parents], [Ledger], [WriteLanded]). The strict kinds (users,
// leads) keep the all-or-nothing chunk below.
//
// A strict chunk is all-or-nothing. A dry run always answers 200 with a verdict per row and writes
// nothing. A commit answers 200 with the created ids when every row passes, otherwise 422
// import_chunk_refused with the same per-row results and nothing written. The caller sends
// X-Command-Id per chunk, so a chunk retried after a lost answer replays the stored 200; a commit
// without one is refused ([ErrCommandIDRequired]).
//
// This package holds what every kind shares: the request and its bounds ([Decode]), the
// per-row verdict builder ([Verdicts]), the 200 / 422 / 409 / 413 / 429 answers
// ([WriteResults], [WriteError]), the per-company budget ([Spend]) and the facts every chunk
// event carries ([ChunkFacts]). Each kind keeps its own row struct, row rules and row codes.
package bulkimport

import (
	"slices"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/humantext"
)

// route is one kind's bulk import route (POST).
type route struct {
	kind Kind
	path string
}

// routes are the bulk import routes, one per kind built: the one table the idempotency middleware's
// oversize answer ([AnswerOversized]) and every client (cmd/import-workbook) read. A new kind's
// route joins the list.
var routes = []route{
	{KindUsers, "/api/v1/users/bulk"},
	{KindSuppliers, "/api/v1/purchase/suppliers/bulk"},
	{KindProducts, "/api/v1/inventory/products/bulk"},
	{KindBatches, "/api/v1/inventory/batches/bulk"},
	{KindCustomerAccounts, "/api/v1/orders/customer-accounts/bulk"},
	{KindOpeningBills, "/api/v1/orders/opening-bills/bulk"},
}

// Paths is the bulk import routes' paths, a fresh slice on each call.
func Paths() []string {
	out := make([]string, 0, len(routes))
	for _, r := range routes {
		out = append(out, r.path)
	}
	return out
}

// PathOf is the bulk import route of kind; false for a kind with none (leads).
func PathOf(kind Kind) (string, bool) {
	for _, r := range routes {
		if r.kind == kind {
			return r.path, true
		}
	}
	return "", false
}

// MaxRows is the most rows one chunk carries.
const MaxRows = 500

// MaxFileNameRunes is the longest file name a chunk names, in runes.
const MaxFileNameRunes = 255

// Kind is what an import creates. The list is closed: [Kinds].
type Kind string

// The kinds, in the order the product lists them.
const (
	KindSuppliers        Kind = "suppliers"
	KindProducts         Kind = "products"
	KindBatches          Kind = "batches"
	KindUsers            Kind = "users"
	KindLeads            Kind = "leads"
	KindCustomerAccounts Kind = "customer_accounts"
	KindOpeningBills     Kind = "opening_bills"
)

var kinds = []Kind{KindSuppliers, KindProducts, KindBatches, KindUsers, KindLeads, KindCustomerAccounts, KindOpeningBills}

// Kinds is the closed list of kinds, a fresh copy on each call.
func Kinds() []Kind { return slices.Clone(kinds) }

// ParseKind is the kind s names exactly; false when s is none of [Kinds].
func ParseKind(s string) (Kind, bool) {
	k := Kind(s)
	return k, slices.Contains(kinds, k)
}

// Request is one chunk as the browser sends it. R is the kind's row struct; [Decode] reads it
// strictly (an unknown member anywhere is a 400).
type Request[R any] struct { // arch-test:bare-any-generic — R is the kind's row DTO; it is only decoded.
	// DryRun asks for the verdicts only: nothing is written and the answer is always 200.
	DryRun bool `json:"dry_run"`
	// ImportID is minted by the browser once per import and sent on every chunk of it.
	ImportID uuid.UUID `json:"import_id"`
	// FileName is the name of the file the rows came from, trimmed.
	FileName string `json:"file_name"`
	// LastChunk marks the import's final chunk.
	LastChunk bool `json:"last_chunk"`
	// Rows are the chunk's rows, 1 to [MaxRows]; a row's index in the answer is its place here.
	Rows []R `json:"rows"`
}

// Problem codes of the bulk endpoints (the error member of the RFC 9457 body).
const (
	// ErrCodeChunkRefused (422): a commit with at least one failing row; the body carries
	// the per-row results and nothing was written.
	ErrCodeChunkRefused = "import_chunk_refused"
	// ErrCodeRateLimited (429 + Retry-After): the company's bulk import budget is spent.
	ErrCodeRateLimited = "import_rate_limited"
	// ErrCodeTooLarge (413): the chunk's body is over the body limit.
	ErrCodeTooLarge = "import_chunk_too_large"
	// ErrCodeInvalidRequest (400): the body is not a chunk (malformed JSON, an unknown
	// member), or names its fields at fault: import_id, file_name, rows.
	ErrCodeInvalidRequest = "import_request_invalid"
	// ErrCodeConflict (409): the company changed under the commit (a unique violation);
	// a fresh dry run says which rows.
	ErrCodeConflict = "import_conflict"
	// ErrCodeCommandIDRequired (400): a commit (dry_run false) sent without X-Command-Id. The
	// field errors name the header: {"X-Command-Id": ["required"]}. Nothing was judged or written.
	ErrCodeCommandIDRequired = "import_command_id_required"
)

// CommandIDField is the key of the field error [ErrCodeCommandIDRequired] carries: the header.
const CommandIDField = "X-Command-Id"

// Codes of a request field ([ErrCodeInvalidRequest]) and of a row field, shared by every kind;
// a kind adds its own row codes (already_member, ...).
const (
	CodeRequired          = humantext.CodeRequired // a blank value
	CodeTooLong           = humantext.CodeTooLong  // a value over its length limit
	CodeInvalidCharacters = humantext.Code         // a value holding a refused character (U+0000)
	CodeInvalid           = "invalid"              // a value that is not of its kind (an email, a number)
	CodeDuplicateInImport = "duplicate_in_import"  // the value appears on an earlier row of the import
	CodeTooMany           = "too_many"             // more than [MaxRows] rows
)
