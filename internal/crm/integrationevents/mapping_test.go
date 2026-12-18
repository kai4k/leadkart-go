package integrationevents_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadnote"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// All UUIDs used in this test are deterministic so a snapshot-shaped
// assertion is trivial to write.
var (
	leadID   = uuid.MustParse("01923400-0000-7000-8000-000000000001")
	tenantID = uuid.MustParse("01923400-0000-7000-8000-000000000002")
	memberA  = uuid.MustParse("01923400-0000-7000-8000-000000000003")
	memberB  = uuid.MustParse("01923400-0000-7000-8000-000000000004")
	callID   = uuid.MustParse("01923400-0000-7000-8000-000000000006")
	at       = time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)
)

func registered(lead uuid.UUID, source crmlead.RegisteredSource, origin *bulkimport.Origin) crmlead.Registered {
	return crmlead.Registered{LeadID: crmlead.ID(lead.String()), TenantID: tenant.ID(tenantID.String()),
		Source: source, Origin: origin, Stage: crmlead.StageNew, At: at}
}

func TestFromDomainEvent_RegisteredV1(t *testing.T) {
	t.Parallel()
	got, err := integrationevents.FromDomainEvent(registered(leadID, crmlead.RegisteredManual, nil))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	v1, ok := got.(integrationevents.LeadsRegisteredV1)
	if !ok {
		t.Fatalf("type: %T", got)
	}
	if v1.TenantIDClaim != tenantID || v1.Source != "manual" || v1.ImportID != uuid.Nil ||
		len(v1.Items) != 1 || v1.Items[0].LeadID != leadID || v1.Items[0].Stage != "new" {
		t.Fatalf("fields: %+v", v1)
	}
	if v1.Topic() != "crm.leads_registered.v1" {
		t.Fatalf("topic: %q", v1.Topic())
	}
}

