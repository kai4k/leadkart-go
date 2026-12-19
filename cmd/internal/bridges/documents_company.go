package bridges

import (
	"context"

	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// CopyLabels tells the documents module what the company names each copy of a kind (ADR 0085),
// through the Company Settings query. It is the documents module's printdoc.LabelReader.
type CopyLabels struct {
	Labels companysettingsquery.CopyLabelsHandler
}

// CopyLabels answers the labels of k's copies.
func (b CopyLabels) CopyLabels(ctx context.Context, tenantID tenant.ID, k kind.Slug) ([]string, error) {
	return b.Labels.Handle(ctx, companysettingsquery.CopyLabelsQuery{TenantID: tenantID, Kind: string(k)})
}
