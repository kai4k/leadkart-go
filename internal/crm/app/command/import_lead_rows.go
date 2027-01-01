package command

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// ImportLeadRow is one row of the leads kind (leads workbook v1, the Leads sheet), as the importer sends it:
// every value a string, parsed here. The profile members are the customers sheet's; the rest says where the
// lead stands (stage, temperature, lost reason), what it wants (order value, buy timeline, product ranges,
// dosage forms), the next follow-up and a note, and who owns it (their mobile or sign-in email).
type ImportLeadRow struct {
	Key                string `json:"source_key"`
	Name               string `json:"name"`
	ContactPerson      string `json:"contact_person,omitzero"`
	Phone              string `json:"phone,omitzero"`
	Email              string `json:"email,omitzero"`
	AddressLine1       string `json:"address_line1,omitzero"`
	AddressLine2       string `json:"address_line2,omitzero"`
	City               string `json:"city,omitzero"`
	District           string `json:"district,omitzero"`
	Pincode            string `json:"pincode,omitzero"`
	State              string `json:"state,omitzero"`
	GSTIN              string `json:"gstin,omitzero"`
	PAN                string `json:"pan,omitzero"`
	DrugLicenceNumbers string `json:"drug_licence_numbers,omitzero"`
	HasDrugLicence     string `json:"has_drug_licence,omitzero"`
	HasGST             string `json:"has_gst,omitzero"`
	BusinessType       string `json:"business_type,omitzero"`
	MedicineSystem     string `json:"medicine_system,omitzero"`
	OrderValue         string `json:"order_value,omitzero"`
	BuyTimeline        string `json:"buy_timeline,omitzero"`
	ProductRanges      string `json:"product_ranges,omitzero"`
	DosageForms        string `json:"dosage_forms,omitzero"`
	Stage              string `json:"stage,omitzero"`
	Temperature        string `json:"temperature,omitzero"`
	LostReason         string `json:"lost_reason,omitzero"`
	NextFollowUp       string `json:"next_follow_up,omitzero"`
	Notes              string `json:"notes,omitzero"`
	OwnerMobile        string `json:"owner_mobile,omitzero"`
	OwnerEmail         string `json:"owner_email,omitzero"`
}

// SourceKey is the row's source key, as sent (bulkimport.Keyed).
func (r ImportLeadRow) SourceKey() string { return r.Key }

// Label is the lead's name (bulkimport.Keyed).
func (r ImportLeadRow) Label() string { return r.Name }

// The row members and notes only the leads kind names.
const (
	fieldStage        = "stage"
	fieldTemperature  = "temperature"
	fieldLostReason   = "lost_reason"
	fieldNextFollowUp = "next_follow_up"
	fieldNotes        = "notes"
	// noteDefaulted is the note of a lost row that gave no reason: the lead landed with the stand-in.
	noteDefaulted = "defaulted"
	// noteLeadTerminal is the note of a next follow-up a lost lead does not take.
	noteLeadTerminal = "lead_terminal"
	// lostReasonStandIn is the reason a lost row without one lands with.
	lostReasonStandIn = "Not given (imported)"
	// followUpClock is the hour a follow-up named by a date alone falls at, in the company's day.
	followUpClockHour = 10
	productListMax    = 20
	productItemMax    = 100
)

// companyZone is the zone an imported date or clock time is read in.
//
//nolint:gochecknoglobals // read-only
var companyZone = commercepolicy.CompanyZone()

// leadRow is a lead row after the row rules: the profile, the state it lands with, the values it dropped
// (notes), and why it cannot land (reasons; then it is to fix).
type leadRow struct {
	customerRow
	state crmlead.ImportedState
}

// normaliseLead applies the kind's row rules to a row Triage left undecided. The profile members read as a
// customer's do; an unknown stage or temperature is to fix (invalid), a lost row without a reason lands with
// a stand-in and a note, every other value that cannot be kept is left empty with a note.
func normaliseLead(r ImportLeadRow) leadRow {
	c := normaliseCustomer(ImportCustomerRow{Name: r.Name, ContactPerson: r.ContactPerson, AddressLine1: r.AddressLine1,
		AddressLine2: r.AddressLine2, City: r.City, District: r.District, Pincode: r.Pincode, State: r.State,
		GSTIN: r.GSTIN, PAN: r.PAN, DrugLicenceNumbers: r.DrugLicenceNumbers, Phone: r.Phone, Email: r.Email,
		BusinessType: r.BusinessType, MedicineSystem: r.MedicineSystem})
	l := leadRow{customerRow: c}
	p := &l.profile
	l.flag(fieldHasDrugLicence, r.HasDrugLicence, &p.HasDrugLicence)
	l.flag(fieldHasGST, r.HasGST, &p.HasGst)
	p.OrderValue = crmlead.OrderValue(l.choice("order_value", r.OrderValue, orderValues))
	p.BuyTimeline = crmlead.BuyTimeline(l.choice("buy_timeline", r.BuyTimeline, buyTimelines))
	p.ProductRanges = l.list("product_ranges", r.ProductRanges)
	p.DosageForms = l.list("dosage_forms", r.DosageForms)

	l.state.Stage = l.stage(r.Stage)
	l.state.Temperature = l.temperature(r.Temperature)
	if l.state.Stage == crmlead.StageLost {
		l.state.LostReason = l.text(fieldLostReason, r.LostReason, crmlead.LostReasonMaxChars)
		if l.state.LostReason == "" {
			l.state.LostReason = lostReasonStandIn
			l.notes = append(l.notes, completeness.Note{Field: fieldLostReason, Code: noteDefaulted})
		}
	}
	l.state.PendingNote = l.noteText(r.Notes)
	if due, ok := l.followUp(r.NextFollowUp); ok {
		if l.state.Stage == crmlead.StageLost {
			l.note(fieldNextFollowUp, noteLeadTerminal, "")
		} else {
			l.state.PendingFollowUpAt = due
		}
	}
	return l
}

