package customeraccount

import (
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// MaxTermsDays is the longest credit terms an account may set, in days: the one bound of the
// create-and-update path ([Account.Change]), the import's account ([NewImported]) and the import row
// reader ([ParseTermsDays]). The column's CHECK mirrors it.
const MaxTermsDays = 365

// FieldError is a cell the rule refuses: the code is the import's reason code for it
// ([bulkimport.CodeInvalid]).
type FieldError struct{ Code string }

// Error describes the refusal.
func (e *FieldError) Error() string { return "customer account: terms: " + e.Code }

// ParseTermsDays reads a terms cell: whole days, 0 to [MaxTermsDays], a trailing ".0" allowed. A blank
// cell is the caller's to judge before it asks (it means "no terms set"); anything else that is not
// such a number is a [FieldError].
func ParseTermsDays(s string) (int, *FieldError) {
	n, ok := bulkimport.ParseWhole(strings.TrimSpace(s))
	if !ok || n < 0 || n > MaxTermsDays {
		return 0, &FieldError{Code: bulkimport.CodeInvalid}
	}
	return int(n), nil
}

// termsInRange reports whether days is a bound-respecting terms value.
func termsInRange(days int) bool { return days >= 0 && days <= MaxTermsDays }
