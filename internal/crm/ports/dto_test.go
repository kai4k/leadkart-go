package ports

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory/assignmenthistorytest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog/calllogtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder"
	"github.com/leadkart/leadkart-go/internal/crm/domain/reminder/remindertest"
	"gopkg.in/yaml.v3"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// text_limits_test.go — I6: a text over its limit is a field-named 422, never a
// 500, and a too-long lose reason is no longer reported as invalid_stage.

// tlNow pins the clock every handler in this file runs on.
var tlNow = time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)

func tlClock() time.Time { return tlNow }

type directUoW struct{}

func (directUoW) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	return fn(ctx)
}

type textLimitFixture struct {
	app    app.Application
	tenant string
	actor  string
	lead   string
}

func newTextLimitFixture(t *testing.T) textLimitFixture {
	t.Helper()
	f := textLimitFixture{tenant: uuid.NewString(), actor: uuid.NewString(), lead: uuid.NewString()}
	leads := crmleadtest.NewFakeRepository()
	l, err := crmlead.New(crmlead.ID(f.lead), tenancy.ID(f.tenant), crmlead.Profile{
		ContactName: "Sharma Medical Store", PhoneE164: "+919876543210", City: "Pune", District: "Pune",
		StateCode: "27", Pincode: "411001", BusinessType: "PCD", MedicineSystem: "Allopathic",
		OrderValue: "Upto25000", BuyTimeline: "WithinWeek",
	}, f.actor, tlNow)
	if err != nil {
		t.Fatalf("seed lead: %v", err)
	}
	if err := leads.Add(t.Context(), l); err != nil {
		t.Fatalf("seed lead add: %v", err)
	}
	history := assignmenthistorytest.NewFakeRepository()
	calls := calllogtest.NewFakeRepository()
	reminders := remindertest.NewFakeRepository()
	f.app = app.Application{LeadTeam: teamOf{}, Directory: fakeDirectory{}, Commands: app.Commands{
		AssignLead: command.NewAssignLeadHandler(leads, history, reminders, directUoW{}, fakeDirectory{}, tlClock,
			func() assignmenthistory.ID { return assignmenthistory.ID(uuid.NewString()) }),
		LogCall: command.NewLogCallHandler(leads, calls, directUoW{}, tlClock,
			func() calllog.ID { return calllog.ID(uuid.NewString()) }),
		LoseLead: command.NewLoseLeadHandler(leads, tlClock),
		CreateReminder: command.NewCreateReminderHandler(leads, reminders, directUoW{}, tlClock,
			func() reminder.ID { return reminder.ID(uuid.NewString()) }),
	}}
	return f
}

// post runs h with a read_all caller (so no assignee scoping applies) and
// returns the status and the error code of the answer.
func (f textLimitFixture) post(t *testing.T, h http.Handler, body any) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	claims := h8Claims(f.actor, true)
	claims.TenantID = f.tenant
	req := httptest.NewRequestWithContext(h8Ctx(t.Context(), claims), http.MethodPost, "/x", strings.NewReader(string(raw)))
	req.SetPathValue("leadId", f.lead)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var er errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return rec.Code, er.Error
}

func TestCrmWrites_TextOverItsLimitIs422WithAFieldCode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		run  func(t *testing.T, f textLimitFixture) (int, string)
		code string
	}{
		{"assign reason over 1000 bytes", func(t *testing.T, f textLimitFixture) (int, string) {
			return f.post(t, handleAssignLead(silentLog(), f.app), AssignLeadRequest{
				AssigneeMembershipID: uuid.NewString(), Reason: strings.Repeat("x", 1001)})
		}, "reason_too_long"},
		{"call notes over 4000 bytes", func(t *testing.T, f textLimitFixture) (int, string) {
			return f.post(t, handleLogCall(silentLog(), f.app), LogCallRequest{
				Outcome: "connected", Notes: strings.Repeat("x", 4001)})
		}, "notes_too_long"},
		{"lose reason over 1000 bytes (was invalid_stage)", func(t *testing.T, f textLimitFixture) (int, string) {
			return f.post(t, handleLoseLead(silentLog(), f.app), LoseLeadRequest{ReasonCode: "other", Reason: strings.Repeat("x", 1001)})
		}, "reason_too_long"},
		{"reminder notes over 2000 bytes (was invalid_due_at)", func(t *testing.T, f textLimitFixture) (int, string) {
			return f.post(t, handleCreateReminder(silentLog(), f.app), CreateReminderRequest{
				AssignedToMembershipID: uuid.NewString(), DueAt: tlNow.Add(time.Hour),
				Notes: strings.Repeat("x", 2001)})
		}, "notes_too_long"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, code := tc.run(t, newTextLimitFixture(t))
			if status != http.StatusUnprocessableEntity || code != tc.code {
				t.Fatalf("status %d code %q; want 422 %s", status, code, tc.code)
			}
		})
	}
}

// The value just inside each limit still goes through (nothing refused early).
func TestCrmWrites_TextAtItsLimitIsAccepted(t *testing.T) {
	t.Parallel()
	f := newTextLimitFixture(t)
	status, code := f.post(t, handleLogCall(silentLog(), f.app), LogCallRequest{
		Outcome: "connected", Notes: strings.Repeat("x", 4000)})
	if status != http.StatusCreated {
		t.Fatalf("4000-byte note: status %d code %q; want 201", status, code)
	}
}

