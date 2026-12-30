package ports

// Closed catalogue of the generic error codes the Purchase HTTP layer emits. Wire-stable. The codes of
// domain refusals live beside their sentinels in error_responses.go.
const (
	errCodeInvalidBody   = "invalid_body"
	errCodeInvalidID     = "invalid_id"
	errCodeInvalidCursor = "invalid_cursor"
	errCodeInvalidFilter = "invalid_filter"
	// errCodeInvalidMissingFilter is a ?missing= value that names no gap (the code every module answers).
	errCodeInvalidMissingFilter = "invalid_missing_filter"
	errCodeInvalidDate          = "invalid_date"
	errCodeDateInFuture         = "date_in_future"
	errCodeDirectNotAllowed     = "direct_receipt_not_allowed"
	errCodeForbidden            = "forbidden"
	errCodeUnauthenticated      = "unauthenticated"
	errCodeInternalError        = "internal_error"
	// errCodeValidationFailed is a refused body member, keyed in errors (a goods-receipt line: lines[i].field).
	errCodeValidationFailed = "validation_failed"
	// errCodeLicenceRequired keys a licence a supplier's kind needs and the request lacks (errors.drug_licence, errors.mfg_licence).
	errCodeLicenceRequired = "licence_required"

	// the lists' search box (`q`), the identity directory's codes
	errCodeSearchQueryTooShort = "search_query_too_short"
	errCodeSearchQueryTooLong  = "search_query_too_long"
)
