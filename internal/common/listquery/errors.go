package listquery

// The codes a list query is refused with (exact, ADR 00NN). A range field's codes are built by
// [FromCode], [ToCode], [RangeCode], [MinCode] and [MaxCode].
const (
	CodeInvalidSort         = "invalid_sort"
	CodeSortNotOffered      = "sort_not_offered"
	CodeTooManyValues       = "too_many_values"
	CodeInvalidFilter       = "invalid_filter"
	CodePhoneQueryTooShort  = "phone_query_too_short"
	CodeSearchQueryTooShort = "search_query_too_short"
	CodeSearchQueryTooLong  = "search_query_too_long"
)

// FromCode is the code of a date range's unreadable `<field>_from`: `invalid_<field>_from`.
func FromCode(field string) string { return "invalid_" + field + "_from" }

// ToCode is the code of a date range's unreadable `<field>_to`: `invalid_<field>_to`.
func ToCode(field string) string { return "invalid_" + field + "_to" }

// RangeCode is the code of a range whose end is before its start: `invalid_<field>_range`.
func RangeCode(field string) string { return "invalid_" + field + "_range" }

// MinCode is the code of an amount range's unreadable `<field>_min`: `invalid_<field>_min`.
func MinCode(field string) string { return "invalid_" + field + "_min" }

// MaxCode is the code of an amount range's unreadable `<field>_max`: `invalid_<field>_max`.
func MaxCode(field string) string { return "invalid_" + field + "_max" }

// Error is a refused list query: Code is the problem's machine code, Detail the sentence a person
// reads. Error() is the detail.
type Error struct{ Code, Detail string }

func (e *Error) Error() string { return e.Detail }

func refuse(code, detail string) *Error { return &Error{Code: code, Detail: detail} }
