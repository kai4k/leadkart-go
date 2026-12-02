-- A receivable row adds up (review GOR-M14): outstanding = billed - received (refunds and cheque returns
-- negative) - credited - written off + the bounce charges the customer owes on top of the bill. The
-- charges were in the outstanding figure but on no column, so a row with a Rs 250 bounce charge did not
-- add up and the web could not say why. charges_paise holds them, written by RefreshReceivable with the
-- rest, and a CHECK keeps the row's arithmetic.
--
-- Pre-launch: a development database whose receivables carry a bounce charge fails the CHECK here and is
-- recreated (BFF_API_CHANGES 5k).

-- +goose Up
-- +goose StatementBegin

ALTER TABLE orders.receivables ADD COLUMN charges_paise bigint NOT NULL DEFAULT 0 CHECK (charges_paise >= 0);

ALTER TABLE orders.receivables ADD CONSTRAINT orders_receivables_adds_up_check
    CHECK (outstanding_paise = billed_paise - received_paise - credited_paise - written_off_paise + charges_paise);

COMMENT ON COLUMN orders.receivables.charges_paise IS
    'Bounce charges the customer owes on this order''s invoice, on top of the bill (cheque returns charged to the order).';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE orders.receivables DROP CONSTRAINT IF EXISTS orders_receivables_adds_up_check;
ALTER TABLE orders.receivables DROP COLUMN IF EXISTS charges_paise;

-- +goose StatementEnd
