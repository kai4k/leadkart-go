//go:build integration

package hosttest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
)

// invalidationFastPathBudget is the wall-clock budget for the
// forwarder→router→subscriber→Invalidate→family-revoke chain. The
// subscriber's Watermill retry middleware recovers transient
// Invalidate failures (5 attempts, 200ms→5s exponential, ~5-10s
// max worst case). 15s tolerates that retry envelope on busy CI
// runners while still being well under the 30s SecurityStampCache
// TTL — the assertion still distinguishes "cache-invalidation
// cascade ran" from "TTL fallback masked the failure."
const InvalidationFastPathBudget = 15 * time.Second

// postJSONWithBearer mirrors postJSON with an Authorization header.
func PostJSONWithBearer(t *testing.T, url, bearer string, body any) HttpResp {
	t.Helper()
	buf := &bytes.Buffer{}
	if err := json.NewEncoder(buf).Encode(body); err != nil {
		t.Fatalf("encode body: %v", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, buf)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return HttpResp{Status: resp.StatusCode, Body: respBody}
}

// startStampCascade wires the same outbox-forwarder + router + subscribers stack
// internal/host/run.go runs in production. Without it, the events the commands emit
// to the outbox (password change, stamp rotation, membership deactivation) never
// reach the cascade subscribers (cache eviction, family revocation).
func StartStampCascade(t *testing.T, pool *pgxpool.Pool, wiring host.IdentityWiring) {
	t.Helper()

	pubsub := gochannel.NewGoChannel(gochannel.Config{}, watermill.NewSlogLogger(SilentLogger()))
	t.Cleanup(func() { _ = pubsub.Close() })

	outboxForwarder, err := messaging.NewOutboxForwarder(pool, pubsub, watermill.NewSlogLogger(SilentLogger()))
	if err != nil {
		t.Fatalf("messaging.NewOutboxForwarder: %v", err)
	}
	router, err := messaging.NewRouter(messaging.Deps{
		Subscriber:       pubsub,
		Publisher:        pubsub,
		Logger:           SilentLogger(),
		IdempotencyInbox: messaging.NewIdempotentReceiver(pool),
		AuditWriter:      audit.NewWriter(pool, SilentLogger(), time.Now),
		DeadLetters:      messaging.NewDeadLetterWriter(pool, SilentLogger(), time.Now, nil),
		CloseTimeout:     2 * time.Second,
		Retry: messaging.RetryConfig{
			MaxRetries:      1,
			InitialInterval: 10 * time.Millisecond,
			MaxInterval:     50 * time.Millisecond,
			Multiplier:      2.0,
		},
	})
	if err != nil {
		t.Fatalf("messaging.NewRouter: %v", err)
	}
	// ADR 0067 — Register was deleted; build the cqrs EventProcessor over
	// the router + register every identity handler with the canonical
	// resilience stack (mirrors registerIdentityHandlers in the subscribers
	// integration test, inlined here since that helper is in another package).
	ep, err := messaging.NewEventProcessor(router.RawRouter(), pubsub, watermill.NewSlogLogger(SilentLogger()))
	if err != nil {
		t.Fatalf("messaging.NewEventProcessor: %v", err)
	}
	for _, h := range subscribers.Handlers(wiring.Families, wiring.StampCache, SilentLogger(), time.Now) {
		if err := router.AddCqrsHandler(ep, h); err != nil {
			t.Fatalf("AddCqrsHandler: %v", err)
		}
	}

	stackCtx, stackCancel := context.WithCancel(t.Context())
	t.Cleanup(stackCancel)

	go func() {
		if err := outboxForwarder.Run(stackCtx); err != nil && !errors.Is(err, context.Canceled) {
			t.Logf("forwarder: %v", err)
		}
	}()
	t.Cleanup(func() { _ = outboxForwarder.Close() })

	routerDone := make(chan struct{})
	go func() {
		defer close(routerDone)
		if err := router.Run(stackCtx); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("router.Run: %v", err)
		}
	}()
	t.Cleanup(func() {
		stackCancel()
		select {
		case <-routerDone:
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
