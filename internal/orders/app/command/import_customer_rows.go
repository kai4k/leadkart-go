package command

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/gst"
	"github.com/leadkart/leadkart-go/internal/common/gststate"
	"github.com/leadkart/leadkart-go/internal/common/pan"
	"github.com/leadkart/leadkart-go/internal/common/phone"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// ImportCustomerRow is one row of a customer_accounts chunk (workbook v1, the Customers sheet), as the
// browser sends it: every value a string, parsed here (ruling 14).
type ImportCustomerRow struct {
	Key                string `json:"source_key"`
	Name               string `json:"name"`
	ContactPerson      string `json:"contact_person"`
	AddressLine1       string `json:"address_line1"`
	AddressLine2       string `json:"address_line2"`
	City               string `json:"city"`
	District           string `json:"district"`
	Pincode            string `json:"pincode"`
	State              string `json:"state"`
	GSTIN              string `json:"gstin"`
	PAN                string `json:"pan"`
	DrugLicenceNumbers string `json:"drug_licence_numbers"`
	Phone              string `json:"phone"`
	Email              string `json:"email"`
	CreditLimit        string `json:"credit_limit"`
	TermsDays          string `json:"terms_days"`
	BusinessType       string `json:"business_type"`
	MedicineSystem     string `json:"medicine_system"`
}

// SourceKey is the row's source key, as sent.
func (r ImportCustomerRow) SourceKey() string { return r.Key }

// Label is the customer's name.
func (r ImportCustomerRow) Label() string { return r.Name }

// CustomerProfile is an imported customer's profile as CRM stores it, in plain fields (Orders never
// names a CRM type): every value already normalised. StateCode is a current GST state code; Phone is
// E.164 (+91 and 10 digits) or "".
type CustomerProfile struct {
	Name, ContactPerson, AddressLine1, AddressLine2, City, District  string
	Pincode, StateCode, GSTIN, PAN, DrugLicenceNumbers, Phone, Email string
	// BusinessType is "", "PCD" or "ThirdParty"; MedicineSystem "", "Allopathic" or "Ayurvedic".
	BusinessType, MedicineSystem string
}

// The customer row's fields a reason or a note names (the row's JSON members).
const (
	fieldName         = "name"
	fieldPhone        = "phone"
	fieldPincode      = "pincode"
	fieldState        = "state"
	fieldGSTIN        = "gstin"
	fieldCreditLimit  = "credit_limit"
	fieldTermsDays    = "terms_days"
	maxTermsDays      = 365
	customerTextChars = 200 // CRM's bound on the name and the customer text columns (crmlead.CustomerTextMax)
)

// The gap fields of a customer, in the order CRM lists them (crmlead.GapFields).
const (
	gapPhone     = "phone"
	gapPincode   = "pincode"
	gapAddress   = "address"
	gapStateCode = "state_code"
)

// customerRow is a row after the row rules: the profile and account terms it lands with, the values
// it dropped (notes), and why it cannot land (reasons; then it is to fix).
type customerRow struct {
	profile    CustomerProfile
	termsDays  *int
	limitPaise *int64
	notes      []completeness.Note
	reasons    []bulkimport.Reason
}

// gaps are the customer's missing fields and what each blocks: what CRM's MissingFields answers for
// the lead it becomes (the bridge test pins the two together).
func (c customerRow) gaps() []completeness.Gap {
	var fields []string
	for _, f := range []struct {
		field   string
		missing bool
	}{
		{gapPhone, c.profile.Phone == ""},
		{gapPincode, c.profile.Pincode == ""},
		{gapAddress, c.profile.AddressLine1 == ""},
		{gapStateCode, c.profile.StateCode == ""},
	} {
		if f.missing {
			fields = append(fields, f.field)
		}
	}
	return completeness.GapsOf(completeness.KindCustomer, fields)
}

// hasAccount says the row sets credit terms or a limit: only then is an account written.
func (c customerRow) hasAccount() bool { return c.termsDays != nil || c.limitPaise != nil }

