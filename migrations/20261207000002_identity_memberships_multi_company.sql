-- LeadKart Go — one person, one login, Active in several companies at once (ADR 0079):
-- the one-Active-membership-per-person unique index goes. A person with more than one
-- Active membership chooses the company at sign-in; a refresh stays in its family's
-- company. The person_id lookup of their Active memberships (sign-in, the joins' check)
-- keeps a plain partial index. No data change (pre-launch).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX identity.uq_memberships_person_active;

CREATE INDEX idx_memberships_person_active
    ON identity.tenant_memberships (person_id)
    WHERE status = 'active';

COMMENT ON TABLE identity.tenant_memberships IS 'Per-tenant junction (Person ↔ Tenant). Tenant-scoped, FORCE RLS. One membership per person per tenant; a person may be active in several tenants (ADR 0079).';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX identity.idx_memberships_person_active;

CREATE UNIQUE INDEX uq_memberships_person_active
    ON identity.tenant_memberships (person_id)
    WHERE status = 'active';

COMMENT ON TABLE identity.tenant_memberships IS 'Per-tenant junction (Person ↔ Tenant). Tenant-scoped, FORCE RLS. Single-Active-Membership invariant via partial unique index.';
-- +goose StatementEnd
