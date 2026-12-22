//go:build integration

// arch-test:no-timeout-needed — per-test clone database; every commit is a short transaction.
// arch-test:sql-contract — the opening_receivables import landing on real Postgres: the unique source key and natural key decide a race.

package adapters_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

type importRules struct{}

func (importRules) CreditRules(context.Context, tenant.ID) (command.CreditRules, error) {
	return command.CreditRules{DefaultTermsDays: 30}, nil
}

type noHeldRows struct{}

func (noHeldRows) HeldRow(context.Context, tenant.ID, uuid.UUID) (bulkimport.HeldRowView, error) {
	return bulkimport.HeldRowView{}, bulkimport.ErrHeldRowNotFound
}

// blindToNaturalKeys is the repository that did not see a natural key posted meanwhile: the chunk was
// judged against an empty answer, so only the unique index can refuse it.
type blindToNaturalKeys struct{ openingreceivable.Repository }

func (blindToNaturalKeys) ListIDsByKey(context.Context, tenant.ID, []openingreceivable.Key) (map[openingreceivable.Key]openingreceivable.ID, error) {
	return map[openingreceivable.Key]openingreceivable.ID{}, nil
}

type importWorld struct {
	tid      tenant.ID
	receipts *adapters.OpeningReceivableRepository
	handler  command.ImportOpeningReceivablesHandler
}

// newImportWorld is a company whose customer C1 landed as a customer account, and the opening_receivables
// handler over the real repositories.
func newImportWorld(t *testing.T) (*importWorld, func(openingreceivable.Repository) command.ImportOpeningReceivablesHandler) {
	t.Helper()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	w := &importWorld{tid: tenant.ID(uuid.NewString()), receipts: adapters.NewOpeningReceivableRepository(pool, tx)}
	accounts := adapters.NewCustomerAccountRepository(pool, tx)
	origin, err := bulkimport.NewOrigin(uuid.New(), "C1")
	require.NoError(t, err)
	acc, err := customeraccount.NewImported(w.tid, uuid.NewString(), nil, nil, origin, membership.ID(uuid.NewString()), uuid.Nil, nowUTC())
	require.NoError(t, err)
	require.NoError(t, accounts.AddMany(tenancy.WithID(t.Context(), tenancy.ID(w.tid.String())), w.tid, []*customeraccount.Account{acc}))
	build := func(r openingreceivable.Repository) command.ImportOpeningReceivablesHandler {
		return command.NewImportOpeningReceivablesHandler(tx, r, accounts, importRules{}, noHeldRows{}, adapters.NewOutboxEnqueuer(),
			nowUTC, uuid.NewString, uuid.New)
	}
	w.handler = build(w.receipts)
	return w, build
}

func (w *importWorld) commit(t *testing.T, h command.ImportOpeningReceivablesHandler, importID uuid.UUID, rows ...command.ImportOpeningReceivableRow) (bulkimport.LandingResult, error) {
	t.Helper()
	return h.Handle(t.Context(), command.ImportOpeningReceivablesCommand{
		TenantID: w.tid, Actor: bulkimport.Actor{MembershipID: uuid.New()}, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportOpeningReceivableRow]{ImportID: importID, FileName: "open-bills.xlsx", Rows: rows},
	})
}

func bill(key, number string) command.ImportOpeningReceivableRow {
	return command.ImportOpeningReceivableRow{Key: key, PartyKey: "C1", BillNumber: number, BillDate: "2026-04-10", OpenAmount: "1000"}
}

// postedAndImported counts the company's opening_receivables_posted events in the outbox, and what its
// _imported chunk events say they created.
func (w *importWorld) postedAndImported(t *testing.T) (posted, imported int) {
	t.Helper()
	for _, row := range messagingtest.DrainOutbox(t.Context(), t, ordersPool(t)) {
		if !strings.Contains(string(row.Message.Payload), w.tid.String()) {
			continue
		}
		switch row.Message.Metadata.Get(messaging.HeaderEventType) {
		case integrationevents.TopicOpeningReceivablesPostedV1:
			posted++
		case integrationevents.TopicOpeningReceivablesImportedV1:
			var evt integrationevents.OpeningReceivablesImportedV1
			require.NoError(t, json.Unmarshal(row.Message.Payload, &evt))
			imported += evt.Created // a chunk that found the key known is a chunk too, with nothing created
		}
	}
	return posted, imported
}

