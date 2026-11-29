package quotationtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Policy is a fixed commerce policy for the quotation handlers: the zero value reads the defaults.
type Policy struct {
	// Set, when non-nil, edits the defaults before they are answered.
	Set func(*commercepolicy.Policy)
}

// ReadPolicy answers the defaults, edited by Set.
func (p Policy) ReadPolicy(context.Context, tenant.ID) (commercepolicy.Versioned, error) {
	v := commercepolicy.Initial()
	if p.Set != nil {
		p.Set(&v.Policy)
	}
	return v, nil
}
