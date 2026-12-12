//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; each case is a few short tenant-scoped
// statements on a fresh tenant.
// arch-test:parallel-safe — every test mints a fresh tenant; the tables are RLS-scoped.

package adapters_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// noSuppliers answers no supplier: these proofs are about keys and stock, not makers.
type noSuppliers struct{}

func (noSuppliers) Facts(context.Context, tenant.ID, command.SupplierFactsAsk) (command.SupplierFactSet, error) {
	return command.SupplierFactSet{}, nil
}

// noHeldRows holds nothing: these proofs commit chunks, they retry none.
type noHeldRows struct{}

func (noHeldRows) HeldRow(context.Context, tenant.ID, uuid.UUID) (bulkimport.HeldRowView, error) {
	return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
}

// importRig is the two catalogue imports over the real repositories, in one fresh company.
type importRig struct {
	*stockRig
	productsH command.ImportProductsHandler
	batchesH  command.ImportBatchesHandler
	movements *adapters.StockMovementRepository
	actor     bulkimport.Actor
}

func newImportRig(t *testing.T) *importRig {
	t.Helper()
	rig := newStockRig(t)
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	movements := adapters.NewStockMovementRepository(pool, tx)
	clock := func() time.Time { return fixedNow }
	return &importRig{
		stockRig: rig, movements: movements,
		actor: bulkimport.Actor{MembershipID: uuid.MustParse(rig.actor.String())},
		productsH: command.NewImportProductsHandler(tx, rig.products, policy, noSuppliers{}, noHeldRows{}, adapters.NewOutboxEnqueuer(), clock,
			func() product.ID { return product.ID(ids.NewV7().String()) }, ids.NewV7),
		batchesH: command.NewImportBatchesHandler(tx, rig.batches, rig.products, movements, policy, noSuppliers{}, noHeldRows{}, adapters.NewOutboxEnqueuer(), clock,
			func() batch.ID { return batch.ID(ids.NewV7().String()) }, func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }, ids.NewV7),
	}
}

func (r *importRig) importProducts(t *testing.T, importID uuid.UUID, rows ...command.ImportProductRow) (bulkimport.LandingResult, error) {
	t.Helper()
	return r.productsH.Handle(r.ctx, command.ImportProductsCommand{TenantID: r.tid, Actor: r.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportProductRow]{ImportID: importID, FileName: "nemo.xlsx", LastChunk: true, Rows: rows}})
}

func (r *importRig) importBatches(t *testing.T, importID uuid.UUID, rows ...command.ImportBatchRow) (bulkimport.LandingResult, error) {
	t.Helper()
	return r.batchesH.Handle(r.ctx, command.ImportBatchesCommand{TenantID: r.tid, Actor: r.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportBatchRow]{ImportID: importID, FileName: "nemo.xlsx", LastChunk: true, Rows: rows}})
}

// movementsOf is the ledger rows of one batch.
func (r *importRig) movementsOf(t *testing.T, id batch.ID) int {
	t.Helper()
	page, err := r.movements.ListByBatchPage(r.ctx, r.tid, id, stockmovement.PageRequest{PageSize: pagination.MaxPageSize})
	require.NoError(t, err)
	return len(page.Items)
}

func landedKey(t *testing.T, got map[string]batch.Keyed, key string) batch.ID {
	t.Helper()
	k, ok := got[key]
	require.True(t, ok, "key %q landed", key)
	return k.ID
}

// Commits racing on one batch key land it once: the unique source key lets one win, the others answer
// already_there or a conflict, and the opening stock is posted by the winner alone.
func TestImports_ConcurrentCommitsOfOneKeyLandOnce(t *testing.T) {
	t.Parallel()
	t.Run("batches", func(t *testing.T) {
		t.Parallel()
		rig := newImportRig(t)
		_, err := rig.importProducts(t, uuid.New(), command.ImportProductRow{Key: "P1", Name: "NEMOCIN 250", HSNCode: "3004", DosageForm: "Tablet", PackSize: "10"})
		require.NoError(t, err)
		// each racer has its own batch number: only the source key can make one of them lose
		row := func(i int) command.ImportBatchRow {
			return command.ImportBatchRow{Key: "B1", ProductKey: "P1", BatchNumber: fmt.Sprintf("NB%d", i), Expiry: "2099-03", OpeningStock: "5"}
		}

		const racers = 6
		var wg sync.WaitGroup
		results := make([]error, racers)
		for i := range racers {
			wg.Go(func() { _, results[i] = rig.importBatches(t, uuid.New(), row(i)) })
		}
		wg.Wait()
		for _, err := range results {
			if err != nil {
				require.ErrorIs(t, err, bulkimport.ErrConflict, "a loser answers a conflict, never anything else")
			}
		}

		got, err := rig.batches.ListIDsBySourceKeys(rig.ctx, rig.tid, []string{"B1"})
		require.NoError(t, err)
		id := landedKey(t, got, "B1")
		b, err := rig.batches.GetByID(rig.ctx, rig.tid, id)
		require.NoError(t, err)
		require.EqualValues(t, 5, b.QuantityOnHand(), "the opening stock is the stock of one commit")
		require.Equal(t, 1, rig.movementsOf(t, id), "one opening movement")
	})
}

