-- Each verified marketplace lead reads every company's alerting views of one list; few views alert.

-- +goose NO TRANSACTION
-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS identity.idx_identity_saved_views_alerting;
CREATE INDEX CONCURRENTLY idx_identity_saved_views_alerting
    ON identity.saved_views (list_key, tenant_id, id) WHERE alerts AND archived_at IS NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS identity.idx_identity_saved_views_alerting;
