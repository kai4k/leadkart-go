-- Purchase tolerances are company settings (PUR-M4): purchase.invoice_total_tolerance_paise (0..10000,
-- default 100) is how far a supplier's invoice total may be from the lines and their tax. The bill's
-- round-off line is that difference, so its bound follows the setting's largest value (₹100 each way)
-- instead of the one rupee the constant allowed. The bill domain refuses past the company's own value.
-- The CHECK is replaced, not loosened past the setting's bound: ADR 0070 (the company commerce policy
-- owns business rules a company may choose; integrity bounds stay in the schema).

-- +goose Up
-- +goose StatementBegin

ALTER TABLE purchase.bills DROP CONSTRAINT bills_round_off_paise_check;
ALTER TABLE purchase.bills ADD CONSTRAINT bills_round_off_paise_check CHECK (round_off_paise BETWEEN -10000 AND 10000);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE purchase.bills DROP CONSTRAINT bills_round_off_paise_check;
ALTER TABLE purchase.bills ADD CONSTRAINT bills_round_off_paise_check CHECK (round_off_paise BETWEEN -100 AND 100) NOT VALID;

-- +goose StatementEnd
