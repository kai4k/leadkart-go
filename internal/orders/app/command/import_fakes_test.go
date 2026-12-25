package command_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// fakeCustomerKeys is CRM's customers kind as the accounts import sees it: key → the customer's lead id.
type fakeCustomerKeys map[string]string

func (f fakeCustomerKeys) CustomersByKey(_ context.Context, _ tenancy.ID, keys []string) (map[string]string, error) {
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

func (f fakeHeldRows) HeldRow(_ context.Context, _ tenancy.ID, id uuid.UUID) (bulkimport.HeldRowView, error) {
	v, ok := f[id]
	if !ok {
		return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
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
