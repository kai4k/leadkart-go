package leadlicence_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/leadlicence"
)

func TestSet(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	s, err := leadlicence.NewSet("t", "l")
	if err != nil {
		t.Fatal(err)
	}
	if !s.AddImported([]string{"mh-20b-12345", "MH-20B-12345", ""}, at) || len(s.Licences()) != 1 {
		t.Fatalf("imported: %+v", s.Licences())
	}
	if _, err := s.Replace([]leadlicence.Licence{{Number: "KA-12345"}, {Number: "ka-12345"}}, at); !errors.Is(err, leadlicence.ErrInvalid) {
		t.Errorf("twice: %v", err)
	}
	changed, err := s.Replace([]leadlicence.Licence{{Number: "KA-12345"}}, at)
	if err != nil || !changed {
		t.Fatalf("replace: %v %v", changed, err)
	}
	// The number left out is deactivated, never removed.
	if l := s.Licences(); len(l) != 2 || l[0].Active || !l[1].Active {
		t.Errorf("licences: %+v", l)
	}
	if changed, _ := s.Replace([]leadlicence.Licence{{Number: "KA-12345"}}, at); changed {
		t.Error("same set changed")
	}
}
