package messaging

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	wmw "github.com/ThreeDotsLabs/watermill/message/router/middleware"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/leadkart/leadkart-go/internal/common/audit"
)

// failingStore refuses every insert, as a database that is down does.
type failingStore struct{}

func (failingStore) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("connection refused")
}

func poisoned(handler, topic string) *message.Message {
	msg := message.NewMessage("01J0000000000000000000000A", []byte(`{}`))
	msg.Metadata.Set(wmw.PoisonedHandlerKey, handler)
	msg.Metadata.Set(wmw.PoisonedTopicKey, topic)
	msg.Metadata.Set(wmw.ReasonForPoisonedKey, "boom")
	return msg
}

// Every poisoned message is counted when it is persisted, by handler, topic and whether its handler is
// replay-safe; a failed insert still counts (the alert must not depend on the table being writable).
func TestDeadLetterWriter_CountsEveryPoisonedMessage(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	w := newDeadLetterWriter(failingStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now,
		[]string{"notifications.lead_assigned"}, meter)

	ctx := t.Context()
	if err := w.persist(ctx, poisoned("orders.reserve", "orders.events")); err == nil {
		t.Fatal("persist hid a failed insert")
	}
	if err := w.persist(ctx, poisoned("notifications.lead_assigned", "crm.events")); err == nil {
		t.Fatal("persist hid a failed insert")
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != DeadLetteredCounterName {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				h, _ := dp.Attributes.Value("handler")
				tp, _ := dp.Attributes.Value("topic")
				rs, _ := dp.Attributes.Value("replay_safe")
				if rs.Type() != attribute.BOOL {
					t.Fatalf("replay_safe is %v, want a bool attribute", rs.Type())
				}
				got[h.AsString()+"|"+tp.AsString()+"|"+rs.String()] += dp.Value
			}
		}
	}
	want := map[string]int64{
		"orders.reserve|orders.events|false":          1,
		"notifications.lead_assigned|crm.events|true": 1,
	}
	if len(got) != len(want) {
		t.Fatalf("dead_lettered points = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("dead_lettered points = %v, want %v", got, want)
		}
	}
}

// replayStore is a store whose inserts succeed and whose replay count of every pair is n.
type replayStore struct{ n int }

func (replayStore) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (s replayStore) ReplaysOf(context.Context, string, string) (int, error) { return s.n, nil }

func (failingStore) ReplaysOf(context.Context, string, string) (int, error) {
	return 0, errors.New("connection refused")
}

func timedOut(handler string) *message.Message {
	msg := poisoned(handler, "crm.events")
	msg.Metadata.Set(wmw.ReasonForPoisonedKey, TimeoutReasonPrefix+" after 30s: context deadline exceeded")
	return msg
}

// sumOf collects the counter name's points keyed by the given attributes joined with "|".
func sumOf(t *testing.T, reader *sdkmetric.ManualReader, name string, keys ...attribute.Key) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				var parts []string
				for _, k := range keys {
					v, _ := dp.Attributes.Value(k)
					parts = append(parts, v.String())
				}
				got[strings.Join(parts, "|")] += dp.Value
			}
		}
	}
	return got
}

