package bridges_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
)

type keyedRow struct {
	SourceKey string `json:"source_key"`
	Name      string `json:"name"`
}

// A lander decodes each payload strictly into the kind's row and lands them through the kind's
// handler as one retry of the import that held them: no dry run, the import id and file name passed
// through, the handler's outcomes answered in payload order.
func TestRowLander_LandsThePayloadsAsOneRetryChunk(t *testing.T) {
	t.Parallel()
	tid, imp, actor := tenant.ID(uuid.NewString()), uuid.New(), bulkimport.Actor{MembershipID: uuid.New()}
	var got bulkimport.LandingRequest[keyedRow]
	lander := bridges.RowLanderOf(func(_ context.Context, gotTenant tenant.ID, gotActor bulkimport.Actor, req bulkimport.LandingRequest[keyedRow]) (bulkimport.LandingResult, error) {
		if gotTenant != tid || gotActor != actor {
			t.Fatalf("landed for %s by %+v", gotTenant, gotActor)
		}
		got = req
		out := make([]bulkimport.Landed, len(req.Rows))
		for i, r := range req.Rows {
			out[i] = bulkimport.Landed{Index: i, SourceKey: r.SourceKey, State: bulkimport.StateCreated}
		}
		return bulkimport.LandingResult{ImportID: req.ImportID, Rows: out}, nil
	})
	landed, err := lander.Land(t.Context(), importscommand.LandRows{TenantID: tid, Actor: actor, Kind: bulkimport.KindProducts,
		ImportID: imp, FileName: "catalogue.xlsx",
		Payloads: []json.RawMessage{json.RawMessage(`{"source_key":"P1","name":"A"}`), json.RawMessage(`{"source_key":"P2","name":"B"}`)}})
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	if got.DryRun || got.ImportID != imp || got.FileName != "catalogue.xlsx" || len(got.Rows) != 2 || got.Rows[1] != (keyedRow{"P2", "B"}) {
		t.Fatalf("request = %+v", got)
	}
	if len(landed) != 2 || landed[0].SourceKey != "P1" || landed[1].State != bulkimport.StateCreated {
		t.Fatalf("landed = %+v", landed)
	}
}

// A payload that is not the kind's row never reaches the handler.
func TestRowLander_RefusesAPayloadThatIsNotTheRow(t *testing.T) {
	t.Parallel()
	lander := bridges.RowLanderOf(func(context.Context, tenant.ID, bulkimport.Actor, bulkimport.LandingRequest[keyedRow]) (bulkimport.LandingResult, error) {
		t.Fatal("the handler ran")
		return bulkimport.LandingResult{}, nil
	})
	_, err := lander.Land(t.Context(), importscommand.LandRows{ImportID: uuid.New(),
		Payloads: []json.RawMessage{json.RawMessage(`{"source_key":"P1","colour":"red"}`)}})
	pe, ok := errors.AsType[*importscommand.PayloadError](err)
	if !errors.Is(err, importscommand.ErrPayloadInvalid) || !ok || pe.Field != "colour" || pe.Code != importscommand.CodeUnknownField {
		t.Fatalf("Land = %v, want unknown_field colour", err)
	}
}

// Every per-row kind has its lander, bound to that kind's own import handler.
func TestImportLanders_CoverEveryPerRowKind(t *testing.T) {
	t.Parallel()
	landers := bridges.ImportLanders(bridges.ImportHandlers{})
	for _, k := range bulkimport.Kinds() {
		if _, ok := landers[k]; ok != k.LandsPerRow() {
			t.Errorf("kind %s: lander = %v, lands per row = %v", k, ok, k.LandsPerRow())
		}
	}
}

// Rows of suppliers, customers, customer_accounts, opening_receivables and opening_payables are retried by their own modules' retry routes (design
// 2026-12-12 §4.2.3); the old inbox retry refuses them rather than land them through nothing.
func TestImportLanders_TheModuleRetriedKindsRefuse(t *testing.T) {
	t.Parallel()
	landers := bridges.ImportLanders(bridges.ImportHandlers{})
	for _, k := range []bulkimport.Kind{bulkimport.KindSuppliers, bulkimport.KindCustomers, bulkimport.KindCustomerAccounts,
		bulkimport.KindOpeningReceivables, bulkimport.KindOpeningPayables} {
		_, err := landers[k].Land(t.Context(), importscommand.LandRows{Kind: k})
		require.ErrorContains(t, err, "retried by their own module", k)
	}
}
