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

// ImportCells are a row's cells as the file had them, for the values the importer parsed before
// [NormaliseImport] sees them: a note on one quotes the cell, never the parsed value.
type ImportCells struct {
	State            string // read into [Details].StateCode (a state name or a GST state code)
	PaymentTermsDays string // read into [Details].PaymentTermsDays
}

// NormaliseImport drops each optional value of d a supplier cannot keep, noting it (the spec's row
// rule 6) with the cell it was read from, and trims what it keeps, so [NewImported] takes the rest:
//
//   - a GSTIN that is not one; a valid GSTIN fixes the state code and the PAN (a state or PAN it
//     contradicts is dropped, noted);
//   - a PAN that is not one, a state code that is not a known GST state code;
//   - a drug licence that is not one (it is then a gap, [Supplier.MissingFields]);
//   - a manufacturing licence, address, phone or email over its bound or holding a NUL;
//   - payment terms outside 0 to [MaxTermsDays].
//
// The name, the kind and whether a state remains are [NewImported]'s to judge: a supplier without a
// state is to fix, never created.
func NormaliseImport(d Details, cells ImportCells) (Details, []completeness.Note) {
	var notes []completeness.Note
	drop := func(field, code, original string) { notes = append(notes, DroppedNote(field, code, original)) }
	d = importIdentity(d, cells.State, drop)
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
			drop(f.field, completeness.NoteTooLong, *f.v) // a NUL makes it invalid characters (DroppedNote)
			t = ""
		}
		*f.v = t
	}
	if d.PaymentTermsDays < 0 || d.PaymentTermsDays > MaxTermsDays {
		drop(FieldPaymentTermsDays, completeness.NoteInvalid, cellOr(cells.PaymentTermsDays, strconv.Itoa(d.PaymentTermsDays)))
		d.PaymentTermsDays = 0
	}
	return d, notes
}

// importIdentity settles the GSTIN, PAN and state code of an imported supplier as [normaliseIdentity]
// does, dropping what it would refuse; stateCell is the State column the state code was read from.
func importIdentity(d Details, stateCell string, drop func(field, code, original string)) Details {
	gstin := strings.ToUpper(strings.TrimSpace(d.GSTIN))
	p := strings.ToUpper(strings.TrimSpace(d.PAN))
	d.StateCode = strings.TrimSpace(d.StateCode)
	if gstin != "" {
		if g, err := gst.New(gstin); err != nil {
			drop(FieldGSTIN, completeness.NoteInvalid, d.GSTIN)
			gstin = ""
		} else {
			if code := fmt.Sprintf("%02d", g.StateCode()); d.StateCode != code {
				if d.StateCode != "" {
					drop(FieldState, completeness.NoteInvalid, cellOr(stateCell, d.StateCode))
				}
				d.StateCode = code
			}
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
		drop(FieldState, completeness.NoteInvalid, cellOr(stateCell, d.StateCode))
		d.StateCode = ""
	}
	d.GSTIN, d.PAN = gstin, p
	return d
}

// cellOr is the cell a value was read from, or the value itself when it came from no cell.
func cellOr(cell, value string) string {
	if cell != "" {
		return cell
	}
	return value
}

// DroppedNote is the note on a value an import left empty: a value holding U+0000 is invalid characters
// and never quoted, whatever else is wrong with it (it may carry spoofing characters, and the bulk
// contract's ImportNote leaves its original out).
func DroppedNote(field, code, original string) completeness.Note {
	if textlimit.NoNUL(field, original) != nil {
		return completeness.Note{Field: field, Code: completeness.NoteInvalidCharacters}
	}
	return completeness.Note{Field: field, Code: code, Original: original}
}
