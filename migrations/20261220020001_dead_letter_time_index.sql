-- The dead-letter gauge (leadkart.messaging.dead_letters.unreplayed, internal/common/messaging) reads the
-- dead letters of the last 30 days. idx_dead_letter_topic_time and idx_dead_letter_handler_time lead with
-- the topic and the handler, so neither bounds a read by time alone; this index lets the gauge read the
-- window, never the history (TestDeadLetterGauges_PlanUsesTheTimeIndex).
--
-- Pre-launch: plain CREATE INDEX, nothing to backfill.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_dead_letter_time ON common.dead_letter (dead_lettered_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX common.idx_dead_letter_time;
-- +goose StatementEnd
