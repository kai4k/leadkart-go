package command_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	"github.com/leadkart/leadkart-go/internal/imports/domain/inbox/inboxtest"
	"github.com/leadkart/leadkart-go/internal/imports/domain/sourcekey"
)

// keysSpy is a source-key ledger that counts the claims it is asked to write.
type keysSpy struct{ adds *int }

func (s keysSpy) AddAll(context.Context, tenant.ID, []sourcekey.Key) error {
	*s.adds++
	return nil
}

func (keysSpy) GetByKeys(context.Context, tenant.ID, string, []string) ([]sourcekey.Key, error) {
	return nil, nil
}

func landRows(t *testing.T, kind bulkimport.Kind) (command.LandRowsHandler, *inboxtest.FakeRepository, *int, command.LandRowsCommand) {
	t.Helper()
	rows, adds := inboxtest.NewFakeRepository(), new(int)
	h := command.NewLandRowsHandler(keysSpy{adds: adds}, rows, func() time.Time { return at },
		func() inbox.ID { return "0190d000-0000-7000-8000-000000000001" })
	cmd := command.LandRowsCommand{TenantID: tenantA, ImportID: importID.String(), Kind: kind, Actor: bulkimport.Actor{MembershipID: actor},
		Claims: map[string]string{"B1": "0190e000-0000-7000-8000-000000000001"},
		Holds: []bulkimport.Held{{SourceKey: "B2", Payload: json.RawMessage(`{"source_key":"B2"}`),
			Reasons: []bulkimport.Reason{{Code: bulkimport.CodeInvalid, Field: "mrp"}}}}}
	return h, rows, adds, cmd
}

// A chunk's ledger steps are one part of its transaction: called without one they write nothing and
// fail closed (a claim or a held row committed apart from the chunk's records would outlive a
// rollback of them).
func TestLandRows_RefusesWithoutATransaction(t *testing.T) {
	t.Parallel()
	h, rows, adds, cmd := landRows(t, bulkimport.KindBatches)
	n, err := h.Handle(t.Context(), cmd)
	if !errors.Is(err, pg.ErrNoActiveTx) || n != 0 || *adds != 0 || rows.Len() != 0 {
		t.Fatalf("land = %d, %v (claims %d, rows %d); want 0, ErrNoActiveTx, nothing written", n, err, *adds, rows.Len())
	}
}

// users and leads keep the all-or-nothing contract: they have no ledger steps.
func TestLandRows_RefusesAStrictKind(t *testing.T) {
	t.Parallel()
	for _, kind := range []bulkimport.Kind{bulkimport.KindUsers, bulkimport.KindLeads, "orders"} {
		h, rows, adds, cmd := landRows(t, kind)
		n, err := h.Handle(t.Context(), cmd)
		if !errors.Is(err, command.ErrNotPerRow) || n != 0 || *adds != 0 || rows.Len() != 0 {
			t.Fatalf("%s: land = %d, %v; want 0, ErrNotPerRow, nothing written", kind, n, err)
		}
	}
}
