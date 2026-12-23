package integrationevents_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// fixedTime returns a deterministic UTC instant; pins a known value so
// post-mapping mutations surface in equality assertions.
func fixedTime() time.Time {
	return time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC)
}

// Re-review 2 RR2-M5: a request that became staff's is told to staff on its own topic, tenant-scoped.
func TestFromDomainEvent_EmailChangeRequestRerouted(t *testing.T) {
	t.Parallel()
	rid, tid, mid, pid := ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()
	got, err := integrationevents.FromDomainEvent(emailchange.ReroutedEvent{
		RequestID: emailchange.ID(rid), TenantID: tenancy.ID(tid), RequesterMembershipID: memberid.ID(mid), PersonID: person.ID(pid), At: fixedTime(),
	})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	v1, ok := got.(integrationevents.EmailChangeRequestReroutedV1)
	if !ok {
		t.Fatalf("type: got %T", got)
	}
	if v1.RequestID.String() != rid || v1.TenantID().String() != tid || v1.RequesterMembershipID.String() != mid || v1.PersonID.String() != pid || !v1.OccurredAt().Equal(fixedTime()) {
		t.Fatalf("got %+v", v1)
	}
	if v1.Topic() != "identity.email_change_request_rerouted.v1" {
		t.Fatalf("topic: %q", v1.Topic())
	}
}

func TestFromDomainEvent_TenantRegistered_RoundTrip(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(ids.NewV7().String())
	s, _ := slug.New("acme-pharma")
	addr, _ := email.New("admin@acme.test")
	at := fixedTime()

	got, err := integrationevents.FromDomainEvent(tenant.RegisteredEvent{
		TenantID:    tid,
		Slug:        s,
		LegalName:   "Acme Pharma Pvt Ltd",
		DisplayName: "Acme",
		AdminEmail:  addr,
		At:          at,
	})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	v1, ok := got.(integrationevents.TenantRegisteredV1)
	if !ok {
		t.Fatalf("type: got %T", got)
	}
	if v1.Slug != "acme-pharma" {
		t.Fatalf("slug: %q", v1.Slug)
	}
	if v1.AdminEmail != "admin@acme.test" {
		t.Fatalf("email: %q", v1.AdminEmail)
	}
	if !v1.OccurredAtUTC.Equal(at) {
		t.Fatalf("time: %v", v1.OccurredAtUTC)
	}
	if v1.Topic() != "identity.tenant_registered.v1" {
		t.Fatalf("topic: %q", v1.Topic())
	}
}

// Re-review RR-C1: the audit of a returning person's initial password names the company, the
// membership and who issued it (no one: empty), never a password.
func TestFromDomainEvent_InitialPasswordIssued(t *testing.T) {
	t.Parallel()
	pid, tid, mid, by := ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()
	owner := login.Owner{PersonID: person.ID(pid), TenantID: tenancy.ID(tid), MembershipID: memberid.ID(mid)}
	got, err := integrationevents.FromDomainEvent(login.InitialPasswordIssuedEvent{Owner: owner, By: person.ID(by), At: fixedTime()})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	v1, ok := got.(integrationevents.PersonInitialPasswordIssuedV1)
	if !ok {
		t.Fatalf("type: got %T", got)
	}
	if v1.PersonID.String() != pid || v1.TenantID.String() != tid || v1.MembershipID != mid || v1.IssuedBy != by || !v1.OccurredAtUTC.Equal(fixedTime()) {
		t.Fatalf("mapped %+v", v1)
	}
	if v1.Topic() != "identity.person_initial_password_issued.v1" {
		t.Fatalf("topic: %q", v1.Topic())
	}
	anon, err := integrationevents.FromDomainEvent(login.InitialPasswordIssuedEvent{Owner: owner, At: fixedTime()})
	if err != nil || anon.(integrationevents.PersonInitialPasswordIssuedV1).IssuedBy != "" {
		t.Fatalf("without an issuer: %+v %v", anon, err)
	}
}

