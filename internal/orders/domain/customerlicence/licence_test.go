package customerlicence_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/orders/domain/customerlicence"
)

func TestJudgeAndCheck(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	lic := func(validTo string) customerlicence.Licence {
		return customerlicence.Licence{Number: "DL-" + validTo, ValidTo: validTo, Active: true}
	}
	for _, tc := range []struct {
		name string
		ls   []customerlicence.Licence
		want customerlicence.Standing
		err  error
	}{
		{"none on file", nil, customerlicence.StandingMissing, customerlicence.ErrMissing},
		{"only inactive", []customerlicence.Licence{{Number: "x", ValidTo: "2030-01-01"}}, customerlicence.StandingMissing, customerlicence.ErrMissing},
		{"expired yesterday", []customerlicence.Licence{lic("2026-06-14")}, customerlicence.StandingExpired, customerlicence.ErrExpired},
		{"last day", []customerlicence.Licence{lic("2026-06-15")}, customerlicence.StandingExpiringSoon, nil},
		{"undated", []customerlicence.Licence{lic(""), lic("2020-01-01")}, customerlicence.StandingUnknownExpiry, nil},
		{"one far valid wins", []customerlicence.Licence{lic("2020-01-01"), lic("2030-01-01")}, customerlicence.StandingNone, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := customerlicence.Judge(tc.ls, day); got != tc.want {
				t.Errorf("Judge = %s, want %s", got, tc.want)
			}
			if err := customerlicence.Check(tc.ls, day); !errors.Is(err, tc.err) {
				t.Errorf("Check = %v, want %v", err, tc.err)
			}
		})
	}
}
