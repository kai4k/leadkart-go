package crmlead

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The refusals of a hand-entered or edited profile, one per field the web marks. Each is wrapped
// together with [ErrInvalid], so a caller can branch on the field or on the family.
var (
	ErrContactNameRequired   = errors.New("contact name required")
	ErrPhoneInvalid          = errors.New("phone invalid")
	ErrPincodeInvalid        = errors.New("pincode invalid")
	ErrStateCodeInvalid      = errors.New("state code invalid")
	ErrBusinessTypeInvalid   = errors.New("business type invalid")
	ErrMedicineSystemInvalid = errors.New("medicine system invalid")
)

// ErrPhoneTaken is returned when a hand-entered lead's phone is already held by another lead of the
// company and the database's own guard caught it (two creates racing). The command-side check
// answers with the holder; this is the same refusal without one.
var ErrPhoneTaken = errors.New("crm lead: phone already held by another lead")

// ProfilePatch is a partial edit of a lead's contact and profile (LB-4). A nil field is left as it
// is; a non-nil one is set, so an optional text field can be cleared by sending "".
type ProfilePatch struct {
	ContactName    *string
	PhoneE164      *string
	City           *string
	District       *string
	StateCode      *string // a GST state code; "" clears it
	Pincode        *string
	BusinessType   *BusinessType
	MedicineSystem *MedicineSystem
	// The customer-profile columns (Ruling 11); "" clears one.
	GSTIN, AddressLine1, AddressLine2, DrugLicenceNumbers, ContactPerson *string
}

// IsEmpty reports whether the patch names no field at all.
func (p ProfilePatch) IsEmpty() bool { return p == ProfilePatch{} }

// NewManual constructs a lead a person typed in (LB-3): [New] plus the rule that a hand-entered lead
// has a valid pincode, which the web needs to place it on the route. Purchased leads may arrive with
// a partial profile; a hand-entered one may not.
func NewManual(id ID, tenantID tenant.ID, p Profile, createdByMembershipID string, now time.Time) (*CrmLead, error) {
	if !pincodePattern.MatchString(p.Pincode) {
		return nil, fmt.Errorf("%w: %w: pincode %q must match %s", ErrInvalid, ErrPincodeInvalid, p.Pincode, pincodeRegex)
	}
	l, err := build(id, tenantID, p, createdByMembershipID, now)
	if err != nil {
		return nil, err
	}
	l.record(Registered{LeadID: id, TenantID: tenantID, Source: RegisteredManual, Stage: l.stage, Phone: l.profile.PhoneE164, At: now})
	return l, nil
}

// UpdateProfile applies a partial edit to the lead's contact and profile and reports whether
// anything changed. An unchanged lead is not stamped. Allowed in every stage: a converted lead is a
// customer whose phone still needs correcting, and stage and temperature have their own transitions.
// A refused edit changes nothing.
func (l *CrmLead) UpdateProfile(patch ProfilePatch, by string, now time.Time) (bool, error) {
	if err := validateUUIDString("changed-by membership id", strings.TrimSpace(by)); err != nil {
		return false, err
	}
	next := l.profile
	if patch.BusinessType != nil {
		next.BusinessType = *patch.BusinessType
	}
	if patch.MedicineSystem != nil {
		next.MedicineSystem = *patch.MedicineSystem
	}
	for _, f := range []struct{ dst, in *string }{
		{&next.ContactName, patch.ContactName}, {&next.PhoneE164, patch.PhoneE164}, {&next.City, patch.City},
		{&next.District, patch.District}, {&next.StateCode, patch.StateCode}, {&next.Pincode, patch.Pincode},
		{&next.GSTIN, patch.GSTIN}, {&next.AddressLine1, patch.AddressLine1}, {&next.AddressLine2, patch.AddressLine2},
		{&next.DrugLicenceNumbers, patch.DrugLicenceNumbers}, {&next.ContactPerson, patch.ContactPerson},
	} {
		if f.in != nil {
			*f.dst = *f.in
		}
	}
	next = next.trimmed() // the one normalisation of New and the edit (trim; GSTIN upper case)
	if err := validateProfile(next, l.phonePolicyOf()); err != nil {
		return false, err
	}
	if patch.PhoneE164 != nil && next.PhoneE164 == "" && l.profile.PhoneE164 != "" {
		return false, fmt.Errorf("%w: %w: a lead keeps its phone", ErrInvalid, ErrPhoneInvalid)
	}
	if patch.Pincode != nil && next.Pincode == "" && l.profile.Pincode != "" {
		return false, fmt.Errorf("%w: %w: a lead keeps its pincode", ErrInvalid, ErrPincodeInvalid)
	}
	if sameProfile(next, l.profile) {
		return false, nil
	}
	if now.IsZero() {
		return false, fmt.Errorf("%w: now required", ErrInvalid)
	}
	phoneMoved := next.PhoneE164 != l.profile.PhoneE164
	l.profile = next
	l.profileUpdatedAt = now
	l.profileUpdatedByMembershipID = by
	if phoneMoved {
		l.record(PhoneChangedEvent{LeadID: l.id, TenantID: l.tenantID, Phone: next.PhoneE164, At: now})
	}
	return true, nil
}

// sameProfile compares the fields a patch can touch.
func sameProfile(a, b Profile) bool {
	return a.ContactName == b.ContactName && a.PhoneE164 == b.PhoneE164 && a.City == b.City &&
		a.District == b.District && a.StateCode == b.StateCode && a.Pincode == b.Pincode &&
		a.BusinessType == b.BusinessType && a.MedicineSystem == b.MedicineSystem &&
		a.GSTIN == b.GSTIN && a.AddressLine1 == b.AddressLine1 && a.AddressLine2 == b.AddressLine2 &&
		a.DrugLicenceNumbers == b.DrugLicenceNumbers && a.ContactPerson == b.ContactPerson
}

// ProfileUpdatedAt is when the contact or profile was last edited by hand; zero when never.
func (l *CrmLead) ProfileUpdatedAt() time.Time { return l.profileUpdatedAt }

// ProfileUpdatedByMembershipID is who made that edit; empty when never edited.
func (l *CrmLead) ProfileUpdatedByMembershipID() string { return l.profileUpdatedByMembershipID }
