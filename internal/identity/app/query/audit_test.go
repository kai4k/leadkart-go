package query_test

import (
	"context"
	"errors"
	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"testing"
	"time"
)

// fakeAuditReader is an inline minimal [audit.Reader] that records args
// and returns canned entries or errors.
type fakeAuditReader struct {
	tenantArgs    []readerArgs
	userArgs      []readerArgs
	tenantEntries []audit.Entry
	userEntries   []audit.Entry
	tenantErr     error
	userErr       error
	accessArgs    []accessArgs
	accessEntries []audit.Entry
	accessErr     error
	tenantStop    *audit.Position
}

type readerArgs struct {
	id       uuid.UUID
	filter   audit.TenantFilter
	before   time.Time
	beforeID uuid.UUID
	limit    int32
}

func (f *fakeAuditReader) ListByTenant(_ context.Context, tID uuid.UUID, flt audit.TenantFilter, before time.Time, beforeID uuid.UUID, limit int32) ([]audit.Entry, *audit.Position, error) {
	f.tenantArgs = append(f.tenantArgs, readerArgs{id: tID, filter: flt, before: before, beforeID: beforeID, limit: limit})
	if f.tenantErr != nil {
		return nil, nil, f.tenantErr
	}
	return f.tenantEntries, f.tenantStop, nil
}

func (f *fakeAuditReader) ListByUser(_ context.Context, uID uuid.UUID, before time.Time, beforeID uuid.UUID, limit int32) ([]audit.Entry, error) {
	f.userArgs = append(f.userArgs, readerArgs{id: uID, before: before, beforeID: beforeID, limit: limit})
	if f.userErr != nil {
		return nil, f.userErr
	}
	return f.userEntries, nil
}

type accessArgs struct {
	filter   audit.AccessFilter
	before   time.Time
	beforeID uuid.UUID
	limit    int32
}

func (f *fakeAuditReader) ListPlatformAccess(_ context.Context, flt audit.AccessFilter, before time.Time, beforeID uuid.UUID, limit int32) ([]audit.Entry, error) {
	f.accessArgs = append(f.accessArgs, accessArgs{filter: flt, before: before, beforeID: beforeID, limit: limit})
	if f.accessErr != nil {
		return nil, f.accessErr
	}
	return f.accessEntries, nil
}

var _ audit.Reader = (*fakeAuditReader)(nil)

// ADR 0076 P5: the platform-access trail is read through one query; the payload the middleware
// wrote becomes typed fields, filters reach the reader as given, and a reader failure is returned.
func TestListPlatformAccess_ProjectsThePayloadAndForwardsTheFilter(t *testing.T) {
	t.Parallel()
	op, tn := uuid.MustParse(auditUserUUID), uuid.MustParse(auditTenantUUID)
	at := time.Date(2026, 11, 26, 9, 30, 0, 0, time.UTC)
	r := &fakeAuditReader{accessEntries: []audit.Entry{{
		ID: uuid.MustParse("bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"), Action: audit.ActionPlatformScopeRead, UserID: op, TenantID: tn,
		OccurredAtUTC: at, Duration: 12 * time.Millisecond, Succeeded: true,
		Payload: []byte(`{"method":"GET","route":"GET /api/v1/users/{userId}","path_ids":{"userId":"u-1"},"status":200,"reason":"ticket 4412"}`),
	}}}
	h := query.NewListPlatformAccessHandler(r)
	page, err := h.Handle(t.Context(), query.ListPlatformAccessQuery{
		Filter: audit.AccessFilter{OperatorID: op, TenantID: tn, From: at.Add(-time.Hour)}, PageSize: 20,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(page.Items))
	}
	v := page.Items[0]
	if v.OperatorPersonID != op.String() || v.TenantID != tn.String() || v.Method != "GET" || v.Route != "GET /api/v1/users/{userId}" ||
		v.PathIDs["userId"] != "u-1" || v.Status != 200 || v.Reason != "ticket 4412" || !v.OccurredAt.Equal(at) || v.DurationMs != 12 || v.Action != audit.ActionPlatformScopeRead {
		t.Errorf("view = %+v", v)
	}
	if len(r.accessArgs) != 1 || r.accessArgs[0].filter.OperatorID != op || r.accessArgs[0].limit != 21 || r.accessArgs[0].beforeID != uuid.Max {
		t.Errorf("reader args = %+v", r.accessArgs)
	}
	// a row whose payload is not what the middleware writes still lists, with the typed fields empty
	r2 := &fakeAuditReader{accessEntries: []audit.Entry{{Action: audit.ActionPlatformScopeWrite, OccurredAtUTC: at, Payload: []byte(`not json`)}}}
	page, err = query.NewListPlatformAccessHandler(r2).Handle(t.Context(), query.ListPlatformAccessQuery{})
	if err != nil || len(page.Items) != 1 || page.Items[0].Route != "" {
		t.Errorf("a malformed payload must list, empty: %+v err %v", page.Items, err)
	}
	boom := errors.New("boom")
	if _, err := query.NewListPlatformAccessHandler(&fakeAuditReader{accessErr: boom}).Handle(t.Context(), query.ListPlatformAccessQuery{}); !errors.Is(err, boom) {
		t.Errorf("reader error: %v", err)
	}
}