func TestMembersRegistered_ReportsToActiveIsAFactAtRegistration(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(ids.NewV7().String())
	boss := memberid.ID(ids.NewV7().String())
	importID := ids.NewV7().String()
	at := fixedTime()
	reg := func(source membership.Source, reportsTo memberid.ID, active bool, imp string) membership.Registered {
		return membership.Registered{
			MembershipID: memberid.ID(ids.NewV7().String()), PersonID: person.ID(ids.NewV7().String()), TenantID: tid,
			ReportsTo: reportsTo, ReportsToActive: active, Source: source, ImportID: imp, At: at,
		}
	}
	rs := []membership.Registered{
		reg(membership.SourceImport, boss, true, importID),
		reg(membership.SourceImport, boss, false, importID),
		reg(membership.SourceImport, "", false, importID),
	}
	got, err := integrationevents.MembersRegistered(rs)
	if err != nil || len(got) != 1 {
		t.Fatalf("MembersRegistered = %+v, %v; want one batched event", got, err)
	}
	ev := got[0]
	if ev.Topic() != "identity.members_registered.v1" || ev.TenantID().String() != tid.String() || ev.Source != "import" || ev.ImportID.String() != importID || len(ev.Items) != 3 {
		t.Fatalf("event = %+v", ev)
	}
	for i, want := range []struct {
		reportsTo string
		active    bool
	}{{boss.String(), true}, {boss.String(), false}, {"00000000-0000-0000-0000-000000000000", false}} {
		it := ev.Items[i]
		if it.ReportsTo.String() != want.reportsTo || it.ReportsToActive != want.active || it.MembershipID.String() != rs[i].MembershipID.String() {
			t.Errorf("item %d = %+v, want reports_to %s active %v", i, it, want.reportsTo, want.active)
		}
	}
	// A manual add is the same event with one item and no import.
	manual, err := integrationevents.MembersRegistered([]membership.Registered{reg(membership.SourceManual, "", false, "")})
	if err != nil || len(manual) != 1 || manual[0].Source != "manual" || manual[0].ImportID != uuid.Nil || len(manual[0].Items) != 1 {
		t.Fatalf("manual = %+v, %v", manual, err)
	}
	// Sources never merge.
	mixed, err := integrationevents.MembersRegistered([]membership.Registered{reg(membership.SourceManual, "", false, ""), reg(membership.SourceImport, "", false, importID)})
	if err != nil || len(mixed) != 2 {
		t.Fatalf("mixed = %+v, %v; want one event per source", mixed, err)
	}
	if _, err := integrationevents.MembersRegistered(nil); err == nil {
		t.Fatal("nothing registered must be an error")
	}
	// The single-event mapping is the same fact.
	one, err := integrationevents.FromDomainEvent(rs[0])
	if v, ok := one.(integrationevents.MembersRegisteredV1); err != nil || !ok || len(v.Items) != 1 {
		t.Fatalf("FromDomainEvent = %+v, %v", one, err)
	}
}

func TestFromDomainEvent_RefreshTokenRotated_CarriesPersonAndTenant(t *testing.T) {
	t.Parallel()
	fid := refreshtoken.FamilyID(ids.NewV7().String())
	pid := person.ID(ids.NewV7().String())
	tid := tenancy.ID(ids.NewV7().String())
	consumedID := refreshtoken.TokenID(ids.NewV7().String())
	newID := refreshtoken.TokenID(ids.NewV7().String())

	got, err := integrationevents.FromDomainEvent(refreshtoken.RotatedEvent{
		FamilyID:           fid,
		PersonID:           pid,
		TenantID:           tid,
		ConsumedTokenID:    consumedID,
		NewTokenID:         newID,
		NewTokenGeneration: 1,
		At:                 fixedTime(),
	})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	v1, ok := got.(integrationevents.RefreshTokenRotatedV1)
	if !ok {
		t.Fatalf("type: got %T", got)
	}
	if v1.PersonID.String() != pid.String() {
		t.Fatalf("person_id: %s", v1.PersonID)
	}
	if v1.TenantID().String() != tid.String() {
		t.Fatalf("tenant_id: %s", v1.TenantID())
	}
	if v1.NewTokenGeneration != 1 {
		t.Fatalf("generation: %d", v1.NewTokenGeneration)
	}
}

func TestFromDomainEvent_RefreshTokenRevoked_ReuseDetected(t *testing.T) {
	t.Parallel()
	got, err := integrationevents.FromDomainEvent(refreshtoken.RevokedEvent{
		FamilyID: refreshtoken.FamilyID(ids.NewV7().String()),
		PersonID: person.ID(ids.NewV7().String()),
		TenantID: tenancy.ID(ids.NewV7().String()),
		Reason:   "reuse_detected",
		At:       fixedTime(),
	})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	v1, ok := got.(integrationevents.RefreshTokenFamilyRevokedV1)
	if !ok {
		t.Fatalf("type: got %T", got)
	}
	if v1.Reason != "reuse_detected" {
		t.Fatalf("reason: %q", v1.Reason)
	}
}

func TestFromDomainEvent_UnknownType_ReturnsErrUnknown(t *testing.T) {
	t.Parallel()
	type bogusEvent struct{ X int }
	_, err := integrationevents.FromDomainEvent(bogusEvent{X: 1})
	if !errors.Is(err, integrationevents.ErrUnknownDomainEvent) {
		t.Fatalf("expected ErrUnknownDomainEvent, got %v", err)
	}
}

