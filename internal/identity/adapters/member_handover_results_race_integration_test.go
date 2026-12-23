//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
// package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest; the race is real
// transactions on two connections.

package adapters_test

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmevents "github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
	tasksevents "github.com/leadkart/leadkart-go/internal/tasks/integrationevents"
)

// completions counts the completion events each handover's subscriber enqueued in a transaction that
// committed (the subscriber returns nil only when its transaction does).
type completions struct {
	mu  sync.Mutex
	got map[uuid.UUID]int
}

func (c *completions) EnqueueInTx(_ context.Context, events ...integrationevents.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range events {
		if done, ok := e.(integrationevents.MemberHandoverCompletedV1); ok {
			c.got[done.HandoverID]++
		}
	}
	return nil
}

// LVR-I3: the CRM and the Tasks result of one handover arrive on two topics and are handled at the
// same moment, each in its own READ COMMITTED transaction. Exactly one of them emits the completion,
// every time: the store serialises the results of one handover, so the second waits for the first
// and its read sees both.
func TestHandoverResults_TwoKindsAtOnceCompleteExactlyOnce(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	tx := pg.NewTransactor(pool)
	persons, members := adapters.NewPersonRepository(pool, tx), adapters.NewMembershipRepository(pool, tx)
	tn := seedTenant(t, adapters.NewTenantRepository(pool, tx)).ID()
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tn.String()))
	lead, _ := seedHistoryMember(t, persons, members, tn)
	store := adapters.NewMemberHandoverPG(pool, tx)
	out := &completions{got: map[uuid.UUID]int{}}
	h := subscribers.NewHandoverResults(store, store, adapters.NewMemberNamesPG(pool, tx), out, tx, slog.New(slog.NewTextHandler(io.Discard, nil)))
	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

	const rounds = 25
	handovers := make([]uuid.UUID, 0, rounds)
	for range rounds {
		leaver, _ := seedHistoryMember(t, persons, members, tn)
		id := ids.NewV7()
		require.NoError(t, store.Insert(ctx, command.HandoverRecord{
			ID: id.String(), TenantID: tn, MembershipID: leaver, RequestedBy: lead, Reason: "Left the company: resigned",
			WorkTo: membership.HandoverToManager, WorkTarget: lead, Lead: lead, At: at,
		}))
		handovers = append(handovers, id)
		tid, from := uuid.MustParse(tn.String()), uuid.MustParse(leaver.String())
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			errs[0] = h.HandleLeads(t.Context(), &crmevents.CrmLeadsHandedOverV1{HandoverID: id, TenantIDClaim: tid, FromMembershipID: from, Chosen: "manager", Assigned: 3, OccurredAtUTC: at})
		}()
		go func() {
			defer wg.Done()
			<-start
			errs[1] = h.HandleTasks(t.Context(), &tasksevents.WorkItemsHandedOverV1{HandoverID: id, TenantIDClaim: tid, FromMembershipID: from, Chosen: "manager", Assigned: 2, OccurredAtUTC: at})
		}()
		close(start)
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
	}
	for _, id := range handovers {
		require.Equal(t, 1, out.got[id], "handover %s: completions emitted", id)
	}
	// a redelivery of either kind emits nothing more
	_, err := store.InsertResult(ctx, command.HandoverResult{HandoverID: handovers[0].String(), TenantID: tn, Kind: command.HandoverKindLeads, Chosen: "manager", At: at})
	require.NoError(t, err)
	require.Equal(t, 1, out.got[handovers[0]])
}
