// dispatch_eway.go — the company's e-way rule for Dispatch, read from Orders' replica of the commerce policy.
package bridges

import (
	"context"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// PolicyReader is the read of Orders' policy replica this bridge uses.
type PolicyReader interface {
	ReadPolicy(ctx context.Context, tenantID tenancy.ID) (commercepolicy.Versioned, error)
}

// DispatchEwayRule answers dispatch's command.EwayRuleReader.
type DispatchEwayRule struct {
	Policy PolicyReader
}

// EwayBlocks satisfies dispatch's command.EwayRuleReader.
func (b DispatchEwayRule) EwayBlocks(ctx context.Context, tenantID tenancy.ID) (bool, error) {
	v, err := b.Policy.ReadPolicy(ctx, tenantID)
	if err != nil {
		return false, fmt.Errorf("read the e-way rule: %w", err)
	}
	// policy-reads: eway.enforcement
	return v.Policy.Eway.Enforcement == commercepolicy.EwayBlock, nil
}