func TestAccessActions_AreThePlatformScopePair(t *testing.T) {
	t.Parallel()
	for a, want := range map[string]bool{
		audit.ActionPlatformScopeRead: true, audit.ActionPlatformScopeWrite: true,
		"platform.scope.other": false, "tenant.suspended": false, "": false,
	} {
		if got := audit.IsPlatformAccessAction(a); got != want {
			t.Errorf("IsPlatformAccessAction(%q) = %v, want %v", a, got, want)
		}
	}
}

const auditTenantUUID = "11111111-1111-1111-1111-111111111111"
const auditUserUUID = "22222222-2222-2222-2222-222222222222"

// ----- ListAuditEventsByTenantHandler --------------------------------------

func TestNewListAuditEventsByTenantHandler_PanicsOnNilReader(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic")
		}
	}()
	_ = query.NewListAuditEventsByTenantHandler(nil) // arch-test:ignore-err - test fixture setup
}

func TestListAuditByTenant_RejectsZeroTenant(t *testing.T) {
	t.Parallel()
	h := query.NewListAuditEventsByTenantHandler(&fakeAuditReader{})
	_, err := h.Handle(t.Context(), query.ListAuditEventsByTenantQuery{})
	if err == nil {
		t.Fatal("expected error on zero tenant")
	}
}

func TestListAuditByTenant_RejectsNonUUIDTenant(t *testing.T) {
	t.Parallel()
	h := query.NewListAuditEventsByTenantHandler(&fakeAuditReader{})
	_, err := h.Handle(t.Context(), query.ListAuditEventsByTenantQuery{
		TenantID: tenancy.ID("not-a-uuid"),
	})
	if err == nil {
		t.Fatal("expected error on malformed tenant uuid")
	}
}

