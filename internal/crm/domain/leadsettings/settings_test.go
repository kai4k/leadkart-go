package leadsettings_test

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

var (
	tenant = tenancy.ID(uuid.NewString())
	member = uuid.NewString()
	now    = time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
)

func replace(t *testing.T, s *leadsettings.Settings, in leadsettings.Input) error {
	t.Helper()
	return s.Replace(in, uuid.NewString, member, now)
}

func fresh(t *testing.T) *leadsettings.Settings {
	t.Helper()
	s, err := leadsettings.New(tenant)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNewIsNinetyDaysWithNoWebForm(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	if s.MatureAfterDays() != 90 || s.WebFormKey() != "" || s.Version() != 0 {
		t.Fatalf("default = %d days, key %q, version %d", s.MatureAfterDays(), s.WebFormKey(), s.Version())
	}
}

func TestEachSaveIsANewVersion(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	for want := 1; want <= 2; want++ {
		if err := replace(t, s, leadsettings.Input{MatureAfterDays: 30}); err != nil || s.Version() != want {
			t.Fatalf("version = %d, want %d, err %v", s.Version(), want, err)
		}
	}
}

func TestMatureAfterDaysBounds(t *testing.T) {
	t.Parallel()
	for days, ok := range map[int]bool{0: false, 1: true, 3650: true, 3651: false} {
		err := replace(t, fresh(t), leadsettings.Input{MatureAfterDays: days})
		if (err == nil) != ok || (!ok && !errors.Is(err, leadsettings.ErrInvalid)) {
			t.Errorf("%d days: err = %v", days, err)
		}
	}
}

func TestWebFormKeyIsKeptUntilTheFormIsTurnedOff(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	on := leadsettings.Input{MatureAfterDays: 90, WebFormEnabled: true, WebFormTitle: "Acme Pharma"}
	if err := replace(t, s, on); err != nil {
		t.Fatal(err)
	}
	key := s.WebFormKey()
	if key == "" {
		t.Fatal("no key")
	}
	if err := replace(t, s, on); err != nil || s.WebFormKey() != key {
		t.Fatalf("key changed: %v", err)
	}
	if err := replace(t, s, leadsettings.Input{MatureAfterDays: 90}); err != nil || s.WebFormKey() != "" {
		t.Fatalf("key kept after turning off: %v", err)
	}
	if err := replace(t, s, on); err != nil || s.WebFormKey() == key {
		t.Fatalf("old key came back: %v", err)
	}
	if err := replace(t, s, leadsettings.Input{MatureAfterDays: 90, WebFormEnabled: true}); !errors.Is(err, leadsettings.ErrInvalid) {
		t.Fatalf("form without a title: %v", err)
	}
}

func TestCustomFieldsAreNeverRemoved(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	if err := replace(t, s, leadsettings.Input{MatureAfterDays: 90, CustomFields: []leadsettings.CustomField{{Label: " Route ", Active: true}}}); err != nil {
		t.Fatal(err)
	}
	f := s.CustomFields()[0]
	if f.ID == "" || f.Label != "Route" {
		t.Fatalf("field = %+v", f)
	}
	bad := [][]leadsettings.CustomField{
		nil,
		{{ID: uuid.NewString(), Label: "Route"}, f},
		{f, {Label: "route"}},
		{f, {Label: ""}},
		{f, f},
	}
	many := []leadsettings.CustomField{f}
	for i := range leadsettings.MaxCustomFields {
		many = append(many, leadsettings.CustomField{Label: "f" + strconv.Itoa(i)})
	}
	for _, fields := range append(bad, many) {
		if err := replace(t, s, leadsettings.Input{MatureAfterDays: 90, CustomFields: fields}); !errors.Is(err, leadsettings.ErrInvalid) {
			t.Errorf("%+v: err = %v", fields, err)
		}
	}
	f.Active = false
	if err := replace(t, s, leadsettings.Input{MatureAfterDays: 90, CustomFields: []leadsettings.CustomField{f}}); err != nil {
		t.Fatalf("turning a field off: %v", err)
	}
}

func TestCheckValuesAcceptsOnlyActiveFieldsForNewValues(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	if err := replace(t, s, leadsettings.Input{MatureAfterDays: 90, CustomFields: []leadsettings.CustomField{{Label: "a", Active: true}, {Label: "b"}}}); err != nil {
		t.Fatal(err)
	}
	on, off := s.CustomFields()[0].ID, s.CustomFields()[1].ID
	if err := s.CheckValues(map[string]string{on: "x", off: ""}); err != nil {
		t.Fatalf("set active, clear inactive: %v", err)
	}
	for _, v := range []map[string]string{{off: "x"}, {uuid.NewString(): "x"}} {
		if err := s.CheckValues(v); !errors.Is(err, leadsettings.ErrInvalid) {
			t.Errorf("%v: err = %v", v, err)
		}
	}
}
