package person_test

import (
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestBoundedPassword_OversizeIsTruncatedForTheDummyVerify(t *testing.T) {
	t.Parallel()
	atBound := strings.Repeat("a", tenant.MaxPasswordBytes)
	if got, over := person.BoundedPassword(atBound); over || got != atBound {
		t.Errorf("at the bound: got len %d over=%v, want unchanged and not over", len(got), over)
	}
	big := atBound + "tail"
	got, over := person.BoundedPassword(big)
	if !over || got != atBound {
		t.Errorf("over the bound: got len %d over=%v, want the first %d bytes and over", len(got), over, tenant.MaxPasswordBytes)
	}
}
