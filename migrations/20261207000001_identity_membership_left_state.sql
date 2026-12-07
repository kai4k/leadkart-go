-- LeadKart Go — a membership has three states (ADR 0079): active, inactive (switched
-- off, still with the company) and left (an ex-employee, their work handed over).
-- 'inactive' used to mean "left"; the domain now writes 'left' for a leaver, so the
-- status CHECK admits it. No data change (pre-launch, no row to carry over).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.tenant_memberships
    DROP CONSTRAINT tenant_memberships_status_check,
    ADD CONSTRAINT tenant_memberships_status_check
        CHECK (status IN ('active', 'inactive', 'left'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE identity.tenant_memberships
    DROP CONSTRAINT tenant_memberships_status_check,
    ADD CONSTRAINT tenant_memberships_status_check
        CHECK (status IN ('active', 'inactive'));
-- +goose StatementEnd
