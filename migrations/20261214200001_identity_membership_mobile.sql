-- A team member's mobile (owner decision 2026-12-14, lane OW). An imported customer names the member who
-- owns it by that member's mobile (the workbook's "Owner mobile", MARG's SMS number), so the number lives
-- on the membership: per company, as every login is (ADR 0079 amendment). Optional. Stored in the E.164
-- form of an Indian mobile, the rule lead phones keep: +91, then 6 to 9, then nine digits
-- (common/phone.ParseIndianMobile normalises what a person typed).
--
-- One company's members who have not left hold distinct mobiles (uq_memberships_tenant_mobile): an owner
-- mobile names one member. A member who left keeps the number on record and no longer counts, so the
-- number is free for someone else; reactivating them while another member holds it is refused by the
-- same index (the API answers 409 mobile_taken).
--
-- Pre-launch: no existing row is touched (no backfill). Read and written only by Identity.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.tenant_memberships
    ADD COLUMN mobile text NULL,
    ADD CONSTRAINT chk_memberships_mobile_e164 CHECK (mobile IS NULL OR mobile ~ '^\+91[6-9][0-9]{9}$');
-- The partial index both keeps the rule and serves the lookups by mobile (the import's owner match, the
-- clash check), which always ask among the company's members who have not left.
CREATE UNIQUE INDEX uq_memberships_tenant_mobile ON identity.tenant_memberships (tenant_id, mobile)
    WHERE mobile IS NOT NULL AND status <> 'left';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Dropping the column forgets the members' mobiles: the Down refuses while any member has one (a
-- rollback never destroys business data; roll forward instead). is_platform lets the check see every
-- company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM identity.tenant_memberships WHERE mobile IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261214200001 down: a member has a mobile (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX identity.uq_memberships_tenant_mobile;
ALTER TABLE identity.tenant_memberships
    DROP CONSTRAINT chk_memberships_mobile_e164,
    DROP COLUMN mobile;
-- +goose StatementEnd