// One write's Registered events of one source and import are one integration event, placed where the first
// stood; another source, another import and every other fact stay apart, in order.
func TestFromDomainEvent_LeadsRegisteredIsBatched(t *testing.T) {
	t.Parallel()
	imp, other := uuid.New(), uuid.New()
	second, third := uuid.New(), uuid.New()
	assigned := crmlead.AssignedEvent{LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID(tenantID.String()),
		AssigneeMembershipID: memberA.String(), AssignedByMembershipID: memberB.String(), At: at}
	got, err := integrationevents.FromDomainEvents([]any{
		registered(leadID, crmlead.RegisteredImport, &bulkimport.Origin{ImportID: imp, SourceKey: "C1"}),
		assigned,
		registered(second, crmlead.RegisteredImport, &bulkimport.Origin{ImportID: imp, SourceKey: "C2"}),
		registered(third, crmlead.RegisteredImport, &bulkimport.Origin{ImportID: other, SourceKey: "C3"}),
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("events = %d (%v), want 3: the import's batch, the assignment, the other import", len(got), got)
	}
	batch, ok := got[0].(integrationevents.LeadsRegisteredV1)
	if !ok || batch.Source != "import" || batch.ImportID != imp || len(batch.Items) != 2 ||
		batch.Items[0].LeadID != leadID || batch.Items[1].LeadID != second {
		t.Fatalf("first = %+v, want the import's two leads", got[0])
	}
	if _, ok := got[1].(integrationevents.CrmLeadAssignedV1); !ok {
		t.Fatalf("second = %T, want the assignment", got[1])
	}
	if o, ok := got[2].(integrationevents.LeadsRegisteredV1); !ok || o.ImportID != other || len(o.Items) != 1 {
		t.Fatalf("third = %+v, want the other import's lead", got[2])
	}
}

func TestFromDomainEvent_AssignedV1_FirstAndReassign(t *testing.T) {
	t.Parallel()
	first := crmlead.AssignedEvent{
		LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID(tenantID.String()),
		AssigneeMembershipID: memberA.String(), AssignedByMembershipID: memberB.String(), At: at,
	}
	got, err := integrationevents.FromDomainEvent(first)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	v1 := got.(integrationevents.CrmLeadAssignedV1)
	if v1.PreviousAssignee != uuid.Nil {
		t.Fatalf("first should be uuid.Nil prev, got %v", v1.PreviousAssignee)
	}
	if v1.AssigneeMembershipID != memberA {
		t.Fatalf("assignee: %v", v1.AssigneeMembershipID)
	}

	reassign := first
	reassign.Reason = "leaver"
	reassign.PreviousAssignee = memberA.String()
	reassign.AssigneeMembershipID = memberB.String()
	got2, err := integrationevents.FromDomainEvent(reassign)
	if err != nil {
		t.Fatalf("reassign err: %v", err)
	}
	v2 := got2.(integrationevents.CrmLeadAssignedV1)
	if v2.Reason != "leaver" || v1.Reason != "" {
		t.Fatalf("reason: first %q, reassign %q (ADR 0076 W7: consumers audit the move with the same reason)", v1.Reason, v2.Reason)
	}
	if v2.PreviousAssignee != memberA {
		t.Fatalf("prev: %v", v2.PreviousAssignee)
	}
	reassign.Version = 7
	got3, err := integrationevents.FromDomainEvent(reassign)
	if err != nil {
		t.Fatalf("versioned err: %v", err)
	}
	if v3 := got3.(integrationevents.CrmLeadAssignedV1); v3.AssignmentVersion != 7 {
		t.Fatalf("assignment_version = %d, want the lead's fencing token 7 (review G4 final M-6)", v3.AssignmentVersion)
	}
}

func TestFromDomainEvent_StageChangedAndTemperatureChanged(t *testing.T) {
	t.Parallel()
	sc := crmlead.StageChangedEvent{
		LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID(tenantID.String()),
		OldStage: crmlead.StageNew, NewStage: crmlead.StageContacted,
		ChangedByMembershipID: memberA.String(), Reason: "first call", At: at,
	}
	got, err := integrationevents.FromDomainEvent(sc)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	v1 := got.(integrationevents.CrmLeadStageChangedV1)
	if v1.OldStage != "new" || v1.NewStage != "contacted" || v1.Reason != "first call" {
		t.Fatalf("stage v1: %+v", v1)
	}

	tc := crmlead.TemperatureChangedEvent{
		LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID(tenantID.String()),
		OldTemperature: crmlead.TemperatureWarm, NewTemperature: crmlead.TemperatureHot,
		ChangedByMembershipID: memberA.String(), At: at,
	}
	got2, err := integrationevents.FromDomainEvent(tc)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	v2 := got2.(integrationevents.CrmLeadTemperatureChangedV1)
	if v2.OldTemperature != "warm" || v2.NewTemperature != "hot" {
		t.Fatalf("temp v1: %+v", v2)
	}
}

func TestFromDomainEvent_ConvertedAndLost(t *testing.T) {
	t.Parallel()
	conv, err := integrationevents.FromDomainEvent(crmlead.ConvertedEvent{
		LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID(tenantID.String()),
		ConvertedByMembershipID: memberA.String(), At: at,
	})
	if err != nil {
		t.Fatalf("conv: %v", err)
	}
	if conv.Topic() != "crm.lead_converted.v1" {
		t.Fatalf("topic: %q", conv.Topic())
	}

	lost, err := integrationevents.FromDomainEvent(crmlead.LostEvent{
		LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID(tenantID.String()),
		LostByMembershipID: memberA.String(), Reason: "no budget", At: at,
	})
	if err != nil {
		t.Fatalf("lost: %v", err)
	}
	lv := lost.(integrationevents.CrmLeadLostV1)
	if lv.Reason != "no budget" {
		t.Fatalf("reason: %q", lv.Reason)
	}
}

func TestFromDomainEvent_CallLogged(t *testing.T) {
	t.Parallel()
	got, err := integrationevents.FromDomainEvent(calllog.LoggedEvent{
		CallID: calllog.ID(callID.String()), LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID(tenantID.String()),
		Outcome: calllog.OutcomeInterested, LoggedByMembershipID: memberA.String(), At: at,
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	v1 := got.(integrationevents.CrmCallLoggedV1)
	if v1.CallID != callID || v1.Outcome != "interested" {
		t.Fatalf("fields: %+v", v1)
	}
}

// TestFromDomainEvent_UnknownPanics pins reviewer H5: an unmapped
// domain event MUST fail-loud (panic), not silently return nil. The
// previous "(nil, ErrUnknownDomainEvent)" shape combined with the
// outbox writer's tolerant nil-skip path could silently drop new
// domain events whose integration counterpart was forgotten.
func TestFromDomainEvent_UnknownPanics(t *testing.T) {
	t.Parallel()
	type unknown struct{}
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("FromDomainEvent(unknown): expected panic, got none")
		}
		msg, ok := r.(string)
		if !ok {
			t.Fatalf("panic payload: %T %v", r, r)
		}
		if !strings.Contains(msg, "unmapped domain event") {
			t.Fatalf("panic msg: %q", msg)
		}
	}()
	_, _ = integrationevents.FromDomainEvent(unknown{})
}

// TestFromDomainEvent_MalformedUUIDReturnsErr pins reviewer H6: a
// malformed UUID in a domain event must surface as ErrInvalidUUID
// (not a panic) so the outbox writer can map it back to a clean
// error path. Normally impossible because aggregate constructors
// validate at construction time; this is defense-in-depth.
func TestFromDomainEvent_MalformedUUIDReturnsErr(t *testing.T) {
	t.Parallel()
	in := crmlead.Registered{LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID("not-a-uuid"), Source: crmlead.RegisteredManual, At: at}
	_, err := integrationevents.FromDomainEvent(in)
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if !strings.Contains(err.Error(), "invalid uuid") {
		t.Fatalf("error: %v", err)
	}
}

func TestFromDomainEvent_LeadNoteAdded(t *testing.T) {
	t.Parallel()
	noteID := uuid.MustParse("01923400-0000-7000-8000-ffffffff0042")
	got, err := integrationevents.FromDomainEvent(leadnote.AddedEvent{
		NoteID: leadnote.ID(noteID.String()), LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID(tenantID.String()),
		By: memberA.String(), At: at,
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	v1, ok := got.(integrationevents.CrmLeadNoteAddedV1)
	if !ok || v1.NoteID != noteID || v1.LeadID != leadID || v1.TenantIDClaim != tenantID || v1.By != memberA || !v1.OccurredAtUTC.Equal(at) {
		t.Fatalf("event = %+v", got)
	}
	if v1.Topic() != "crm.lead_note_added.v1" {
		t.Fatalf("topic = %q", v1.Topic())
	}
}

func TestFromDomainEvent_BulkEventsCarryTheBatch(t *testing.T) {
	t.Parallel()
	batch := uuid.MustParse("01923400-0000-7000-8000-0000000000b1")
	lead, ten := crmlead.ID(leadID.String()), tenant.ID(tenantID.String())

	sc, err := integrationevents.FromDomainEvent(crmlead.StageChangedEvent{LeadID: lead, TenantID: ten,
		OldStage: crmlead.StageNew, NewStage: crmlead.StageContacted, ChangedByMembershipID: memberA.String(), At: at, BatchID: batch.String()})
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if got := sc.(integrationevents.CrmLeadStageChangedV1).BatchID; got != batch {
		t.Fatalf("stage batch = %s, want %s", got, batch)
	}
	tc, err := integrationevents.FromDomainEvent(crmlead.TemperatureChangedEvent{LeadID: lead, TenantID: ten,
		OldTemperature: crmlead.TemperatureWarm, NewTemperature: crmlead.TemperatureHot, ChangedByMembershipID: memberA.String(), At: at, BatchID: batch.String()})
	if err != nil {
		t.Fatalf("temperature: %v", err)
	}
	if got := tc.(integrationevents.CrmLeadTemperatureChangedV1).BatchID; got != batch {
		t.Fatalf("temperature batch = %s, want %s", got, batch)
	}
	rc, err := integrationevents.FromDomainEvent(reminder.CreatedEvent{ReminderID: reminder.ID(callID.String()), TenantID: ten, LeadID: lead,
		AssignedToMembershipID: memberA.String(), Type: reminder.TypeManual, DueAt: at, CreatedByMembershipID: memberB.String(), At: at, BatchID: batch.String()})
	if err != nil {
		t.Fatalf("reminder: %v", err)
	}
	if got := rc.(integrationevents.CrmReminderCreatedV1).BatchID; got != batch {
		t.Fatalf("reminder batch = %s, want %s", got, batch)
	}
}

func TestFromDomainEvent_BulkConvertedAndLostCarryTheBatch(t *testing.T) {
	t.Parallel()
	batch := uuid.MustParse("01923400-0000-7000-8000-0000000000b2")
	lead, ten := crmlead.ID(leadID.String()), tenant.ID(tenantID.String())
	cv, err := integrationevents.FromDomainEvent(crmlead.ConvertedEvent{LeadID: lead, TenantID: ten, ConvertedByMembershipID: memberA.String(), At: at, BatchID: batch.String()})
	if err != nil {
		t.Fatal(err)
	}
	if got := cv.(integrationevents.CrmLeadConvertedV1).BatchID; got != batch {
		t.Fatalf("converted batch = %s", got)
	}
	ls, err := integrationevents.FromDomainEvent(crmlead.LostEvent{LeadID: lead, TenantID: ten, LostByMembershipID: memberA.String(), Reason: "r", At: at, BatchID: batch.String()})
	if err != nil {
		t.Fatal(err)
	}
	if got := ls.(integrationevents.CrmLeadLostV1).BatchID; got != batch {
		t.Fatalf("lost batch = %s", got)
	}
}

func TestMapping_RegisteredCarriesPhone(t *testing.T) {
	t.Parallel()
	purchase := uuid.MustParse("01923400-0000-7000-8000-000000000009")
	e := registered(leadID, crmlead.RegisteredPurchased, nil)
	e.Phone, e.PurchaseID = "+919876543210", purchase.String()
	got, err := integrationevents.FromDomainEvent(e)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	item := got.(integrationevents.LeadsRegisteredV1).Items[0]
	if item.PhoneE164 != "+919876543210" || item.PurchaseID != purchase {
		t.Fatalf("item: %+v", item)
	}
	// No phone, no purchase: both are left off the wire.
	got, err = integrationevents.FromDomainEvent(registered(leadID, crmlead.RegisteredImport, &bulkimport.Origin{}))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if it := got.(integrationevents.LeadsRegisteredV1).Items[0]; it.PhoneE164 != "" || it.PurchaseID != uuid.Nil {
		t.Fatalf("item: %+v", it)
	}
}

func TestMapping_PhoneChangedV1(t *testing.T) {
	t.Parallel()
	got, err := integrationevents.FromDomainEvent(crmlead.PhoneChangedEvent{
		LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID(tenantID.String()), Phone: "+919811112222", At: at})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	v1, ok := got.(integrationevents.CrmLeadPhoneChangedV1)
	if !ok || v1.Topic() != "crm.lead_phone_changed.v1" || v1.LeadID != leadID || v1.TenantIDClaim != tenantID ||
		v1.PhoneE164 != "+919811112222" || !v1.OccurredAtUTC.Equal(at) {
		t.Fatalf("event: %T %+v", got, got)
	}
}

func TestMapping_PurchaseAttachedV1(t *testing.T) {
	t.Parallel()
	purchase := uuid.MustParse("01923400-0000-7000-8000-00000000000a")
	platformLead := uuid.MustParse("01923400-0000-7000-8000-00000000000b")
	got, err := integrationevents.FromDomainEvent(crmlead.PurchaseAttachedEvent{
		LeadID: crmlead.ID(leadID.String()), TenantID: tenant.ID(tenantID.String()),
		PurchaseID: purchase.String(), PlatformLeadID: platformLead.String(), At: at})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	v1, ok := got.(integrationevents.CrmPurchaseAttachedV1)
	if !ok || v1.Topic() != "crm.purchase_attached.v1" || v1.LeadID != leadID || v1.PurchaseID != purchase || v1.PlatformLeadID != platformLead {
		t.Fatalf("event: %T %+v", got, got)
	}
}
