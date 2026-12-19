-- Marketplace 10: a verification call records the one consent question (D9 trimmed: did the contact agree
-- that LeadKart may share the details with buying companies), and a rejection records a reason from a closed
-- set beside its free text. Both are additive: a call logged before has no answer (NULL, "not asked"), a
-- contact rejected before has no code (''). Nothing to backfill, pre-launch.
--
-- consent_given is NULL when the call did not ask. The platform lead keeps the consent (who asked, when) on
-- its own row (Task 5); this is the call's own record of the answer.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE platform.verification_calls
    ADD COLUMN consent_given boolean NULL;

ALTER TABLE platform.unverified_contacts
    ADD COLUMN rejection_reason_code varchar(32) NOT NULL DEFAULT ''
        CONSTRAINT chk_uvc_rejection_reason_code
        CHECK (rejection_reason_code IN ('', 'wrong_number', 'not_a_buyer', 'no_consent', 'duplicate', 'unreachable', 'other'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys what staff recorded (ADR 0071): it refuses while a call holds a consent answer or a rejected contact
-- holds its reason code.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM platform.verification_calls WHERE consent_given IS NOT NULL)
       OR EXISTS (SELECT 1 FROM platform.unverified_contacts WHERE rejection_reason_code <> '') THEN
        RAISE EXCEPTION 'migration 20261229010003 down: consent answers or rejection reasons exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

ALTER TABLE platform.unverified_contacts DROP COLUMN IF EXISTS rejection_reason_code;
ALTER TABLE platform.verification_calls DROP COLUMN IF EXISTS consent_given;

-- +goose StatementEnd