// Cancel-reminder reasons are mapped by mapReminderMutationErr: a too-long
// reason is reason_too_long, not reason_required.
func TestMapReminderMutationErr_ReasonTooLong(t *testing.T) {
	t.Parallel()
	err := wrapInvalid(reminder.ErrInvalid, textlimit.Bytes("reason", strings.Repeat("x", 1001), 1000))
	rec := httptest.NewRecorder()
	mapReminderMutationErr(rec, silentLog(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", nil), err, "cancel reminder")
	var er errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	if rec.Code != http.StatusUnprocessableEntity || er.Error != "reason_too_long" {
		t.Fatalf("status %d code %q; want 422 reason_too_long", rec.Code, er.Error)
	}
}

// Other crmlead validation failures keep their existing code; only the
// too-long reason moved.
func TestMapMutationErr_OtherInvalidKeepsInvalidStage(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	mapMutationErr(rec, silentLog(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", nil),
		wrapInvalid(crmlead.ErrInvalid, nil), "stage")
	var er errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	if rec.Code != http.StatusUnprocessableEntity || er.Error != errCodeInvalidStage {
		t.Fatalf("status %d code %q; want 422 %s", rec.Code, er.Error, errCodeInvalidStage)
	}
}

func wrapInvalid(sentinel, cause error) error {
	if cause == nil {
		return sentinel
	}
	return fmt.Errorf("%w: %w", sentinel, cause)
}

func (directUoW) WithinTenantTx(ctx context.Context, _ tenancy.ID, fn func(context.Context) error) error {
	return fn(ctx)
}

// M1: a value holding U+0000 (valid JSON, impossible to store in PostgreSQL) is
// a 422 "<field>_invalid_characters" on every CRM text input, never a 500.
func TestCrmWrites_NULInTextIs422WithAFieldCode(t *testing.T) {
	t.Parallel()
	const nul = "bad\x00value"
	cases := []struct {
		name string
		run  func(t *testing.T, f textLimitFixture) (int, string)
		code string
	}{
		{"assign reason", func(t *testing.T, f textLimitFixture) (int, string) {
			return f.post(t, handleAssignLead(silentLog(), f.app), AssignLeadRequest{AssigneeMembershipID: uuid.NewString(), Reason: nul})
		}, "reason_invalid_characters"},
		{"call notes", func(t *testing.T, f textLimitFixture) (int, string) {
			return f.post(t, handleLogCall(silentLog(), f.app), LogCallRequest{Outcome: "connected", Notes: nul})
		}, "notes_invalid_characters"},
		{"lose reason", func(t *testing.T, f textLimitFixture) (int, string) {
			return f.post(t, handleLoseLead(silentLog(), f.app), LoseLeadRequest{ReasonCode: "other", Reason: nul})
		}, "reason_invalid_characters"},
		{"reminder notes", func(t *testing.T, f textLimitFixture) (int, string) {
			return f.post(t, handleCreateReminder(silentLog(), f.app), CreateReminderRequest{
				AssignedToMembershipID: uuid.NewString(), DueAt: tlNow.Add(time.Hour), Notes: nul})
		}, "notes_invalid_characters"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, code := tc.run(t, newTextLimitFixture(t))
			if status != http.StatusUnprocessableEntity || code != tc.code {
				t.Fatalf("status %d code %q; want 422 %s", status, code, tc.code)
			}
		})
	}

	// The two mappers the fixture does not drive end to end: a stage-change
	// reason and a cancel-reminder reason.
	for name, c := range map[string]struct {
		mapper func(http.ResponseWriter, *slog.Logger, *http.Request, error, string)
		err    error
	}{
		"stage change reason":    {mapMutationErr, wrapInvalid(crmlead.ErrInvalid, textlimit.NoNUL("reason", nul))},
		"cancel reminder reason": {mapReminderMutationErr, wrapInvalid(reminder.ErrInvalid, textlimit.Bytes("reason", nul, 1000))},
	} {
		rec := httptest.NewRecorder()
		c.mapper(rec, silentLog(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", nil), c.err, name)
		var er errorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
			t.Fatalf("%s: decode error body %q: %v", name, rec.Body.String(), err)
		}
		if rec.Code != http.StatusUnprocessableEntity || er.Error != "reason_invalid_characters" {
			t.Fatalf("%s: status %d code %q; want 422 reason_invalid_characters", name, rec.Code, er.Error)
		}
	}
}

// The web refuses a response that lacks a field the API description requires, which left every lead's
// history unreadable: a history row and a last page may only require what is always sent.
func TestLeadHistoryResponse_SendsEveryFieldTheDescriptionRequires(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required []string `yaml:"required"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for schema, emptiest := range map[string]any{
		"LeadHistoryEventDto":     LeadHistoryEventDto{},
		"ListLeadHistoryResponse": ListLeadHistoryResponse{Events: []LeadHistoryEventDto{}},
	} {
		b, err := json.Marshal(emptiest)
		var sent map[string]any
		if err != nil || json.Unmarshal(b, &sent) != nil {
			t.Fatalf("%s: %v", schema, err)
		}
		for _, field := range doc.Components.Schemas[schema].Required {
			if _, ok := sent[field]; !ok {
				t.Errorf("%s requires %q, which an answer may leave out", schema, field)
			}
		}
	}
}
