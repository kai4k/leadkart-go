package bridges

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	importsquery "github.com/leadkart/leadkart-go/internal/imports/app/query"
)

// ImportLedger binds bulkimport.Ledger, the imports module's store as every per-row import kind sees
// it (the source-key ledger and the Import inbox, ADR 0081), to the imports module's handlers. Each
// owning module (Purchase, Inventory, Orders) lands its chunk's keys and to-fix rows through it
// inside the chunk's transaction (the precedent of ADR 0072): the records, the claims and the held
// rows commit or roll back together. Land fails closed with [pg.ErrNoActiveTx] without one
// (pg.Transactor.WithinTx always opens a NEW transaction, so a step that opened its own would commit
// apart from the chunk). cmd/api builds the one instance (importLedger, in importDeps) and hands it
// to each kind's app builder.
type ImportLedger struct {
	Lands importscommand.LandRowsHandler
	Keys  importsquery.KnownKeysHandler
}

var _ bulkimport.Ledger = ImportLedger{}

// Known answers the claimed keys of kind among keys, through the transaction on ctx when there is one
// (a chunk sees its own earlier claims).
func (b ImportLedger) Known(ctx context.Context, tenantID tenancy.ID, kind bulkimport.Kind, keys []string) (map[string]bulkimport.Known, error) {
	got, err := b.Keys.Handle(ctx, importsquery.KnownKeysQuery{TenantID: tenant.ID(tenantID.String()), Kind: kind, Keys: keys})
	if err != nil {
		return nil, err
	}
	out := make(map[string]bulkimport.Known, len(got))
	for key, k := range got {
		imp, err := uuid.Parse(k.ImportID)
		if err != nil {
			return nil, fmt.Errorf("import ledger: stored import id: %w", err)
		}
		out[key] = bulkimport.Known{RecordID: k.RecordID, ImportID: imp}
	}
	return out, nil
}

// Land claims the chunk's landed keys, then holds its to-fix rows, and answers how many held rows are
// new to the inbox; a taken key is bulkimport.ErrConflict.
func (b ImportLedger) Land(ctx context.Context, tenantID tenancy.ID, importID uuid.UUID, kind bulkimport.Kind, actor bulkimport.Actor, l bulkimport.Landing) (int, error) {
	if err := pg.RequireTx(ctx); err != nil {
		return 0, err
	}
	return b.Lands.Handle(ctx, importscommand.LandRowsCommand{
		TenantID: tenant.ID(tenantID.String()), ImportID: importID.String(), Kind: kind, Actor: actor,
		Claims: l.Claims, Incomplete: l.Incomplete, Holds: l.Holds,
	})
}