// Several commits of one workbook row race: one lands it, the others lose to the unique source key as
// 409s or find it known, and the balance is posted once.
func TestImports_ConcurrentCommitsOfOneKeyLandOnce(t *testing.T) {
	t.Parallel()
	t.Run("opening_receivables", func(t *testing.T) {
		t.Parallel()
		w, _ := newImportWorld(t)
		const racers = 6
		start := make(chan struct{})
		errs := make([]error, racers)
		var wg sync.WaitGroup
		for i := range racers {
			wg.Go(func() {
				<-start
				_, errs[i] = w.commit(t, w.handler, uuid.New(), bill("B1", "INV-1"))
			})
		}
		close(start)
		wg.Wait()

		for _, err := range errs {
			if err != nil {
				require.ErrorIs(t, err, bulkimport.ErrConflict, "a lost race is a 409, never a 500: %v", errs)
			}
		}
		known, err := w.receipts.ListIDsBySourceKeys(tenancy.WithID(t.Context(), tenancy.ID(w.tid.String())), w.tid, []string{"B1"})
		require.NoError(t, err)
		require.Len(t, known, 1)
		posted, imported := w.postedAndImported(t)
		require.Equal(t, 1, posted, "the balance is posted once")
		require.Equal(t, 1, imported, "one entry created, by whichever chunk won")
	})
}

// A key already landed posts nothing again. Within its own import it is a repeat in the workbook (to fix);
// from another import it is already there, with the first record's id. (The replay of one command id is
// the idempotency middleware's: cmd/api's opening_receivables bulk e2e.)
func TestImports_ReplayedCommitPostsNothing(t *testing.T) {
	t.Parallel()
	t.Run("opening_receivables", func(t *testing.T) {
		t.Parallel()
		w, _ := newImportWorld(t)
		importID := uuid.New()
		first, err := w.commit(t, w.handler, importID, bill("B1", "INV-1"))
		require.NoError(t, err)
		require.Equal(t, bulkimport.StateCreated, first.Rows[0].State)

		sameImport, err := w.commit(t, w.handler, importID, bill("B1", "INV-1"))
		require.NoError(t, err)
		require.Equal(t, bulkimport.StateToFix, sameImport.Rows[0].State)
		require.Equal(t, bulkimport.CodeDuplicateInWorkbook, sameImport.Rows[0].Reasons[0].Code)

		otherImport, err := w.commit(t, w.handler, uuid.New(), bill("B1", "INV-1"))
		require.NoError(t, err)
		require.Equal(t, bulkimport.StateAlreadyThere, otherImport.Rows[0].State)
		require.Equal(t, first.Rows[0].ID, otherImport.Rows[0].ID, "names the record the first import posted")

		posted, _ := w.postedAndImported(t)
		require.Equal(t, 1, posted, "the balance is posted once")
	})
}

// A natural key another import posted after this chunk was judged is the import's 409: the unique index
// refuses it, the chunk rolls back whole and nothing of it is posted.
func TestImports_NaturalKeyTakenMeanwhileIsConflict(t *testing.T) {
	t.Parallel()
	w, build := newImportWorld(t)
	_, err := w.commit(t, w.handler, uuid.New(), bill("B1", "INV-1"))
	require.NoError(t, err)

	_, err = w.commit(t, build(blindToNaturalKeys{w.receipts}), uuid.New(), bill("B2", "INV-2"), bill("B1-again", "INV-1"))
	require.ErrorIs(t, err, bulkimport.ErrConflict)

	known, err := w.receipts.ListIDsBySourceKeys(tenancy.WithID(t.Context(), tenancy.ID(w.tid.String())), w.tid, []string{"B1", "B2", "B1-again"})
	require.NoError(t, err)
	require.Len(t, known, 1, "the refused chunk posted none of its rows")
	posted, imported := w.postedAndImported(t)
	require.Equal(t, 1, posted)
	require.Equal(t, 1, imported)
}