// membershipIDs is a fresh membership, person and tenant id.
func membershipIDs() (memberid.ID, person.ID, tenancy.ID) {
	return memberid.ID(ids.NewV7().String()), person.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String())
}

// ADR 0079: a switch-off travels on its own topic, ids and reason copied.
func TestMapping_SwitchedOffEvent(t *testing.T) {
	t.Parallel()
	mid, pid, tid := membershipIDs()
	got, err := integrationevents.FromDomainEvent(membership.SwitchedOffEvent{MembershipID: mid, PersonID: pid, TenantID: tid, Reason: "on leave", At: fixedTime()})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	v1, ok := got.(integrationevents.MembershipSwitchedOffV1)
	if !ok {
		t.Fatalf("type: got %T", got)
	}
	if v1.Topic() != "identity.membership_switched_off.v1" {
		t.Fatalf("topic: %q", v1.Topic())
	}
	if v1.MembershipID.String() != mid.String() || v1.PersonID.String() != pid.String() || v1.TenantID().String() != tid.String() ||
		v1.Reason != "on leave" || !v1.OccurredAt().Equal(fixedTime()) {
		t.Fatalf("got %+v", v1)
	}
}

func TestMapping_ActivatedEvent(t *testing.T) {
	t.Parallel()
	mid, pid, tid := membershipIDs()
	got, err := integrationevents.FromDomainEvent(membership.ActivatedEvent{MembershipID: mid, PersonID: pid, TenantID: tid, Reason: "back", At: fixedTime()})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	v1, ok := got.(integrationevents.MembershipActivatedV1)
	if !ok {
		t.Fatalf("type: got %T", got)
	}
	if v1.Topic() != "identity.membership_activated.v1" {
		t.Fatalf("topic: %q", v1.Topic())
	}
	if v1.MembershipID.String() != mid.String() || v1.PersonID.String() != pid.String() || v1.TenantID().String() != tid.String() ||
		v1.Reason != "back" || !v1.OccurredAt().Equal(fixedTime()) {
		t.Fatalf("got %+v", v1)
	}
}

// ADR 0079 renames the departure topic to identity.membership_left.v1 (no alias); the
// hand-over plan rides it as before (ADR 0077).
func TestMapping_LeftEvent_CarriesTheHandover(t *testing.T) {
	t.Parallel()
	mid, pid, tid := membershipIDs()
	target := memberid.ID(ids.NewV7().String())
	hid := ids.NewV7().String()
	got, err := integrationevents.FromDomainEvent(membership.LeftEvent{
		MembershipID: mid, PersonID: pid, TenantID: tid, Reason: "job change", At: fixedTime(),
		Handover: membership.HandoverPlan{ID: hid, To: membership.HandoverToMember, Target: target, Reason: "Left the company: job change"},
	})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	v1, ok := got.(integrationevents.MembershipLeftV1)
	if !ok {
		t.Fatalf("type: got %T", got)
	}
	if v1.Topic() != "identity.membership_left.v1" {
		t.Fatalf("topic: %q", v1.Topic())
	}
	if v1.MembershipID.String() != mid.String() || v1.PersonID.String() != pid.String() || v1.TenantID().String() != tid.String() ||
		v1.Reason != "job change" || !v1.OccurredAt().Equal(fixedTime()) {
		t.Fatalf("got %+v", v1)
	}
	h := v1.Handover
	if h == nil || h.HandoverID.String() != hid || h.To != "member" || h.TargetMembershipID.String() != target.String() || h.Reason != "Left the company: job change" {
		t.Fatalf("handover = %+v", h)
	}
}

// Owner decision 4 (2026-12-08): the session event names the company the sign-in landed in, so
// Notifications tells the person's other companies (never naming this one).
func TestMapping_SessionStarted_NamesTheCompany(t *testing.T) {
	t.Parallel()
	pid, sid, tid, mid := ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String(), ids.NewV7().String()
	got, err := integrationevents.FromDomainEvent(person.SessionStartedEvent{
		PersonID: person.ID(pid), SessionID: person.SessionID(sid),
		Company: person.SessionCompany{TenantID: tid, MembershipID: mid}, At: fixedTime(),
	})
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	v1, ok := got.(integrationevents.PersonSessionStartedV1)
	if !ok {
		t.Fatalf("type: got %T", got)
	}
	if v1.PersonID.String() != pid || v1.SessionID.String() != sid || v1.SessionTenantID.String() != tid || v1.SessionMembershipID.String() != mid {
		t.Fatalf("got %+v", v1)
	}
}

