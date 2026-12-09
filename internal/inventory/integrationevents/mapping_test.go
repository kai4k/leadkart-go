package integrationevents

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func TestFromDomainEvent_BatchFilled(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := ids.NewV7(), ids.NewV7(), ids.NewV7(), ids.NewV7()
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.FixedZone("IST", 19800))
	got, err := FromDomainEvent(batch.FilledEvent{
		BatchID: batch.ID(bid.String()), ProductID: product.ID(pid.String()), TenantID: tenant.ID(tid.String()),
		ActorID: membership.ID(actor.String()), Fields: []string{"expiry_date", "mrp"}, At: at,
	})
	require.NoError(t, err)
	require.Equal(t, BatchFilledV1{
		BatchID: bid, ProductID: pid, TenantIDClaim: tid, FilledFields: []string{"expiry_date", "mrp"},
		FilledAt: at.UTC(), FilledByMembershipID: actor, OccurredAtUTC: at.UTC(),
	}, got)
	require.Equal(t, "inventory.batch_filled.v1", got.Topic())
}
