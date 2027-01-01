package integrationevents

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

func TestFromDomainEvent_BatchFilled(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := ids.NewV7(), ids.NewV7(), ids.NewV7(), ids.NewV7()
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.FixedZone("IST", 19800))
	got, err := FromDomainEvent(batch.FilledEvent{
		BatchID: batch.ID(bid.String()), ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()),
		ActorID: memberid.ID(actor.String()), Fields: []string{"expiry_date", "mrp"}, At: at,
	})
	require.NoError(t, err)
	require.Equal(t, BatchFilledV1{
		BatchID: bid, ProductID: pid, TenantIDClaim: tid, FilledFields: []string{"expiry_date", "mrp"},
		FilledAt: at.UTC(), FilledByMembershipID: actor, OccurredAtUTC: at.UTC(),
	}, got)
	require.Equal(t, "inventory.batch_filled.v1", got.Topic())
}

func TestFromDomainEvent_RegisteredIsOneItem(t *testing.T) {
	t.Parallel()
	pid, bid, tid, imp := ids.NewV7(), ids.NewV7(), ids.NewV7(), ids.NewV7()
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	gotP, err := FromDomainEvent(product.Registered{
		ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()), Source: product.SourceImport,
		Origin: bulkimport.Origin{ImportID: imp, SourceKey: "k1"}, At: at,
	})
	require.NoError(t, err)
	require.Equal(t, ProductsRegisteredV1{
		Source: "import", ImportID: imp, TenantIDClaim: tid, Items: []ProductRegisteredItem{{ProductID: pid}}, OccurredAtUTC: at,
	}, gotP)
	require.Equal(t, "inventory.products_registered.v1", gotP.Topic())

	gotB, err := FromDomainEvent(batch.Registered{
		BatchID: batch.ID(bid.String()), ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()),
		Source: batch.SourceManual, OpeningQty: 12, At: at,
	})
	require.NoError(t, err)
	require.Equal(t, BatchesRegisteredV1{
		Source: "manual", TenantIDClaim: tid, Items: []BatchRegisteredItem{{BatchID: bid, ProductID: pid, OpeningQty: 12}}, OccurredAtUTC: at,
	}, gotB)
	require.Equal(t, "inventory.batches_registered.v1", gotB.Topic())
}

func TestCoalesceRegistered_OneEventPerSourceAndImport(t *testing.T) {
	t.Parallel()
	tid, imp := ids.NewV7(), ids.NewV7()
	a, b, c := ids.NewV7(), ids.NewV7(), ids.NewV7()
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	reg := func(id uuid.UUID, source string, importID uuid.UUID) Event {
		return ProductsRegisteredV1{Source: source, ImportID: importID, TenantIDClaim: tid, Items: []ProductRegisteredItem{{ProductID: id}}, OccurredAtUTC: at}
	}
	updated := ProductUpdatedV1{ProductID: a, TenantIDClaim: tid}
	got := CoalesceRegistered([]Event{reg(a, "import", imp), updated, reg(b, "import", imp), reg(c, "manual", uuid.Nil)})
	require.Len(t, got, 3)
	require.Equal(t, []ProductRegisteredItem{{ProductID: a}, {ProductID: b}}, got[0].(ProductsRegisteredV1).Items)
	require.Equal(t, updated, got[1])
	require.Equal(t, "manual", got[2].(ProductsRegisteredV1).Source)
}

func TestFromDomainEvent_ProductUpdatedByStaffCarriesNoMember(t *testing.T) {
	t.Parallel()
	pid, tid := ids.NewV7(), ids.NewV7()
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	got, err := FromDomainEvent(product.UpdatedEvent{
		ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()), ChangedFields: []string{"manufacturer"}, At: at,
	})
	require.NoError(t, err, "a change LeadKart staff made (the maker link of their import) has no member to name")
	require.Equal(t, uuid.Nil, got.(ProductUpdatedV1).UpdatedByMembershipID)
}

func TestFromDomainEvent_BatchFilledByStaffCarriesNoMember(t *testing.T) {
	t.Parallel()
	bid, pid, tid := ids.NewV7(), ids.NewV7(), ids.NewV7()
	got, err := FromDomainEvent(batch.FilledEvent{
		BatchID: batch.ID(bid.String()), ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()),
		Fields: []string{"supplier_id"}, At: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, got.(BatchFilledV1).FilledByMembershipID)
}

