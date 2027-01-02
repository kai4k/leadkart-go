package crmlead

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
	// Channel and Campaign say where the lead came from; "" clears one.
	Channel, Campaign *string
	// Email and PanNumber live in [ExtraProfile]; "" clears one.
	Email, PanNumber *string
	// Tags replaces the tags. CustomFields sets the fields it names and keeps the others; "" clears one.
	Tags         *[]string
	CustomFields *map[string]string
}

// IsEmpty reports whether the patch names no field at all.
func (p ProfilePatch) IsEmpty() bool { return p == ProfilePatch{} }

// NewManual constructs a lead a person typed in (LB-3): [New] plus the rule that a hand-entered lead
// has a valid pincode, which the web needs to place it on the route. Purchased leads may arrive with
// a partial profile; a hand-entered one may not.
func NewManual(id ID, tenantID tenancy.ID, p Profile, createdByMembershipID string, now time.Time) (*CrmLead, error) {
	if !pincodePattern.MatchString(p.Pincode) {
		return nil, fmt.Errorf("%w: %w: pincode %q must match %s", ErrInvalid, ErrPincodeInvalid, p.Pincode, pincodeRegex)
	}
	p = p.trimmed()
	p.Extra.HasPan = p.Extra.PanNumber != ""
	if err := validateBilling(p, true, true); err != nil {
		return nil, err
	}
	if err := fixByGSTIN(&p, true, true); err != nil {
		return nil, err
	}
	l, err := build(id, tenantID, p, createdByMembershipID, now)
	if err != nil {
		return nil, err
	}
	l.record(Registered{LeadID: id, TenantID: tenantID, Source: RegisteredManual, Stage: l.stage, At: now})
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
	if l.stage == StageMerged {
		return false, ErrMerged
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
		{&next.Extra.Email, patch.Email}, {&next.Extra.PanNumber, patch.PanNumber},
		{&next.Channel, patch.Channel}, {&next.Campaign, patch.Campaign},
	} {
		if f.in != nil {
			*f.dst = *f.in
		}
	}
	if patch.Tags != nil {
		next.Tags = *patch.Tags
	}
	if patch.CustomFields != nil {
		next.CustomFields = mergeCustomFields(next.CustomFields, *patch.CustomFields)
	}
	next = next.trimmed() // the one normalisation of New and the edit (trim; GSTIN upper case)
	unsetRemovedRegistrations(&next, l.profile)
	if err := settleBilling(&next, patch); err != nil {
		return false, err
	}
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
	phoneChanged := next.PhoneE164 != l.profile.PhoneE164
	l.profile = next
	l.profileUpdatedAt = now
	l.profileUpdatedByMembershipID = by
	if phoneChanged {
		l.recordCustomerPhone(now)
	}
	return true, nil
}

// settleBilling checks the billing fields patch names and makes next's state and PAN agree with its
// GSTIN, when the patch touches any of the three.
func settleBilling(next *Profile, patch ProfilePatch) error {
	if patch.PanNumber != nil {
		next.Extra.HasPan = next.Extra.PanNumber != ""
	}
	if err := validateBilling(*next, patch.PanNumber != nil, patch.Email != nil); err != nil {
		return err
	}
	if patch.GSTIN == nil && patch.StateCode == nil && patch.PanNumber == nil {
		return nil
	}
	return fixByGSTIN(next, patch.StateCode != nil, patch.PanNumber != nil)
}

// unsetRemovedRegistrations takes a removed number's flag with it ([Profile.trimmed] only ever sets one).
func unsetRemovedRegistrations(next *Profile, was Profile) {
	if next.GSTIN == "" && was.GSTIN != "" {
		next.HasGst = false
	}
	if next.DrugLicenceNumbers == "" && was.DrugLicenceNumbers != "" {
		next.HasDrugLicence = false
	}
}

// sameProfile compares the fields a patch can touch.
func sameProfile(a, b Profile) bool {
	return a.ContactName == b.ContactName && a.PhoneE164 == b.PhoneE164 && a.City == b.City &&
		a.District == b.District && a.StateCode == b.StateCode && a.Pincode == b.Pincode &&
		a.BusinessType == b.BusinessType && a.MedicineSystem == b.MedicineSystem &&
		a.GSTIN == b.GSTIN && a.AddressLine1 == b.AddressLine1 && a.AddressLine2 == b.AddressLine2 &&
		a.DrugLicenceNumbers == b.DrugLicenceNumbers && a.ContactPerson == b.ContactPerson &&
		a.Extra.Email == b.Extra.Email && a.Extra.PanNumber == b.Extra.PanNumber &&
		a.Channel == b.Channel && a.Campaign == b.Campaign &&
		slices.Equal(a.Tags, b.Tags) && maps.Equal(a.CustomFields, b.CustomFields)
}

// ProfileUpdatedAt is when the contact or profile was last edited by hand; zero when never.
func (l *CrmLead) ProfileUpdatedAt() time.Time { return l.profileUpdatedAt }

// ProfileUpdatedByMembershipID is who made that edit; empty when never edited.
func (l *CrmLead) ProfileUpdatedByMembershipID() string { return l.profileUpdatedByMembershipID }
