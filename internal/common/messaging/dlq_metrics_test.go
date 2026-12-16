package messaging

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	wmw "github.com/ThreeDotsLabs/watermill/message/router/middleware"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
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
	if err := w.persist(ctx, poisoned("orders.reserve", "orders.events")); err != nil {
		t.Fatal(err)
	}
	if err := w.persist(ctx, poisoned("notifications.lead_assigned", "crm.events")); err != nil {
		t.Fatal(err)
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
