package crmlead

import "fmt"

// LostReasonCode says why a lead was lost, from a closed set; the person's own words stay beside it.
type LostReasonCode string

// The closed set, matching the CHECK on crm.crm_leads.lost_reason_code.
const (
	LostPrice               LostReasonCode = "price"
	LostCompetitor          LostReasonCode = "competitor"
	LostNoRequirement       LostReasonCode = "no_requirement"
	LostNotReachable        LostReasonCode = "not_reachable"
	LostWrongContact        LostReasonCode = "wrong_contact"
	LostCreditTerms         LostReasonCode = "credit_terms"
	LostProductNotAvailable LostReasonCode = "product_not_available"
	LostDuplicate           LostReasonCode = "duplicate"
	LostOther               LostReasonCode = "other"
)

// String returns the wire form.
func (c LostReasonCode) String() string { return string(c) }

// ParseLostReasonCode turns an untrusted string into a code, or [ErrInvalid].
func ParseLostReasonCode(raw string) (LostReasonCode, error) {
	switch c := LostReasonCode(raw); c {
	case LostPrice, LostCompetitor, LostNoRequirement, LostNotReachable, LostWrongContact,
		LostCreditTerms, LostProductNotAvailable, LostDuplicate, LostOther:
		return c, nil
	}
	return "", fmt.Errorf("%w: lost reason code %q not in catalogue", ErrInvalid, raw)
}