// Review ops I-1: a dead letter is replayable only when its handler is replay-safe AND it timed out;
// a replay-safe handler that failed for another reason waits for a person like any other.
func TestDeadLetterWriter_ReplayableIsReplaySafeAndTimedOut(t *testing.T) {
	t.Parallel()
	reader := sdkmetric.NewManualReader()
	w := newDeadLetterWriter(replayStore{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now,
		[]string{"notifications.lead_assigned"}, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"))
	for _, msg := range []*message.Message{timedOut("notifications.lead_assigned"), poisoned("notifications.lead_assigned", "crm.events"), timedOut("orders.reserve")} {
		if err := w.persist(t.Context(), msg); err != nil {
			t.Fatal(err)
		}
	}
	got := sumOf(t, reader, DeadLetteredCounterName, "handler", "replay_safe", "replayable")
	want := map[string]int64{
		"notifications.lead_assigned|true|true":  1,
		"notifications.lead_assigned|true|false": 1,
		"orders.reserve|false|false":             1,
	}
	if len(got) != len(want) {
		t.Fatalf("dead_lettered = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("dead_lettered = %v, want %v", got, want)
		}
	}
}

// Review ops I-2: a replayable dead letter whose pair already had every replay is the replay job giving
// up: dead_letter_replays_exhausted counts it; one with replays left does not.
func TestDeadLetterWriter_CountsTheReplaysExhausted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		replays int
		want    int64
	}{{MaxDeadLetterReplays - 1, 0}, {MaxDeadLetterReplays, 1}} {
		reader := sdkmetric.NewManualReader()
		w := newDeadLetterWriter(replayStore{n: tc.replays}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now,
			[]string{"notifications.lead_assigned"}, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"))
		if err := w.persist(t.Context(), timedOut("notifications.lead_assigned")); err != nil {
			t.Fatal(err)
		}
		if got := sumOf(t, reader, DeadLetterReplaysExhaustedCounterName, "handler")["notifications.lead_assigned"]; got != tc.want {
			t.Fatalf("after %d replays: exhausted %d, want %d", tc.replays, got, tc.want)
		}
	}
}

// recoveringStore refuses the first fail inserts, as a database does during an outage, then keeps the
// arguments of the one it takes.
type recoveringStore struct {
	replayStore
	fail    int
	written chan []any
}

func (s *recoveringStore) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	if s.fail > 0 {
		s.fail--
		return pgconn.CommandTag{}, errors.New("connection refused")
	}
	s.written <- args
	return pgconn.CommandTag{}, nil
}

// A dead letter is the only copy of a poisoned message: a failed insert is retried until the row is
// written, past the retry budget of one delivery too. Its text holds no byte Postgres refuses, or that
// insert would never succeed.
func TestRouter_DeadLetterIsRetriedUntilWritten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		pubsub := gochannel.NewGoChannel(gochannel.Config{}, watermill.NopLogger{})
		t.Cleanup(func() { _ = pubsub.Close() })
		store := &recoveringStore{fail: 3, written: make(chan []any, 1)}

		r, err := NewRouter(Deps{
			Subscriber:       pubsub,
			Publisher:        pubsub,
			Logger:           log,
			IdempotencyInbox: NewIdempotentReceiver(nil),
			AuditWriter:      audit.NewWriter(nil, log, time.Now),
			DeadLetters:      newDeadLetterWriter(store, log, time.Now, nil, noop.Meter{}),
			Retry:            RetryConfig{MaxRetries: 1, InitialInterval: time.Millisecond, MaxInterval: time.Millisecond, Multiplier: 2},
		})
		if err != nil {
			t.Fatal(err)
		}
		ran := make(chan error, 1)
		go func() { ran <- r.Run(t.Context()) }()
		t.Cleanup(func() { _ = r.Close(); <-ran })
		<-r.Running()

		msg := poisoned("orders.reserve", "orders.events")
		msg.Metadata.Set(wmw.ReasonForPoisonedKey, "bad\x00byte \xff here")
		if err := pubsub.Publish(DeadLetterTopic, msg); err != nil {
			t.Fatal(err)
		}

		select {
		case args := <-store.written:
			if reason := args[4].(string); reason != "badbyte \uFFFD here" {
				t.Fatalf("reason = %q", reason)
			}
			if meta := string(args[6].([]byte)); strings.Contains(meta, `\u0000`) {
				t.Fatalf("metadata holds a NUL jsonb refuses: %s", meta)
			}
		case <-time.After(5 * time.Second): // virtual time: the backoff sleeps cost nothing
			t.Fatal("dead letter never written: the failed insert was acked")
		}
	})
}
