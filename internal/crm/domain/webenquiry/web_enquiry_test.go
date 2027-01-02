package webenquiry_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/crm/domain/webenquiry"
)

func good() webenquiry.Submission {
	return webenquiry.Submission{Name: " Asha ", Phone: "+919812345678", City: "Pune", Pincode: "411001", Message: "Send a price list", Consent: true}
}

func TestValidSubmissionIsTrimmed(t *testing.T) {
	t.Parallel()
	s, err := good().Validate()
	if err != nil || s.Name != "Asha" {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestSubmissionRefusals(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*webenquiry.Submission){
		"name":    func(s *webenquiry.Submission) { s.Name = " " },
		"phone":   func(s *webenquiry.Submission) { s.Phone = "9812345678" },
		"pincode": func(s *webenquiry.Submission) { s.Pincode = "000000" },
		"city":    func(s *webenquiry.Submission) { s.City = strings.Repeat("a", 101) },
		"message": func(s *webenquiry.Submission) { s.Message = strings.Repeat("a", 1001) },
		"consent": func(s *webenquiry.Submission) { s.Consent = false },
	} {
		s := good()
		change(&s)
		if _, err := s.Validate(); !errors.Is(err, webenquiry.ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
