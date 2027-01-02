package crmlead_test

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

var at = time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)

func taggedLead(t *testing.T) *crmlead.CrmLead {
	t.Helper()
	l, err := crmlead.NewManual(crmlead.ID(uuid.NewString()), tenancy.ID(uuid.NewString()),
		crmlead.Profile{ContactName: "A", PhoneE164: "+919812345678", Pincode: "411001"}, uuid.NewString(), at)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestTagsAreTrimmedLowerCasedAndNotRepeated(t *testing.T) {
	t.Parallel()
	l := taggedLead(t)
	tags := []string{" Hot ", "hot", "", "Ayurveda"}
	changed, err := l.UpdateProfile(crmlead.ProfilePatch{Tags: &tags}, uuid.NewString(), at)
	if err != nil || !changed || !slices.Equal(l.Profile().Tags, []string{"hot", "ayurveda"}) {
		t.Fatalf("%v %v %v", changed, l.Profile().Tags, err)
	}
	if changed, err = l.UpdateProfile(crmlead.ProfilePatch{Tags: &tags}, uuid.NewString(), at); err != nil || changed {
		t.Fatalf("same tags changed the lead: %v", err)
	}
}

func TestTooManyOrTooLongTagsAreRefused(t *testing.T) {
	t.Parallel()
	var many []string
	for i := range 21 {
		many = append(many, strconv.Itoa(i))
	}
	for _, tags := range [][]string{many, {strings.Repeat("a", 41)}} {
		if _, err := taggedLead(t).UpdateProfile(crmlead.ProfilePatch{Tags: &tags}, uuid.NewString(), at); !errors.Is(err, crmlead.ErrInvalid) {
			t.Errorf("%d tags: err = %v", len(tags), err)
		}
	}
}

func TestCustomFieldsPatchMergesAndClears(t *testing.T) {
	t.Parallel()
	l := taggedLead(t)
	patch := func(v map[string]string) error {
		_, err := l.UpdateProfile(crmlead.ProfilePatch{CustomFields: &v}, uuid.NewString(), at)
		return err
	}
	if err := patch(map[string]string{"a": " 1 ", "b": "2"}); err != nil {
		t.Fatal(err)
	}
	before := l.Profile().CustomFields
	if err := patch(map[string]string{"a": ""}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(l.Profile().CustomFields, map[string]string{"b": "2"}) || before["a"] != "1" {
		t.Fatalf("fields = %v, before = %v", l.Profile().CustomFields, before)
	}
	if err := patch(map[string]string{"b": strings.Repeat("a", 201)}); !errors.Is(err, crmlead.ErrInvalid) {
		t.Fatalf("long value: %v", err)
	}
}
