package product

import (
	"errors"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// Stable refusal codes of the company-list product fields, carried in errors{field:[code]}.
const (
	CodeRequired      = "required"
	CodeNotInList     = "not_in_list"
	CodeInactive      = "inactive"
	CodeScheduleIsOff = "schedule_off"
)

// NoteGSTRateNotActive is the import note of a GST % that is not an active rate of the company's list.
const NoteGSTRateNotActive = "gst_rate_not_active"

// ErrFieldRefused is matched by a [FieldRefusal].
var ErrFieldRefused = errors.New("inventory: field refused")

// FieldRefusal is a refusal that names its fields: field name to stable codes. The HTTP layer answers
// 422 with errors{field:[code]}.
type FieldRefusal struct{ Fields map[string][]string }

func (e *FieldRefusal) Error() string { return "inventory: field refused" }

// Is makes errors.Is(err, ErrFieldRefused) match.
func (e *FieldRefusal) Is(target error) bool { return target == ErrFieldRefused }

// Mode says what a value the company lists do not accept costs: [Strict] refuses it (create and
// update), [Lenient] notes it and leaves the field empty, so the record lands incomplete (an import).
type Mode int

const (
	// Strict refuses a missing, unknown, inactive or switched-off entry.
	Strict Mode = iota
	// Lenient turns the same cases into notes; the field stays empty.
	Lenient
)

// CatalogueChoice is what a create, an update or an import row asks for in the company lists.
type CatalogueChoice struct {
	// GSTRateID is the requested rate list entry ("" = not given).
	GSTRateID string
	// GSTPercent is the requested rate in basis points, matched to an active entry of the list (an
	// import row names a percent, not an entry). It applies when GSTRateID is empty; nil = not given.
	GSTPercent *int
	// GSTText is the percent as the file had it, quoted by the note of a percent that matches no
	// active entry.
	GSTText string
	// Schedule is the requested drug schedule class: an id, or its label when ScheduleByLabel.
	Schedule        string
	ScheduleByLabel bool
	// ScheduleGiven says whether the request named the field at all (clearing is given with "").
	ScheduleGiven bool
	// CurrentGSTRateID and CurrentSchedule are the record's existing entries (update): keeping one
	// needs no check, even once it is inactive (ADR 0073).
	CurrentGSTRateID, CurrentSchedule string
	// Create is true when the record is new: a company that requires a class needs one.
	Create bool
}

// Catalogue is what a choice resolved to. A field left empty is a gap of the record (an import) or
// was not asked for (an update).
type Catalogue struct {
	// GSTRateID is the chosen list entry; HasGSTRate is false when none was chosen. GSTRateBps is its rate.
	GSTRateID  string
	GSTRateBps int
	HasGSTRate bool
	// ScheduleClassID is the chosen class ("" = none chosen).
	ScheduleClassID string
}

// ResolveCatalogue checks the company-list fields against the policy: the one rule of create, update
// and import. A [Strict] refusal is a [*FieldRefusal]; [Lenient] never refuses and answers a note for
// each value it could not take.
//
// GST: the rate comes ONLY from the company list; there is no default rate and no category fallback.
// Drug schedule: nullable at every mode except where the company itself chose `required`; the class must
// be one of the company's own list; under mode `off` a class cannot be set (clearing one is always
// allowed). The mode is read from the replica, which lags the company settings, so the company-side
// refusal to turn the mode off while products carry a class is paired with this one.
func ResolveCatalogue(p commercepolicy.Policy, c CatalogueChoice, m Mode) (Catalogue, []completeness.Note, *FieldRefusal) {
	var (
		out    Catalogue
		notes  []completeness.Note
		fields = map[string][]string{}
	)
	reject := func(field, noteField, code, original string) {
		if m == Lenient {
			notes = append(notes, completeness.DroppedNote(noteField, code, original))
		} else if !slices.Contains(fields[field], code) {
			fields[field] = append(fields[field], code)
		}
	}
	if rate, code, original := rateOf(p, c, m); code != "" {
		reject("gst_rate_id", FieldGSTRate, code, original)
	} else if rate != nil {
		out.GSTRateID, out.GSTRateBps, out.HasGSTRate = rate.ID, rate.RateBps, true
	}
	class, code := scheduleOf(p, c, m)
	if code != "" {
		reject("drug_schedule", FieldDrugSchedule, code, c.Schedule)
	}
	out.ScheduleClassID = class
	if len(fields) == 0 {
		return out, notes, nil
	}
	return out, notes, &FieldRefusal{Fields: fields}
}

// rateOf is the list entry the choice names, or the refusal code and the value to quote. No entry and
// no code is a rate not given.
func rateOf(p commercepolicy.Policy, c CatalogueChoice, m Mode) (rate *commercepolicy.GSTRate, code, original string) {
	switch {
	case c.GSTRateID != "":
		entry, found := rateByID(p, c.GSTRateID)
		switch {
		case !found:
			return nil, CodeNotInList, c.GSTRateID
		case !entry.Active && c.GSTRateID != c.CurrentGSTRateID:
			return nil, CodeInactive, c.GSTRateID
		}
		return &entry, "", ""
	case c.GSTPercent != nil:
		for _, r := range p.Tax.GSTRates {
			if r.Active && r.RateBps == *c.GSTPercent {
				return &r, "", ""
			}
		}
		if m == Lenient {
			return nil, NoteGSTRateNotActive, c.GSTText
		}
		return nil, CodeNotInList, c.GSTText
	case m == Strict && c.Create:
		return nil, CodeRequired, ""
	}
	return nil, "", ""
}

// scheduleOf is the drug schedule class the choice names ("" for none), or the refusal code.
func scheduleOf(p commercepolicy.Policy, c CatalogueChoice, m Mode) (id, code string) {
	// policy-reads: drug_schedule.mode
	mode := p.DrugSchedule.Mode
	switch {
	case c.ScheduleGiven && c.Schedule != "":
		if mode == commercepolicy.DrugScheduleOff {
			return "", CodeScheduleIsOff
		}
		class, found := classOf(p.DrugSchedule, c)
		switch {
		case !found:
			return "", CodeNotInList
		case !class.Active && class.ID != c.CurrentSchedule:
			// An inactive class cannot be set on a record; one already carrying it keeps it.
			return "", CodeInactive
		}
		return class.ID, ""
	case m == Strict && mode == commercepolicy.DrugScheduleRequired && (c.Create && !c.ScheduleGiven || c.ScheduleGiven):
		return "", CodeRequired
	}
	return "", ""
}

// classOf is the class the choice names: by id, or by label (case and outer spaces ignored).
func classOf(s commercepolicy.DrugSchedule, c CatalogueChoice) (commercepolicy.ScheduleClass, bool) {
	if !c.ScheduleByLabel {
		return s.ScheduleClassByID(c.Schedule)
	}
	for _, class := range s.Classes {
		if commercepolicy.SameScheduleLabel(class.Label, c.Schedule) {
			return class, true
		}
	}
	return commercepolicy.ScheduleClass{}, false
}

func rateByID(p commercepolicy.Policy, id string) (commercepolicy.GSTRate, bool) {
	for _, r := range p.Tax.GSTRates {
		if r.ID == id {
			return r, true
		}
	}
	return commercepolicy.GSTRate{}, false
}
