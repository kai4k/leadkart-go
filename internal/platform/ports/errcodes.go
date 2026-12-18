package ports

// Error-code wire constants (coding-standards.md "no magic strings"),
// snake_case matching the identity module.
const (
	ErrCodeInvalidBody               = "invalid_body"
	ErrCodeInvalidLeadForm           = "invalid_lead_form"
	ErrCodeInvalidCallOutcome        = "invalid_call_outcome"
	ErrCodeInvalidTenantID           = "invalid_tenant_id"
	ErrCodeInvalidContactID          = "invalid_contact_id"
	ErrCodeInvalidLeadID             = "invalid_lead_id"
	ErrCodeInvalidCursor             = "invalid_cursor"
	ErrCodeContactNotFound           = "contact_not_found"
	ErrCodeContactAlreadyTerminal    = "contact_already_terminal"
	ErrCodeLeadNotFound              = "lead_not_found"
	ErrCodeLeadSoldOut               = "lead_sold_out"
	ErrCodeAlreadyOwned              = "already_owned"
	ErrCodePurchasePending           = "purchase_pending"
	ErrCodeLeadInCrm                 = "lead_in_crm"
	ErrCodeAssignNotAllowed          = "assign_not_allowed"
	ErrCodeAssigneeNotEligible       = "assignee_not_eligible"
	ErrCodePurchaseNotFound          = "purchase_not_found"
	ErrCodeNotPending                = "not_pending"
	ErrCodeContactDuplicate          = "contact_duplicate"
	ErrCodeContactNotEditable        = "contact_not_editable"
	ErrCodeDoNotContact              = "do_not_contact"
	ErrCodeWriteConflict             = "write_conflict"
	ErrCodeInternalError             = "internal_error"
	ErrCodeMembershipContextRequired = "membership_context_required"
)
