package ports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote/consignmentnotetest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/stretchr/testify/require"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Path ids are canonicalised before they reach a command: any spelling
// uuid.Parse accepts comes out lowercase-hyphenated.
func TestPathIDParsers_Canonical(t *testing.T) {
	t.Parallel()
	const canon = "0190a000-0000-7000-8000-0000000000ab"
	tests := []struct {
		name  string
		parse func(w http.ResponseWriter, r *http.Request) (string, bool)
		param string
	}{
		{"consignmentNoteId", func(w http.ResponseWriter, r *http.Request) (string, bool) {
			id, ok := parseConsignmentNoteID(w, r)
			return string(id), ok
		}, "consignmentNoteId"},
	}
	for _, tc := range tests {
		for _, in := range []string{canon, strings.ToUpper(canon), "urn:uuid:" + canon, "{" + canon + "}", strings.ReplaceAll(canon, "-", "")} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
			r.SetPathValue(tc.param, in)
			got, ok := tc.parse(httptest.NewRecorder(), r)
			if !ok || got != canon {
				t.Errorf("%s(%q) = %q, %v; want %q, true", tc.name, in, got, ok, canon)
			}
		}
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
		r.SetPathValue(tc.param, "nope")
		rec := httptest.NewRecorder()
		if _, ok := tc.parse(rec, r); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("%s(nope): ok=%v status=%d, want false 400", tc.name, ok, rec.Code)
		}
	}
}

// Task 8 re-review 2: a pack recorded on a dispatching note (applied if the attempt fails, kept as a record if it
// succeeds) is readable on the note: pending_repack with its moment and details; absent when none.
func TestConsignmentNoteDto_ShowsAPendingRepack(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	eta := at.Add(72 * time.Hour)
	dto := consignmentNoteToDto(query.ConsignmentNoteView{PendingRepack: &query.PendingRepackView{
		PackedAt: at, CarrierName: "Delhivery", BoxCount: 3, WeightGrams: 4200, ExpectedDeliveryAt: &eta}})
	require.Equal(t, &PendingRepackDto{PackedAt: at, CarrierName: "Delhivery", BoxCount: 3, WeightGrams: 4200, ExpectedDeliveryAt: &eta}, dto.PendingRepack)
	require.Nil(t, consignmentNoteToDto(query.ConsignmentNoteView{}).PendingRepack)
}

// ADR 0074 for Dispatch: a consignment-note write answers the body GET returns to
// a caller who may read it; 204 to a caller who may not; 204 (never an error) when
// the follow-up read fails after the write committed.

type failingNotes struct{ consignmentnote.Repository }

func (failingNotes) GetByID(context.Context, tenancy.ID, consignmentnote.ID) (*consignmentnote.ConsignmentNote, error) {
	return nil, errors.New("read side down")
}

func answerRequest(t *testing.T, tid string, perms ...string) *http.Request {
	t.Helper()
	c := &jwt.Claims{MembershipID: uuid.NewString(), TenantID: tid, TenantSlug: "acme", Permissions: perms}
	ctx := tenancy.WithID(authn.WithClaims(t.Context(), c), tenancy.ID(tid))
	return httptest.NewRequestWithContext(ctx, http.MethodPost, "/", http.NoBody)
}

func TestWriteNoteResult_TheGETBodyThe204AndTheReadFailure(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	read := permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read
	manage := permission.IdentityPermissions.Dispatch.ConsignmentNotes.Manage
	tid, noteID := uuid.NewString(), uuid.NewString()
	repo := consignmentnotetest.NewFakeRepository()
	note, err := consignmentnote.New(consignmentnote.NewInput{
		ID: consignmentnote.ID(noteID), TenantID: tenancy.ID(tid), OrderID: consignmentnote.OrderID(uuid.NewString()), CustomerLeadID: consignmentnote.LeadID(uuid.NewString()),
		CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, CreatedByMembershipID: "0190a000-0000-7000-8000-0000000000aa",
		Now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("consignmentnote.New: %v", err)
	}
	if err := repo.Add(t.Context(), note); err != nil {
		t.Fatal(err)
	}
	working := app.Application{EwayRule: ewayWarns{}, Queries: app.Queries{GetConsignmentNote: query.NewGetConsignmentNoteHandler(repo)}}
	broken := app.Application{EwayRule: ewayWarns{}, Queries: app.Queries{GetConsignmentNote: query.NewGetConsignmentNoteHandler(failingNotes{repo})}}

	get := httptest.NewRecorder()
	all := permission.IdentityPermissions.Orders.Orders.ReadAll // the all scope on orders (ADR 0076 N-9), as the dispatch roles hold it
	gr := answerRequest(t, tid, read, all)
	gr.SetPathValue("consignmentNoteId", noteID)
	handleGet(log, working).ServeHTTP(get, gr)
	if get.Code != http.StatusOK {
		t.Fatalf("GET: %d %s", get.Code, get.Body.String())
	}

	tests := []struct {
		name       string
		app        app.Application
		perms      []string
		wantStatus int
		wantBody   string
	}{
		{"a reader gets the GET's body", working, []string{read, manage, all}, http.StatusOK, get.Body.String()},
		{"a writer without read gets 204", working, []string{manage, all}, http.StatusNoContent, ""},
		{"a read failing after the commit is 204", broken, []string{read, manage, all}, http.StatusNoContent, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			writeNoteResult(rec, log, answerRequest(t, tid, tt.perms...), tt.app, tenancy.ID(tid), consignmentnote.ID(noteID), "mark dispatched", nil)
			if rec.Code != tt.wantStatus || rec.Body.String() != tt.wantBody {
				t.Fatalf("%d %q, want %d %q", rec.Code, rec.Body.String(), tt.wantStatus, tt.wantBody)
			}
		})
	}
}

