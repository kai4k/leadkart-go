-- Identity: the company's granted overrides of a permission, by index (backlog "approvals", review
-- APR-I2). The approvals notice picks the nearest member who may decide a request by the token's own
-- rule (role grants ∪ unexpired granted overrides \ revoked overrides), so its holder read starts
-- from the company's grants of the approving permission as well as from its roles. The existing
-- keys cannot serve it: the primary key leads with membership_id, and idx_perm_overrides_tenant
-- reads every override of the company. Partial on kind = 'granted': revokes are only ever probed
-- per member through the primary key. Pre-launch: nothing to backfill.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_perm_overrides_granted
    ON identity.membership_permission_overrides (tenant_id, permission_name)
    WHERE kind = 'granted';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS identity.idx_perm_overrides_granted;
-- +goose StatementEnd
