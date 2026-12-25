package messaging

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// InboxRetention is how long a dedup row is kept: far longer than any redelivery or
// automatic replay (the job's last backoff is half an hour).
const InboxRetention = 30 * 24 * time.Hour

// purgeInboxQuery keeps, however old, the rows of a (message, handler) pair that has a
// dead letter: a person may replay that at any age ([DeadLetterReplayer.ReplayNow]), and
// the row is what stops a handler that did succeed late from running twice.
const purgeInboxQuery = `
DELETE FROM identity.processed_messages p
WHERE  p.processed_at_utc < $1
AND    NOT EXISTS (SELECT 1 FROM common.dead_letter d
                   WHERE  d.message_id = p.message_id::text AND d.handler_name = p.handler_name)`

// PurgeInbox deletes the inbox rows older than [InboxRetention] at now and returns how many.
func PurgeInbox(ctx context.Context, pool *pgxpool.Pool, now time.Time) (int, error) {
	tag, err := pool.Exec(ctx, purgeInboxQuery, now.UTC().Add(-InboxRetention))
	if err != nil {
		return 0, fmt.Errorf("messaging: purge inbox: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
