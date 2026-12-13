package command

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/gst"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/pan"
	"github.com/leadkart/leadkart-go/internal/common/phone"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// ImportCustomerRow is one row of the customers kind (workbook v1, the Customers sheet), as the importer
// sends it: every value a string, parsed here. The same sheet row also lands as a customer_accounts row
// in Orders (credit terms), under the same key.
type ImportCustomerRow struct {
	Key                string `json:"source_key"`
	Name               string `json:"name"`
	ContactPerson      string `json:"contact_person,omitzero"`
	AddressLine1       string `json:"address_line1,omitzero"`
	AddressLine2       string `json:"address_line2,omitzero"`
	City               string `json:"city,omitzero"`
	District           string `json:"district,omitzero"`
	Pincode            string `json:"pincode,omitzero"`
	State              string `json:"state,omitzero"`
	GSTIN              string `json:"gstin,omitzero"`
	PAN                string `json:"pan,omitzero"`
	DrugLicenceNumbers string `json:"drug_licence_numbers,omitzero"`
	Phone              string `json:"phone,omitzero"`
	Email              string `json:"email,omitzero"`
	BusinessType       string `json:"business_type,omitzero"`
	MedicineSystem     string `json:"medicine_system,omitzero"`
	// OwnerMobile and OwnerEmail name the team member who owns the customer (lane OW): their mobile and
	// sign-in email, either or both. Never a hold: see import_customer_owners.go.
	OwnerMobile string `json:"owner_mobile,omitzero"`
	OwnerEmail  string `json:"owner_email,omitzero"`
}

// SourceKey is the row's source key, as sent (bulkimport.Keyed).
func (r ImportCustomerRow) SourceKey() string { return r.Key }

// Label is the customer's name (bulkimport.Keyed).
func (r ImportCustomerRow) Label() string { return r.Name }

// The row members a reason or a note names.
const (
	fieldName    = "name"
	fieldPhone   = "phone"
	fieldPincode = "pincode"
	fieldState   = "state"
	fieldGSTIN   = "gstin"
)

// notePhoneSharedBlanked is the note of a row that landed without its phone because another row or customer
// kept it (rule 4 for phones, owner 2026-12-14).
const notePhoneSharedBlanked = "phone_shared_blanked"

// customerRow is a row after the row rules: the profile it lands with, the values it dropped (notes), and
// why it cannot land (reasons; then it is to fix).
type customerRow struct {
	profile crmlead.Profile
	notes   []completeness.Note
	reasons []bulkimport.Reason
}

// normaliseCustomer applies the kind's row rules to a row Triage left undecided. A name over the bound
// (too_long), or one holding NUL (invalid_characters), is to fix; every other value that cannot be kept is
// left empty with a note (the customer lands without it, incomplete when it is a gap field).
func normaliseCustomer(r ImportCustomerRow) customerRow {
	var c customerRow
	name := strings.TrimSpace(r.Name)
	switch err := textlimit.Chars(fieldName, name, crmlead.CustomerTextMax); {
	case err == nil:
		c.profile.ContactName = name
	case textlimit.NoNUL(fieldName, name) != nil:
		c.reasons = append(c.reasons, bulkimport.Reason{Code: bulkimport.CodeInvalidCharacters, Field: fieldName})
	default:
		c.reasons = append(c.reasons, bulkimport.Reason{Code: bulkimport.CodeTooLong, Field: fieldName})
	}
	c.profile.ContactPerson = c.text("contact_person", r.ContactPerson, crmlead.CustomerTextMax)
	c.profile.AddressLine1 = c.text("address_line1", r.AddressLine1, crmlead.CustomerTextMax)
	c.profile.AddressLine2 = c.text("address_line2", r.AddressLine2, crmlead.CustomerTextMax)
	c.profile.DrugLicenceNumbers = c.text("drug_licence_numbers", r.DrugLicenceNumbers, crmlead.CustomerTextMax)
	c.profile.City = c.text("city", r.City, 0)
	c.profile.District = c.text("district", r.District, 0)
	c.phone(r.Phone)
	c.pincode(r.Pincode)
	c.gstinAndState(r.GSTIN, r.State)
	c.profile.Extra.PanNumber = c.parsed("pan", strings.ToUpper(strings.TrimSpace(r.PAN)), func(s string) (string, error) {
		n, err := pan.New(s)
		return n.String(), err
	})
	c.profile.Extra.Email = c.parsed("email", strings.TrimSpace(r.Email), func(s string) (string, error) {
		a, err := email.New(s)
		return a.String(), err
	})
	c.profile.Extra.HasPan = c.profile.Extra.PanNumber != ""
	c.profile.HasGst = c.profile.GSTIN != ""
	c.profile.HasDrugLicence = c.profile.DrugLicenceNumbers != ""
	c.profile.BusinessType = crmlead.BusinessType(c.choice("business_type", r.BusinessType, businessTypes))
	c.profile.MedicineSystem = crmlead.MedicineSystem(c.choice("medicine_system", r.MedicineSystem, medicineSystems))
	return c
}