// The row members the flags and the choices name.
const (
	fieldHasDrugLicence = "has_drug_licence"
	fieldHasGST         = "has_gst"
)

// alnumKey is a cell as the choice tables of order value and buy timeline compare it: lower case, letters and digits only.
func alnumKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

//nolint:gochecknoglobals // read-only tables
var (
	orderValues = map[string]string{"below5000": string(crmlead.OrderValueBelow5000), "upto25000": string(crmlead.OrderValueUpto25000),
		"upto50000": string(crmlead.OrderValueUpto50000), "above50000": string(crmlead.OrderValueAbove50000)}
	buyTimelines = map[string]string{"withinweek": string(crmlead.BuyTimelineWithinWeek), "within15days": string(crmlead.BuyTimelineWithin15Days),
		"withinmonth": string(crmlead.BuyTimelineWithinMonth)}
	leadStages = map[string]crmlead.Stage{"new": crmlead.StageNew, "contacted": crmlead.StageContacted, "interested": crmlead.StageInterested,
		"negotiation": crmlead.StageNegotiation, "converted": crmlead.StageConverted, "lost": crmlead.StageLost}
	leadTemperatures = map[string]crmlead.Temperature{"hot": crmlead.TemperatureHot, "warm": crmlead.TemperatureWarm,
		"cold": crmlead.TemperatureCold, "dead": crmlead.TemperatureDead}
)

// choice is the value of raw in table (compared as [alnumKey] reads it), or "" with a note when it names none.
func (l *leadRow) choice(field, raw string, table map[string]string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	v, ok := table[alnumKey(s)]
	if !ok {
		l.note(field, completeness.NoteInvalid, s)
		return ""
	}
	return v
}

// flag reads a Yes or No cell onto dst, which a profile content already set (a GSTIN, a licence number) keeps true.
func (l *leadRow) flag(field, raw string, dst *bool) {
	v, ok := bulkimport.ParseYesNo(strings.TrimSpace(raw))
	switch {
	case !ok:
		l.note(field, completeness.NoteInvalid, strings.TrimSpace(raw))
	case v != nil && *v:
		*dst = true
	}
}

// list reads a cell of values split by ";" or "," into distinct trimmed items, at most [productListMax] of
// at most [productItemMax] characters (an item over it is dropped with a note).
func (l *leadRow) list(field, raw string) []string {
	var out []string
	seen := map[string]bool{}
	for _, item := range strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == ',' }) {
		item = strings.TrimSpace(item)
		switch {
		case item == "" || seen[strings.ToLower(item)]:
			continue
		case utf8.RuneCountInString(item) > productItemMax:
			l.note(field, completeness.NoteTooLong, item)
			continue
		case len(out) == productListMax:
			l.note(field, completeness.NoteTooLong, item)
			continue
		}
		seen[strings.ToLower(item)] = true
		out = append(out, item)
	}
	return out
}

// stage is the row's stage: blank is new; a name that is none is to fix (invalid).
func (l *leadRow) stage(raw string) crmlead.Stage {
	s := strings.TrimSpace(raw)
	if s == "" {
		return crmlead.StageNew
	}
	st, ok := leadStages[bulkimport.ChoiceKey(s)]
	if !ok {
		l.reasons = append(l.reasons, bulkimport.Reason{Code: bulkimport.CodeInvalid, Field: fieldStage})
		return crmlead.StageNew
	}
	return st
}

// noteText is the row's note: one too long for the lead is to fix (too_long), never left out, so no note is lost unseen.
func (l *leadRow) noteText(raw string) string {
	s := strings.TrimSpace(raw)
	switch {
	case textlimit.NoNUL(fieldNotes, s) != nil:
		l.note(fieldNotes, completeness.NoteInvalidCharacters, "")
		return ""
	case utf8.RuneCountInString(s) > crmlead.PendingNoteMax:
		l.reasons = append(l.reasons, bulkimport.Reason{Code: bulkimport.CodeTooLong, Field: fieldNotes})
		return ""
	}
	return s
}

// temperature is the row's temperature: blank is warm; a name that is none is to fix (invalid).
func (l *leadRow) temperature(raw string) crmlead.Temperature {
	s := strings.TrimSpace(raw)
	if s == "" {
		return crmlead.TemperatureWarm
	}
	t, ok := leadTemperatures[bulkimport.ChoiceKey(s)]
	if !ok {
		l.reasons = append(l.reasons, bulkimport.Reason{Code: bulkimport.CodeInvalid, Field: fieldTemperature})
		return crmlead.TemperatureWarm
	}
	return t
}

// followUp reads the next follow-up: YYYY-MM-DD (10:00 of the company's day) or YYYY-MM-DD HH:MM; anything
// else is dropped with a note. false for none.
func (l *leadRow) followUp(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if d, ok := bulkimport.ParseDate(s); ok {
		return time.Date(d.Year(), d.Month(), d.Day(), followUpClockHour, 0, 0, 0, companyZone).UTC(), true
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04", s, companyZone); err == nil {
		return t.UTC(), true
	}
	l.note(fieldNextFollowUp, completeness.NoteInvalid, s)
	return time.Time{}, false
}
