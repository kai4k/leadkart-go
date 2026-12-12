// Package policytest is a fixed Inventory policy reader for tests.
package policytest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Reader reads one fixed policy, whatever the company.
type Reader struct{ Value commercepolicy.Versioned }

// ReadPolicy returns the fixed policy.
func (r Reader) ReadPolicy(context.Context, tenant.ID) (commercepolicy.Versioned, error) {
	return r.Value, nil
}

// Default is a reader of the default policy (stop one month before the printed month, business day at
// the default offset).
func Default() Reader { return With(commercepolicy.Default()) }

// With is a reader of p.
func With(p commercepolicy.Policy) Reader {
	return Reader{Value: commercepolicy.Versioned{Version: 1, Policy: p}}
}