// note records a value dropped (completeness.DroppedNote: one holding U+0000 is invalid_characters, never
// quoted).
func (c *customerRow) note(field, code, original string) {
	c.notes = append(c.notes, completeness.DroppedNote(field, code, original))
}

// text is a trimmed optional text, or "" with a note when it holds NUL or is over max characters (max 0: no
// bound).
func (c *customerRow) text(field, raw string, maxChars int) string {
	s := strings.TrimSpace(raw)
	switch {
	case textlimit.NoNUL(field, s) != nil:
		c.note(field, completeness.NoteInvalidCharacters, "")
		return ""
	case maxChars > 0 && utf8.RuneCountInString(s) > maxChars:
		c.note(field, completeness.NoteTooLong, s)
		return ""
	}
	return s
}

// parsed is s in parse's canonical form, or "" with an invalid note when parse refuses it.
func (c *customerRow) parsed(field, s string, parse func(string) (string, error)) string {
	if s == "" {
		return ""
	}
	v, err := parse(s)
	if err != nil {
		c.note(field, completeness.NoteInvalid, s)
		return ""
	}
	return v
}

func (c *customerRow) phone(raw string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return
	}
	n, ok := phone.ParseIndianMobile(s)
	if !ok {
		c.note(fieldPhone, completeness.NoteInvalid, s)
		return
	}
	c.profile.PhoneE164 = n.String()
}

// pincode keeps a six-digit Indian PIN ("302 001" reads as 302001); else "" with a note.
func (c *customerRow) pincode(raw string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return
	}
	pin := strings.ReplaceAll(s, " ", "")
	if !crmlead.ValidPincode(pin) {
		c.note(fieldPincode, completeness.NoteInvalid, s)
		return
	}
	c.profile.Pincode = pin
}

// gstinAndState keeps a valid GSTIN (else "" with a note) and takes the state from it; without one the State
// column decides (a name, a former name, an alpha or a GST code). A State cell that is unknown, or that names
// another state than the GSTIN's, is noted (quoting the trimmed cell); the GSTIN wins. No state at all is a
// gap (state_code).
func (c *customerRow) gstinAndState(rawGSTIN, rawState string) {
	if g := strings.ToUpper(strings.TrimSpace(rawGSTIN)); g != "" {
		n, err := gst.New(g)
		if err != nil {
			c.note(fieldGSTIN, completeness.NoteInvalid, g)
		} else {
			c.profile.GSTIN = n.String()
			if s, err := gststate.CurrentByCode(fmt.Sprintf("%02d", n.StateCode())); err == nil {
				c.profile.StateCode = s.GSTCode
			}
		}
	}
	st := strings.TrimSpace(rawState)
	if st == "" {
		return
	}
	s, ok := gststate.Resolve(st)
	switch {
	case !ok || (c.profile.StateCode != "" && s.GSTCode != c.profile.StateCode):
		c.note(fieldState, completeness.NoteInvalid, st)
	case c.profile.StateCode == "":
		c.profile.StateCode = s.GSTCode
	}
}

// businessTypes and medicineSystems map a cell, compared as [bulkimport.ChoiceKey] reads it, to CRM's value.
//
//nolint:gochecknoglobals // read-only tables
var (
	businessTypes   = map[string]string{"pcd": string(crmlead.BusinessTypePCD), "thirdparty": string(crmlead.BusinessTypeThirdParty), "thirdpartymanufacturing": string(crmlead.BusinessTypeThirdParty)}
	medicineSystems = map[string]string{"allopathic": string(crmlead.MedicineSystemAllopathic), "allopathy": string(crmlead.MedicineSystemAllopathic), "ayurvedic": string(crmlead.MedicineSystemAyurvedic), "ayurveda": string(crmlead.MedicineSystemAyurvedic)}
)

// choice is the value of raw in table, or "" with a note when it names none.
func (c *customerRow) choice(field, raw string, table map[string]string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	v, ok := table[bulkimport.ChoiceKey(s)]
	if !ok {
		c.note(field, completeness.NoteInvalid, s)
		return ""
	}
	return v
}
