package product_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func TestNew_CatalogueFieldsAreOptionalAndBounded(t *testing.T) {
	t.Parallel()
	pid, tid, actor := freshIDs(t)
	spec := validSpec()
	p, err := product.New(pid, tid, actor, spec, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if p.DrugScheduleClassID() != "" || p.GSTRateID() != "" || p.DefaultSaleRatePaise() != 0 || p.GenericName() != "" {
		t.Fatal("the catalogue fields start empty")
	}
	for name, mutate := range map[string]func(*product.Spec){
		"gst rate id not a uuid":     func(s *product.Spec) { s.GSTRateID = "twelve" },
		"drug schedule not a uuid":   func(s *product.Spec) { s.DrugScheduleClassID = "H" },
		"negative default sale rate": func(s *product.Spec) { s.DefaultSaleRatePaise = -1 },
		"default sale rate past cap": func(s *product.Spec) { s.DefaultSaleRatePaise = product.DefaultSaleRateMaxPaise + 1 },
		"generic name over 200":      func(s *product.Spec) { s.GenericName = strings.Repeat("g", 201) },
		"composition over 1000":      func(s *product.Spec) { s.Composition = strings.Repeat("c", 1001) },
		"storage condition with NUL": func(s *product.Spec) { s.StorageCondition = "a\x00b" },
	} {
		s := validSpec()
		mutate(&s)
		if _, err := product.New(pid, tid, actor, s, fixedNow); !errors.Is(err, product.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestUpdate_CatalogueFieldsChangeAndReportTheirNames(t *testing.T) {
	t.Parallel()
	pid, tid, actor := freshIDs(t)
	p, err0 := product.New(pid, tid, actor, validSpec(), fixedNow)
	if err0 != nil {
		t.Fatal(err0)
	}
	_ = p.PullEvents()
	class := uuid.NewString()
	rate := uuid.NewString()
	err := p.Update(actor, product.UpdateSpec{
		GSTRateID: &rate, DrugScheduleClassID: &class, GenericName: strPtr(" amoxicillin "), DefaultSaleRatePaise: int64Ptr(9900),
	}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if p.GSTRateID() != rate || p.DrugScheduleClassID() != class || p.GenericName() != "amoxicillin" || p.DefaultSaleRatePaise() != 9900 {
		t.Fatalf("stored %+v", p)
	}
	ev, ok := p.PullEvents()[0].(product.UpdatedEvent)
	if !ok || !slices.Equal(ev.ChangedFields, []string{"default_sale_rate_paise", "drug_schedule", "generic_name", "gst_rate_id"}) {
		t.Fatalf("changed fields %v", ev.ChangedFields)
	}
	// Clearing the class is an update to the empty string, and a repeat changes nothing.
	empty := ""
	if err := p.Update(actor, product.UpdateSpec{DrugScheduleClassID: &empty}, fixedNow); err != nil || p.DrugScheduleClassID() != "" {
		t.Fatalf("clear: %v %q", err, p.DrugScheduleClassID())
	}
	_ = p.PullEvents()
	if err := p.Update(actor, product.UpdateSpec{DrugScheduleClassID: &empty}, fixedNow); err != nil || len(p.PullEvents()) != 0 {
		t.Fatal("a no-op update must emit nothing")
	}
	// A refused catalogue update changes nothing.
	bad := "x"
	if err := p.Update(actor, product.UpdateSpec{GenericName: strPtr("kept?"), DrugScheduleClassID: &bad}, fixedNow); !errors.Is(err, product.ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
	if p.GenericName() != "amoxicillin" {
		t.Fatalf("a refused update changed the generic name to %q", p.GenericName())
	}
}

func int64Ptr(n int64) *int64 { return &n }

// catalogueLists is a company's lists: an 18% and a nil rate, a retired 5% rate, and three classes.
type catalogueLists struct {
	policy                      commercepolicy.Policy
	eighteen, retired           string
	classA, classB, classOffTab string
}

func listsUnder(mode string) catalogueLists {
	l := catalogueLists{eighteen: uuid.NewString(), retired: uuid.NewString(), classA: uuid.NewString(), classB: uuid.NewString(), classOffTab: uuid.NewString()}
	p := commercepolicy.Default()
	p.Tax.GSTRates = []commercepolicy.GSTRate{
		{ID: l.eighteen, RateBps: 1800, Label: "GST 18%", Active: true},
		{ID: l.retired, RateBps: 500, Label: "GST 5%", Active: false},
	}
	p.DrugSchedule = commercepolicy.DrugSchedule{Mode: mode, Classes: []commercepolicy.ScheduleClass{
		{ID: l.classA, Label: "Class A", Active: true}, {ID: l.classB, Label: "Class B", Active: true},
		{ID: l.classOffTab, Label: "Class Off", Active: false},
	}}
	l.policy = p
	return l
}

func TestResolveCatalogue_StrictRefusesWhatLenientNotes(t *testing.T) {
	t.Parallel()
	l := listsUnder(commercepolicy.DrugScheduleOptional)
	required := listsUnder(commercepolicy.DrugScheduleRequired)
	off := listsUnder(commercepolicy.DrugScheduleOff)
	for _, tc := range []struct {
		name       string
		lists      catalogueLists
		choice     product.CatalogueChoice
		wantField  string
		wantCode   string // the refusal code, or the note code
		noteField  string
		noteOrigin string
		lenientNot bool // true when the lenient mode notes nothing (a missing value is a gap, not a note)
	}{
		{"a missing rate", l, product.CatalogueChoice{Create: true}, "gst_rate_id", product.CodeRequired, "", "", true},
		{"a rate not in the list", l, product.CatalogueChoice{GSTRateID: "ghost"}, "gst_rate_id", product.CodeNotInList, product.FieldGSTRate, "ghost", false},
		{"an inactive rate", l, product.CatalogueChoice{GSTRateID: l.retired}, "gst_rate_id", product.CodeInactive, product.FieldGSTRate, l.retired, false},
		{"a percent no active entry has", l, product.CatalogueChoice{GSTPercent: intPtr(1200), GSTText: "12"}, "gst_rate_id", product.CodeNotInList, product.FieldGSTRate, "12", false},
		{"a class not in the list", l, product.CatalogueChoice{Schedule: "x", ScheduleGiven: true}, "drug_schedule", product.CodeNotInList, product.FieldDrugSchedule, "x", false},
		{"an inactive class", l, product.CatalogueChoice{Schedule: l.classOffTab, ScheduleGiven: true}, "drug_schedule", product.CodeInactive, product.FieldDrugSchedule, l.classOffTab, false},
		{"a class under off", off, product.CatalogueChoice{Schedule: off.classA, ScheduleGiven: true}, "drug_schedule", product.CodeScheduleIsOff, product.FieldDrugSchedule, off.classA, false},
		{"a required class missing", required, product.CatalogueChoice{Create: true}, "drug_schedule", product.CodeRequired, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, refusal := product.ResolveCatalogue(tc.lists.policy, tc.choice, product.Strict)
			if refusal == nil || !slices.Contains(refusal.Fields[tc.wantField], tc.wantCode) {
				t.Fatalf("strict refusal = %v, want %s on %s", refusal, tc.wantCode, tc.wantField)
			}
			_, notes, refusal := product.ResolveCatalogue(tc.lists.policy, tc.choice, product.Lenient)
			if refusal != nil {
				t.Fatalf("lenient refused: %v", refusal)
			}
			if tc.lenientNot {
				if len(notes) != 0 {
					t.Fatalf("lenient notes = %v, want none: a missing value is a gap", notes)
				}
				return
			}
			if len(notes) != 1 || notes[0].Field != tc.noteField || notes[0].Original != tc.noteOrigin {
				t.Fatalf("lenient notes = %v, want one on %s quoting %q", notes, tc.noteField, tc.noteOrigin)
			}
		})
	}
}

func TestResolveCatalogue_LenientLeavesTheFieldEmpty(t *testing.T) {
	t.Parallel()
	l := listsUnder(commercepolicy.DrugScheduleOptional)
	c, notes, _ := product.ResolveCatalogue(l.policy, product.CatalogueChoice{GSTRateID: l.retired, Schedule: "nope", ScheduleGiven: true, ScheduleByLabel: true}, product.Lenient)
	if c.HasGSTRate || c.GSTRateID != "" || c.ScheduleClassID != "" || len(notes) != 2 {
		t.Fatalf("catalogue %+v notes %v", c, notes)
	}
}

func TestResolveCatalogue_TakesAnActiveEntryByPercentAndAClassByLabel(t *testing.T) {
	t.Parallel()
	l := listsUnder(commercepolicy.DrugScheduleOptional)
	c, notes, refusal := product.ResolveCatalogue(l.policy, product.CatalogueChoice{
		GSTPercent: intPtr(1800), Schedule: " class b ", ScheduleGiven: true, ScheduleByLabel: true,
	}, product.Lenient)
	if refusal != nil || len(notes) != 0 || !c.HasGSTRate || c.GSTRateID != l.eighteen || c.GSTRateBps != 1800 || c.ScheduleClassID != l.classB {
		t.Fatalf("catalogue %+v notes %v refusal %v", c, notes, refusal)
	}
}

func TestResolveCatalogue_KeepsACurrentInactiveEntry(t *testing.T) {
	t.Parallel()
	l := listsUnder(commercepolicy.DrugScheduleOptional)
	for _, m := range []product.Mode{product.Strict, product.Lenient} {
		c, notes, refusal := product.ResolveCatalogue(l.policy, product.CatalogueChoice{
			GSTRateID: l.retired, CurrentGSTRateID: l.retired, Schedule: l.classOffTab, ScheduleGiven: true, CurrentSchedule: l.classOffTab,
		}, m)
		if refusal != nil || len(notes) != 0 || c.GSTRateBps != 500 || c.ScheduleClassID != l.classOffTab {
			t.Fatalf("mode %d: catalogue %+v notes %v refusal %v", m, c, notes, refusal)
		}
	}
}

func TestResolveCatalogue_ClearingAClassIsAlwaysAllowedButRequired(t *testing.T) {
	t.Parallel()
	optional, required := listsUnder(commercepolicy.DrugScheduleOptional), listsUnder(commercepolicy.DrugScheduleRequired)
	if _, _, r := product.ResolveCatalogue(optional.policy, product.CatalogueChoice{ScheduleGiven: true, CurrentSchedule: optional.classA}, product.Strict); r != nil {
		t.Fatalf("clearing under optional: %v", r)
	}
	if _, _, r := product.ResolveCatalogue(required.policy, product.CatalogueChoice{ScheduleGiven: true, CurrentSchedule: required.classA}, product.Strict); r == nil {
		t.Fatal("clearing under required must be refused")
	}
}
