package signin_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/people/domain/signin"
)

func TestNewSignIn(t *testing.T) {
	t.Parallel()
	whole := signin.SignIn{SessionID: "s", TenantID: "t", Member: "m", At: time.Unix(1, 0)}
	if _, err := signin.NewSignIn(whole); err != nil {
		t.Fatalf("whole: %v", err)
	}
	for name, s := range map[string]signin.SignIn{
		"session": {TenantID: "t", Member: "m", At: whole.At},
		"company": {SessionID: "s", Member: "m", At: whole.At},
		"member":  {SessionID: "s", TenantID: "t", At: whole.At},
		"time":    {SessionID: "s", TenantID: "t", Member: "m"},
	} {
		if _, err := signin.NewSignIn(s); !errors.Is(err, signin.ErrInvalid) {
			t.Errorf("no %s: %v", name, err)
		}
	}
}
