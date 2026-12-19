package bridges

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// NoCopyLabels answers that a company has set no copy labels, until Company Settings stores them.
type NoCopyLabels struct{}

// CopyLabels answers none.
func (NoCopyLabels) CopyLabels(context.Context, tenant.ID, kind.Slug) ([]string, error) {
	return nil, nil
}
