// Package company holds what Purchase states about the company it buys for: its tax identity as a
// purchase document or the ITC-04 return needs it.
package company

import "github.com/leadkart/leadkart-go/internal/common/completeness"

// fieldGSTIN is the company field a purchase needs and the missing_field problem names.
const fieldGSTIN = "gstin"

// ErrMissingGSTIN is matched (errors.Is) by the problem [GST.State] answers for a company without a GSTIN;
// the problem itself is a [*completeness.MissingError] naming the company. A domain package exports an Err
// sentinel (TestArch_PackageExportsErrSentinels), and callers match this one, not the kernel's.
var ErrMissingGSTIN = completeness.ErrMissingField

// GST is the company as a purchase document's tax needs it, as Identity records it now.
type GST struct {
	ID, Name string
	// StateCode is the GST state code of its GSTIN (the first two digits); "" when it has no GSTIN.
	StateCode string
}

// State is the company's GST state code, the tax heads of a purchase document are chosen by. A company
// without a GSTIN answers the [*completeness.MissingError] of purchasing (preflight M5): its state is
// unknown and it may not take input tax.
func (c GST) State() (string, error) {
	if c.StateCode == "" {
		return "", &completeness.MissingError{
			Kind: completeness.KindCompany, RecordID: c.ID, RecordName: c.Name, Field: fieldGSTIN, Action: completeness.ActionPurchasing,
		}
	}
	return c.StateCode, nil
}
