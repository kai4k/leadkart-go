-- Apply credit, customers (plan 2 Task 3, pre-flight F9): an invoice stores who issued it as an author pair, the
-- member or the LeadKart operator's person inside the company's operator scope (ADR 0080), exactly one of them, as
-- plan 1's author pair. Until now the invoice stored only issued_by_membership_id, which for an operator was the
-- synthetic membership of the impersonation session: the real author was lost. The pair outlives the
-- orders.invoice_issued.v1 event, so a token applied to the invoice long after it was issued (a late acceptance of the
-- token saga) is authored by whoever issued it, an operator included.
--
--   * issued_by_operator_person_id: the operator's person (an identity person id, not a foreign key: ADR 0001), or NULL;
--   * issued_by_membership_id drops NOT NULL: an operator's invoice stores the person and no membership;
--   * orders_invoices_issuer_check: exactly one of the two is set.
--
-- Pre-launch: every stored invoice has a membership and no person, so the CHECK holds for every row; nothing is
-- backfilled.

-- +goose Up
-- +goose StatementBegin

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.invoices
    ADD COLUMN issued_by_operator_person_id uuid NULL,
    ALTER COLUMN issued_by_membership_id DROP NOT NULL,
    ADD CONSTRAINT orders_invoices_issuer_check
        CHECK (num_nonnulls(issued_by_membership_id, issued_by_operator_person_id) = 1);

COMMENT ON COLUMN orders.invoices.issued_by_operator_person_id IS
    'The LeadKart operator''s person who issued the invoice inside the company''s operator scope (ADR 0080), or NULL for a member''s invoice; exactly one of it and issued_by_membership_id is set.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- is_platform lets the check see every company's rows under FORCE RLS. An invoice an operator issued has no
-- membership to fall back to, and an invoice is never deleted (ADR 0071): such a database is recreated.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.invoices WHERE issued_by_operator_person_id IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261217010004 down: invoices issued by an operator exist; a pre-launch database is recreated, never rewritten';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.invoices
    DROP CONSTRAINT orders_invoices_issuer_check,
    ALTER COLUMN issued_by_membership_id SET NOT NULL,
    DROP COLUMN issued_by_operator_person_id;

-- +goose StatementEnd
