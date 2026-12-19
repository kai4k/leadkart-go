package command_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func TestBulkDeactivate_SkipsAlreadyInactive(t *testing.T) {
	t.Parallel()
	repo := newFakeProductRepo()
	tid := newTenantID(t)
	actor := newMembershipID(t)
	active := seedProduct(t, repo, tid, actor, "BULK-1")
	inactive := seedProduct(t, repo, tid, actor, "BULK-2")
	require.NoError(t, inactive.Deactivate(actor, fixedNow))
	missing := product.ID(uuid.NewString())
	now := func() time.Time { return fixedNow }
	h := command.NewBulkProductStateHandler(command.NewDeactivateProductHandler(repo, now), command.NewReactivateProductHandler(repo, now))
	cmd := command.BulkProductStateCommand{
		TenantID: tid, ActorMembershipID: actor,
		ProductIDs: []product.ID{active.ID(), inactive.ID(), missing},
	}

	got, err := h.Handle(t.Context(), cmd)

	require.NoError(t, err)
	assert.Equal(t, 1, got.Changed)
	assert.ElementsMatch(t, []command.SkippedProduct{
		{ID: inactive.ID(), Code: "unchanged"},
		{ID: missing, Code: "product_not_found"},
	}, got.Skipped)
	assert.False(t, active.IsActive())

	cmd.Active = true
	got, err = h.Handle(t.Context(), cmd)

	require.NoError(t, err)
	assert.Equal(t, 2, got.Changed)
	assert.Equal(t, []command.SkippedProduct{{ID: missing, Code: "product_not_found"}}, got.Skipped)
	assert.True(t, active.IsActive())
	assert.True(t, inactive.IsActive())
}

func TestBulkProductState_Refuses(t *testing.T) {
	t.Parallel()
	repo := newFakeProductRepo()
	now := func() time.Time { return fixedNow }
	h := command.NewBulkProductStateHandler(command.NewDeactivateProductHandler(repo, now), command.NewReactivateProductHandler(repo, now))
	ids := make([]product.ID, command.MaxBulkProducts+1)
	for i := range ids {
		ids[i] = product.ID(uuid.NewString())
	}

	_, err := h.Handle(t.Context(), command.BulkProductStateCommand{TenantID: newTenantID(t), ActorMembershipID: newMembershipID(t), ProductIDs: ids})
	require.ErrorIs(t, err, command.ErrBulkTooManyProducts)

	_, err = h.Handle(t.Context(), command.BulkProductStateCommand{ActorMembershipID: newMembershipID(t), ProductIDs: ids[:1]})
	assert.Error(t, err, "a missing tenant must be refused")
}

// failingFor is a product repository whose update of one medicine fails.
type failingFor struct {
	product.Repository
	id  product.ID
	err error
}

func (f failingFor) UpdateByID(ctx context.Context, tid tenant.ID, id product.ID, fn func(*product.Product) (bool, error)) error {
	if id == f.id {
		return f.err
	}
	return f.Repository.UpdateByID(ctx, tid, id, fn)
}

// An unexpected failure of one medicine skips it and the rest are still changed: the changes already made are never
// hidden behind a failed call.
func TestBulkDeactivate_AnUnexpectedFailureSkipsThatMedicineAndGoesOn(t *testing.T) {
	t.Parallel()
	repo := newFakeProductRepo()
	tid := newTenantID(t)
	actor := newMembershipID(t)
	broken := seedProduct(t, repo, tid, actor, "BULK-3")
	fine := seedProduct(t, repo, tid, actor, "BULK-4")
	boom := errors.New("database is down")
	failing := failingFor{Repository: repo, id: broken.ID(), err: boom}
	now := func() time.Time { return fixedNow }
	h := command.NewBulkProductStateHandler(command.NewDeactivateProductHandler(failing, now), command.NewReactivateProductHandler(failing, now))

	got, err := h.Handle(t.Context(), command.BulkProductStateCommand{
		TenantID: tid, ActorMembershipID: actor, ProductIDs: []product.ID{broken.ID(), fine.ID()},
	})

	require.NoError(t, err)
	assert.Equal(t, 1, got.Changed)
	require.Len(t, got.Skipped, 1)
	assert.Equal(t, broken.ID(), got.Skipped[0].ID)
	assert.Equal(t, "internal_error", got.Skipped[0].Code)
	assert.ErrorIs(t, got.Skipped[0].Err, boom)
}
