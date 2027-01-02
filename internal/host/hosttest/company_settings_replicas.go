//go:build integration

package hosttest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingscommand "github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	companysettingssubscribers "github.com/leadkart/leadkart-go/internal/companysettings/ports/subscribers"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasesubscribers "github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
)

// policyStack is the production event path for company settings: the outbox
// forwarder and routers with the subscribers cmd/worker registers (the
// tenant-registered seed, the Orders replica, the Inventory replica, the Purchase
// replica), plus read access to the replicas. The Orders subscriber can start late,
// which is how the test makes Orders miss events.
type PolicyStack struct {
	Orders    *ordersadapters.PolicyReplicaRepository
	Inventory *inventoryadapters.PolicyReplicaRepository
	Purchase  *purchaseadapters.PolicyReplicaRepository
	Pool      *pgxpool.Pool
	Pubsub    *gochannel.GoChannel
	Tx        *pg.Transactor
	// handlerTimeout is the per-attempt handler timeout (zero: the router default).
	handlerTimeout time.Duration
}

// runRouter starts a router hosting handlers on the shared pub/sub and stops it
// with the test.
func (s PolicyStack) RunRouter(t *testing.T, handlers []cqrs.EventHandler) {
	t.Helper()
	log := SilentLogger()
	router, err := messaging.NewRouter(messaging.Deps{
		Subscriber:       s.Pubsub,
		Publisher:        s.Pubsub,
		Logger:           log,
		IdempotencyInbox: messaging.NewIdempotentReceiver(s.Pool),
		AuditWriter:      audit.NewWriter(s.Pool, log, time.Now),
		DeadLetters:      messaging.NewDeadLetterWriter(s.Pool, log, time.Now, nil),
		CloseTimeout:     2 * time.Second,
		Retry:            messaging.RetryConfig{MaxRetries: 1, InitialInterval: 10 * time.Millisecond, MaxInterval: 50 * time.Millisecond, Multiplier: 2.0},
		HandlerTimeout:   s.handlerTimeout,
	})
	if err != nil {
		t.Fatalf("messaging.NewRouter: %v", err)
	}
	ep, err := messaging.NewEventProcessor(router.RawRouter(), s.Pubsub, watermill.NewSlogLogger(log))
	if err != nil {
		t.Fatalf("messaging.NewEventProcessor: %v", err)
	}
	for _, h := range handlers {
		if err := router.AddCqrsHandler(ep, h); err != nil {
			t.Fatalf("AddCqrsHandler: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := router.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("router.Run: %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("router did not stop within 3s")
		}
	})
	select {
	case <-router.Running():
	case <-time.After(2 * time.Second):
		t.Fatal("router did not start within 2s")
	}
}

// ordersHandlers is the Orders subscriber, built the way cmd/worker builds it.
func (s PolicyStack) OrdersHandlers() []cqrs.EventHandler {
	return orderssubscribers.Handlers(nil, nil, nil, nil, nil,
		orderssubscribers.NewPolicyChangedSubscriber(orderscommand.NewApplyPolicyHandler(s.Tx, s.Orders)), nil)
}

// waitFor polls cond until it holds, failing after 60 seconds (a passing run returns at once; the slack absorbs full-suite load) with what.
func WaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond) // arch-test:wait-justified — poll interval inside the 60s deadline-bounded loop awaiting the async forwarder -> router -> subscriber path
	}
	t.Fatalf("timed out waiting for %s", what)
}

// replicasAt returns the Orders replica's policy and whether EVERY replica (Orders,
// Inventory, Purchase) holds exactly version v with identical policies.
func (s PolicyStack) ReplicasAt(t *testing.T, tid string, v int64) (commercepolicy.Versioned, bool) {
	t.Helper()
	o, err := s.Orders.ReadPolicy(t.Context(), tenancy.ID(tid))
	if err != nil {
		t.Fatalf("orders replica: %v", err)
	}
	i, err := s.Inventory.ReadPolicy(t.Context(), tenancy.ID(tid))
	if err != nil {
		t.Fatalf("inventory replica: %v", err)
	}
	p, err := s.Purchase.ReadPolicy(t.Context(), tenancy.ID(tid))
	if err != nil {
		t.Fatalf("purchase replica: %v", err)
	}
	return o, o.Version == v && i.Version == v && p.Version == v && EqualPolicies(t, o.Policy, i.Policy) && EqualPolicies(t, o.Policy, p.Policy)
}

func EqualPolicies(t *testing.T, a, b commercepolicy.Policy) bool {
	t.Helper()
	ra, errA := commercepolicy.Encode(a)
	rb, errB := commercepolicy.Encode(b)
	if errA != nil || errB != nil {
		t.Fatalf("encode: %v %v", errA, errB)
	}
	return string(ra) == string(rb)
}

// companyPolicyHandlers are the subscribers cmd/worker runs for a new company's commerce policy: the
// seed (its first version, the statutory GST rates included) and the Inventory, Purchase and Orders
// replicas that learn every version. A test whose router already drains the outbox hosts them there.
func CompanyPolicyHandlers(pool *pgxpool.Pool) []cqrs.EventHandler {
	log := SilentLogger()
	tx := pg.NewTransactor(pool)
	return slices.Concat(
		companysettingssubscribers.Handlers(companysettingssubscribers.NewTenantRegisteredSubscriber(
			companysettingscommand.NewSeedSettingsHandler(companysettingsadapters.NewSettingsRepository(pool, tx), time.Now))),
		inventorysubscribers.Handlers(nil, nil, inventorysubscribers.NewPolicyChangedSubscriber(
			inventorycommand.NewApplyPolicyHandler(tx, inventoryadapters.NewPolicyReplicaRepository(pool, tx)), log), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil),
		purchasesubscribers.Handlers(purchasesubscribers.NewPolicyChangedSubscriber(
			purchasecommand.NewApplyPolicyHandler(tx, purchaseadapters.NewPolicyReplicaRepository(pool, tx)), log)),
		orderssubscribers.Handlers(nil, nil, nil, nil, nil, orderssubscribers.NewPolicyChangedSubscriber(
			orderscommand.NewApplyPolicyHandler(tx, ordersadapters.NewPolicyReplicaRepository(pool, tx))), nil))
}
