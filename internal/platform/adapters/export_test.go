package adapters

import (
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
)

// ContactWalkInfo is one walk of a contact-list request as the reader plans it, for the plan gate and the planning tests.
type ContactWalkInfo struct {
	Selector, State string
	Budget          int
	Residual        bool
}

// ContactWalks is the reader's plan of a request: the walks it would run.
func ContactWalks(sort listquery.Sort, f query.ContactFilter) ([]ContactWalkInfo, error) {
	walks, err := planContactWalks(sort, f)
	out := make([]ContactWalkInfo, 0, len(walks))
	for _, w := range walks {
		out = append(out, ContactWalkInfo{Selector: w.selector, State: w.state, Budget: w.budget, Residual: w.residual})
	}
	return out, err
}
