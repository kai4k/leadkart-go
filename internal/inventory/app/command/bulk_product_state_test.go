package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