// ADR 0076 A3: "everything X did in this company" is the tenant feed filtered by actor (a
// membership, active or not) and by time; the filter reaches the reader as given.
func TestListAuditByTenant_ForwardsTheActorAndTimeFilter(t *testing.T) {
	t.Parallel()
	r := &fakeAuditReader{}
	h := query.NewListAuditEventsByTenantHandler(r)
	actor := memberid.ID("33333333-3333-3333-3333-333333333333")
	from, to := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if _, err := h.Handle(t.Context(), query.ListAuditEventsByTenantQuery{
		TenantID: tenancy.ID(auditTenantUUID), ActorMembershipID: actor, From: from, To: to,
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(r.tenantArgs) != 1 {
		t.Fatalf("reader calls = %d, want 1", len(r.tenantArgs))
	}
	got := r.tenantArgs[0].filter
	if got.ActorMembershipID != uuid.MustParse(string(actor)) || !got.From.Equal(from) || !got.To.Equal(to) {
		t.Errorf("filter = %+v, want actor %s from %s to %s", got, actor, from, to)
	}
	// no filter: the zero filter, so the feed is unchanged
	r2 := &fakeAuditReader{}
	if _, err := query.NewListAuditEventsByTenantHandler(r2).Handle(t.Context(), query.ListAuditEventsByTenantQuery{TenantID: tenancy.ID(auditTenantUUID)}); err != nil {
		t.Fatal(err)
	}
	if f := r2.tenantArgs[0].filter; cmp.Diff(audit.TenantFilter{}, f) != "" {
		t.Errorf("filter = %+v, want the zero filter", f)
	}
	// a malformed actor id is refused before the reader is asked
	r3 := &fakeAuditReader{}
	if _, err := query.NewListAuditEventsByTenantHandler(r3).Handle(t.Context(), query.ListAuditEventsByTenantQuery{
		TenantID: tenancy.ID(auditTenantUUID), ActorMembershipID: "nope"}); err == nil || len(r3.tenantArgs) != 0 {
		t.Errorf("a malformed actor id: err=%v reader calls=%d, want an error and no call", err, len(r3.tenantArgs))
	}
}

func TestListAuditByTenant_PropagatesReaderError(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("reader boom")
	r := &fakeAuditReader{tenantErr: sentinel}
	h := query.NewListAuditEventsByTenantHandler(r)
	_, err := h.Handle(t.Context(), query.ListAuditEventsByTenantQuery{
		TenantID: tenancy.ID(auditTenantUUID),
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
}

func TestListAuditByTenant_HappyPath_BuildsView(t *testing.T) {
	t.Parallel()
	tID := uuid.MustParse(auditTenantUUID)
	uID := uuid.MustParse(auditUserUUID)
	corrID := uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	id1 := uuid.MustParse("bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb")
	at1 := time.Date(2026, 5, 20, 10, 0, 0, 0, time.UTC)

	r := &fakeAuditReader{
		tenantEntries: []audit.Entry{
			{
				ID:            id1,
				Action:        "tenant.suspended",
				UserID:        uID,
				TenantID:      tID,
				CorrelationID: corrID,
				OccurredAtUTC: at1,
				Duration:      125 * time.Millisecond,
				Succeeded:     true,
				FailureReason: "",
				Payload:       []byte(`{"foo":"bar"}`),
			},
		},
	}
	h := query.NewListAuditEventsByTenantHandler(r)
	page, err := h.Handle(t.Context(), query.ListAuditEventsByTenantQuery{
		TenantID: tenancy.ID(auditTenantUUID),
		PageSize: 50,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(page.Items))
	}
	v := page.Items[0]
	if v.ID != id1.String() {
		t.Errorf("ID = %q", v.ID)
	}
	if v.Action != "tenant.suspended" {
		t.Errorf("Action = %q", v.Action)
	}
	if v.ActorID != uID.String() {
		t.Errorf("ActorID = %q", v.ActorID)
	}
	if v.TenantID != tID.String() {
		t.Errorf("TenantID = %q", v.TenantID)
	}
	if v.CorrelationID != corrID.String() {
		t.Errorf("CorrelationID = %q", v.CorrelationID)
	}
	if !v.OccurredAt.Equal(at1) {
		t.Errorf("OccurredAt = %v", v.OccurredAt)
	}
	if v.DurationMs != 125 {
		t.Errorf("DurationMs = %d", v.DurationMs)
	}
	if !v.Succeeded {
		t.Errorf("Succeeded = false")
	}
	if string(v.PayloadRaw) != `{"foo":"bar"}` {
		t.Errorf("PayloadRaw = %s", v.PayloadRaw)
	}

	// Reader called with first-page sentinel + limit = pageSize+1.
	if len(r.tenantArgs) != 1 {
		t.Fatalf("reader calls = %d, want 1", len(r.tenantArgs))
	}
	if !r.tenantArgs[0].before.Equal(pagination.FirstPageSortValue()) {
		t.Errorf("before = %v, want sentinel", r.tenantArgs[0].before)
	}
	if r.tenantArgs[0].beforeID != uuid.Max {
		t.Errorf("beforeID = %v, want sentinel", r.tenantArgs[0].beforeID)
	}
	if r.tenantArgs[0].limit != 51 {
		t.Errorf("limit = %d, want 51 (pageSize+1)", r.tenantArgs[0].limit)
	}
}

func TestListAuditByTenant_NilFieldsProjectAsEmpty(t *testing.T) {
	t.Parallel()
	r := &fakeAuditReader{
		tenantEntries: []audit.Entry{
			{
				Action:        "no-actor",
				OccurredAtUTC: testNow,
				Succeeded:     false,
				FailureReason: "boom",
			},
		},
	}
	h := query.NewListAuditEventsByTenantHandler(r)
	page, err := h.Handle(t.Context(), query.ListAuditEventsByTenantQuery{
		TenantID: tenancy.ID(auditTenantUUID),
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	v := page.Items[0]
	if v.ActorID != "" || v.TenantID != "" || v.CorrelationID != "" || v.ID != "" {
		t.Errorf("nil uuids should project empty; got %+v", v)
	}
	if v.FailureReason != "boom" || v.Succeeded {
		t.Errorf("failure fields wrong: %+v", v)
	}
}

func TestListAuditByTenant_CursorOverridesSentinel(t *testing.T) {
	t.Parallel()
	r := &fakeAuditReader{}
	h := query.NewListAuditEventsByTenantHandler(r)
	cursorTime := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	cursorID := uuid.MustParse("cccccccc-cccc-cccc-cccc-cccccccccccc")
	if _, err := h.Handle(t.Context(), query.ListAuditEventsByTenantQuery{
		TenantID: tenancy.ID(auditTenantUUID),
		Cursor:   pagination.Cursor{SortValue: cursorTime, ID: cursorID.String()},
		PageSize: 25,
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !r.tenantArgs[0].before.Equal(cursorTime) {
		t.Errorf("before = %v, want cursor", r.tenantArgs[0].before)
	}
	if r.tenantArgs[0].beforeID != cursorID {
		t.Errorf("beforeID mismatch")
	}
}

func TestListAuditByTenant_MalformedCursorIDFallsBackToSentinel(t *testing.T) {
	t.Parallel()
	r := &fakeAuditReader{}
	h := query.NewListAuditEventsByTenantHandler(r)
	if _, err := h.Handle(t.Context(), query.ListAuditEventsByTenantQuery{
		TenantID: tenancy.ID(auditTenantUUID),
		Cursor:   pagination.Cursor{SortValue: testNow, ID: "not-a-uuid"},
	}); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !r.tenantArgs[0].before.Equal(pagination.FirstPageSortValue()) {
		t.Errorf("before should fall back to sentinel; got %v", r.tenantArgs[0].before)
	}
}

// ----- ListAuditEventsByUserHandler ----------------------------------------

func TestNewListAuditEventsByUserHandler_PanicsOnNilReader(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic")
		}
	}()
	_ = query.NewListAuditEventsByUserHandler(nil) // arch-test:ignore-err - test fixture setup
}

func TestListAuditByUser_RejectsZeroUser(t *testing.T) {
	t.Parallel()
	h := query.NewListAuditEventsByUserHandler(&fakeAuditReader{})
	_, err := h.Handle(t.Context(), query.ListAuditEventsByUserQuery{})
	if err == nil {
		t.Fatal("expected error on zero user")
	}
}

func TestListAuditByUser_RejectsNonUUIDUser(t *testing.T) {
	t.Parallel()
	h := query.NewListAuditEventsByUserHandler(&fakeAuditReader{})
	_, err := h.Handle(t.Context(), query.ListAuditEventsByUserQuery{
		UserID: person.ID("not-a-uuid"),
	})
	if err == nil {
		t.Fatal("expected error on malformed user uuid")
	}
}

func TestListAuditByUser_PropagatesReaderError(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("reader boom")
	r := &fakeAuditReader{userErr: sentinel}
	h := query.NewListAuditEventsByUserHandler(r)
	_, err := h.Handle(t.Context(), query.ListAuditEventsByUserQuery{
		UserID: person.ID(auditUserUUID),
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
}

func TestListAuditByUser_HappyPath_CallsReaderWithSentinel(t *testing.T) {
	t.Parallel()
	r := &fakeAuditReader{
		userEntries: []audit.Entry{
			{Action: "person.password_changed", OccurredAtUTC: testNow},
		},
	}
	h := query.NewListAuditEventsByUserHandler(r)
	page, err := h.Handle(t.Context(), query.ListAuditEventsByUserQuery{
		UserID:   person.ID(auditUserUUID),
		PageSize: 0, // exercise default-clamp
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(page.Items))
	}
	// limit should be DefaultPageSize+1 = 51.
	if r.userArgs[0].limit != 51 {
		t.Errorf("limit = %d, want 51", r.userArgs[0].limit)
	}
	if !r.userArgs[0].before.Equal(pagination.FirstPageSortValue()) {
		t.Errorf("before = %v, want sentinel", r.userArgs[0].before)
	}
}

func TestListAuditByUser_PageBoundary_EmitsNextCursor(t *testing.T) {
	t.Parallel()
	entries := []audit.Entry{
		{ID: uuid.MustParse("11111111-1111-1111-1111-111111111111"), Action: "a", OccurredAtUTC: testNow},
		{ID: uuid.MustParse("22222222-2222-2222-2222-222222222222"), Action: "b", OccurredAtUTC: testNow.Add(-time.Minute)},
		{ID: uuid.MustParse("33333333-3333-3333-3333-333333333333"), Action: "c", OccurredAtUTC: testNow.Add(-2 * time.Minute)},
	}
	r := &fakeAuditReader{userEntries: entries}
	h := query.NewListAuditEventsByUserHandler(r)
	page, err := h.Handle(t.Context(), query.ListAuditEventsByUserQuery{
		UserID:   person.ID(auditUserUUID),
		PageSize: 2,
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(page.Items))
	}
	if !page.HasMore {
		t.Errorf("HasMore = false, want true")
	}
	if page.NextCursor == "" {
		t.Errorf("NextCursor empty")
	}
}

// Review B5: under an impersonation session the stored user is the OPERATOR; the tenant
// feed shows that support acted but never which operator. The person own feed keeps it.
var auditAt = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

func TestListAuditEventsByTenant_HidesTheOperatorPersonIdOfImpersonatedRows(t *testing.T) {
	t.Parallel()
	operator := uuid.New()
	member := uuid.New()
	reader := &fakeAuditReader{tenantEntries: []audit.Entry{
		{ID: uuid.New(), Action: "identity.membership_left.v1", UserID: operator, ActOperatorID: operator, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: "identity.person_created.v1", UserID: member, OccurredAtUTC: auditAt},
	}}
	page, err := query.NewListAuditEventsByTenantHandler(reader).Handle(t.Context(), query.ListAuditEventsByTenantQuery{TenantID: tenancy.ID(auditTenantUUID)})
	if err != nil {
		t.Fatal(err)
	}
	if page.Items[0].ActorID != "" || !page.Items[0].BySupport {
		t.Fatalf("an impersonated row must hide the operator and say support acted: %+v", page.Items[0])
	}
	if page.Items[1].ActorID != member.String() || page.Items[1].BySupport {
		t.Fatalf("an ordinary row keeps its actor: %+v", page.Items[1])
	}
}

// A reader whose walk stopped at the scan budget answers a short page that still has more, with a
// cursor at the stop position (the list scan budget).
func TestListAuditByTenant_AStoppedWalkAnswersItsPosition(t *testing.T) {
	t.Parallel()
	stop := &audit.Position{At: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), ID: uuid.MustParse(auditUserUUID)}
	h := query.NewListAuditEventsByTenantHandler(&fakeAuditReader{tenantStop: stop})
	page, err := h.Handle(t.Context(), query.ListAuditEventsByTenantQuery{TenantID: tenancy.ID(auditTenantUUID)})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 0 || !page.HasMore || page.NextCursor == "" {
		t.Errorf("page = %+v, want an empty page with more and a cursor", page)
	}
}

// fakeActors is a [query.ActorDirectory] over fixed people; it records every ask, so a test can
// prove a page costs one lookup and that a hidden operator is never asked about.
type fakeActors struct {
	members  map[person.ID]query.ActorRef // by person, in the one company
	names    map[person.ID]string
	inTenant [][]person.ID
	byName   [][]person.ID
	err      error
}

func (f *fakeActors) InTenant(_ context.Context, _ tenancy.ID, ids []person.ID) ([]query.ActorRef, error) {
	f.inTenant = append(f.inTenant, ids)
	var out []query.ActorRef
	for _, id := range ids {
		if a, ok := f.members[id]; ok {
			out = append(out, a)
		}
	}
	return out, f.err
}

func (f *fakeActors) Persons(_ context.Context, ids []person.ID) ([]query.ActorRef, error) {
	f.byName = append(f.byName, ids)
	var out []query.ActorRef
	for _, id := range ids {
		if n, ok := f.names[id]; ok {
			out = append(out, query.ActorRef{PersonID: id, Name: n})
		}
	}
	return out, f.err
}

// C4-2: the company feed names who did it, in one lookup for the page, a leaver included; an
// impersonated row shows neither the operator's id nor their name.
func TestListAuditEventsByTenant_NamesTheActorsInOneLookup(t *testing.T) {
	t.Parallel()
	ann, bob, operator := uuid.New(), uuid.New(), uuid.New()
	annM, bobM := uuid.New(), uuid.New()
	reader := &fakeAuditReader{tenantEntries: []audit.Entry{
		{ID: uuid.New(), Action: "a", UserID: ann, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: "b", UserID: ann, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: "c", UserID: bob, OccurredAtUTC: auditAt}, // bob has left: still named
		{ID: uuid.New(), Action: "d", UserID: operator, ActOperatorID: operator, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: "e", OccurredAtUTC: auditAt}, // a system event: no actor
	}}
	actors := &fakeActors{members: map[person.ID]query.ActorRef{
		person.ID(ann.String()): {PersonID: person.ID(ann.String()), MembershipID: memberid.ID(annM.String()), Name: "Ann Rao"},
		person.ID(bob.String()): {PersonID: person.ID(bob.String()), MembershipID: memberid.ID(bobM.String()), Name: "Bob Iyer"},
	}}
	page, err := query.NewListAuditEventsByTenantHandler(reader, query.WithActors(actors)).
		Handle(t.Context(), query.ListAuditEventsByTenantQuery{TenantID: tenancy.ID(auditTenantUUID)})
	if err != nil {
		t.Fatal(err)
	}
	if len(actors.inTenant) != 1 || len(actors.inTenant[0]) != 2 {
		t.Fatalf("lookups = %v, want one lookup of the two distinct people (not the operator, not a system row)", actors.inTenant)
	}
	got := page.Items
	if got[0].ActorMembershipID != annM.String() || got[0].ActorName != "Ann Rao" || got[1].ActorName != "Ann Rao" {
		t.Errorf("ann's rows = %+v / %+v", got[0], got[1])
	}
	if got[2].ActorMembershipID != bobM.String() || got[2].ActorName != "Bob Iyer" {
		t.Errorf("bob's row = %+v", got[2])
	}
	for _, v := range []query.AuditEventView{got[3], got[4]} {
		if v.ActorID != "" || v.ActorMembershipID != "" || v.ActorName != "" {
			t.Errorf("a support or system row names nobody: %+v", v)
		}
	}
}

func TestListAuditEventsByTenant_ADirectoryFailureIsReturned(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	reader := &fakeAuditReader{tenantEntries: []audit.Entry{{ID: uuid.New(), Action: "a", UserID: uuid.New(), OccurredAtUTC: auditAt}}}
	_, err := query.NewListAuditEventsByTenantHandler(reader, query.WithActors(&fakeActors{err: boom})).
		Handle(t.Context(), query.ListAuditEventsByTenantQuery{TenantID: tenancy.ID(auditTenantUUID)})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the directory failure", err)
	}
}

// The caller's own feed: the actor is the caller, named once; the membership id is the caller's
// own, and only on events of the company they are in now.
func TestListAuditEventsByUser_NamesTheCallerAndTheirMembershipHere(t *testing.T) {
	t.Parallel()
	me, here, elsewhere := uuid.New(), uuid.MustParse(auditTenantUUID), uuid.New()
	reader := &fakeAuditReader{userEntries: []audit.Entry{
		{ID: uuid.New(), Action: "a", UserID: me, TenantID: here, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: "b", UserID: me, TenantID: elsewhere, OccurredAtUTC: auditAt},
	}}
	actors := &fakeActors{names: map[person.ID]string{person.ID(me.String()): "Me Myself"}}
	page, err := query.NewListAuditEventsByUserHandler(reader, query.WithActors(actors)).Handle(t.Context(), query.ListAuditEventsByUserQuery{
		UserID: person.ID(me.String()), CallerTenantID: tenancy.ID(auditTenantUUID), CallerMembershipID: "0190a000-0000-7000-8000-0000000000a1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(actors.byName) != 1 || page.Items[0].ActorName != "Me Myself" || page.Items[1].ActorName != "Me Myself" {
		t.Fatalf("lookups %v, items %+v", actors.byName, page.Items)
	}
	if page.Items[0].ActorMembershipID == "" || page.Items[1].ActorMembershipID != "" {
		t.Errorf("membership ids = %q / %q, want the caller's only on this company's event", page.Items[0].ActorMembershipID, page.Items[1].ActorMembershipID)
	}
}

// The platform trail names the staff member; one lookup for the page.
func TestListPlatformAccess_NamesTheOperatorsInOneLookup(t *testing.T) {
	t.Parallel()
	op1, op2 := uuid.New(), uuid.New()
	reader := &fakeAuditReader{accessEntries: []audit.Entry{
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, UserID: op1, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: audit.ActionPlatformScopeWrite, UserID: op1, OccurredAtUTC: auditAt},
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, UserID: op2, OccurredAtUTC: auditAt},
	}}
	actors := &fakeActors{names: map[person.ID]string{person.ID(op1.String()): "Staff One"}} // op2 has no name on file
	page, err := query.NewListPlatformAccessHandler(reader, query.WithActors(actors)).Handle(t.Context(), query.ListPlatformAccessQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(actors.byName) != 1 || len(actors.byName[0]) != 2 {
		t.Fatalf("lookups = %v, want one lookup of the two operators", actors.byName)
	}
	if page.Items[0].OperatorName != "Staff One" || page.Items[1].OperatorName != "Staff One" || page.Items[2].OperatorName != "" {
		t.Errorf("operator names = %q %q %q", page.Items[0].OperatorName, page.Items[1].OperatorName, page.Items[2].OperatorName)
	}
}

// LF-SB-2 (I1): a feed whose cursor the query handler mints over an injected reader issues a next_cursor that opens under its own list and scope.

func twoAuditEntries() []audit.Entry {
	at := time.Date(2026, 11, 26, 9, 30, 0, 0, time.UTC)
	return []audit.Entry{
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, OccurredAtUTC: at},
		{ID: uuid.New(), Action: audit.ActionPlatformScopeRead, OccurredAtUTC: at.Add(-time.Minute)},
	}
}

func TestListAuditEventsByTenant_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	tid := tenancy.ID(auditTenantUUID)
	page, err := query.NewListAuditEventsByTenantHandler(&fakeAuditReader{tenantEntries: twoAuditEntries()}).Handle(t.Context(), query.ListAuditEventsByTenantQuery{TenantID: tid, PageSize: 1})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	bindtest.OpensFor(t, page.NextCursor, pagination.BindTenant(pagination.ListIdentityAuditEvents, tid), query.AuditFeedSort, pagination.ValueTime)
}

func TestListPlatformAccess_TheCursorItIssuesOpensUnderItsOwnList(t *testing.T) {
	t.Parallel()
	page, err := query.NewListPlatformAccessHandler(&fakeAuditReader{accessEntries: twoAuditEntries()}).Handle(t.Context(), query.ListPlatformAccessQuery{PageSize: 1})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	bindtest.Opens(t, page.NextCursor, pagination.BindPlatform(pagination.ListIdentityPlatformAccess))
}
