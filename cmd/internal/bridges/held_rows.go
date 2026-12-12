package bridges

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importsquery "github.com/leadkart/leadkart-go/internal/imports/app/query"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
)

// HeldRows binds an owning module's retry (what is this held row: its import, kind, key, payload,
// version and whether it is open) to the imports module's inbox read. It is a read only: the retry
// never writes the inbox, the chunk event does (design 2026-12-12 §4.2.3). NotFound is the module's
// own error for a row that is not there (it maps to 404 inbox_row_not_found).
//
// Interim: the imports module's GetHeldRowHandler replaces the inbox read behind it.
type HeldRows struct {
	Rows     importsquery.GetInboxRowHandler
	NotFound error
}

// HeldRow answers the held row, or the module's NotFound for a row the company does not have.
func (b HeldRows) HeldRow(ctx context.Context, tenantID tenant.ID, rowID uuid.UUID) (bulkimport.HeldRowView, error) {
	v, err := b.Rows.Handle(ctx, importsquery.GetInboxRowQuery{TenantID: tenantID, ID: inbox.ID(rowID.String()),
		May: func(bulkimport.Kind) bool { return true }}) // the module's route gates the kind's permission
	if errors.Is(err, importsquery.ErrInboxRowNotFound) {
		return bulkimport.HeldRowView{}, b.NotFound
	}
	if err != nil {
		return bulkimport.HeldRowView{}, err
	}
	id, err := uuid.Parse(v.ID)
	if err != nil {
		return bulkimport.HeldRowView{}, err
	}
	imp, err := uuid.Parse(v.ImportID)
	if err != nil {
		return bulkimport.HeldRowView{}, err
	}
	return bulkimport.HeldRowView{RowID: id, ImportID: imp, Kind: bulkimport.Kind(v.Kind), SourceKey: v.SourceKey,
		Payload: v.Payload, Version: v.Version, Open: v.Status == inbox.StatusOpen}, nil
}
