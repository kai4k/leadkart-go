package ports_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount/customeraccounttest"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/leadkart/leadkart-go/internal/orders/ports"
)

type inlineUoW struct{}

func (inlineUoW) WithinTenantTx(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

type recordedEvents struct{ events []integrationevents.Event }

func (r *recordedEvents) EnqueueInTx(_ context.Context, evs ...integrationevents.Event) error {
	r.events = append(r.events, evs...)
	return nil
}

type customerKeys map[string]string

func (k customerKeys) CustomersByKey(_ context.Context, _ tenant.ID, keys []string) (map[string]string, error) {
	out := map[string]string{}
	for _, key := range keys {
		if id, ok := k[key]; ok {
			out[key] = id
		}
	}
	return out, nil
}

type heldRows map[uuid.UUID]bulkimport.HeldRowView

func (h heldRows) HeldRow(_ context.Context, _ tenant.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
	v, ok := h[id]
	if !ok {
		return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
	}
	return v, nil
}

const retryLead = "01923400-0000-7000-8000-eeeeeeee0001"

// retryWorld serves Orders' retry routes over a customer_accounts handler on in-memory fakes, holding
// one open row at version 3 and another already closed.
type retryWorld struct {
	mux          *http.ServeMux
	events       *recordedEvents
	accounts     *customeraccounttest.FakeRepository
	open, closed uuid.UUID
	importID     uuid.UUID
}

func newRetryWorld(t *testing.T) *retryWorld {
	t.Helper()
	w := &retryWorld{events: &recordedEvents{}, accounts: customeraccounttest.NewFakeRepository(), importID: uuid.New(),
		open: uuid.New(), closed: uuid.New()}
	held := heldRows{
		w.open: {RowID: w.open, ImportID: w.importID, Kind: bulkimport.KindCustomerAccounts, SourceKey: "C1", Version: 3, Open: true,
			Payload: json.RawMessage(`{"source_key":"C1","credit_limit":"500","terms_days":"30"}`)},
		w.closed: {RowID: w.closed, ImportID: w.importID, Kind: bulkimport.KindCustomerAccounts, SourceKey: "C2", Version: 1, Open: false,
			Payload: json.RawMessage(`{"source_key":"C2"}`)},
	}
	h := command.NewImportCustomerAccountsHandler(inlineUoW{}, customerKeys{"C1": retryLead}, w.accounts, held, w.events,
		func() time.Time { return time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC) }, uuid.New)
	w.mux = http.NewServeMux()
	ports.AddBulkRoutes(w.mux, slog.New(slog.NewTextHandler(io.Discard, nil)),
		app.Application{Commands: app.Commands{ImportCustomerAccounts: &h}}, openBudget{},
		tokenVerifier{importClaims(permission.IdentityPermissions.Orders.Customers.Import)}, stubStampValidator{})
	return w
}

func (w *retryWorld) post(t *testing.T, body string, commandID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/orders/customer-accounts/bulk/retry", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	if commandID != "" {
		req.Header.Set("X-Command-Id", commandID)
	}
	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, req)
	return rec
}

func retryBody(row uuid.UUID, version int) string {
	b, _ := json.Marshal(map[string]any{"row_id": row, "version": version})
	return string(b)
}

// A retry lands the held row under its import and answers {import_id, row_id, result} with the row's
// outcome; the cascade it may release is the kinds the caller may import, on the chunk event.
func TestOrdersHTTP_RetryAnswersTheLandedRow(t *testing.T) {
	t.Parallel()
	w := newRetryWorld(t)
	rec := w.post(t, retryBody(w.open, 3), uuid.NewString())
	if rec.Code != http.StatusOK {
		t.Fatalf("retry = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var got struct {
		ImportID uuid.UUID `json:"import_id"`
		RowID    uuid.UUID `json:"row_id"`
		Result   struct {
			State string `json:"state"`
			ID    string `json:"id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ImportID != w.importID || got.RowID != w.open || got.Result.State != "created" || got.Result.ID != retryLead {
		t.Fatalf("answer = %+v, want the held import, row, created, lead %s", got, retryLead)
	}
	if len(w.events.events) != 1 {
		t.Fatalf("%d events, want the chunk's one", len(w.events.events))
	}
	evt, ok := w.events.events[0].(integrationevents.CustomerAccountsImportedV1)
	if !ok || !evt.Retry || len(evt.CascadeKinds) != 2 {
		t.Fatalf("chunk event = %+v, want a retry cascading the caller's two Orders kinds", w.events.events[0])
	}
}

// The refusals of a retry, each with its code: nothing lands.
func TestOrdersHTTP_RetryRefusals(t *testing.T) {
	t.Parallel()
	w := newRetryWorld(t)
	cmd := uuid.NewString()
	for name, tc := range map[string]struct {
		body, command, code string
		status              int
	}{
		"no command id":           {retryBody(w.open, 3), "", "import_command_id_required", http.StatusBadRequest},
		"a row that is not there": {retryBody(uuid.New(), 1), cmd, "inbox_row_not_found", http.StatusNotFound},
		"a closed row":            {retryBody(w.closed, 1), cmd, "inbox_row_closed", http.StatusConflict},
		"a moved row":             {retryBody(w.open, 2), cmd, "version_conflict", http.StatusConflict},
		"no version":              {`{"row_id":"` + w.open.String() + `"}`, cmd, "import_request_invalid", http.StatusBadRequest},
		"an unknown member":       {`{"row_id":"` + w.open.String() + `","version":3,"x":1}`, cmd, "import_request_invalid", http.StatusBadRequest},
		"a body over 1 KiB":       {`{"row_id":"` + w.open.String() + `","version":3,"pad":"` + strings.Repeat("x", 2048) + `"}`, cmd, "import_request_invalid", http.StatusBadRequest},
	} {
		rec := w.post(t, tc.body, tc.command)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("%s: %d %s, want %d %s", name, rec.Code, rec.Body.String(), tc.status, tc.code)
		}
	}
	if len(w.events.events) != 0 {
		t.Errorf("a refused retry left %d events", len(w.events.events))
	}
}