// normaliseCustomer applies the kind's row rules to a row Triage left undecided. A name over the
// bound (too_long), or one holding NUL (invalid_characters), is to fix; every other value that cannot
// be kept is left empty with a
// note (the customer lands without it, incomplete when it is a gap field).
func normaliseCustomer(r ImportCustomerRow) customerRow {
	var c customerRow
	name := strings.TrimSpace(r.Name)
	switch err := textlimit.Chars(fieldName, name, customerTextChars); {
	case err == nil:
		c.profile.Name = name
	case textlimit.NoNUL(fieldName, name) != nil:
		c.reasons = append(c.reasons, bulkimport.Reason{Code: bulkimport.CodeInvalidCharacters, Field: fieldName})
	default:
		c.reasons = append(c.reasons, bulkimport.Reason{Code: bulkimport.CodeTooLong, Field: fieldName})
	}
	c.profile.ContactPerson = c.text("contact_person", r.ContactPerson, customerTextChars)
	c.profile.AddressLine1 = c.text("address_line1", r.AddressLine1, customerTextChars)
	c.profile.AddressLine2 = c.text("address_line2", r.AddressLine2, customerTextChars)
	c.profile.DrugLicenceNumbers = c.text("drug_licence_numbers", r.DrugLicenceNumbers, customerTextChars)
	c.profile.City = c.text("city", r.City, 0)
	c.profile.District = c.text("district", r.District, 0)
	c.phone(r.Phone)
	c.pincode(r.Pincode)
	c.gstinAndState(r.GSTIN, r.State)
	c.profile.PAN = c.parsed("pan", strings.ToUpper(strings.TrimSpace(r.PAN)), func(s string) (string, error) {
		n, err := pan.New(s)
		return n.String(), err
	})
	c.profile.Email = c.parsed("email", strings.TrimSpace(r.Email), func(s string) (string, error) {
		a, err := email.New(s)
		return a.String(), err
	})
	c.profile.BusinessType = c.choice("business_type", r.BusinessType, businessTypes)
	c.profile.MedicineSystem = c.choice("medicine_system", r.MedicineSystem, medicineSystems)
	c.credit(r.CreditLimit, r.TermsDays)
	return c
}

// note records a value dropped (completeness.DroppedNote: one holding U+0000 is invalid_characters,
// never quoted).
func (c *customerRow) note(field, code, original string) {
	c.notes = append(c.notes, completeness.DroppedNote(field, code, original))
}

// text is a trimmed optional text, or "" with a note when it holds NUL or is over max characters
// (max 0: no bound).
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
	c.profile.Phone = n.String()
}

// pincode keeps a six-digit Indian PIN ("302 001" reads as 302001); else "" with a note.
func (c *customerRow) pincode(raw string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return
	}
	pin := strings.ReplaceAll(s, " ", "")
	if len(pin) != 6 || pin[0] < '1' || pin[0] > '9' || strings.IndexFunc(pin, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		c.note(fieldPincode, completeness.NoteInvalid, s)
		return
	}
	c.profile.Pincode = pin
}

// gstinAndState keeps a valid GSTIN (else "" with a note) and takes the state from it; without one
// the State column decides (a name, a former name, an alpha or a GST code). A State cell that is
// unknown, or that names another state than the GSTIN's, is noted (quoting the trimmed cell); the GSTIN wins.
// No state at all is a gap (state_code).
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

// credit reads the credit limit (rupees, not negative) and the terms (whole days, 0 to 365); a value
// that is neither is "" with a note.
func (c *customerRow) credit(rawLimit, rawTerms string) {
	if s := strings.TrimSpace(rawLimit); s != "" {
		paise, ok := bulkimport.ParseRupees(s)
		if ok && paise >= 0 {
			c.limitPaise = &paise
		} else {
			c.note(fieldCreditLimit, completeness.NoteInvalid, s)
		}
	}
	if s := strings.TrimSpace(rawTerms); s != "" {
		days, ok := bulkimport.ParseWhole(s)
		if ok && days >= 0 && days <= maxTermsDays {
			d := int(days)
			c.termsDays = &d
		} else {
			c.note(fieldTermsDays, completeness.NoteInvalid, s)
		}
	}
}

// businessTypes and medicineSystems map a cell, compared as [choiceKey] reads it, to CRM's value.
//
//nolint:gochecknoglobals // read-only tables
var (
	businessTypes   = map[string]string{"pcd": "PCD", "thirdparty": "ThirdParty", "thirdpartymanufacturing": "ThirdParty"}
	medicineSystems = map[string]string{"allopathic": "Allopathic", "allopathy": "Allopathic", "ayurvedic": "Ayurvedic", "ayurveda": "Ayurvedic"}
)

// choice is the value of raw in table, or "" with a note when it names none.
func (c *customerRow) choice(field, raw string, table map[string]string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	v, ok := table[choiceKey(s)]
	if !ok {
		c.note(field, completeness.NoteInvalid, s)
		return ""
	}
	return v
}

// choiceKey is a cell in the form a choice is compared in: letters only, lower case ("Third party",
// "third-party" and "THIRDPARTY" are one key).
func choiceKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
