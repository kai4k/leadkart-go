package settlement

// The apply-credit refusal vocabulary (RFC 9457 `error` codes). Defined once here; Orders
// and Purchase answer these strings and never respell them (apply-credit spec 2026-12-14).
const (
	CodeExceedsCredit         = "exceeds_credit"
	CodeExceedsOutstanding    = "exceeds_outstanding"
	CodeNotSameParty          = "not_same_party"
	CodeTargetNotOpen         = "target_not_open"
	CodeSourceNotCredit       = "source_not_credit"
	CodeAlreadyReversed       = "already_reversed"
	CodeReversalNotReversible = "reversal_not_reversible"
	CodeAppliedBeforeDocument = "applied_before_document"
	CodeAlreadyCancelled      = "already_cancelled"
	CodeNothingToApply        = "nothing_to_apply"
	CodeImportNotFound        = "import_not_found"
	// CodePaymentDuplicateReference: money received or paid with a reference (UTR, cheque number) the company has
	// already recorded on its side (a customer receipt in Orders, a supplier payment in Purchase); 409.
	CodePaymentDuplicateReference = "payment_duplicate_reference"
)
