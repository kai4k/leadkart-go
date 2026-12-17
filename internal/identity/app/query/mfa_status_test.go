package query_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// MfaStatusHandler: the mode requires a factor only of a session in LeadKart's own company; a person
// with no factor is not enrolled (the confirmed case is covered in command's step_up_test.go).
func TestMfaStatusHandler_RequiredOnlyInThePlatformCompany(t *testing.T) {
	t.Parallel()
	h := query.NewMfaStatusHandler(mfatest.NewFakeRepository(), true)
	who := person.ID("0190a000-0000-7000-8000-0000000000a1")
	for _, platform := range []bool{true, false} {
		v, err := h.Handle(t.Context(), query.MfaStatusQuery{PersonID: who, Platform: platform})
		if err != nil || v.Required != platform || v.Enrolled || v.RecoveryCodesLeft != 0 {
			t.Fatalf("platform=%v: %+v %v", platform, v, err)
		}
	}
}
