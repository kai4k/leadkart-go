package idempotency_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/idempotency"
)

const testCaller = "tenant:019df708-f642-7f66-b73b-c7919f2447cb"

// fixedNow pins time at a single date so test failures are reproducible
// (Khorikov *Unit Testing* §8).
var fixedNow = time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC)

func hashOf(s string) [32]byte { return sha256.Sum256([]byte(s)) }

func TestInMemoryStore(t *testing.T) {
	t.Parallel()
	assertStoreContract(t.Context(), t, idempotency.NewInMemoryStore(func() time.Time { return fixedNow }), fixedNow)
}

// assertStoreContract is what every [idempotency.Store] promises; now is the time the
// store itself reads. The subtests share the store and the purge count needs
// them in order, so they stay serial.
func assertStoreContract(ctx context.Context, t *testing.T, store idempotency.Store, now time.Time) {
	t.Helper()
	record := func(status int, body []byte) idempotency.Record {
		return idempotency.Record{
			CallerID:        testCaller,
			Key:             uuid.New(),
			BodyHash:        hashOf("body"),
			ResponseStatus:  status,
			ResponseBody:    body,
			ResponseHeaders: map[string]string{"Content-Type": "application/json"},
			CreatedAt:       now,
			ExpiresAt:       now.Add(time.Hour),
		}
	}
	put := func(t *testing.T, r idempotency.Record) {
		t.Helper()
		if err := store.Put(ctx, r); err != nil {
			t.Fatalf("Put: %v", err)
		}
	}
	get := func(t *testing.T, caller string, key uuid.UUID) idempotency.Record {
		t.Helper()
		got, err := store.Get(ctx, caller, key, hashOf("body"))
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		return got
	}

	t.Run("returns what was stored", func(t *testing.T) { // arch-test:serial
		r := record(201, []byte(`{"id":"abc"}`))
		put(t, r)
		got := get(t, testCaller, r.Key)
		if got.Key != r.Key || got.ResponseStatus != 201 || string(got.ResponseBody) != `{"id":"abc"}` ||
			got.ResponseHeaders["Content-Type"] != "application/json" {
			t.Errorf("got %+v", got)
		}
	})

	t.Run("stores an answer without a body", func(t *testing.T) { // arch-test:serial
		r := record(204, nil)
		put(t, r)
		if got := get(t, testCaller, r.Key); got.ResponseStatus != 204 || len(got.ResponseBody) != 0 {
			t.Errorf("got %+v", got)
		}
	})

	t.Run("replaces the record of the same caller and key", func(t *testing.T) { // arch-test:serial
		r := record(200, []byte("first"))
		put(t, r)
		r.ResponseBody = []byte("second")
		put(t, r)
		if got := get(t, testCaller, r.Key); string(got.ResponseBody) != "second" {
			t.Errorf("body = %q", got.ResponseBody)
		}
	})

	t.Run("an unknown key is absent", func(t *testing.T) { // arch-test:serial
		if got := get(t, testCaller, uuid.New()); got.Key != uuid.Nil {
			t.Errorf("got %+v", got)
		}
	})

	t.Run("another caller never sees the record", func(t *testing.T) { // arch-test:serial
		r := record(201, []byte(`{"secret":"A"}`))
		put(t, r)
		if got := get(t, "tenant:bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", r.Key); got.Key != uuid.Nil {
			t.Errorf("cross-caller leak: %+v", got)
		}
	})

	t.Run("refuses the key with another body", func(t *testing.T) { // arch-test:serial
		r := record(200, []byte("ok"))
		put(t, r)
		if _, err := store.Get(ctx, testCaller, r.Key, hashOf("other")); !errors.Is(err, idempotency.ErrBodyMismatch) {
			t.Errorf("err = %v, want ErrBodyMismatch", err)
		}
	})

	t.Run("an expired record is absent", func(t *testing.T) { // arch-test:serial
		r := record(200, []byte("ok"))
		r.ExpiresAt = now.Add(-time.Minute)
		put(t, r)
		if got := get(t, testCaller, r.Key); got.Key != uuid.Nil {
			t.Errorf("got %+v", got)
		}
	})

	t.Run("refuses an invalid record", func(t *testing.T) { // arch-test:serial
		for name, spoil := range map[string]func(*idempotency.Record){
			"nil key":         func(r *idempotency.Record) { r.Key = uuid.Nil },
			"empty caller":    func(r *idempotency.Record) { r.CallerID = "" },
			"caller too long": func(r *idempotency.Record) { r.CallerID = strings.Repeat("a", idempotency.MaxCallerIDLen+1) },
			"no expiry":       func(r *idempotency.Record) { r.ExpiresAt = time.Time{} },
			"no status":       func(r *idempotency.Record) { r.ResponseStatus = 0 },
		} {
			r := record(200, []byte("ok"))
			spoil(&r)
			if err := store.Put(ctx, r); !errors.Is(err, idempotency.ErrInvalid) {
				t.Errorf("%s: err = %v, want ErrInvalid", name, err)
			}
		}
	})

	t.Run("purge drops only expired records", func(t *testing.T) { // arch-test:serial
		if _, err := store.Purge(ctx, now); err != nil {
			t.Fatalf("Purge: %v", err)
		}
		live, expired := record(200, []byte("a")), record(200, []byte("b"))
		expired.ExpiresAt = now.Add(-time.Hour)
		put(t, live)
		put(t, expired)
		purged, err := store.Purge(ctx, now)
		if err != nil || purged != 1 {
			t.Fatalf("Purge = %d, %v; want 1", purged, err)
		}
		if got := get(t, testCaller, live.Key); got.Key != live.Key {
			t.Errorf("live record purged")
		}
	})
}

// The clock is injected; a nil one is refused at construction (conformance design §4.11 M2).
func TestNewInMemoryStore_PanicsOnNilNow(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("NewInMemoryStore accepted a nil clock")
		}
	}()
	idempotency.NewInMemoryStore(nil)
}
