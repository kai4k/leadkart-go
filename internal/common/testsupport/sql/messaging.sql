-- Test-support reads and seeds of the messaging tables (outbox, dead letters, inbox).
-- Used by internal/common/messaging/messagingtest; never by production code.

-- name: ListOutboxPayloads :many
SELECT payload FROM common.outbox ORDER BY "offset" ASC;

-- name: CountDeadLettersByHandler :one
SELECT count(*) FROM common.dead_letter WHERE handler_name = @handler_name;

-- name: CountReplaysByHandler :one
SELECT count(*) FROM common.dead_letter_replay WHERE handler_name = @handler_name;

-- name: ListDeadLetterMessageIDsByHandler :many
SELECT DISTINCT message_id FROM common.dead_letter WHERE handler_name = @handler_name ORDER BY message_id;

-- name: ListDeadLetterHandlersByMessage :many
SELECT DISTINCT handler_name FROM common.dead_letter WHERE message_id = @message_id ORDER BY handler_name;

-- name: GetDeadLetterByMessage :one
SELECT reason, handler_name FROM common.dead_letter WHERE message_id = @message_id;

-- name: InsertDeadLetter :exec
INSERT INTO common.dead_letter (id, topic, handler_name, message_id, reason, payload, metadata, dead_lettered_at)
VALUES (@id, @topic, @handler_name, @message_id, @reason, @payload, @metadata::jsonb, @dead_lettered_at);

-- name: InsertDeadLetterReplay :exec
INSERT INTO common.dead_letter_replay (id, dead_letter_id, message_id, handler_name, replayed_at)
VALUES (@id, @dead_letter_id, @message_id, @handler_name, @replayed_at);

-- name: CountProcessedMessages :one
SELECT count(*) FROM identity.processed_messages
WHERE  message_id = @message_id AND handler_name = @handler_name;

-- name: CountProcessedMessagesByMessage :one
SELECT count(*) FROM identity.processed_messages WHERE message_id = @message_id;
