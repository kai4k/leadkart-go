-- +goose NO TRANSACTION
-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS app.idx_events_ok;
CREATE UNIQUE INDEX CONCURRENTLY idx_events_ok ON app.events (id);
-- +goose Down
-- +goose StatementBegin
DO $guard$
BEGIN
    PERFORM 1;
END
$guard$;
-- +goose StatementEnd
DROP INDEX CONCURRENTLY IF EXISTS app.idx_events_ok;