// Each batch of a chunk posts its opening stock once: one movement, on hand equal to the stock.
func TestImports_OpeningStockPostsOncePerBatch(t *testing.T) {
	t.Parallel()
	rig := newImportRig(t)
	_, err := rig.importProducts(t, uuid.New(), command.ImportProductRow{Key: "P1", Name: "NEMOCIN 250", HSNCode: "3004", DosageForm: "Tablet", PackSize: "10"})
	require.NoError(t, err)
	res, err := rig.importBatches(t, uuid.New(),
		command.ImportBatchRow{Key: "B1", ProductKey: "P1", BatchNumber: "NB1", Expiry: "2099-03", OpeningStock: "5"},
		command.ImportBatchRow{Key: "B2", ProductKey: "P1", BatchNumber: "NB2", Expiry: "2099-04", OpeningStock: "7"},
		command.ImportBatchRow{Key: "B3", ProductKey: "P1", BatchNumber: "NB3", Expiry: "2099-05"})
	require.NoError(t, err)
	require.Len(t, res.Rows, 3)

	got, err := rig.batches.ListIDsBySourceKeys(rig.ctx, rig.tid, []string{"B1", "B2", "B3"})
	require.NoError(t, err)
	for key, want := range map[string]int64{"B1": 5, "B2": 7, "B3": 0} {
		id := landedKey(t, got, key)
		b, err := rig.batches.GetByID(rig.ctx, rig.tid, id)
		require.NoError(t, err)
		require.Equal(t, want, b.QuantityOnHand(), key)
		wantMoves := 1
		if want == 0 {
			wantMoves = 0
		}
		require.Equal(t, wantMoves, rig.movementsOf(t, id), key)
	}
}

// A workbook run again (a new import of the same keys) answers every row already_there and posts nothing again.
func TestImports_ReplayedCommitPostsNothing(t *testing.T) {
	t.Parallel()
	t.Run("products", func(t *testing.T) {
		t.Parallel()
		rig := newImportRig(t)
		rows := []command.ImportProductRow{
			{Key: "P1", Name: "NEMOCIN 250", HSNCode: "3004", DosageForm: "Tablet", PackSize: "10"},
			{Key: "P2", Name: "NEMOCIN 500", HSNCode: "3004", DosageForm: "Tablet", PackSize: "10"},
		}
		first, err := rig.importProducts(t, uuid.New(), rows...)
		require.NoError(t, err)
		second, err := rig.importProducts(t, uuid.New(), rows...)
		require.NoError(t, err)
		for i, r := range second.Rows {
			require.Equal(t, bulkimport.StateAlreadyThere, r.State, r.SourceKey)
			require.Equal(t, first.Rows[i].ID, r.ID, "the record the first commit made")
		}
		got, err := rig.products.ListIDsBySourceKeys(rig.ctx, rig.tid, []string{"P1", "P2"})
		require.NoError(t, err)
		require.Len(t, got, 2, "no second record per key")
	})
	t.Run("batches", func(t *testing.T) {
		t.Parallel()
		rig := newImportRig(t)
		_, err := rig.importProducts(t, uuid.New(), command.ImportProductRow{Key: "P1", Name: "NEMOCIN 250", HSNCode: "3004", DosageForm: "Tablet", PackSize: "10"})
		require.NoError(t, err)
		row := command.ImportBatchRow{Key: "B1", ProductKey: "P1", BatchNumber: "NB1", Expiry: "2099-03", OpeningStock: "5"}
		first, err := rig.importBatches(t, uuid.New(), row)
		require.NoError(t, err)
		require.Contains(t, []bulkimport.State{bulkimport.StateCreated, bulkimport.StateIncomplete}, first.Rows[0].State, "the batch landed")
		second, err := rig.importBatches(t, uuid.New(), row)
		require.NoError(t, err)
		require.Equal(t, bulkimport.StateAlreadyThere, second.Rows[0].State)
		require.Equal(t, first.Rows[0].ID, second.Rows[0].ID)
		id := batch.ID(first.Rows[0].ID)
		b, err := rig.batches.GetByID(rig.ctx, rig.tid, id)
		require.NoError(t, err)
		require.EqualValues(t, 5, b.QuantityOnHand(), "the rerun posted no stock")
		require.Equal(t, 1, rig.movementsOf(t, id), "no second opening movement")
	})
}
