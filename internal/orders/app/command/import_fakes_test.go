package command_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// fakeCustomerKeys is CRM's customers kind as the accounts import sees it: key → the customer's lead id.
type fakeCustomerKeys map[string]string

func (f fakeCustomerKeys) CustomersByKey(_ context.Context, _ tenant.ID, keys []string) (map[string]string, error) {
	out := map[string]string{}
	for _, k := range keys {
		if id, ok := f[k]; ok {
			out[k] = id
		}
	}
	return out, nil
}

// fakeHeldRows is the Import inbox's held rows as a retry reads them.
type fakeHeldRows map[uuid.UUID]bulkimport.HeldRowView

func (f fakeHeldRows) HeldRow(_ context.Context, _ tenant.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
	v, ok := f[id]
	if !ok {
		return bulkimport.HeldRowView{}, command.ErrHeldRowNotFound
	}
	return v, nil
}

// held is an open held row of kind, at version, as the inbox keeps it: the row as sent.
func held(t *testing.T, kind bulkimport.Kind, importID uuid.UUID, key string, version int64, row any) bulkimport.HeldRowView {
	t.Helper()
	payload, err := json.Marshal(row)
	require.NoError(t, err)
	return bulkimport.HeldRowView{RowID: uuid.New(), ImportID: importID, Kind: kind, SourceKey: key, Payload: payload, Version: version, Open: true}
}

// chunkEvent is the one chunk event of a kind the enqueuer received, ok false when none.
func chunkEvent[E integrationevents.Event](events []integrationevents.Event) (E, bool) {
	for _, e := range events {
		if got, ok := e.(E); ok {
			return got, true
		}
	}
	var zero E
	return zero, false
}

// decodeLanding is the request body through the shared strict decode: false when it was refused.
func decodeLanding[R any](t *testing.T, body string) (bulkimport.LandingRequest[R], bool) { // arch-test:bare-any-generic — see bulkimport.LandingRequest.
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return bulkimporthttp.DecodeLanding[R](httptest.NewRecorder(), r, uuid.New)
}
