-- The customer's bounce charge on an order cancelled without a bill has no invoice receivable to sit on, so it
-- was never counted as owed (PBI-91 audit item 15). It is owed as a receivable of its own kind, bounce_charge,
-- posted once per cheque return (the row's id is the return's) and, like every opening, paid by a receipt
-- applied to it, cancelled with a reason and never deleted. Widens the kinds of ADR 0081's opening receivables.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.opening_receivables DROP CONSTRAINT opening_receivables_kind_check;
ALTER TABLE orders.opening_receivables ADD CONSTRAINT opening_receivables_kind_check
    CHECK (kind IN ('bill', 'difference', 'on_account', 'bounce_charge'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- the constraint's validation refuses the rollback while a bounce charge exists: records are never destroyed
ALTER TABLE orders.opening_receivables DROP CONSTRAINT opening_receivables_kind_check;
ALTER TABLE orders.opening_receivables ADD CONSTRAINT opening_receivables_kind_check
    CHECK (kind IN ('bill', 'difference', 'on_account'));

-- +goose StatementEnd
