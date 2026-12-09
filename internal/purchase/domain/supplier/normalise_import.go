package supplier

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/druglicence"
	"github.com/leadkart/leadkart-go/internal/common/gst"
	"github.com/leadkart/leadkart-go/internal/common/pan"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// The fields a supplier row's notes name beside the licences: the request members of a supplier.
const (
	FieldGSTIN            = "gstin"
	FieldPAN              = "pan"
	FieldState            = "state"
	FieldAddress          = "address"
	FieldPhone            = "phone"
	FieldEmail            = "email"
	FieldPaymentTermsDays = "payment_terms_days"
)

// MaxMfgLicenceChars is the longest manufacturing licence.
const MaxMfgLicenceChars = 100

// NormaliseImport drops each optional value of d a supplier cannot keep, noting it (the spec's row
// rule 6), and trims what it keeps, so [NewImported] takes the rest:
//
//   - a GSTIN that is not one; a valid GSTIN fixes the state code and the PAN (a PAN it contradicts
//     is dropped, noted);
//   - a PAN that is not one, a state code that is not a known GST state code;
//   - a drug licence that is not one (it is then a gap, [Supplier.MissingFields]);
//   - a manufacturing licence, address, phone or email over its bound or holding a NUL;
//   - payment terms outside 0 to [MaxTermsDays].
//
// The name, the kind and whether a state remains are [NewImported]'s to judge: a supplier without a
// state is to fix, never created.
func NormaliseImport(d Details) (Details, []completeness.Note) {
	var notes []completeness.Note
	drop := func(field, code, original string) {
		notes = append(notes, completeness.Note{Field: field, Code: code, Original: original})
	}
	d = importIdentity(d, drop)
	if dl := strings.ToUpper(strings.TrimSpace(d.DrugLicence)); dl != "" {
		if _, err := druglicence.New(dl); err != nil {
			drop(FieldDrugLicence, completeness.NoteInvalid, d.DrugLicence)
			dl = ""
		}
		d.DrugLicence = dl
	}
	for _, f := range []struct {
		field    string
		v        *string
		maxChars int
	}{
		{FieldAddress, &d.Address, MaxAddressChars}, {FieldPhone, &d.Phone, MaxPhoneChars},
		{FieldEmail, &d.Email, MaxEmailChars}, {FieldMfgLicence, &d.MfgLicence, MaxMfgLicenceChars},
	} {
		t := strings.TrimSpace(*f.v)
		if err := textlimit.Chars(f.field, t, f.maxChars); err != nil {
			code := completeness.NoteTooLong
			if strings.IndexByte(t, 0) >= 0 {
				code = completeness.NoteInvalidCharacters
			}
			drop(f.field, code, *f.v)
			t = ""
		}
		*f.v = t
	}
	if d.PaymentTermsDays < 0 || d.PaymentTermsDays > MaxTermsDays {
		drop(FieldPaymentTermsDays, completeness.NoteInvalid, strconv.Itoa(d.PaymentTermsDays))
		d.PaymentTermsDays = 0
	}
	return d, notes
}

// importIdentity settles the GSTIN, PAN and state code of an imported supplier as [normaliseIdentity]
// does, dropping what it would refuse.
func importIdentity(d Details, drop func(field, code, original string)) Details {
	gstin := strings.ToUpper(strings.TrimSpace(d.GSTIN))
	p := strings.ToUpper(strings.TrimSpace(d.PAN))
	d.StateCode = strings.TrimSpace(d.StateCode)
	if gstin != "" {
		if g, err := gst.New(gstin); err != nil {
			drop(FieldGSTIN, completeness.NoteInvalid, d.GSTIN)
			gstin = ""
		} else {
			d.StateCode = fmt.Sprintf("%02d", g.StateCode())
			if p != "" && p != g.PAN() {
				drop(FieldPAN, completeness.NoteInvalid, d.PAN)
			}
			p = g.PAN()
		}
	}
	if p != "" {
		if _, err := pan.New(p); err != nil {
			drop(FieldPAN, completeness.NoteInvalid, d.PAN)
			p = ""
		}
	}
	if d.StateCode != "" && !knownStateCode(d.StateCode) {
		drop(FieldState, completeness.NoteInvalid, d.StateCode)
		d.StateCode = ""
	}
	d.GSTIN, d.PAN = gstin, p
	return d
}
