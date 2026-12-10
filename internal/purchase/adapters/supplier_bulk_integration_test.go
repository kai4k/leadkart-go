//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

func importedSupplier(t *testing.T, tid tenant.ID, name, gstin string, inactive bool) *supplier.Supplier {
	t.Helper()
	s, err := supplier.NewImported(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Operator: uuid.New(),
		Details: supplier.Details{Name: name, Kind: supplier.KindPacking, GSTIN: gstin, StateCode: "27"}, Now: supplierImportedAt, Inactive: inactive})
	require.NoError(t, err)
	return s
}

// A chunk's suppliers go in as one statement: an inactive one may share a live one's GSTIN, a second
// live one may not (and then nothing of the chunk is written), and the live GSTINs read back by id.
func TestSupplierRepository_AddManyAndTheLiveGSTINs(t *testing.T) {
	pool := purchasePool(t)
	repo := adapters.NewSupplierRepository(pool, pg.NewTransactor(pool))
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	const g = "27AAACM1234C1Z5"

	live := importedSupplier(t, tid, "Live Co", g, false)
	asleep := importedSupplier(t, tid, "Asleep Co", g, true)
	require.NoError(t, repo.AddMany(ctx, tid, []*supplier.Supplier{live, asleep}))
	got, err := repo.GetByID(ctx, tid, asleep.ID())
	require.NoError(t, err)
	require.False(t, got.IsActive())
	require.Equal(t, asleep.OperatorPersonID(), got.OperatorPersonID())
	require.Equal(t, "AAACM1234C", got.Details().PAN)

	byGSTIN, err := repo.ListLiveGSTINs(ctx, tid, []string{g, "29AAACP1234C1Z5"})
	require.NoError(t, err)
	require.Equal(t, map[string]supplier.ID{g: live.ID()}, byGSTIN)
	other, err := repo.ListLiveGSTINs(ctx, tenant.ID(ids.NewV7().String()), []string{g})
	require.NoError(t, err)
	require.Empty(t, other, "another company's suppliers are not this one's")

	fresh := importedSupplier(t, tid, "Fresh Co", "", false)
	twin := importedSupplier(t, tid, "Twin Co", g, false)
	require.ErrorIs(t, repo.AddMany(ctx, tid, []*supplier.Supplier{fresh, twin}), supplier.ErrGSTINTaken)
	_, err = repo.GetByID(ctx, tid, fresh.ID())
	require.ErrorIs(t, err, supplier.ErrNotFound, "one statement: nothing of the chunk is written")
}

// ledgerSpy is the imports module's ledger as the retry sees it: nothing claimed before, every Land kept.
type ledgerSpy struct{ lands []bulkimport.Landing }

func (*ledgerSpy) Known(context.Context, tenancy.ID, bulkimport.Kind, []string) (map[string]bulkimport.Known, error) {
	return map[string]bulkimport.Known{}, nil
}

func (l *ledgerSpy) Land(ctx context.Context, _ tenancy.ID, _ uuid.UUID, _ bulkimport.Kind, _ bulkimport.Actor, in bulkimport.Landing) (int, error) {
	if err := pg.RequireTx(ctx); err != nil {
		return 0, err
	}
	l.lands = append(l.lands, in)
	return len(in.Holds), nil
}

type eventSpy struct{ events []integrationevents.Event }

func (e *eventSpy) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	e.events = append(e.events, evs...)
	return nil
}

type noBudget struct{}

func (noBudget) Allow(string) (bool, time.Duration) { return false, time.Minute }

// A retry from the Import inbox runs inside the inbox's transaction: it lands the row there, holds
// nothing (a row still to fix stays as the inbox has it), spends no bulk budget and says Retry.
func TestImportSuppliers_ARetryLandsInsideTheCallersTransaction(t *testing.T) {
	pool := purchasePool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewSupplierRepository(pool, tx)
	ledger, events := &ledgerSpy{}, &eventSpy{}
	h := command.NewImportSuppliersHandler(tx, repo, ledger, events, noBudget{}, func() time.Time { return supplierImportedAt },
		func() supplier.ID { return supplier.ID(ids.NewV7().String()) }, uuid.New)
	tid := tenant.ID(ids.NewV7().String())
	member := membership.ID(uuid.NewString())
	importID := uuid.New()
	cmd := command.ImportSuppliersCommand{TenantID: tid, Actor: bulkimport.Actor{MembershipID: uuid.MustParse(string(member))}, Retry: true,
		Request: bulkimport.LandingRequest[command.ImportSupplierRow]{ImportID: importID, Rows: []command.ImportSupplierRow{
			{Key: "R1", Name: "Fixed Co", Kind: "Packing", State: "27"},
			{Key: "R2", Name: "Still Nowhere"},
		}}}

	var res bulkimport.LandingResult
	require.NoError(t, tx.WithinTenantTx(t.Context(), tid.String(), func(ctx context.Context) error {
		var err error
		res, err = h.Handle(ctx, cmd)
		return err
	}))
	require.Equal(t, bulkimport.StateCreated, res.Rows[0].State)
	require.Equal(t, bulkimport.StateToFix, res.Rows[1].State)
	got, err := repo.GetByID(t.Context(), tid, supplier.ID(res.Rows[0].ID))
	require.NoError(t, err)
	require.Equal(t, member, got.CreatedBy())

	require.Len(t, ledger.lands, 1)
	require.Equal(t, map[string]string{"R1": res.Rows[0].ID}, ledger.lands[0].Claims)
	require.Empty(t, ledger.lands[0].Holds, "a retry holds nothing")
	require.Len(t, events.events, 1)
	ev := events.events[0].(integrationevents.SuppliersImportedV1)
	require.True(t, ev.Retry)
	require.Equal(t, 1, ev.Created)
	require.Zero(t, ev.Failed)
	require.Equal(t, importID, ev.ImportID)
}