type ewayWarns struct{}

func (ewayWarns) EwayBlocks(context.Context, tenancy.ID) (bool, error) { return false, nil }

type noPincode struct{}

func (noPincode) AddressFacts(context.Context, tenancy.ID, string) (command.AddressFacts, error) {
	return command.AddressFacts{Name: "City Medicos", HasAddress: true}, nil
}

type addressedCustomer struct{}

func (addressedCustomer) AddressFacts(context.Context, tenancy.ID, string) (command.AddressFacts, error) {
	return command.AddressFacts{Name: "City Medicos", HasAddress: true, HasPincode: true}, nil
}

// POST .../dispatch records the request and answers the note as GET reads it: dispatching, with the request
// time and no failure; a writer who may not read it gets 204; another docket while it runs is 409.
func TestRequestDispatch_AnswersTheNoteDispatching(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	read := permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read
	manage := permission.IdentityPermissions.Dispatch.ConsignmentNotes.Manage
	all := permission.IdentityPermissions.Orders.Orders.ReadAll
	tid, noteID := uuid.NewString(), uuid.NewString()
	now := func() time.Time { return time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC) }
	repo := consignmentnotetest.NewFakeRepository()
	note, err := consignmentnote.New(consignmentnote.NewInput{
		ID: consignmentnote.ID(noteID), TenantID: tenancy.ID(tid), OrderID: consignmentnote.OrderID(uuid.NewString()), CustomerLeadID: consignmentnote.LeadID(uuid.NewString()),
		CarrierName: "BlueDart", BoxCount: 2, WeightGrams: 1500, CreatedByMembershipID: "0190a000-0000-7000-8000-0000000000aa", Now: now().Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Add(t.Context(), note); err != nil {
		t.Fatal(err)
	}
	a := app.Application{
		EwayRule: ewayWarns{},
		Commands: app.Commands{RequestDispatch: command.NewRequestDispatchHandler(repo, addressedCustomer{}, ewayWarns{}, uuid.NewString, now, messaging.SagaStalled)},
		Queries:  app.Queries{GetConsignmentNote: query.NewGetConsignmentNoteHandler(repo, query.WithStall(now, messaging.SagaStalled))},
	}
	post := func(docket string, perms ...string) *httptest.ResponseRecorder {
		r := answerRequest(t, tid, perms...)
		r.Body = io.NopCloser(strings.NewReader(`{"docket_number":"` + docket + `"}`))
		r.SetPathValue("consignmentNoteId", noteID)
		rec := httptest.NewRecorder()
		handleRequestDispatch(log, a).ServeHTTP(rec, r)
		return rec
	}

	// a customer without a pincode: 422 missing_field naming the customer, and nothing is recorded
	unaddressed := a
	unaddressed.Commands.RequestDispatch = command.NewRequestDispatchHandler(repo, noPincode{}, ewayWarns{}, uuid.NewString, now, messaging.SagaStalled)
	complete := a
	a = unaddressed
	if rec := post("BDX-1", read, manage, all); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "missing_field") {
		t.Fatalf("no pincode: %d %s, want 422 missing_field", rec.Code, rec.Body.String())
	}
	a = complete

	rec := post("BDX-1", read, manage, all)
	if rec.Code != http.StatusOK {
		t.Fatalf("a reader: %d %s", rec.Code, rec.Body.String())
	}
	var dto ConsignmentNoteDto
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatal(err)
	}
	if dto.Status != "dispatching" || dto.DocketNumber != "BDX-1" || dto.DispatchRequestedAt == nil || dto.DispatchFailure != nil || dto.Stalled || dto.DispatchedAt != nil {
		t.Fatalf("answer = %+v, want dispatching with the request time, not stalled, no failure, not dispatched", dto)
	}

	if rec := post("BDX-1", manage, all); rec.Code != http.StatusNoContent {
		t.Fatalf("a writer without read: %d %s, want 204", rec.Code, rec.Body.String())
	}
	rec = post("BDX-OTHER", read, manage, all)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "dispatch_in_progress") {
		t.Fatalf("another docket while dispatching: %d %s, want 409 dispatch_in_progress", rec.Code, rec.Body.String())
	}
}

// A text over its column limit answers 422 with the limit's own code, not the generic invalid_body.
func TestWriteInvalid_ATextOverItsLimitNamesTheRule(t *testing.T) {
	t.Parallel()
	err := textlimit.Chars("docket", "abc", 2)
	te, ok := textlimit.Of(err)
	require.True(t, ok)
	rec := httptest.NewRecorder()
	writeInvalid(rec, fmt.Errorf("wrapped: %w", err))
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	require.Contains(t, rec.Body.String(), te.Code())
}
