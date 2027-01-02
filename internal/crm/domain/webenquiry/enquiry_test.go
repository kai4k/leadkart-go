package webenquiry_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/webenquiry"
)

func TestNewRefusesASubmissionWithoutConsent(t *testing.T) {
	t.Parallel()
	_, err := webenquiry.New(
		webenquiry.ID(uuid.NewString()), tenancy.ID(uuid.NewString()), crmlead.ID(uuid.NewString()),
		webenquiry.Submission{}, false, time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC),
	)
	if !errors.Is(err, webenquiry.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}