// A registered event names the member who made the records (the importer), none for LeadKart staff: the
// maker relink of an import's own chunk is recorded under that member.
func TestFromDomainEvent_RegisteredNamesItsMember(t *testing.T) {
	t.Parallel()
	pid, bid, tid, by := ids.NewV7(), ids.NewV7(), ids.NewV7(), ids.NewV7()
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	gotP, err := FromDomainEvent(product.Registered{
		ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()), ActorID: memberid.ID(by.String()), Source: product.SourceImport, At: at,
	})
	require.NoError(t, err)
	require.Equal(t, by, gotP.(ProductsRegisteredV1).CreatedByMembershipID)
	gotB, err := FromDomainEvent(batch.Registered{
		BatchID: batch.ID(bid.String()), ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()),
		ActorID: memberid.ID(by.String()), Source: batch.SourceImport, At: at,
	})
	require.NoError(t, err)
	require.Equal(t, by, gotB.(BatchesRegisteredV1).CreatedByMembershipID)

	staffP, err := FromDomainEvent(product.Registered{ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()), Source: product.SourceImport, At: at})
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, staffP.(ProductsRegisteredV1).CreatedByMembershipID, "LeadKart staff have no membership")
}

func TestCoalesceRegistered_KeepsTheMemberOfTheChunk(t *testing.T) {
	t.Parallel()
	tid, imp, by := ids.NewV7(), ids.NewV7(), ids.NewV7()
	reg := func(id uuid.UUID) Event {
		return ProductsRegisteredV1{Source: "import", ImportID: imp, TenantIDClaim: tid, CreatedByMembershipID: by, Items: []ProductRegisteredItem{{ProductID: id}}}
	}
	got := CoalesceRegistered([]Event{reg(ids.NewV7()), reg(ids.NewV7())})
	require.Len(t, got, 1)
	require.Equal(t, by, got[0].(ProductsRegisteredV1).CreatedByMembershipID)
}

// The corrected events are the audit record of a correction: who, what and why.
func TestFromDomainEvent_Corrected(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := ids.NewV7(), ids.NewV7(), ids.NewV7(), ids.NewV7()
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.FixedZone("IST", 19800))

	gotB, err := FromDomainEvent(batch.CorrectedEvent{
		BatchID: batch.ID(bid.String()), ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()),
		ActorID: memberid.ID(actor.String()), ChangedFields: []string{"mrp"}, Reason: "typed wrong", At: at,
	})
	require.NoError(t, err)
	require.Equal(t, BatchCorrectedV1{
		BatchID: bid, ProductID: pid, TenantIDClaim: tid, ChangedFields: []string{"mrp"},
		Reason: "typed wrong", CorrectedByMembership: actor, OccurredAtUTC: at.UTC(),
	}, gotB)

	gotBlocked, err := FromDomainEvent(batch.BlockedEvent{
		BatchID: batch.ID(bid.String()), ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()),
		ActorID: memberid.ID(actor.String()), Reason: "recall", At: at,
	})
	require.NoError(t, err)
	require.Equal(t, BatchBlockedV1{
		BatchID: bid, ProductID: pid, TenantIDClaim: tid,
		Reason: "recall", BlockedByMembership: actor, OccurredAtUTC: at.UTC(),
	}, gotBlocked)

	gotUnblocked, err := FromDomainEvent(batch.UnblockedEvent{
		BatchID: batch.ID(bid.String()), ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()),
		ActorID: memberid.ID(actor.String()), Reason: "cleared", At: at,
	})
	require.NoError(t, err)
	require.Equal(t, BatchUnblockedV1{
		BatchID: bid, ProductID: pid, TenantIDClaim: tid,
		Reason: "cleared", UnblockedByMembership: actor, OccurredAtUTC: at.UTC(),
	}, gotUnblocked)

	gotP, err := FromDomainEvent(product.CorrectedEvent{
		ProductID: product.ID(pid.String()), TenantID: tenancy.ID(tid.String()),
		ActorID: memberid.ID(actor.String()), ChangedFields: []string{"hsn_code"}, Reason: "typed wrong", At: at,
	})
	require.NoError(t, err)
	require.Equal(t, ProductCorrectedV1{
		ProductID: pid, TenantIDClaim: tid, ChangedFields: []string{"hsn_code"},
		Reason: "typed wrong", CorrectedByMembership: actor, OccurredAtUTC: at.UTC(),
	}, gotP)
}
