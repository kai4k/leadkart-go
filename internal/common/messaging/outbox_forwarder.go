package messaging

import (
	"fmt"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	wmsql "github.com/ThreeDotsLabs/watermill-sql/v4/pkg/sql"
	"github.com/ThreeDotsLabs/watermill/components/forwarder"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ackDeadlineMargin is the slack above the retry budget before the outbox
// subscriber redelivers an unacknowledged message.
const ackDeadlineMargin = 30 * time.Second

// forwarderBatchSize is how many outbox rows the subscriber reads, and buffers,
// per poll. The library default is 100; an import chunk event can reach about
// 8.3 MiB stored (ADR 0084, P-IM-1), so 100 rows could hold about 830 MiB in the
// worker. Delivery is serial per topic, so a small batch costs no throughput:
// 10 rows bound the worst case near 83 MiB.
const forwarderBatchSize = 10

// outboxSubscriberConfig is the watermill-sql subscriber configuration of the outbox
// forwarder. A message is redelivered when it is not acknowledged within AckDeadline,
// which must exceed the longest a handler may legitimately hold the message (every
// attempt at its timeout, plus the backoffs), or a slow handler is run a second time
// while its first delivery is still being retried.
func outboxSubscriberConfig() wmsql.SubscriberConfig {
	ackDeadline := RetryBudget(DefaultRetry, defaultHandlerTimeout) + ackDeadlineMargin
	schema := OutboxQueueSchema()
	schema.SubscribeBatchSize = forwarderBatchSize
	return wmsql.SubscriberConfig{
		SchemaAdapter:  schema,
		OffsetsAdapter: OutboxOffsetsAdapter(),
		AckDeadline:    &ackDeadline,
		// Schema is owned by goose (migration 20260604000002); the
		// library must not issue CREATE TABLE.
		InitializeSchema: false,
	}
}

// NewOutboxForwarder builds the single Watermill Forwarder that drains the
// shared transactional outbox (OutboxTable) and republishes each event to its
// destination module topic on outPub. Replaces the four hand-rolled per-module
// poll loops (ADR 0064).
//
// A watermill-sql subscriber reads enveloped rows from common.outbox
// (PostgreSQLQueueSchema, DeleteOnAck); the Forwarder unwraps each envelope
// and publishes the inner message to the destination topic embedded by
// PublishOutbox. Producer and subscriber MUST share the same schema/table —
// both go through OutboxQueueSchema, so they can't drift.
//
// outPub is the destination broker publisher (gochannel in v0.2). Drive the
// returned Forwarder with Run(ctx)/Close() like the router. The subscriber
// AckDeadline is the retry budget plus [ackDeadlineMargin].
func NewOutboxForwarder(
	pool *pgxpool.Pool,
	outPub message.Publisher,
	logger watermill.LoggerAdapter,
) (*forwarder.Forwarder, error) {
	if logger == nil {
		logger = watermill.NopLogger{}
	}
	sub, err := wmsql.NewSubscriber(wmsql.BeginnerFromPgx(pool), outboxSubscriberConfig(), logger)
	if err != nil {
		return nil, fmt.Errorf("outbox forwarder: new sql subscriber: %w", err)
	}

	fwd, err := forwarder.NewForwarder(sub, outPub, logger, forwarder.Config{
		ForwarderTopic: OutboxForwarderTopic,
	})
	if err != nil {
		return nil, fmt.Errorf("outbox forwarder: new forwarder: %w", err)
	}
	return fwd, nil
}
