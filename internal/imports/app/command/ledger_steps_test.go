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

// The ledger steps are one part of a chunk's transaction: called without one they write nothing and
// fail closed (a claim or a held row committed apart from the chunk's records would outlive a
// rollback of them).
func TestLedgerSteps_RefuseWithoutATransaction(t *testing.T) {
	t.Parallel()
	rows := inboxtest.NewFakeRepository()
	now := func() time.Time { return at }
	by := bulkimport.Actor{MembershipID: actor}

	hold := command.NewHoldRowsHandler(rows, now, func() inbox.ID { return "0190d000-0000-7000-8000-000000000001" })
	n, err := hold.Handle(t.Context(), command.HoldRowsCommand{TenantID: tenantA, ImportID: importID.String(), Kind: bulkimport.KindBatches,
		Actor: by, Rows: []bulkimport.Held{{SourceKey: "B1", Payload: json.RawMessage(`{"source_key":"B1"}`),
			Reasons: []bulkimport.Reason{{Code: bulkimport.CodeInvalid, Field: "mrp"}}}}})
	if !errors.Is(err, pg.ErrNoActiveTx) || n != 0 || rows.Len() != 0 {
		t.Fatalf("hold = %d, %v (rows %d); want 0, ErrNoActiveTx, nothing held", n, err, rows.Len())
	}

	adds := 0
	claim := command.NewClaimKeysHandler(keysSpy{adds: &adds}, rows, now)
	err = claim.Handle(t.Context(), command.ClaimKeysCommand{TenantID: tenantA, ImportID: importID.String(), Kind: bulkimport.KindBatches,
		Actor: by, IDs: map[string]string{"B1": "0190e000-0000-7000-8000-000000000001"}})
	if !errors.Is(err, pg.ErrNoActiveTx) || adds != 0 {
		t.Fatalf("claim = %v (adds %d); want ErrNoActiveTx, nothing claimed", err, adds)
	}
}
