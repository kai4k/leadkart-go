package command

import (
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
)

// ImportCustomerAccountRow is one row of a customer_accounts chunk (workbook v1, the Customers sheet's
// credit columns), as the browser sends it: every value a string, parsed here (ruling 14). The
// customer's own profile is the customers kind's row (CRM); this row names the customer by the same
// source key and sets its credit terms.
type ImportCustomerAccountRow struct {
	Key         string `json:"source_key"`
	CreditLimit string `json:"credit_limit"`
	TermsDays   string `json:"terms_days"`
}

// SourceKey is the row's source key, as sent.
func (r ImportCustomerAccountRow) SourceKey() string { return r.Key }

// Label is the row's name for Triage, never empty: the credit row has no name cell (the customer's
// name is the customers row's).
func (r ImportCustomerAccountRow) Label() string { return "customer account" }

// The credit row's members a note names.
const (
	fieldSourceKey   = "source_key"
	fieldCreditLimit = "credit_limit"
	fieldTermsDays   = "terms_days"
)

// accountRow is a row after the row rules: the terms and limit it lands with and the values it dropped
// (notes). A value that cannot be kept is left empty with a note: the account lands on the company
// default for it.
type accountRow struct {
	termsDays  *int
	limitPaise *int64
	notes      []completeness.Note
}

// readAccount applies the kind's row rules to a row Triage left undecided: the credit limit (rupees, at
// most 2 decimals, not negative) and the terms ([customeraccount.ParseTermsDays], the account's one
// bound).
func readAccount(r ImportCustomerAccountRow) accountRow {
	var a accountRow
	if s := strings.TrimSpace(r.CreditLimit); s != "" {
		if paise, ok := bulkimport.ParseRupees(s); ok && paise >= 0 {
			a.limitPaise = &paise
		} else {
			a.notes = append(a.notes, completeness.DroppedNote(fieldCreditLimit, completeness.NoteInvalid, s))
		}
	}
	if s := strings.TrimSpace(r.TermsDays); s != "" {
		if days, bad := customeraccount.ParseTermsDays(s); bad == nil {
			a.termsDays = &days
		} else {
			a.notes = append(a.notes, completeness.DroppedNote(fieldTermsDays, completeness.NoteInvalid, s))
		}
	}
	return a
}
