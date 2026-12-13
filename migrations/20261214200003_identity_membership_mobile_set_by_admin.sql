-- Who set a team member's mobile (lane OW round 1, review I-2). Only an admin-set number names its member
-- as the owner of imported customers: one set by someone at the Administrator tier or above, a super user
-- or LeadKart staff in the company, the team import, or whoever created the member with it. A number the
-- member set themself below that tier is kept but names nothing, until an admin re-saves it (which
-- endorses it). The flag lives beside the number so every match (at import, after each chunk, on a
-- member's registration, reactivation and profile update) reads one fact.
--
-- Pre-launch: no existing row is touched (no backfill; every number so far reads as not admin-set). Read
-- and written only by Identity.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.tenant_memberships
    ADD COLUMN mobile_set_by_admin boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT chk_memberships_mobile_set_by_admin CHECK (NOT mobile_set_by_admin OR mobile IS NOT NULL);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Dropping the column forgets which numbers an admin vetted: the Down refuses while any member holds one
-- (a rollback never destroys business data; roll forward instead). is_platform lets the check see every
-- company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM identity.tenant_memberships WHERE mobile_set_by_admin) THEN
        RAISE EXCEPTION 'migration 20261214200003 down: a member has an admin-set mobile (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.tenant_memberships
    DROP CONSTRAINT chk_memberships_mobile_set_by_admin,
    DROP COLUMN mobile_set_by_admin;
-- +goose StatementEnd