// The event names who made the members, once per event: an actor never merges with another, and a
// system path (no membership) leaves the field absent from the wire.
func TestMembersRegistered_NamesWhoCreatedTheMembers(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(ids.NewV7().String())
	alice, bob := memberid.ID(ids.NewV7().String()), memberid.ID(ids.NewV7().String())
	reg := func(by memberid.ID) membership.Registered {
		return membership.Registered{
			MembershipID: memberid.ID(ids.NewV7().String()), PersonID: person.ID(ids.NewV7().String()), TenantID: tid,
			Source: membership.SourceManual, CreatedBy: by, At: fixedTime(),
		}
	}
	got, err := integrationevents.MembersRegistered([]membership.Registered{reg(alice), reg(alice), reg(bob), reg("")})
	if err != nil || len(got) != 3 {
		t.Fatalf("MembersRegistered = %+v, %v; want one event per actor", got, err)
	}
	for i, want := range []struct {
		by    string
		items int
	}{{alice.String(), 2}, {bob.String(), 1}, {uuid.Nil.String(), 1}} {
		if got[i].CreatedByMembershipID.String() != want.by || len(got[i].Items) != want.items {
			t.Errorf("event %d: created_by %s with %d items, want %s with %d", i, got[i].CreatedByMembershipID, len(got[i].Items), want.by, want.items)
		}
	}
	raw, err := json.Marshal(got[2])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "created_by_membership_id") {
		t.Errorf("a system path must omit created_by_membership_id: %s", raw)
	}
}

// Lane OW round 1: a member's mobile rides no event (CRM re-reads a member's keys through Identity's
// owner directory); the profile update says only that it changed and whether an admin set it.
func TestMemberMobile_NeverRidesAnEvent_OnlyWhoSetIt(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(ids.NewV7().String())
	at := fixedTime()
	got, err := integrationevents.MembersRegistered([]membership.Registered{{
		MembershipID: memberid.ID(ids.NewV7().String()), PersonID: person.ID(ids.NewV7().String()), TenantID: tid,
		Source: membership.SourceManual, At: at,
	}})
	if err != nil || len(got) != 1 {
		t.Fatalf("MembersRegistered = %+v, %v", got, err)
	}
	if wire, err := json.Marshal(got[0]); err != nil || strings.Contains(string(wire), `"mobile"`) {
		t.Fatalf("a registration carries no mobile: %s %v", wire, err)
	}
	for _, byAdmin := range []bool{true, false} {
		mapped, err := integrationevents.FromDomainEvent(membership.ProfileUpdatedEvent{
			MembershipID: memberid.ID(ids.NewV7().String()), PersonID: person.ID(ids.NewV7().String()), TenantID: tid,
			Designation: "Rep", MobileChanged: true, MobileSetByAdmin: byAdmin, At: at,
		})
		v, ok := mapped.(integrationevents.MembershipProfileUpdatedV1)
		if err != nil || !ok || !v.MobileChanged || v.MobileSetByAdmin != byAdmin || v.Designation != "Rep" {
			t.Fatalf("profile updated = %+v, %v", mapped, err)
		}
		if wire, err := json.Marshal(v); err != nil || strings.Contains(string(wire), `"mobile"`) {
			t.Fatalf("a profile update carries no mobile: %s %v", wire, err)
		}
	}
}

// Lane OW round 1: an email change says whether someone other than the member made it (an admin, an
// approver, LeadKart staff), and a company's change names the membership it re-addressed.
func TestPersonEmailChanged_SaysWhetherAnotherChangedIt(t *testing.T) {
	t.Parallel()
	member, admin := person.ID(ids.NewV7().String()), person.ID(ids.NewV7().String())
	mid, tid := memberid.ID(ids.NewV7().String()), tenancy.ID(ids.NewV7().String())
	for _, tc := range []struct {
		name string
		by   person.ID
		want bool
	}{{"by an admin", admin, true}, {"by the member", member, false}} {
		mapped, err := integrationevents.FromDomainEvent(membership.MovedToPersonEvent{MembershipID: mid, TenantID: tid, FromPersonID: member,
			ToPersonID: person.ID(ids.NewV7().String()), OldEmail: "a@x.test", NewEmail: "b@x.test", By: tc.by, At: fixedTime()})
		v, ok := mapped.(integrationevents.PersonEmailChangedV1)
		if err != nil || !ok || v.ChangedByAnother != tc.want || v.MembershipID.String() != mid.String() {
			t.Fatalf("%s: company change = %+v, %v", tc.name, mapped, err)
		}
		mapped, err = integrationevents.FromDomainEvent(person.EmailChangedEvent{PersonID: member, By: tc.by, At: fixedTime()})
		if v, ok := mapped.(integrationevents.PersonEmailChangedV1); err != nil || !ok || v.ChangedByAnother != tc.want {
			t.Fatalf("%s: staff change = %+v, %v", tc.name, mapped, err)
		}
	}
}
